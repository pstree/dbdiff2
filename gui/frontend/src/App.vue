<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { Events } from '@wailsio/runtime'
import { ConfigService } from '../bindings/dbdiff2gui'
import type { AppInfo, DiffConfig, LastRun, LogLine, RunResult, SQLFiles, TableStat } from '../bindings/dbdiff2gui'
import DbCard from './components/DbCard.vue'
import LogPanel from './components/LogPanel.vue'
import SqlPanel from './components/SqlPanel.vue'

// 结果行尾部带有后端追加的 ` 状态 ok|fail|skipped` 和可选的原因，旧版本没有这一段
const statRegexp = /表：(.+?) 新增 (\d+) 行 修改 (\d+) 行 删除 (\d+) 行 耗时 (\d+h\d+m\d+s)(.*)$/

// 主题保存在 localStorage，没有记录时使用暗色
type Theme = 'dark' | 'light'

const themeKey = 'dbdiff-theme'

function loadTheme(): Theme {
  try {
    const saved = localStorage.getItem(themeKey)
    if (saved === 'dark' || saved === 'light') {
      return saved
    }
  } catch {
    // 隐私模式下 localStorage 不可用，直接使用默认主题
  }

  return 'dark'
}

const theme = ref<Theme>(loadTheme())

function applyTheme(value: Theme): void {
  document.documentElement.dataset.theme = value
  try {
    localStorage.setItem(themeKey, value)
  } catch {
    // 写入失败不影响本次切换
  }
}

// 在挂载前写入，首帧就是正确的主题
document.documentElement.dataset.theme = theme.value

function toggleTheme(): void {
  theme.value = theme.value === 'dark' ? 'light' : 'dark'
  applyTheme(theme.value)
}

// 高级参数在 JSON 里是带连字符的键，单独用一个对象保存，避免在模板里写下标访问
const advanced = reactive({ chunkSize: 5000, threadCount: 8, useChecksum: false, useCheckpoint: true })

type BaseConfig = Omit<DiffConfig, 'chunk-size' | 'check-thread-count' | 'use-checksum' | 'use-checkpoint'>

const config = reactive<BaseConfig>({
  outDir: 'sql',
  logFile: 'log/ndsdiff.log',
  source: { host: '127.0.0.1', port: 3306, user: 'root', password: '', database: '' },
  target: { host: '127.0.0.1', port: 3306, user: 'root', password: '', database: '' },
  includeTable: [],
  ignoreColumns: [],
  scripts: { insert: true, update: true, delete: true }
})

const includeText = ref('')
const ignoreText = ref('')

const info = ref<AppInfo | null>(null)
// webOn is the status of the browser access, it is off when the app starts.
const webOn = ref(false)
const logs = ref<LogLine[]>([])
// progress is the current table progress, it is only shown in the ticker of the log panel
const progress = ref('')
const stats = ref<TableStat[]>([])
// comparedTables records the tables which already have a compare result, the
// rows taken from the config are shown as pending with a dash instead of numbers.
const comparedTables = ref<string[]>([])
const sql = ref<SQLFiles>({ outDir: '', tables: [] })
const selectedTable = ref('')
const running = ref(false)
// reRunning is the table which is being compared again, empty means no single table task.
const reRunning = ref('')
// extractingIDs is true while the ids of every table are being extracted.
const extractingIDs = ref(false)
const building = ref(false)
const saving = ref(false)
const showConfig = ref(false)
const message = ref('')
const messageType = ref<'info' | 'error'>('info')
let messageTimer: ReturnType<typeof setTimeout> | undefined

// failedCount is the tables which were not compared completely in this run.
const failedCount = computed(() => stats.value.filter((item) => isFailed(item)).length)

const totals = computed(() => {
  return stats.value.reduce(
    (acc, item) => {
      acc.insert += item.insert
      acc.update += item.update
      acc.delete += item.delete
      return acc
    },
    { insert: 0, update: 0, delete: 0 }
  )
})

const lastRun = ref<{ exitCode: number; cost: string; state: string } | null>(null)
// lastFinished is the finish time of the restored or just finished compare.
const lastFinished = ref('')

