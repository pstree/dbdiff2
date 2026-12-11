<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'
import type { LogLine } from '../../bindings/dbdiff2gui'

const props = defineProps<{
  logs: LogLine[]
  running: boolean
}>()

const emit = defineEmits<{ (e: 'clear'): void }>()

const body = ref<HTMLElement | null>(null)

watch(
  () => props.logs.length,
  async () => {
    await nextTick()
    if (body.value) {
      body.value.scrollTop = body.value.scrollHeight
    }
  }
)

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
  color: #b9c2d6;
}

.line.stat {
  color: var(--text);
  background: rgba(79, 140, 255, 0.07);
}

.tag {
  flex: none;
  width: 38px;
  color: #5d6a85;
  font-size: 11px;
}

.line.build .tag {
  color: var(--warn);
}

.line.process .tag {
  color: #7d8aa5;
}

.text {
  flex: 1;
}
</style>
