package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindProjectRoot(t *testing.T) {
	root := findProjectRoot()
	if !isProjectRoot(root) {
		t.Fatalf("project root not found, got %q", root)
	}
}

func TestPickConfigDir(t *testing.T) {
	exeDir := t.TempDir()
	sourceDir := t.TempDir()

	// 程序目录没有配置文件时，使用源码目录的配置
	if err := os.WriteFile(filepath.Join(sourceDir, configFileName), []byte("{}"), 0644); err != nil {
		t.Fatalf("write the config of the source dir failed: %v", err)
	}
	if got := pickConfigDir(exeDir, sourceDir); got != sourceDir {
		t.Fatalf("expect the config dir of the source tree, got %q", got)
	}

	// 程序目录有配置文件时，优先使用程序目录
	if err := os.WriteFile(filepath.Join(exeDir, configFileName), []byte("{}"), 0644); err != nil {
		t.Fatalf("write the config of the exec dir failed: %v", err)
	}
	if got := pickConfigDir(exeDir, sourceDir); got != exeDir {
		t.Fatalf("expect the config dir of the executable, got %q", got)
	}

	// 两边都没有配置文件时，使用程序目录，配置文件会在那里创建
	emptyDir := t.TempDir()
	if got := pickConfigDir(emptyDir, ""); got != emptyDir {
		t.Fatalf("expect the config dir of the executable, got %q", got)
	}
}

func TestPickCLIPath(t *testing.T) {
	exeDir := t.TempDir()
	workDir := t.TempDir()

	// 可执行文件同目录的 sdi 优先，只有它不存在时才用工作目录的
	exePath := filepath.Join(exeDir, cliBinaryName)
	workPath := filepath.Join(workDir, cliBinaryName)
	if got := pickCLIPath(exeDir, workDir); got != exePath {
		t.Fatalf("expect the cli next to the executable, got %q", got)
	}

	if err := os.WriteFile(workPath, nil, 0755); err != nil {
		t.Fatalf("write the cli of the work dir failed: %v", err)
	}
	if got := pickCLIPath(exeDir, workDir); got != workPath {
		t.Fatalf("expect the cli of the working directory, got %q", got)
	}

	if err := os.WriteFile(exePath, nil, 0755); err != nil {
		t.Fatalf("write the cli next to the executable failed: %v", err)
	}
	if got := pickCLIPath(exeDir, workDir); got != exePath {
		t.Fatalf("expect the cli next to the executable, got %q", got)
	}

	// 都取不到目录时退回裸文件名
	if got := pickCLIPath(""); got != cliBinaryName {
		t.Fatalf("expect the bare cli name, got %q", got)
	}
}

