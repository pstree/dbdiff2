# 初次打开显示表列表 Implementation Plan

> **For agentic workers:** 小改动，直接在当前会话执行（native）。

**Goal:** 窗口打开、配置加载完成后，用 `diff.json` 的 `includeTable` 把「表列表」填出来，未对比的行差异列显示 `—`。

**Architecture:** 纯前端改动（`gui/frontend/src/App.vue`）。`stats` 继续作为唯一数据源，占位行是 `insert/update/delete = 0, cost = ''` 的 `TableStat`；另加 `comparedTables: string[]` 记录哪些表已有真实结果，模板按它决定显示数字还是 `—`。跑完对比后 `stats` 被整体替换并重建 `comparedTables`。

**Tech Stack:** Vue 3 + TypeScript、bun、Wails v3

## Global Constraints

- 只改 `App.vue`，不动后端与绑定
- 占位行差异列显示 `—`，不是 `0`
- `includeTable` 为空时保持空列表，不连数据库探测
- 编译用 `make frontend gui`

## Review Focus

- 占位行与真实结果混在一起时不能重复（跑对比开始时列表先清空，沿用原行为）
- 「提取全部 ID」在没有真实结果时必须禁用
- 单表「重新对比」成功后，该行差异列要从 `—` 变成数字
- 配置里是正则/通配（如 `t_*`）时，占位行会原样显示该字符串（已知局限）

---

### Task 1: 占位表列表

**Files:**
- Modify: `gui/frontend/src/App.vue`

**Interfaces:**
- Produces（组件内部）：`comparedTables: Ref<string[]>`、`fillPendingTables(names: string[]): void`、`markCompared(name: string): void`

- [ ] **Step 1: 加状态与函数**

```ts
// comparedTables records the tables which already have a compare result, the
// rows of the config are shown as pending with a dash instead of the numbers.
const comparedTables = ref<string[]>([])

// fillPendingTables shows the tables of the config before the first run.
function fillPendingTables(names: string[]): void {
  if (stats.value.length > 0) {
    return
  }
  stats.value = names
    .map((name) => name.trim())
    .filter((name) => name.length > 0)
    .map((name) => ({ table: name, insert: 0, update: 0, delete: 0, cost: '' }))
}

// markCompared records that the table has a real compare result now.
function markCompared(name: string): void {
  const key = normalizeTable(name)
  if (!comparedTables.value.includes(key)) {
    comparedTables.value.push(key)
  }
}
```

- [ ] **Step 2: 在配置加载后填充**

`applyConfig` 末尾追加 `fillPendingTables(cfg.includeTable || [])`。

- [ ] **Step 3: 模板按状态渲染**

行内三个数字改为 `{{ comparedTables.includes(normalizeTable(item.table)) ? item.insert : '—' }}`（update/delete 同理），耗时改为 `{{ comparedTables.includes(normalizeTable(item.table)) ? item.cost : '—' }}`；「提取全部 ID」按钮的 `:disabled` 追加 `|| comparedTables.length === 0`。

- [ ] **Step 4: 跑对比后重建标记**

`run()` 里拿到结果后执行 `stats.value = result.tables || []; comparedTables.value = (result.tables || []).map((item) => normalizeTable(item.table))`；`run()` 开头重置时一并清空 `comparedTables.value = []`。`recompare()` 成功后调用 `markCompared(stat.table)`。

- [ ] **Step 5: 编译并验证**

Run: `make frontend gui`
Expected: 构建成功；重启后不跑对比就能看到 `test / test2 / big` 三行，差异列为 `—`，`提取全部 ID` 置灰；跑一次后差异列变成数字。

- [ ] **Step 6: 提交**

```bash
git add gui/frontend/src/App.vue docs/superpowers/plans/2026-12-11-pending-table-list.md
git commit -m "feat(gui): 打开窗口即用配置里的表填充表列表"
```
