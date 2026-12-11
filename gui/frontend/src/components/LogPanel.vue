<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import type { LogLine } from '../../bindings/dbdiff2gui'

const props = defineProps<{
  logs: LogLine[]
  progress: string
  running: boolean
}>()

const emit = defineEmits<{ (e: 'clear'): void }>()

// refreshInterval is the interval of the progress ticker, it refreshes once per second.
const refreshInterval = 1000

const body = ref<HTMLElement | null>(null)
// shown is the progress which is bound to the ticker, it lags behind props.progress
// so the ticker only refreshes once per second.
const shown = ref('')
let tickerTimer: ReturnType<typeof setInterval> | undefined

watch(
  () => props.logs.length,
  async () => {
    await nextTick()
    if (body.value) {
      body.value.scrollTop = body.value.scrollHeight
    }
  }
)

// show the final state at once when the run is over
watch(
  () => props.running,
  (running) => {
    if (!running) {
      shown.value = props.progress
    }
  }
)

onMounted(() => {
  tickerTimer = setInterval(() => {
    if (props.running) {
      shown.value = props.progress
    }
  }, refreshInterval)
})

onUnmounted(() => {
  clearInterval(tickerTimer)
})

function isStat(line: string): boolean {
  return line.includes('表：')
}
</script>

<template>
  <section class="log-panel">
    <header class="head">
      <h3>运行日志</h3>
      <span class="count">{{ logs.length }} 行</span>
      <span v-if="running" class="live"><i></i>运行中</span>
      <div v-if="running || shown" class="ticker" :title="shown">
        <Transition name="roll" mode="out-in">
          <span v-if="shown" :key="shown" class="ticker-item">{{ shown }}</span>
          <span v-else key="wait" class="ticker-item empty-item">等待进度…</span>
        </Transition>
      </div>
      <button class="ghost" @click="emit('clear')" :disabled="logs.length === 0">清空</button>
    </header>

    <div class="body" ref="body">
      <p v-if="logs.length === 0" class="empty">点击「开始对比」后，这里会实时输出日志。</p>
      <div v-for="(log, index) in logs" :key="index" class="line" :class="[log.source, { stat: isStat(log.line) }]">
        <span class="tag">{{ log.source === 'log' ? 'LOG' : log.source === 'build' ? 'BUILD' : 'OUT' }}</span>
        <span class="text">{{ log.line }}</span>
      </div>
    </div>
  </section>
</template>

<style scoped>
.log-panel {
  border: 1px solid var(--border);
  background: var(--panel);
  border-radius: var(--radius);
  display: flex;
  flex-direction: column;
  min-height: 180px;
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
}

.count {
  font-size: 11px;
  color: var(--muted);
}

.live {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: var(--accent);
}

.live i {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--accent);
  animation: pulse 1.1s infinite ease-in-out;
}

@keyframes pulse {
  0%,
  100% {
    opacity: 0.35;
  }
  50% {
    opacity: 1;
  }
}

/* 运行中的进度：只显示当前正在对比的表，每秒刷新一次 */
.ticker {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  overflow: hidden;
  white-space: nowrap;
  font-family: var(--mono);
  font-size: 11px;
  color: var(--accent);
  padding-left: 10px;
  border-left: 1px solid var(--border);
}

.ticker-item {
  overflow: hidden;
  text-overflow: ellipsis;
}

.ticker-item.empty-item {
  color: var(--muted);
}

/* 每秒刷新时轻微上滚淡入，表示进度在走 */
.roll-enter-active,
.roll-leave-active {
  transition: opacity 0.22s ease, transform 0.22s ease;
}

.roll-enter-from {
  opacity: 0;
  transform: translateY(7px);
}

.roll-leave-to {
  opacity: 0;
  transform: translateY(-7px);
}

.ghost {
  margin-left: auto;
  padding: 4px 10px;
  font-size: 12px;
  background: transparent;
  border-color: var(--border);
}

.body {
  flex: 1;
  max-height: 260px;
  overflow-y: auto;
  padding: 8px 0;
  font-family: var(--mono);
  font-size: 12px;
}

.empty {
  margin: 12px 14px;
  color: var(--muted);
  font-family: inherit;
}

.line {
  display: flex;
  gap: 8px;
  padding: 2px 14px;
  white-space: pre-wrap;
  word-break: break-all;
  color: var(--code-text);
}

.line.stat {
  color: var(--text);
  background: var(--accent-soft);
}

.tag {
  flex: none;
  width: 38px;
  color: var(--muted);
  font-size: 11px;
}

.line.build .tag {
  color: var(--warn);
}

.line.process .tag {
  color: var(--muted);
}

.text {
  flex: 1;
}
</style>