// normalizeTable strips the backticks of `db`.`table`, the sql files are named by the plain name.
function normalizeTable(name: string): string {
  return name.replace(/`/g, '')
}

// stripTableLimit removes the `,123` primary key limit of an includeTable entry, the
// rows of the table list are matched by the bare table name the cli logs.
function stripTableLimit(name: string): string {
  const text = name.trim()
  const index = text.lastIndexOf(',')
  if (index < 0) {
    return text
  }
  const limit = text.slice(index + 1).trim()
  return /^-?\d+$/.test(limit) ? text.slice(0, index).trim() : text
}

// tableKey returns the comparable form of a table name, the config stores the plain
// name while the cli prints the qualified one in the log.
function tableKey(name: string): string {
  return normalizeTable(stripTableLimit(name)).trim().toLowerCase()
}

// qualifiedTableName prefixes the plain table name with the target database, so the
// pending row matches the `db`.`table` which the cli logs when the table is compared.
function qualifiedTableName(name: string): string {
  const plain = stripTableLimit(name)
  if (plain === '') {
    return ''
  }
  if (normalizeTable(plain).includes('.')) {
    return plain
  }

  const db = config.target.database
  return db ? `\`${db}\`.${plain}` : plain
}

// fillPendingTables shows the tables of the config before the first run, the
// rows carry no result yet and are rendered with a dash.
function fillPendingTables(names: string[]): void {
  if (stats.value.length > 0) {
    return
  }

  stats.value = names
    .map((name) => qualifiedTableName(name))
    .filter((name) => name.length > 0)
    .map((name) => ({ table: name, insert: 0, update: 0, delete: 0, cost: '', status: '', reason: '' }))
}

// markCompared records that the table has a real compare result now.
function markCompared(name: string): void {
  const key = tableKey(name)
  if (!comparedTables.value.includes(key)) {
    comparedTables.value.push(key)
  }
}

// hasResult reports whether the row of the table shows numbers instead of a dash.
function hasResult(name: string): boolean {
  return comparedTables.value.includes(tableKey(name))
}

// isFailed reports whether the table was not compared completely: the backend marks the
// tables which failed, were skipped or of which a part was not compared.
function isFailed(item: TableStat): boolean {
  return item.status !== '' && item.status !== 'ok'
}

// failTitle is the tooltip of the failed badge, it explains why the table failed.
function failTitle(item: TableStat): string {
  return item.reason || '该表没有完成比对'
}

// parseStatTail reads the ` 状态 ok 原因 ...` tail which the diff inspector appends to
// the numbers of a table, an older log line has no tail and stays without a status.
function parseStatTail(tail: string): { status: string; reason: string } {
  const text = tail.replace(/"\]\s*$/, '').replace(/"\s*$/, '').trim()
  if (!text.startsWith('状态 ')) {
    return { status: '', reason: '' }
  }

  const rest = text.slice('状态 '.length)
  const mark = ' 原因 '
  const index = rest.indexOf(mark)
  if (index < 0) {
    return { status: rest.trim(), reason: '' }
  }

  return {
    status: rest.slice(0, index).trim(),
    reason: rest.slice(index + mark.length).replace(/\\"/g, '"').trim()
  }
}

// markUncompared marks every table which got no result in this run as failed, a table
// which was skipped or never reached looks like a table without any difference otherwise.
function markUncompared(): void {
  stats.value = stats.value.map((item) =>
    hasResult(item.table) ? item : { ...item, status: 'fail', reason: '本次运行没有返回该表的对比结果' }
  )
}

// nowText formats the current time like the backend does for the saved result.
function nowText(): string {
  const date = new Date()
  const pad = (value: number) => String(value).padStart(2, '0')

  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}

// restoreLastRun shows the result of the last compare when the program is opened again,
// the sql files are still on disk so the right panel is filled from them.
async function restoreLastRun(): Promise<void> {
  try {
    const last: LastRun | null = await ConfigService.LastResult()
    if (!last) {
      return
    }

    // 只要知道上一次是怎么结束的就要恢复按钮，即使没有表结果（第一次运行就被中断）
    lastRun.value = { exitCode: last.exitCode, cost: last.cost, state: last.state }
    // 对比还在跑（比如用浏览器打开正在运行的窗口）时按钮显示对比中，而不是继续对比
    running.value = last.state === 'running'
    if (!last.tables || last.tables.length === 0) {
      return
    }

    stats.value = last.tables.map((item) => ({ ...item }))
    comparedTables.value = last.tables.map((item) => tableKey(item.table))
    logs.value = (last.logs || []).map((item) => ({ ...item }))
    lastFinished.value = last.finishedAt || ''
    progress.value = ''

    await refreshSQL()
    pickDefaultTable(stats.value)
  } catch (err) {
    flash(errorText(err), 'error')
  }
}

// mergeStats keeps the rows which are already shown (the pending tables of the config)
// and fills them with the results of this run, so the list never becomes empty.
function mergeStats(current: TableStat[], results: TableStat[]): TableStat[] {
  const merged = current.map((row) => {
    const hit = results.find((item) => tableKey(item.table) === tableKey(row.table))
    return hit ? { ...hit } : row
  })

  for (const item of results) {
    if (!merged.some((row) => tableKey(row.table) === tableKey(item.table))) {
      merged.push({ ...item })
    }
  }

  return merged
}

const selectedSQL = computed(() => {
  const name = normalizeTable(selectedTable.value)
  if (!name) {
    return null
  }

  return (sql.value.tables || []).find((item) => item.table === name) || null
})

// findTableSQL returns the generated sql of one table from the current snapshot.
function findTableSQL(name: string): boolean {
  const key = normalizeTable(name)
  return (sql.value.tables || []).some((item) => item.table === key)
}

// refreshSQL re-reads the sql directory, the files are written table by table during a run.
async function refreshSQL(): Promise<void> {
  try {
    sql.value = await ConfigService.LoadSQL(config.outDir)
  } catch (err) {
    flash(errorText(err), 'error')
  }
}

let sqlRefreshTimer: ReturnType<typeof setTimeout> | undefined

// scheduleSQLRefresh coalesces the reloads triggered by the finished tables.
function scheduleSQLRefresh(): void {
  clearTimeout(sqlRefreshTimer)
  sqlRefreshTimer = setTimeout(() => void refreshSQL(), 200)
}

// selectTable loads the sql of the table on demand, so a finished table can be
// opened before the whole run ends.
async function selectTable(name: string): Promise<void> {
  selectedTable.value = name
  if (!findTableSQL(name)) {
    await refreshSQL()
  }
}

// pickDefaultTable selects the first table which has generated sql, so the sql panel is filled after a run.
function pickDefaultTable(items: TableStat[]): void {
  const first = items.find((item) =>
    (sql.value.tables || []).some((entry) => entry.table === normalizeTable(item.table))
  )
  selectedTable.value = first ? first.table : items[0]?.table || ''
}

// resumeNext reports whether the last compare died before it finished. In that case the
// button continues the run and keeps the checkpoints and the sql of the interrupted run.
const resumeNext = computed(() => lastRun.value?.state === 'interrupted')
// runningResume keeps the mode of the running task, the last result is cleared when the
// run starts so it can't be read from `lastRun` any more.
const runningResume = ref(false)

const statusText = computed(() => {
  if (running.value) {
    return runningResume.value ? '正在继续对比' : '正在对比'
  }
  if (reRunning.value) {
    return '正在重新对比'
  }
  if (!lastRun.value) {
    return '待运行'
  }
  if (lastRun.value.state === 'interrupted') {
    return '对比中断'
  }
  if (lastRun.value.state === 'stopped') {
    return '已停止'
  }

  return lastRun.value.exitCode === 0 ? '数据一致' : '存在差异'
})

const statusKind = computed(() => {
  if (running.value || reRunning.value) {
    return 'busy'
  }
  if (!lastRun.value) {
    return 'idle'
  }

  return lastRun.value.exitCode === 0 ? 'ok' : 'diff'
})

function flash(text: string, type: 'info' | 'error' = 'info'): void {
  message.value = text
  messageType.value = type
  clearTimeout(messageTimer)
  messageTimer = setTimeout(() => (message.value = ''), 4000)
}

function errorText(err: unknown): string {
  if (typeof err === 'string') {
    return err
  }
  if (err instanceof Error) {
    return err.message
  }

  return String(err)
}

function splitList(text: string): string[] {
  return text
    .split(/[\n,，]/)
    .map((item) => item.trim())
    .filter((item) => item.length > 0)
}

function collectConfig(): DiffConfig {
  return {
    ...config,
    source: { ...config.source },
    target: { ...config.target },
    scripts: { ...config.scripts },
    includeTable: splitList(includeText.value),
    ignoreColumns: splitList(ignoreText.value),
    'chunk-size': advanced.chunkSize > 0 ? advanced.chunkSize : 5000,
    'check-thread-count': advanced.threadCount > 0 ? advanced.threadCount : 8,
    'use-checksum': advanced.useChecksum,
    'use-checkpoint': advanced.useCheckpoint
  }
}

function applyConfig(cfg: DiffConfig): void {
  config.outDir = cfg.outDir || 'sql'
  config.logFile = cfg.logFile || ''
  config.source = { ...cfg.source }
  config.target = { ...cfg.target }
  config.scripts = { ...cfg.scripts }
  includeText.value = (cfg.includeTable || []).join('\n')
  ignoreText.value = (cfg.ignoreColumns || []).join('\n')
  advanced.chunkSize = cfg['chunk-size'] || 5000
  advanced.threadCount = cfg['check-thread-count'] || 8
  advanced.useChecksum = cfg['use-checksum'] ?? false
  advanced.useCheckpoint = cfg['use-checkpoint'] ?? true
  fillPendingTables(cfg.includeTable || [])
}

// progressText returns the progress part of a log line, the line is logged by the
// cli as `... ["进度：`db`.`table` 已比对 1/10 块 共 5000 行 耗时 0h0m1s"]`
function progressText(line: string): string {
  const mark = '进度：'
  const index = line.indexOf(mark)
  if (index < 0) {
    return ''
  }

  return line
    .slice(index + mark.length)
    .trim()
    .replace(/"\]$/, '')
    .trim()
}

function appendLog(line: LogLine): void {
  // the progress lines are shown in the ticker only, they are not written into the log body
  const text = progressText(line.line)
  if (text) {
    progress.value = text
    return
  }

  logs.value.push(line)
  if (logs.value.length > 800) {
    logs.value.splice(0, logs.value.length - 800)
  }

  const match = statRegexp.exec(line.line)
  if (!match) {
    return
  }

  const tail = parseStatTail(match[6] || '')
  const stat: TableStat = {
    table: match[1],
    insert: Number(match[2]),
    update: Number(match[3]),
    delete: Number(match[4]),
    cost: match[5],
    status: tail.status,
    reason: tail.reason
  }
  // the row of this table may already exist as a pending one, fill it in place so the
  // list keeps its order and the numbers replace the dash immediately.
  const index = stats.value.findIndex((item) => tableKey(item.table) === tableKey(stat.table))
  if (index >= 0) {
    stats.value.splice(index, 1, stat)
  } else {
    stats.value.push(stat)
  }
  markCompared(stat.table)

  // the table has just been written, refresh the panel if it is the selected one
  if (tableKey(stat.table) === tableKey(selectedTable.value)) {
    scheduleSQLRefresh()
  }
}

async function refreshInfo(): Promise<void> {
  try {
    info.value = await ConfigService.Info()
    webOn.value = await ConfigService.WebStatus()
  } catch (err) {
    flash(errorText(err), 'error')
  }
}

// toggleWeb switches the browser access which is served on port 18066.
async function toggleWeb(): Promise<void> {
  try {
    webOn.value = await ConfigService.ToggleWeb()
    flash(webOn.value ? '浏览器访问已开启：http://localhost:18066' : '浏览器访问已关闭')
  } catch (err) {
    flash(errorText(err), 'error')
  }
}

async function save(): Promise<void> {
  saving.value = true
  try {
    const path = await ConfigService.SaveConfig(collectConfig())
    flash(`配置已保存：${path}`)
    showConfig.value = false
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    saving.value = false
  }
}

function clearLogs(): void {
  logs.value = []
  progress.value = ''
}

function openConfig(): void {
  showConfig.value = true
}

function closeConfig(): void {
  showConfig.value = false
}

// esc closes the config dialog
function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && showConfig.value) {
    closeConfig()
  }
}

async function run(): Promise<void> {
  if (running.value || reRunning.value) {
    return
  }

  const cfg = collectConfig()
  // 上次异常中断时这次是继续对比，后端会保留断点与已产出的 SQL
  const resume = resumeNext.value

  running.value = true
  runningResume.value = resume
  logs.value = []
  progress.value = ''
  // keep the table list of the config, the rows are filled with the numbers while the
  // run goes on, instead of clearing the list and showing nothing during the compare.
  stats.value = []
  comparedTables.value = []
  fillPendingTables(cfg.includeTable || [])
  sql.value = { outDir: '', tables: [] }
  selectedTable.value = ''
  lastRun.value = null
  lastFinished.value = ''
  if (resume) {
    flash('继续上次中断的对比')
  }

  try {
    const result: RunResult | null = await ConfigService.RunDiff(cfg)
    if (result) {
      stats.value = mergeStats(stats.value, result.tables || [])
      comparedTables.value = (result.tables || []).map((item) => tableKey(item.table))
      // 没有返回结果的表（被跳过、运行中断）在列表里标成失败，否则和「没有差异」无法区分
      markUncompared()
      sql.value = result.sql
      pickDefaultTable(stats.value)
      lastRun.value = { exitCode: result.exitCode, cost: result.cost, state: result.state }
      lastFinished.value = nowText()
      flash(result.exitCode === 0 ? '对比完成：数据一致' : `对比完成：存在差异（exit ${result.exitCode}）`)
    }
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    running.value = false
    runningResume.value = false
    await refreshInfo()
  }
}

async function stop(): Promise<void> {
  try {
    await ConfigService.Stop()
    flash('已发送停止信号')
  } catch (err) {
    flash(errorText(err), 'error')
  }
}

// recompare runs the compare of one table again and replaces the row's result,
// the sql of the table is rewritten by the backend.
async function recompare(item: TableStat): Promise<void> {
  if (running.value || reRunning.value) {
    return
  }

  reRunning.value = item.table
  progress.value = ''
  try {
    const stat = await ConfigService.RecompareTable(collectConfig(), item.table)
    if (!stat) {
      flash(`未获取到 ${normalizeTable(item.table)} 的对比结果`, 'error')
      return
    }

    const index = stats.value.findIndex((row) => tableKey(row.table) === tableKey(stat.table))
    if (index >= 0) {
      stats.value.splice(index, 1, stat)
    } else {
      stats.value.push(stat)
    }
    selectedTable.value = stat.table
    markCompared(stat.table)
    await refreshSQL()
    flash(`已重新对比：${normalizeTable(stat.table)}`)
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    reRunning.value = ''
  }
}

// extractAllIDs writes the `<table>_<type>_ids.sql` files of every table which
// has generated sql, the files are written next to the sql files.
async function extractAllIDs(): Promise<void> {
  if (extractingIDs.value || running.value || reRunning.value) {
    return
  }

  extractingIDs.value = true
  try {
    const summary = await ConfigService.ExtractAllIDs(config.outDir)
    if (!summary) {
      flash('未返回提取结果', 'error')
      return
    }
    if (summary.failures > 0) {
      const first = summary.errors && summary.errors.length > 0 ? `：${summary.errors[0]}` : ''
      flash(
        `已提取 ${summary.tables} 张表、${summary.ids} 个 ID，${summary.failures} 个文件失败${first}`,
        'error'
      )
      return
    }

    flash(`已提取 ${summary.tables} 张表、${summary.files} 个 ID 文件、共 ${summary.ids} 个 ID`)
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    extractingIDs.value = false
  }
}

async function buildCLI(): Promise<void> {
  building.value = true
  flash('正在编译对比程序…')
  try {
    await ConfigService.BuildCLI()
    await refreshInfo()
    flash('对比程序编译完成')
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    building.value = false
  }
}

function openOutDir(): void {
  ConfigService.OpenOutDir(config.outDir)
}

// onFocus refreshes the paths so a sdi compiled outside of the gui is detected
// as soon as the window gets the focus back.
function onFocus(): void {
  void refreshInfo()
}

onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown)
  window.removeEventListener('focus', onFocus)
})