type stubWebServer struct {
	enabled  bool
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

func (s *stubWebServer) Disable() error {
	s.enabled = false

	return nil
}

func (s *stubWebServer) Enabled() bool {
	return s.enabled
}

func TestToggleWeb(t *testing.T) {
	service := &ConfigService{}
	if service.WebStatus() {
		t.Fatal("expect disabled without a web server")
	}
	if _, err := service.ToggleWeb(); err == nil {
		t.Fatal("expect an error without a web server")
	}

	stub := &stubWebServer{}
	service.setWebServer(stub)
	if service.WebStatus() {
		t.Fatal("expect disabled by default")
	}
	if on, err := service.ToggleWeb(); err != nil || !on {
		t.Fatalf("expect enabled, got %v %v", on, err)
	}
	if !service.WebStatus() {
		t.Fatal("expect the enabled status")
	}
	if on, err := service.ToggleWeb(); err != nil || on {
		t.Fatalf("expect disabled, got %v %v", on, err)
	}

	// 开启失败时状态保持关闭，错误交给前端
	stub.failNext = true
	if _, err := service.ToggleWeb(); err == nil {
		t.Fatal("expect the enable error")
	}
	if service.WebStatus() {
		t.Fatal("expect still disabled after a failed enable")
	}
}

func TestParseTableStats(t *testing.T) {
	lines := []string{
		`[2026/12/11 10:45:36.441 +08:00] [INFO] [diff.go:544] ["表：` + "`ztlj_hub`.`test`" + ` 新增 1 行 修改 2 行 删除 3 行 耗时 0h0m2s"]`,
		"[INFO] nothing to do",
	}

	stats := parseTableStats(lines)
	if len(stats) != 1 {
		t.Fatalf("expect 1 stat, got %d", len(stats))
	}
	stat := stats[0]
	if stat.Insert != 1 || stat.Update != 2 || stat.Delete != 3 || stat.Cost != "0h0m2s" {
		t.Fatalf("unexpected stat: %+v", stat)
	}
	if !strings.Contains(stat.Table, "ztlj_hub") {
		t.Fatalf("unexpected table: %q", stat.Table)
	}
}

func TestFormatCost(t *testing.T) {
	if got := formatCost(3723 * 1e9); got != "1h2m3s" {
		t.Fatalf("unexpected cost: %s", got)
	}
}

func TestLoadAndSaveConfig(t *testing.T) {
	service := NewConfigService()

	cfg, err := service.LoadConfig()
	if err != nil {
		t.Fatalf("load config failed: %v", err)
	}
	if cfg.Source.Database == "" {
		t.Fatalf("expect the database of the source config, got %+v", cfg.Source)
	}

	cfg.OutDir = "sql"
	path, err := service.SaveConfig(*cfg)
	if err != nil {
		t.Fatalf("save config failed: %v", err)
	}
	if !strings.HasSuffix(path, configFileName) {
		t.Fatalf("unexpected config path: %s", path)
	}

	cfg.IncludeTable = []string{}
	if _, err = service.SaveConfig(*cfg); err == nil {
		t.Fatalf("expect an error when includeTable is empty")
	}
}

func TestRunDiff(t *testing.T) {
	service := NewConfigService()
	cfg, err := service.LoadConfig()
	if err != nil {
		t.Fatalf("load config failed: %v", err)
	}
	if len(cfg.IncludeTable) == 0 {
		t.Skip("no table to check")
	}

	result, err := service.RunDiff(*cfg)
	if err != nil {
		t.Fatalf("run diff failed: %v", err)
	}

	if len(result.Tables) == 0 {
		t.Fatalf("expect the table statistics, got 0")
	}
	hasSQL := false
	for _, entry := range result.SQL.Tables {
		for _, preview := range []SQLPreview{entry.Insert, entry.Update, entry.Delete} {
			if preview.Lines > 0 {
				hasSQL = true
			}
			if strings.Contains(preview.Content, "`ztlj_hub`.`test`") {
				t.Fatalf("schema name should not be in the sql: %s", preview.Content)
			}
		}
	}
	if !hasSQL {
		t.Logf("the source and target data are equal, exit code %d", result.ExitCode)
	}
}

func TestRecompareTable(t *testing.T) {
	service := NewConfigService()
	cfg, err := service.LoadConfig()
	if err != nil {
		t.Fatalf("load config failed: %v", err)
	}
	if len(cfg.IncludeTable) == 0 {
		t.Skip("no table to check")
	}
	table := cfg.IncludeTable[0]

	outDir := t.TempDir()
	otherPath := filepath.Join(outDir, "other_insert.sql")
	if err := os.WriteFile(otherPath, []byte("INSERT INTO `other` VALUES (1);\n"), 0644); err != nil {
		t.Fatalf("write the sql of the other table failed: %v", err)
	}

	cfg.OutDir = outDir
	stat, err := service.RecompareTable(*cfg, "`"+cfg.Target.Database+"`.`"+table+"`")
	if err != nil {
		t.Fatalf("recompare failed: %v", err)
	}
	if plainTableName(stat.Table) != table {
		t.Fatalf("expect the stat of %s, got %q", table, stat.Table)
	}

	// the recompare writes the sql into a temporary directory, the sql of the
	// other tables in the output directory must be kept.
	if content := readFile(otherPath); !strings.Contains(content, "`other`") {
		t.Fatalf("the sql of the other tables should be kept, got %q", content)
	}

	names, err := filepath.Glob(filepath.Join(outDir, "*.sql"))
	if err != nil {
		t.Fatalf("list the sql files failed: %v", err)
	}
	t.Logf("stat %+v, sql files %v", *stat, names)
}

func TestReadSQLPreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t_insert.sql")

	var builder strings.Builder
	total := sqlPreviewLines + 25
	for i := 0; i < total; i++ {
		builder.WriteString(fmt.Sprintf("INSERT INTO `t` VALUES (%d);\n", i))
	}
	if err := os.WriteFile(path, []byte(builder.String()), 0644); err != nil {
		t.Fatalf("write sql file failed: %v", err)
	}

	preview := readSQLPreview(path)
	if preview.Lines != total {
		t.Fatalf("expect %d lines, got %d", total, preview.Lines)
	}
	if !preview.Truncated {
		t.Fatalf("expect the preview to be truncated")
	}
	if got := strings.Count(preview.Content, "\n"); got != sqlPreviewLines {
		t.Fatalf("expect %d lines of content, got %d", sqlPreviewLines, got)
	}
}

