# Web 访问开关 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 GUI 顶栏「黑夜/白天」按钮左侧加一个 Web 访问开关，默认关闭，开启后浏览器可通过 `http://localhost:18066` 使用同一个前端。

**Architecture:** `webTransport` 目前在建应用时就无条件监听 `:18066`。改为只在 `ServeAssets` 保存 assets handler，由 `Enable()/Disable()` 按需监听/关闭；`ConfigService` 通过一个 `webServer` 接口持有它并暴露 `WebStatus()/ToggleWeb()`；前端按钮调用绑定切换。

**Tech Stack:** Go 1.23+、Wails v3 beta.27、Vue 3 + TypeScript、bun

**Spec:** 本文件（改动小，设计与计划合写）

## Global Constraints

- 编译 GUI 用 `make gui`，**不要**用 `task`/`wails3 build`
- CLI 与 GUI 的 linkname 参数已在 Makefile 里，不要直接手敲 `go build`
- 改了 `ConfigService` 的导出方法后**必须**跑 `make bindings`，禁止手改 `gui/frontend/bindings/dbdiff2gui/index.ts`
- 默认状态必须是关闭，且不持久化
- 端口固定 18066（`webPort` 常量）

## Review Focus

- 端口 18066 已被占用时点开启 → 必须返回错误并在界面提示，不能静默失败
- 连续快速点击开关 → 不能出现两个 listener 或关闭时关错对象
- 关闭后已连接的浏览器页面 → 事件流断开、端口释放，重新开启后能再次连上
- 桌面窗口开着但 Web 从未开启 → 按钮显示关闭态，不报错

---

### Task 1: transport 按需启停

**Files:**
- Modify: `gui/web.go`
- Test: `gui/web_test.go`

**Interfaces:**
- Produces:
  - `func (t *webTransport) Enable() error`
  - `func (t *webTransport) Disable() error`
  - `func (t *webTransport) Enabled() bool`
  - `newWebTransport(hub *eventHub) *webTransport` 保持原签名，内部新增 `addr string`（默认 `":18066"`）与 `assets http.Handler` 字段
- `ServeAssets(assets http.Handler) error` 只保存 `assets`，不监听

- [ ] **Step 1: 写失败测试**

```go
func TestWebTransportEnableDisable(t *testing.T) {
	transport := newWebTransport(newEventHub())
	transport.addr = "127.0.0.1:0"
	assets := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write([]byte("ok"))
	})
	if err := transport.ServeAssets(assets); err != nil {
		t.Fatalf("serve assets failed: %v", err)
	}
	if transport.Enabled() {
		t.Fatal("expect disabled after ServeAssets")
	}
	if err := transport.Enable(); err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	defer func() { _ = transport.Disable() }()
	if !transport.Enabled() {
		t.Fatal("expect enabled after Enable")
	}
	// 端口可访问
	if _, err := http.Get("http://" + transport.listener.Addr().String() + "/"); err != nil {
		t.Fatalf("request the enabled server failed: %v", err)
	}
	// 重复 Enable 不报错也不重复监听
	if err := transport.Enable(); err != nil {
		t.Fatalf("enable twice failed: %v", err)
	}
	if err := transport.Disable(); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	if transport.Enabled() {
		t.Fatal("expect disabled after Disable")
	}
	// 未 Enable 时 Disable 不报错
	if err := transport.Disable(); err != nil {
		t.Fatalf("disable twice failed: %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd gui && go test ./... -run TestWebTransportEnableDisable`
Expected: FAIL（`transport.addr`、`Enable` 等未定义）

- [ ] **Step 3: 实现**

`webTransport` 增加 `addr string`、`assets http.Handler`、`listener net.Listener`、`server *http.Server`（已有）与 `mu sync.Mutex`。`Enable` 在锁内：已监听则直接返回 nil；否则 `net.Listen("tcp", t.addr)`，失败返回错误，成功起 goroutine `Serve`。`Disable` 在锁内：server 为空返回 nil，否则先 `server.Close()` 再置空 server/listener。`Enabled` 返回 `server != nil`。`ServeAssets` 只赋值 `t.assets`。监听失败沿用现有文案打印到 stderr 的行为改为返回 error。

- [ ] **Step 4: 跑测试确认通过，并跑全量**