onMounted(async () => {
  window.addEventListener('keydown', onKeydown)
  window.addEventListener('focus', onFocus)
  Events.On('diff:log', (event: { data: LogLine }) => appendLog(event.data))
  // 后端广播对比的启停，浏览器窗口与发起对比的窗口保持同一个按钮状态
  Events.On('diff:state', (event: { data: string }) => {
    const state = event.data
    running.value = state === 'running'
    if (state === 'running') {
      runningResume.value = false
      return
    }
    runningResume.value = false
    // 另一个窗口发起或结束的对比，本窗口重新读取结果（等后端把结果写完）
    setTimeout(() => void restoreLastRun(), 600)
  })

  await refreshInfo()
  try {
    const cfg = await ConfigService.LoadConfig()
    if (cfg) {
      applyConfig(cfg)
    }
  } catch (err) {
    flash(errorText(err), 'error')
  }

  await restoreLastRun()
})
</script>

<template>
  <div class="app">
    <header class="topbar">
      <div class="brand">
        <div class="logo">DB</div>
        <div>
          <h1>DB Diff</h1>
          <p>MySQL 数据对比 · 差异 SQL 生成</p>
        </div>
      </div>

      <div class="topbar-right">
        <span class="pill" :class="statusKind"><i></i>{{ statusText }}</span>
        <span
          class="pill"
          :class="{ ok: info?.cliExists }"
          :title="info?.cliExists ? `对比程序：${info?.cliPath}` : `未找到 ${info?.cliPath || 'sdi'}，可在配置面板中重新编译`"
        >
          {{ info?.cliExists ? ' 已就绪' : 'CLI 未编译' }}
        </span>
        <span class="config-path" :title="info?.configPath || ''">{{ info?.configPath || '' }}</span>

        <div class="topbar-actions">
          <button
            class="ghost web-toggle"
            :class="{ ok: webOn }"
            :title="webOn ? '浏览器访问：http://localhost:18066' : '开启浏览器访问（默认关闭）'"
            @click="toggleWeb"
          >
            <svg
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              stroke-width="1.7"
              stroke-linecap="round"
            >
              <circle cx="12" cy="12" r="8.4" />
              <path d="M3.6 12h16.8M12 3.6c2.2 2.4 3.4 5.3 3.4 8.4s-1.2 6-3.4 8.4c-2.2-2.4-3.4-5.3-3.4-8.4s1.2-6 3.4-8.4z" />
            </svg>
            {{ webOn ? 'Web 开启' : 'Web 访问' }}
          </button>
          <button
            class="ghost theme-toggle"
            :title="theme === 'dark' ? '切换到白天模式' : '切换到黑夜模式'"
            @click="toggleTheme"
          >
            <svg
              v-if="theme === 'dark'"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              stroke-width="1.7"
              stroke-linecap="round"
            >
              <circle cx="12" cy="12" r="4.2" />
              <path
                d="M12 2.6v2.2M12 19.2v2.2M2.6 12h2.2M19.2 12h2.2M5.2 5.2l1.6 1.6M17.2 17.2l1.6 1.6M18.8 5.2l-1.6 1.6M6.8 17.2l-1.6 1.6"
              />
            </svg>
            <svg
              v-else
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              stroke-width="1.7"
              stroke-linecap="round"
              stroke-linejoin="round"
            >
              <path d="M20.6 15.1A8.6 8.6 0 0 1 8.9 3.4a8.6 8.6 0 1 0 11.7 11.7z" />
            </svg>
            {{ theme === 'dark' ? '白天' : '黑夜' }}
          </button>
          <button class="ghost" @click="openConfig">{{ showConfig ? '关闭配置' : '配置' }}</button>
          <button class="primary" @click="run" :disabled="running || reRunning !== ''">{{ running ? '对比中…' : resumeNext ? '继续对比' : '开始对比' }}</button>
          <button class="danger" @click="stop" :disabled="!running && reRunning === ''">停止</button>
        </div>
      </div>
    </header>

    <main class="layout">
      <Teleport to="body">
        <div v-if="showConfig" class="modal-mask" @click.self="closeConfig">
          <section class="panel config-panel" role="dialog" aria-label="连接配置">
            <header class="panel-head">
              <h2>连接配置</h2>
              <div class="panel-head-actions">
                <button class="ghost plain" @click="buildCLI" :disabled="building">
                  {{ building ? '编译中…' : '重新编译 CLI' }}
                </button>
                <button class="plain icon" title="关闭 (Esc)" @click="closeConfig">✕</button>
              </div>
            </header>

            <DbCard title="源数据库" accent="var(--accent)" :db="config.source" />
            <DbCard title="目标数据库" accent="var(--ok)" :db="config.target" />

            <div class="section">
              <h4>输出</h4>
              <div class="grid-2">
                <div>
                  <label>SQL 输出目录</label>
                  <input v-model="config.outDir" placeholder="sql" spellcheck="false" />
                </div>
                <div>
                  <label>日志文件</label>
                  <input v-model="config.logFile" placeholder="log/ndsdiff.log" spellcheck="false" />
                </div>
              </div>
            </div>

            <div class="section">
              <h4>对比范围</h4>
              <div>
                <label>包含的表（每行一个，支持 ~正则）</label>
                <textarea v-model="includeText" rows="3" placeholder="test&#10;~^t_order.*" spellcheck="false"></textarea>
              </div>
              <div class="mt-10">
                <label>忽略的列（每行一个或逗号分隔）</label>
                <textarea v-model="ignoreText" rows="4" placeholder="create_time&#10;update_time" spellcheck="false"></textarea>
              </div>
            </div>

            <div class="section">
              <h4>生成的脚本</h4>
              <div class="switches">
                <label class="switch" :class="{ on: config.scripts.insert }">
                  <input type="checkbox" v-model="config.scripts.insert" />
                  新增
                </label>
                <label class="switch" :class="{ on: config.scripts.update }">
                  <input type="checkbox" v-model="config.scripts.update" />
                  修改
                </label>
                <label class="switch" :class="{ on: config.scripts.delete }">
                  <input type="checkbox" v-model="config.scripts.delete" />
                  删除
                </label>
              </div>
            </div>

            <div class="section">
              <h4>高级参数</h4>
              <div class="grid-2">
                <div>
                  <label>分块行数 chunk-size</label>
                  <input type="number" min="1000" step="1000" v-model.number="advanced.chunkSize" />
                </div>
                <div>
                  <label>检查线程数</label>
                  <input type="number" min="1" max="64" v-model.number="advanced.threadCount" />
                </div>
              </div>
              <div class="switches mt-10">
                <label class="switch" :class="{ on: advanced.useChecksum }">
                  <input type="checkbox" v-model="advanced.useChecksum" />
                  checksum 预比对
                </label>
                <label class="switch" :class="{ on: advanced.useCheckpoint }">
                  <input type="checkbox" v-model="advanced.useCheckpoint" />
                  断点续传
                </label>
              </div>
            </div>

            <div class="actions">
              <button @click="save" :disabled="saving || running">{{ saving ? '保存中…' : '保存配置' }}</button>
              <button class="ghost plain" @click="closeConfig" :disabled="saving">关闭</button>
            </div>
          </section>
        </div>
      </Teleport>

      <div class="stat-grid">
        <div class="tile">
          <span class="tile-label">对比表数</span>
          <strong>{{ stats.length }}</strong>
        </div>
        <div class="tile insert">
          <span class="tile-label">新增行</span>
          <strong>{{ totals.insert }}</strong>
        </div>
        <div class="tile update">
          <span class="tile-label">修改行</span>
          <strong>{{ totals.update }}</strong>
        </div>
        <div class="tile delete">
          <span class="tile-label">删除行</span>
          <strong>{{ totals.delete }}</strong>
        </div>
        <div class="tile cost" :title="lastFinished ? `完成于 ${lastFinished}` : ''">
          <span class="tile-label">本次耗时</span>
          <strong>{{ lastRun?.cost || '-' }}</strong>
        </div>
      </div>

      <section class="mid-col">
        <div v-if="stats.length > 0" class="table-card">
          <header class="list-head">
            <h3>表列表</h3>
            <span class="list-count">{{ stats.length }} 张</span>
            <span v-if="failedCount > 0" class="list-failed">{{ failedCount }} 张失败</span>
            <button
              class="list-action"
              :disabled="extractingIDs || running || reRunning !== '' || comparedTables.length === 0"
              title="把所有表的新增/修改/删除主键 id 汇总写入 *_ids.sql"
              @click="extractAllIDs"
            >
              {{ extractingIDs ? '提取中…' : '提取全部 ID' }}
            </button>
          </header>

          <div class="table-list">
            <div
              v-for="item in stats"
              :key="item.table"
              class="table-row"
              :class="{ active: tableKey(item.table) === tableKey(selectedTable) }"
              :title="item.table"
              role="button"
              tabindex="0"
              @click="selectTable(item.table)"
              @keydown.enter="selectTable(item.table)"
            >
              <span class="row-name">
                <span class="row-title">{{ item.table }}</span>
                <b v-if="isFailed(item)" class="row-fail" :title="failTitle(item)">失败</b>
              </span>
              <span class="row-nums">
                <template v-if="hasResult(item.table)">
                  <b class="insert">+{{ item.insert }}</b>
                  <b class="update">~{{ item.update }}</b>
                  <b class="delete">-{{ item.delete }}</b>
                </template>
                <b v-else class="pending" title="尚未对比">—</b>
              </span>
              <span class="row-cost">{{ hasResult(item.table) ? item.cost : '—' }}</span>
              <button
                type="button"
                class="row-retry"
                :class="{ busy: reRunning === item.table }"
                :disabled="running || reRunning !== ''"
                title="只重新对比这张表"
                @click.stop="recompare(item)"
              >
                {{ reRunning === item.table ? '对比中…' : '重新对比' }}
              </button>
            </div>
          </div>
        </div>

      </section>

      <section class="right-col">
        <SqlPanel :sql="sql" :entry="selectedSQL" :selected="selectedTable" @open-dir="openOutDir" />
      </section>

      <section class="log-row">
        <LogPanel
          class="log-fill"
          :logs="logs"
          :progress="progress"
          :running="running || reRunning !== ''"
          @clear="clearLogs"
        />
      </section>
    </main>

    <footer class="statusbar">
      <span v-if="message" class="message" :class="messageType">{{ message }}</span>
      <span v-else class="hint">配置会写入 {{ info?.configPath || 'diff.json' }}，对比结果写入 {{ config.outDir || 'sql' }} 目录</span>
      <span class="root" :title="info?.projectRoot || ''">目录：{{ info?.projectRoot || '-' }}</span>
    </footer>
  </div>