func TestApplyConfigDefaults(t *testing.T) {
	cfg := loadTestConfig(t, `{"outDir":"sql"}`)
	if cfg.ChunkSize != defaultChunkSize || cfg.CheckThreadCount != defaultCheckThreadCount {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	// the checksum is off by default, its BIT_XOR aggregate cancels duplicated rows.
	if cfg.UseChecksum || !cfg.UseCheckpoint {
		t.Fatalf("checksum should be disabled and checkpoint enabled by default: %+v", cfg)
	}

	cfg = loadTestConfig(t, `{"chunk-size":1000,"check-thread-count":2,"use-checksum":false,"use-checkpoint":false}`)
	if cfg.ChunkSize != 1000 || cfg.CheckThreadCount != 2 {
		t.Fatalf("the values of the config file should be kept: %+v", cfg)
	}
	if cfg.UseChecksum || cfg.UseCheckpoint {
		t.Fatalf("the explicit false of the config file should be kept: %+v", cfg)
	}
}

func TestClearRunOutputs(t *testing.T) {
	root := t.TempDir()
	service := &ConfigService{root: root}
	sqlDir := filepath.Join(root, "sql")
	logDir := filepath.Join(root, logDirName)
	for _, dir := range []string{sqlDir, logDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("create %s failed: %v", dir, err)
		}
	}

	// 不是本工具产物的文件要保留
	keep := []string{
		filepath.Join(sqlDir, "keep.txt"),
	}
	remove := []string{
		filepath.Join(sqlDir, "ztlj_hub.test_insert.sql"),
		filepath.Join(sqlDir, "ztlj_hub.test_update.sql"),
		filepath.Join(sqlDir, "ztlj_hub.test_delete.sql"),
		// 从上一次 SQL 导出的 ID 文件同样是上次的产物
		filepath.Join(sqlDir, "ztlj_hub.test_insert_ids.sql"),
		filepath.Join(sqlDir, "ztlj_hub.test_update_ids.sql"),
		filepath.Join(logDir, "ndsdiff.log"),
		filepath.Join(logDir, "ndsdiff.progress.log"),
		// 上次的结果记录与运行状态也不保留
		filepath.Join(logDir, lastRunFileName),
		filepath.Join(logDir, runStateFileName),
	}
	for _, name := range append(append([]string{}, keep...), remove...) {
		if err := os.WriteFile(name, []byte("x"), 0644); err != nil {
			t.Fatalf("write %s failed: %v", name, err)
		}
	}

	logFile := filepath.Join(logDir, "ndsdiff.log")
	if err := service.clearRunOutputs("sql", logFile); err != nil {
		t.Fatalf("clear the outputs of the last run failed: %v", err)
	}

	for _, name := range remove {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed", filepath.Base(name))
		}
	}
	for _, name := range keep {
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("%s should be kept: %v", filepath.Base(name), err)
		}
	}
}

func TestProgressLogPath(t *testing.T) {
	cases := map[string]string{
		"log/ndsdiff.log":  "log/ndsdiff.progress.log",
		"/tmp/a/b/run.log": "/tmp/a/b/run.progress.log",
		"/tmp/a/b/run":     "/tmp/a/b/run.progress",
		"":                 "",
	}

	for input, expect := range cases {
		if got := progressLogPath(input); got != expect {
			t.Fatalf("progressLogPath(%q) = %q, expect %q", input, got, expect)
		}
	}
}

