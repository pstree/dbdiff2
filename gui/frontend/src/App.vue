<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { Events } from '@wailsio/runtime'
import { ConfigService } from '../bindings/dbdiff2gui'
import type { AppInfo, DiffConfig, LogLine, RunResult, SQLFiles, TableStat } from '../bindings/dbdiff2gui'
import DbCard from './components/DbCard.vue'
import LogPanel from './components/LogPanel.vue'
import SqlPanel from './components/SqlPanel.vue'

const statRegexp = /表：(.+?) 新增 (\d+) 行 修改 (\d+) 行 删除 (\d+) 行 耗时 (\d+h\d+m\d+s)/

// 高级参数在 JSON 里是带连字符的键，单独用一个对象保存，避免在模板里写下标访问
const advanced = reactive({ chunkSize: 5000, threadCount: 8, useChecksum: true, useCheckpoint: true })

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
const logs = ref<LogLine[]>([])
const stats = ref<TableStat[]>([])
const sql = ref<SQLFiles>({ outDir: '', tables: [] })
const selectedTable = ref('')
const running = ref(false)
const building = ref(false)
const saving = ref(false)
const message = ref('')
const messageType = ref<'info' | 'error'>('info')
let messageTimer: ReturnType<typeof setTimeout> | undefined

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

const lastRun = ref<{ exitCode: number; cost: string } | null>(null)