</template>

<style scoped>
.app {
  height: 100%;
  display: flex;
  flex-direction: column;
}

.topbar {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 14px 20px;
  border-bottom: 1px solid var(--border);
  background: var(--topbar-bg);
  backdrop-filter: blur(6px);
}

.brand {
  display: flex;
  align-items: center;
  gap: 12px;
}

.logo {
  width: 38px;
  height: 38px;
  border-radius: 10px;
  display: grid;
  place-items: center;
  font-weight: 700;
  font-size: 13px;
  letter-spacing: 0.5px;
  color: #fff;
  background: linear-gradient(135deg, #4f8cff, #2fbf71);
  box-shadow: 0 6px 18px rgba(79, 140, 255, 0.28);
}

h1 {
  margin: 0;
  font-size: 16px;
  font-weight: 650;
  letter-spacing: 0.2px;
}

.brand p {
  margin: 0;
  font-size: 11px;
  color: var(--muted);
}

.topbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: 999px;
  font-size: 11px;
  color: var(--muted);
  border: 1px solid var(--border);
  background: var(--panel);
  white-space: nowrap;
}

.pill i {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--muted);
}

.pill.ok {
  color: var(--ok);
  border-color: rgba(47, 191, 113, 0.35);
  background: rgba(47, 191, 113, 0.08);
}

