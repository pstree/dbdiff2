<script setup lang="ts">
import { computed, ref } from 'vue'
import { ConfigService } from '../../bindings/dbdiff2gui'
import type { IDFile, SQLFiles, TableSQL } from '../../bindings/dbdiff2gui'

const props = defineProps<{
  sql: SQLFiles
  entry: TableSQL | null
  // selected is the table picked in the list, it may have no sql file yet
  selected: string
}>()

const emit = defineEmits<{ (e: 'open-dir'): void }>()

type DmlKey = 'insert' | 'update' | 'delete'

const copied = ref('')

// extraction results and errors, keyed by dml type
const idFiles = ref<Partial<Record<DmlKey, IDFile>>>({})
const idErrors = ref<Partial<Record<DmlKey, string>>>({})
const extracting = ref<DmlKey | 'all' | ''>('')

const tableName = computed(() => props.entry?.table || '')

// the sql of every dml type is a preview, only part of the file is loaded
const blocks = computed(() => [
  { key: 'insert' as DmlKey, label: '新增', color: 'var(--ok)', preview: props.entry?.insert },
  { key: 'update' as DmlKey, label: '修改', color: 'var(--warn)', preview: props.entry?.update },
  { key: 'delete' as DmlKey, label: '删除', color: 'var(--danger)', preview: props.entry?.delete }
])

const hasAnySQL = computed(() => blocks.value.some((block) => Boolean(block.preview?.content)))

async function copy(key: DmlKey, sql: string): Promise<void> {
  if (!sql) {
    return
  }
  await navigator.clipboard.writeText(sql)
  copied.value = key
  setTimeout(() => (copied.value = ''), 1500)
}