func TestParseTableStatsStatus(t *testing.T) {
	lines := []string{
		// 结构不一致：差异照常输出，状态 fail 并带原因
		`[2026/12/14 09:53:55.901 +08:00] [INFO] [diff.go:651] ["表：` + "`ztlj_hub`.`test2`" + ` 新增 1 行 修改 0 行 删除 1 行 耗时 0h0m0s 状态 fail 原因 表结构不一致（已按两侧共有的列比对）：column num not equal, one is 4 another is 3"]`,
		// 正常完成
		`[2026/12/14 09:53:57.648 +08:00] [INFO] [diff.go:651] ["表：` + "`ztlj_hub`.`test`" + ` 新增 1 行 修改 1 行 删除 1 行 耗时 0h0m0s 状态 ok"]`,
		// 旧版本没有状态，仍然按正常的行数解析
		`[2026/12/13 00:12:06.730 +08:00] [INFO] [diff.go:645] ["表：` + "`ztlj_hub`.`m_gear`" + ` 新增 0 行 修改 775 行 删除 0 行 耗时 0h0m0s"]`,
	}

	stats := parseTableStats(lines)
	if len(stats) != 3 {
		t.Fatalf("expect 3 tables, got %d: %+v", len(stats), stats)
	}

	if stats[0].Insert != 1 || stats[0].Delete != 1 || stats[0].Status != "fail" {
		t.Fatalf("unexpected failed table: %+v", stats[0])
	}
	if !strings.HasPrefix(stats[0].Reason, "表结构不一致") {
		t.Fatalf("unexpected reason: %q", stats[0].Reason)
	}

	if stats[1].Status != "ok" || stats[1].Reason != "" || stats[1].Update != 1 {
		t.Fatalf("unexpected passed table: %+v", stats[1])
	}

	if stats[2].Status != "" || stats[2].Update != 775 {
		t.Fatalf("a line without status should keep the numbers: %+v", stats[2])
	}
}

// loadTestConfig parses the content like loadConfigFile does.
func loadTestConfig(t *testing.T, content string) *DiffConfig {
	t.Helper()

	cfg := &DiffConfig{}
	if err := json.Unmarshal([]byte(content), cfg); err != nil {
		t.Fatalf("unmarshal config failed: %v", err)
	}
	applyConfigDefaults(cfg, []byte(content))

	return cfg
}

func TestLastResult(t *testing.T) {
	service := &ConfigService{root: t.TempDir()}

	// 没有跑过对比时返回 nil，界面保持空列表
	last, err := service.LastResult()
	if err != nil {
		t.Fatalf("read the empty last result failed: %v", err)
	}
	if last != nil {
		t.Fatalf("expect no saved result, got %+v", last)
	}

	tables := []TableStat{{Table: "`ztlj_hub`.`o_rate`", Update: 2, Cost: "0h0m1s", Status: "fail", Reason: "表结构不一致"}}
	service.saveLastRun(&RunResult{ExitCode: 1, Cost: "0h1m2s", Tables: tables},
		[]LogLine{{Source: "process", Line: "line-1"}})

	last, err = service.LastResult()
	if err != nil || last == nil {
		t.Fatalf("read the saved result failed: %v %+v", err, last)
	}
	if last.ExitCode != 1 || last.Cost != "0h1m2s" || len(last.Tables) != 1 || last.Tables[0].Update != 2 {
		t.Fatalf("the saved result is wrong: %+v", last)
	}
	// 失败状态要随结果一起保存，重启窗口后表列表仍然能显示失败
	if last.Tables[0].Status != "fail" || last.Tables[0].Reason != "表结构不一致" {
		t.Fatalf("the status of the table should be saved: %+v", last.Tables[0])
	}
	if last.FinishedAt == "" || len(last.Logs) != 1 || last.Logs[0].Line != "line-1" {
		t.Fatalf("the saved logs are wrong: %+v", last)
	}
	// 结果文件放在 log 目录下
	if _, err := os.Stat(filepath.Join(service.root, logDirName, lastRunFileName)); err != nil {
		t.Fatalf("the result should be saved in the log directory: %v", err)
	}

	// 单表重新对比后替换原来的行，不会新增一行
	service.updateLastRun(&TableStat{Table: "`ztlj_hub`.`o_rate`", Update: 7, Cost: "0h0m2s"})
	last, err = service.LastResult()
	if err != nil || last == nil {
		t.Fatalf("read the updated result failed: %v %+v", err, last)
	}
	if len(last.Tables) != 1 || last.Tables[0].Update != 7 {
		t.Fatalf("the row should be replaced, got %+v", last.Tables)
	}

	if err := service.ClearLastResult(); err != nil {
		t.Fatalf("clear the saved result failed: %v", err)
	}
	if last, _ := service.LastResult(); last != nil {
		t.Fatalf("expect no result after clearing, got %+v", last)
	}
}