.pill.busy {
  color: var(--accent);
  border-color: rgba(79, 140, 255, 0.35);
  background: var(--accent-soft);
}

.pill.busy i {
  background: var(--accent);
}

.pill.diff {
  color: var(--warn);
  border-color: rgba(245, 165, 36, 0.35);
  background: rgba(245, 165, 36, 0.08);
}

.pill.diff i {
  background: var(--warn);
}

.pill.ok i {
  background: var(--ok);
}

.config-path {
  font-family: var(--mono);
  font-size: 11px;
  color: var(--muted);
  max-width: 300px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  direction: rtl;
}

/* 顶部右侧的操作按钮：配置 / 开始对比 / 停止 */
.topbar-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex: none;
  padding-left: 10px;
  margin-left: 4px;
  border-left: 1px solid var(--border);
}

.topbar-actions button {
  min-width: 76px;
  padding: 6px 14px;
  font-size: 12px;
}

/* 主题切换按钮：图标 + 将要切换到的模式 */
.topbar-actions .theme-toggle {
  min-width: 82px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
}

.theme-toggle svg {
  width: 14px;
  height: 14px;
  flex: none;
}

/* 浏览器访问开关：默认关闭是灰色，开启后与已就绪同色 */
.topbar-actions .web-toggle {
  min-width: 90px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
}