function fileBase(path: string): string {
  const parts = path.split(/[\\/]/)
  return parts[parts.length - 1] || path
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

// extractOne collects the ids of one dml type and keeps the result for the block.
async function extractOne(key: DmlKey): Promise<boolean> {
  try {
    const result = await ConfigService.ExtractIDs(props.sql.outDir, tableName.value, key)
    if (!result) {
      throw new Error('未返回结果，请确认该类型的 SQL 文件已生成')
    }
    idFiles.value = { ...idFiles.value, [key]: result }
    idErrors.value = { ...idErrors.value, [key]: '' }
    return true
  } catch (err) {
    idErrors.value = { ...idErrors.value, [key]: errorText(err) }
    return false
  }
}

async function extract(key: DmlKey): Promise<void> {
  if (!tableName.value || extracting.value) {
    return
  }
  extracting.value = key
  try {
    await extractOne(key)
  } finally {
    extracting.value = ''
  }
}

// extractAll runs the extraction of every dml type which has generated sql.
async function extractAll(): Promise<void> {
  if (!tableName.value || extracting.value) {
    return
  }
  extracting.value = 'all'
  try {
    for (const block of blocks.value) {
      if (block.preview?.content) {
        await extractOne(block.key)
      }
    }
  } finally {
    extracting.value = ''
  }
}
</script>

<template>
  <section class="sql-panel">
    <header class="head">
      <h3>生成的 SQL</h3>
      <span v-if="tableName" class="table-name" :title="tableName">{{ tableName }}</span>
      <span class="dir" :title="sql.outDir">{{ sql.outDir || '未生成' }}</span>
      <button
        class="ghost"
        :disabled="!tableName || !hasAnySQL || extracting !== ''"
        :title="tableName ? '把新增/修改/删除的主键 id 汇总写入 *_ids.sql' : '先选择一张表'"
        @click="extractAll"
      >
        {{ extracting === 'all' ? '提取中…' : '提取全部 ID' }}
      </button>
      <button class="ghost plain" @click="emit('open-dir')">打开目录</button>
    </header>

    <p v-if="!selected" class="hint">点击中间列表中的表，查看该表生成的 SQL。</p>
    <p v-else-if="!entry" class="hint">「{{ selected }}」暂无可查看的 SQL：该表没有数据差异，或仍在对比中。</p>
    <div v-else class="blocks">
      <article
        v-for="block in blocks"
        :key="block.key"
        class="block"
        :style="{ '--block-color': block.color }"
      >
        <header class="block-head">
          <i class="dot"></i>
          <span class="block-label">{{ block.label }}</span>
          <span class="block-count">{{ block.preview?.lines || 0 }} 条</span>
          <span v-if="block.preview?.truncated" class="block-tip">仅预览部分</span>
          <button
            class="ghost tiny"
            :disabled="!block.preview?.content || extracting !== ''"
            title="把本块 SQL 里的主键 id 汇总写入 *_ids.sql"
            @click="extract(block.key)"
          >
            {{ extracting === block.key ? '提取中…' : '提取 ID' }}
          </button>
          <button
            class="ghost small"
            :disabled="!block.preview?.content"
            @click="copy(block.key, block.preview?.content || '')"
          >
            {{ copied === block.key ? '已复制' : block.preview?.truncated ? '复制预览' : '复制' }}
          </button>
        </header>

        <p v-if="idErrors[block.key]" class="id-line error">{{ idErrors[block.key] }}</p>
        <p v-else-if="idFiles[block.key]" class="id-line">
          <span class="id-ok">
            已提取 {{ idFiles[block.key]?.count }} 个 ID<template v-if="idFiles[block.key]?.groups">
              · {{ idFiles[block.key]?.groups }} 组</template>
          </span>
          <span class="id-file" :title="idFiles[block.key]?.file">{{ fileBase(idFiles[block.key]?.file || '') }}</span>
        </p>

        <pre class="code"><code v-if="block.preview?.content">{{ block.preview.content }}</code><span v-else class="empty">无</span></pre>
      </article>
    </div>
  </section>
</template>

<style scoped>
.sql-panel {
  flex: 1;
  min-height: 0;
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.head {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--border);
}

h3 {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
  flex: none;
}

.table-name {
  font-family: var(--mono);
  font-size: 12px;
  padding: 2px 8px;
  border-radius: 6px;
  color: var(--accent);
  background: var(--accent-soft);
  max-width: 320px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dir {
  font-family: var(--mono);
  font-size: 11px;
  color: var(--muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 40%;
}

.ghost {
  margin-left: auto;
  padding: 4px 10px;
  font-size: 12px;
  background: transparent;
  border-color: var(--border);
  flex: none;
}

/* 头部第二个按钮不需要再撑开，紧跟在前一个按钮之后 */
.ghost.plain {
  margin-left: 0;
}

.tiny {
  margin-left: 6px;
  padding: 2px 8px;
  font-size: 11px;
  color: var(--accent);
  border-color: rgba(79, 140, 255, 0.35);
}

/* 提取结果条：文件与数量 */
.id-line {
  margin: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 10px;
  font-size: 11px;
  border-bottom: 1px solid var(--border);
  background: rgba(79, 140, 255, 0.06);
  min-width: 0;
}

.id-line.error {
  color: var(--danger);
  background: rgba(229, 83, 83, 0.08);
}

.id-ok {
  flex: none;
  color: var(--accent);
  font-variant-numeric: tabular-nums;
}

.id-file {
  font-family: var(--mono);
  color: var(--muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.hint {
  margin: 0;
  padding: 20px 14px;
  font-size: 12px;
  color: var(--muted);
}

/* 新增 / 修改 / 删除 竖向排列，每块平分右侧高度并各自滚动 */
.blocks {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
}

.block {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  border: 1px solid var(--border);
  border-radius: 10px;
  overflow: hidden;
  background: var(--bg-soft);
  min-width: 0;
}

.block-head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--border);
  background: rgba(255, 255, 255, 0.015);
}

.dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--block-color);
  flex: none;
}

.block-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--block-color);
}

.block-count {
  font-size: 11px;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}

.block-tip {
  font-size: 11px;
  color: var(--warn);
}

.small {
  margin-left: auto;
  padding: 2px 8px;
  font-size: 11px;
}

.code {
  margin: 0;
  padding: 10px 12px;
  flex: 1;
  min-height: 120px;
  overflow: auto;
  font-family: var(--mono);
  font-size: 12px;
  line-height: 1.6;
  color: #cdd6e8;
  white-space: pre;
}

.code code {
  font-family: inherit;
}

.empty {
  color: var(--muted);
  font-family: inherit;
  font-size: 12px;
}
</style>
