<script setup lang="ts">
import type { DBConfig } from '../../bindings/dbdiff2gui'

defineProps<{
  title: string
  accent: string
  db: DBConfig
}>()
</script>

<template>
  <div class="db-card">
    <div class="db-head">
      <span class="dot" :style="{ background: accent }"></span>
      <span class="db-title">{{ title }}</span>
      <span class="db-name">{{ db.database || '未填写' }}</span>
    </div>

    <div class="grid-2">
      <div>
        <label>Host</label>
        <input v-model="db.host" placeholder="127.0.0.1" spellcheck="false" />
      </div>
      <div>
        <label>Port</label>
        <input v-model.number="db.port" type="number" placeholder="3306" />
      </div>
    </div>

    <div class="grid-2">
      <div>
        <label>用户</label>
        <input v-model="db.user" placeholder="root" spellcheck="false" />
      </div>
      <div>
        <label>密码</label>
        <input v-model="db.password" type="password" placeholder="password" />
      </div>
    </div>

    <div>
      <label>数据库</label>
      <input v-model="db.database" placeholder="database" spellcheck="false" />
    </div>
  </div>
</template>

<style scoped>
.db-card {
  border: 1px solid var(--border);
  background: var(--panel-2);
  border-radius: 10px;
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.db-head {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  font-weight: 600;
}

.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
}

.db-title {
  flex: none;
}

.db-name {
  margin-left: auto;
  font-family: var(--mono);
  font-size: 11px;
  color: var(--muted);
  max-width: 50%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.grid-2 {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}
</style>