.web-toggle svg {
  width: 14px;
  height: 14px;
  flex: none;
}

.web-toggle.ok {
  color: var(--ok);
  border-color: rgba(47, 191, 113, 0.35);
  background: rgba(47, 191, 113, 0.08);
}

.layout {
  flex: 1;
  min-height: 0;
  display: grid;
  /* 顶排是横跨整宽的统计条，中间是表列表/SQL，下排的日志横跨两列 */
  grid-template-columns: minmax(420px, 560px) minmax(0, 1fr);
  grid-template-rows: auto minmax(0, 1fr) 240px;
  gap: 14px;
  padding: 14px 20px;
}

.panel {
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  padding: 14px;
}

/* 配置弹窗 */
.config-panel {
  width: min(460px, 92vw);
  max-height: min(84vh, 760px);
  display: flex;
  flex-direction: column;
  gap: 14px;
  overflow-y: auto;
  box-shadow: 0 24px 60px var(--shadow);
}

.modal-mask {
  position: fixed;
  inset: 0;
  z-index: 50;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
  background: var(--overlay);
  backdrop-filter: blur(2px);
}

.panel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.panel-head-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: none;
}

.icon {
  padding: 4px 8px;
  font-size: 12px;
  line-height: 1;
  color: var(--muted);
}