func TestRunState(t *testing.T) {
	service := &ConfigService{root: t.TempDir()}

	// 没有记录时下一次是全新的对比
	if got := service.lastRunState(); got != "" {
		t.Fatalf("expect no state, got %q", got)
	}

	// 进程或窗口崩溃时状态停在 running，读出来就是异常中断
	service.writeRunState(runStateRunning, "2026-01-01 00:00:00")
	if got := service.lastRunState(); got != runStateInterrupted {
		t.Fatalf("a left over running state should be an interruption, got %q", got)
	}

	service.writeRunState(runStateCompleted, "2026-01-01 00:00:00")
	if got := service.lastRunState(); got != runStateCompleted {
		t.Fatalf("expect completed, got %q", got)
	}

	// 用户主动停止 → 下一次是全新的对比
	service.writeRunState(runStateStopped, "2026-01-01 00:00:00")
	if got := service.lastRunState(); got != runStateStopped {
		t.Fatalf("expect stopped, got %q", got)
	}

	// 状态文件在 log 目录下
	if _, err := os.Stat(filepath.Join(service.root, logDirName, runStateFileName)); err != nil {
		t.Fatalf("the state should be saved in the log directory: %v", err)
	}
}

func TestTakeStopped(t *testing.T) {
	service := &ConfigService{}
	service.mu.Lock()
	service.cancel = func() {}
	service.mu.Unlock()

	if service.takeStopped() {
		t.Fatal("a run which was not stopped should not report stopped")
	}

	service.Stop()
	if !service.takeStopped() {
		t.Fatal("the run should report stopped after the user stopped it")
	}
	if service.takeStopped() {
		t.Fatal("the stopped flag should be cleared after it is read")
	}
}

// TestLastResultWhileRunning 覆盖了浏览器在对比过程中打开的按钮状态：
// 运行中必须报告 running，否则窗口会把「正在对比」显示成「继续对比」。
func TestLastResultWhileRunning(t *testing.T) {
	service := &ConfigService{root: t.TempDir()}
	service.setRunState(runStateRunning, "2026-01-01 00:00:00")

	service.mu.Lock()
	service.cancel = func() {}
	service.mu.Unlock()

	last, err := service.LastResult()
	if err != nil {
		t.Fatalf("read the result failed: %v", err)
	}
	if last == nil || last.State != runStateRunning {
		t.Fatalf("a running compare should be reported as running, got %+v", last)
	}

	// 没有任务在跑的时候，残留的 running 才是异常中断
	service.mu.Lock()
	service.cancel = nil
	service.mu.Unlock()

	last, err = service.LastResult()
	if err != nil {
		t.Fatalf("read the result failed: %v", err)
	}
	if last == nil || last.State != runStateInterrupted {
		t.Fatalf("a left over running state should be an interruption, got %+v", last)
	}
}

func TestIncludeTableFor(t *testing.T) {
	entries := []string{
		"o_new_product_market_plan_list,123",
		"`ztlj_hub`.`b_bill`,50",
		"o_rate",
	}

	cases := map[string]string{
		// 保留 `,123` 的主键下限
		"o_new_product_market_plan_list": "o_new_product_market_plan_list,123",
		"b_bill":                         "`ztlj_hub`.`b_bill`,50",
		"o_rate":                         "o_rate",
		// 配置里没有的表按原样返回
		"other": "other",
	}

	for table, expect := range cases {
		if got := includeTableFor(entries, table); got != expect {
			t.Fatalf("includeTableFor(%q) = %q, expect %q", table, got, expect)
		}
	}
}

func TestTableIncludeName(t *testing.T) {
	cases := map[string]string{
		"orders,123":     "orders",
		" orders , 123 ": "orders",
		"orders,abc":     "orders,abc",
		"orders,":        "orders,",
		"orders":         "orders",
	}

	for entry, expect := range cases {
		if got := tableIncludeName(entry); got != expect {
			t.Fatalf("tableIncludeName(%q) = %q, expect %q", entry, got, expect)
		}
	}
}