Run: `cd gui && go test ./...`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add gui/web.go gui/web_test.go
git commit -m "feat(gui): start and stop the web server on demand"
```

### Task 2: ConfigService 暴露开关

**Files:**
- Modify: `gui/configservice.go`、`gui/main.go`
- Test: `gui/configservice_test.go`

**Interfaces:**
- Consumes: `Enable() error`、`Disable() error`、`Enabled() bool`（Task 1）
- Produces:
  - `type webServer interface { Enable() error; Disable() error; Enabled() bool }`
  - `func (s *ConfigService) SetWebServer(srv webServer)`
  - `func (s *ConfigService) WebStatus() bool`
  - `func (s *ConfigService) ToggleWeb() (bool, error)`
- `ConfigService` 增加字段 `websrv webServer`、`webMu sync.Mutex`

- [ ] **Step 1: 写失败测试**

```go
type stubWebServer struct {
	enabled bool
	failNext bool
}

func (s *stubWebServer) Enable() error {
	if s.failNext {
		s.failNext = false
		return errors.New("port busy")
	}
	s.enabled = true
	return nil
}
func (s *stubWebServer) Disable() error { s.enabled = false; return nil }
func (s *stubWebServer) Enabled() bool  { return s.enabled }

func TestToggleWeb(t *testing.T) {
	service := &ConfigService{}
	// 没有注入 web server 时状态为关闭，切换报错
	if service.WebStatus() {
		t.Fatal("expect disabled without a web server")
	}
	if _, err := service.ToggleWeb(); err == nil {
		t.Fatal("expect error without a web server")
	}

	stub := &stubWebServer{}
	service.SetWebServer(stub)
	if service.WebStatus() {
		t.Fatal("expect disabled by default")
	}
	if on, err := service.ToggleWeb(); err != nil || !on {
		t.Fatalf("expect enabled, got %v %v", on, err)
	}
	if !service.WebStatus() {
		t.Fatal("expect status enabled")
	}
	if on, err := service.ToggleWeb(); err != nil || on {
		t.Fatalf("expect disabled, got %v %v", on, err)
	}

	// 开启失败时状态保持关闭并把错误抛给前端
	stub.failNext = true
	if _, err := service.ToggleWeb(); err == nil {
		t.Fatal("expect the enable error")
	}
	if service.WebStatus() {
		t.Fatal("expect still disabled after a failed enable")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd gui && go test ./... -run TestToggleWeb`
Expected: FAIL（`WebStatus`、`ToggleWeb`、`SetWebServer` 未定义）

- [ ] **Step 3: 实现**

`ToggleWeb` 在 `webMu` 内：`websrv == nil` 返回 `fmt.Errorf("web 服务未初始化")`；当前已开启则 `Disable()` 后返回 `false`；否则 `Enable()`，失败时返回 `false, err`（状态由 transport 自身保证不会半开）。`WebStatus` 同样在锁内读 `websrv.Enabled()`，`nil` 返回 false。`main.go` 在 `NewConfigService()` 之后创建 transport 并 `service.SetWebServer(transport)`，再传给 `application.Options.Transport`。

- [ ] **Step 4: 跑测试确认通过**

Run: `cd gui && go test ./... -run TestToggleWeb`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add gui/configservice.go gui/configservice_test.go gui/main.go
git commit -m "feat(gui): expose the web access toggle to the bindings"
```

### Task 3: 顶栏按钮

**Files:**
- Modify: `gui/frontend/src/App.vue`

**Interfaces:**
- Consumes: `ConfigService.WebStatus()`、`ConfigService.ToggleWeb()`（Task 2 生成的绑定）

- [ ] **Step 1: 重新生成绑定**

Run: `make bindings`
Expected: `gui/frontend/bindings/dbdiff2gui/index.ts` 出现 `WebStatus`、`ToggleWeb`

- [ ] **Step 2: 加状态与切换函数**

在 `App.vue` 的 `refreshInfo` 附近加 `const webOn = ref(false)`、`async function toggleWeb()`（调用 `ToggleWeb`，用返回值更新 `webOn`，失败走 `flash(errorText(err), 'error')`），并在 `refreshInfo` 里同步 `webOn.value = await ConfigService.WebStatus()`。

- [ ] **Step 3: 加按钮**

在 `.theme-toggle` 按钮**前面**插入：关闭态 `class="ghost"`、文案「Web 访问」；开启态加 `ok` 类、文案「Web 开启」，`title` 开启时为 `http://localhost:18066`，关闭时为「开启浏览器访问（默认关闭）」，`@click="toggleWeb"`，`building` 无关的 `disabled` 不需要。

- [ ] **Step 4: 编译并目视验证**

Run: `make frontend gui`
Expected: 构建成功；启动后按钮为灰色「Web 访问」，点击后变绿「Web 开启」，`curl -s -o /dev/null -w '%{http_code}' http://localhost:18066/` 返回 200，再点一次返回连接失败。

- [ ] **Step 5: 提交**

```bash
git add gui/frontend/src/App.vue gui/frontend/bindings
git commit -m "feat(gui): add the web access toggle to the top bar"
```