h2 {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
}

h4 {
  margin: 0 0 8px;
  font-size: 12px;
  font-weight: 600;
  color: var(--muted);
  letter-spacing: 0.4px;
  text-transform: uppercase;
}

.ghost {
  padding: 4px 10px;
  font-size: 12px;
  background: transparent;
  border-color: var(--border);
}

.grid-2 {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.mt-10 {
  margin-top: 10px;
}

.section {
  border-top: 1px dashed var(--border);
  padding-top: 12px;
}

.switches {
  display: flex;
  gap: 8px;
}

.switch {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  padding: 6px 12px;
  border-radius: 8px;
  border: 1px solid var(--border);
  color: var(--muted);
  font-size: 12px;
  cursor: pointer;
  user-select: none;
}

.switch input {
  width: auto;
  margin: 0;
  accent-color: var(--accent);
}

.switch.on {
  color: var(--text);
  border-color: rgba(79, 140, 255, 0.45);
  background: var(--accent-soft);
}

.actions {
  display: flex;
  gap: 8px;
  position: sticky;
  bottom: 0;
  padding-top: 12px;
  margin-top: auto;
  background: linear-gradient(to top, var(--panel) 70%, transparent);
}

.actions button {
  flex: 1;
}

.mid-col,
.right-col {
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  gap: 14px;
  overflow-y: auto;
  padding-right: 2px;
}

.mid-col {
  grid-column: 1;
  grid-row: 2;
}

.right-col {
  grid-column: 2;
  grid-row: 2;
}

.log-row {
  grid-column: 1 / 3;
  grid-row: 3;
  min-width: 0;
  display: flex;
}

.log-fill {
  flex: 1;
  min-height: 0;
}

/* 统计条：横跨整宽，五个指标横向排开 */
.stat-grid {
  grid-column: 1 / 3;
  grid-row: 1;
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 10px;
}

.tile {
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  padding: 12px 16px;
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 10px;
  min-width: 0;
}

.tile-label {
  font-size: 11px;
  color: var(--muted);
}

.tile strong {
  font-size: 22px;
  font-weight: 650;
  font-variant-numeric: tabular-nums;
  line-height: 1.1;
}

.tile.insert strong {
  color: var(--ok);
}

.tile.update strong {
  color: var(--warn);
}

.tile.delete strong {
  color: var(--danger);
}

.tile.cost strong {
  font-size: 16px;
  color: var(--accent);
}

.table-card {
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  overflow: hidden;
  /* 撑满中间栏除统计卡片外的剩余高度，表多时在卡片内滚动 */
  flex: 1;
  min-height: 180px;
  display: flex;
  flex-direction: column;
}

/* 表列表的标题条：标题 + 表数 + 提取全部 ID */
.list-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-bottom: 1px solid var(--border);
  background: var(--fill-subtle);
}