// normalizeTable strips the backticks of `db`.`table`, the sql files are named by the plain name.
function normalizeTable(name: string): string {
  return name.replace(/`/g, '')
}

const selectedSQL = computed(() => {
  const name = normalizeTable(selectedTable.value)
  if (!name) {
    return null
  }

  return (sql.value.tables || []).find((item) => item.table === name) || null
})

function selectTable(name: string): void {
  selectedTable.value = name
}

// pickDefaultTable selects the first table which has generated sql, so the sql panel is filled after a run.
function pickDefaultTable(items: TableStat[]): void {
  const first = items.find((item) =>
    (sql.value.tables || []).some((entry) => entry.table === normalizeTable(item.table))
  )
  selectedTable.value = first ? first.table : items[0]?.table || ''
}

const statusText = computed(() => {
  if (running.value) {
    return '正在对比'
  }
  if (!lastRun.value) {
    return '待运行'
  }

  return lastRun.value.exitCode === 0 ? '数据一致' : '存在差异'
})

const statusKind = computed(() => {
  if (running.value) {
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
  advanced.useChecksum = cfg['use-checksum'] ?? true
  advanced.useCheckpoint = cfg['use-checkpoint'] ?? true
}

function appendLog(line: LogLine): void {
  logs.value.push(line)
  if (logs.value.length > 800) {
    logs.value.splice(0, logs.value.length - 800)
  }

  const match = statRegexp.exec(line.line)
  if (!match) {
    return
  }

  const stat: TableStat = {
    table: match[1],
    insert: Number(match[2]),
    update: Number(match[3]),
    delete: Number(match[4]),
    cost: match[5]
  }
  const index = stats.value.findIndex((item) => item.table === stat.table)
  if (index >= 0) {
    stats.value.splice(index, 1, stat)
  } else {
    stats.value.push(stat)
  }
}

async function refreshInfo(): Promise<void> {
  try {
    info.value = await ConfigService.Info()
  } catch (err) {
    flash(errorText(err), 'error')
  }
}

async function save(): Promise<void> {
  saving.value = true
  try {
    const path = await ConfigService.SaveConfig(collectConfig())
    flash(`配置已保存：${path}`)
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    saving.value = false
  }
}

async function run(): Promise<void> {
  if (running.value) {
    return
  }

  running.value = true
  logs.value = []
  stats.value = []
  sql.value = { outDir: '', tables: [] }
  selectedTable.value = ''
  lastRun.value = null

  try {
    const result: RunResult | null = await ConfigService.RunDiff(collectConfig())
    if (result) {
      stats.value = result.tables || []
      sql.value = result.sql
      pickDefaultTable(stats.value)
      lastRun.value = { exitCode: result.exitCode, cost: result.cost }
      flash(result.exitCode === 0 ? '对比完成：数据一致' : `对比完成：存在差异（exit ${result.exitCode}）`)
    }
  } catch (err) {
    flash(errorText(err), 'error')
  } finally {
    running.value = false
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

onMounted(async () => {
  Events.On('diff:log', (event: { data: LogLine }) => appendLog(event.data))

  await refreshInfo()
  try {
    const cfg = await ConfigService.LoadConfig()
    if (cfg) {
      applyConfig(cfg)
    }
  } catch (err) {
    flash(errorText(err), 'error')
  }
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
        <span class="pill" :class="{ ok: info?.cliExists }">{{ info?.cliExists ? 'CLI 已就绪' : 'CLI 未编译' }}</span>
        <span class="config-path" :title="info?.configPath || ''">{{ info?.configPath || '' }}</span>
      </div>
    </header>

    <main class="layout">
      <section class="panel config-panel">
        <header class="panel-head">
          <h2>连接配置</h2>
          <button class="ghost" @click="buildCLI" :disabled="building">
            {{ building ? '编译中…' : '重新编译 CLI' }}
          </button>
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
          <button class="primary" @click="run" :disabled="running">{{ running ? '对比中…' : '开始对比' }}</button>
          <button class="danger" @click="stop" :disabled="!running">停止</button>
        </div>
      </section>

      <section class="mid-col">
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
          <div class="tile cost">
            <span class="tile-label">本次耗时</span>
            <strong>{{ lastRun?.cost || '-' }}</strong>
          </div>
        </div>

        <div v-if="stats.length > 0" class="table-card">
          <div class="table-list">
            <button
              v-for="item in stats"
              :key="item.table"
              type="button"
              class="table-row"
              :class="{ active: item.table === selectedTable }"
              :title="item.table"
              @click="selectTable(item.table)"
            >
              <span class="row-name">{{ item.table }}</span>
              <span class="row-nums">
                <b class="insert">+{{ item.insert }}</b>
                <b class="update">~{{ item.update }}</b>
                <b class="delete">-{{ item.delete }}</b>
              </span>
              <span class="row-cost">{{ item.cost }}</span>
            </button>
          </div>
        </div>

      </section>

      <section class="right-col">
        <SqlPanel :sql="sql" :entry="selectedSQL" @open-dir="openOutDir" />
      </section>

      <section class="log-row">
        <LogPanel class="log-fill" :logs="logs" :running="running" @clear="logs = []" />
      </section>
    </main>

    <footer class="statusbar">
      <span v-if="message" class="message" :class="messageType">{{ message }}</span>
      <span v-else class="hint">配置会写入 {{ info?.configPath || 'diff.json' }}，对比结果写入 {{ config.outDir || 'sql' }} 目录</span>
      <span class="root" :title="info?.projectRoot || ''">项目：{{ info?.projectRoot || '-' }}</span>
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
  background: rgba(18, 22, 31, 0.75);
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

.layout {
  flex: 1;
  min-height: 0;
  display: grid;
  grid-template-columns: 340px minmax(300px, 380px) minmax(0, 1fr);
  /* 上排是配置/表列表/SQL，下排的日志横跨中间与右侧 */
  grid-template-rows: minmax(0, 1fr) 240px;
  gap: 14px;
  padding: 14px 20px;
}

.panel {
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  padding: 14px;
}

.config-panel {
  grid-row: 1 / span 2;
  display: flex;
  flex-direction: column;
  gap: 14px;
  overflow-y: auto;
}

.panel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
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

.log-row {
  grid-column: 2 / 4;
  min-width: 0;
  display: flex;
}

.log-fill {
  flex: 1;
  min-height: 0;
}

.stat-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
  flex: none;
}

.tile {
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 6px;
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
}

.table-list {
  height: 100%;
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
}

.table-row:hover:not(:disabled) {
  background: rgba(255, 255, 255, 0.03);
}

.table-row.active {
  background: var(--accent-soft);
  box-shadow: inset 2px 0 0 var(--accent);
}

.row-name {
  flex: 1;
  min-width: 0;
  font-family: var(--mono);
  overflow: hidden;
  text-overflow: ellipsis;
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

.row-cost {
  flex: none;
  width: 52px;
  text-align: right;
  font-size: 11px;
  color: var(--accent);
  font-variant-numeric: tabular-nums;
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