.list-head h3 {
  margin: 0;
  font-size: 12px;
  font-weight: 600;
}

.list-count {
  font-size: 11px;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}

/* 表列表标题条上的失败表数量 */
.list-failed {
  padding: 1px 6px;
  border-radius: 5px;
  border: 1px solid rgba(255, 84, 112, 0.4);
  background: rgba(255, 84, 112, 0.12);
  color: var(--danger);
  font-size: 10px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.list-action {
  margin-left: auto;
  padding: 3px 10px;
  font-size: 11px;
  color: var(--muted);
  background: transparent;
  border-color: var(--border);
  flex: none;
}

.list-action:hover:not(:disabled) {
  color: var(--accent);
  border-color: rgba(79, 140, 255, 0.45);
  background: var(--accent-soft);
}

.table-list {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 4px;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.table-row {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 7px 8px;
  border: none;
  border-radius: 8px;
  background: transparent;
  color: var(--text);
  font: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
  user-select: none;
}

.table-row:hover:not(:disabled) {
  background: var(--fill-hover);
}

.table-row.active {
  background: var(--accent-soft);
  box-shadow: inset 2px 0 0 var(--accent);
}

.row-name {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  font-family: var(--mono);
}

.row-title {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* 没有完成比对（未比对 / 被跳过 / 分块失败）的表在名字后面标红 */
.row-fail {
  flex: none;
  padding: 0 5px;
  border-radius: 5px;
  border: 1px solid rgba(255, 84, 112, 0.4);
  background: rgba(255, 84, 112, 0.12);
  color: var(--danger);
  font-size: 10px;
  font-weight: 600;
  line-height: 1.6;
  white-space: nowrap;
}

.row-nums {
  flex: none;
  display: flex;
  gap: 6px;
  font-family: var(--mono);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
}

.row-nums b {
  font-weight: 500;
}

.row-nums .insert {
  color: var(--ok);
}

.row-nums .update {
  color: var(--warn);
}

.row-nums .delete {
  color: var(--danger);
}

/* 还没对比过的表：数字位置显示一个破折号 */
.row-nums .pending {
  color: var(--muted);
}

.row-cost {
  flex: none;
  width: 52px;
  text-align: right;
  font-size: 11px;
  color: var(--accent);
  font-variant-numeric: tabular-nums;
}

/* 每行右侧的重新对比按钮，点击不会触发行本身的选中 */
.row-retry {
  flex: none;
  padding: 3px 8px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--muted);
  font-size: 11px;
  line-height: 1.4;
  white-space: nowrap;
}

.row-retry:hover:not(:disabled) {
  color: var(--accent);
  border-color: rgba(79, 140, 255, 0.45);
  background: var(--accent-soft);
}

.row-retry.busy {
  color: var(--accent);
  border-color: rgba(79, 140, 255, 0.45);
  background: var(--accent-soft);
  opacity: 1;
}

.statusbar {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 20px;
  border-top: 1px solid var(--border);
  font-size: 11px;
  color: var(--muted);
  background: var(--bg-soft);
}

.message {
  color: var(--accent);
}

.message.error {
  color: var(--danger);
}

.root {
  font-family: var(--mono);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 45%;
}
</style>
