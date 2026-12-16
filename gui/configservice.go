package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	// configFileName is the config file which is used by the diff inspector.
	configFileName = "diff.json"
	// lastRunFileName keeps the result of the last compare, the window shows it again
	// after a restart instead of an empty list. It lives in the log directory.
	lastRunFileName = "lastrun.json"
	// runStateFileName keeps how the last compare ended, the window uses it to decide
	// whether the next run continues the interrupted one or starts a new one.
	runStateFileName = "runstate.json"
	// logDirName is the directory which keeps the logs and the saved result.
	logDirName = "log"
	// cliBinaryName is the name of the compiled diff inspector.
	cliBinaryName = "sdi"
	// eventLog is the event which is used to stream the output to the frontend.
	eventLog = "diff:log"
	// eventRunState tells every window whether a compare is running, a browser which is
	// opened while the compare runs has to show 对比中 instead of 继续对比.
	eventRunState = "diff:state"

	// defaultChunkSize is the chunk size used by the gui, the cli default 1000 creates
	// too many chunks when a table has tens of millions of rows.
	defaultChunkSize = 5000
	// defaultCheckThreadCount is the goroutines used to check the data.
	defaultCheckThreadCount = 8
	// sqlPreviewLines is the max sql lines of a table which are sent to the frontend,
	// the sql files may be very large so they are previewed instead of being loaded.
	sqlPreviewLines = 200
	// maxLogLines is the log lines which are kept in memory and in the saved result.
	maxLogLines = 800
)

var tableStatRegexp = regexp.MustCompile(`表：(.+?) 新增 (\d+) 行 修改 (\d+) 行 删除 (\d+) 行 耗时 (\d+h\d+m\d+s)`)

const (
	// statStatusMark starts the status which the diff inspector appends to the numbers of
	// a table, the tables which are not compared or are skipped are marked as failed.
	statStatusMark = "状态 "
	// statReasonMark starts the reason of a status which is not ok.
	statReasonMark = " 原因 "
)

// The states of a compare task, they decide what the next click on the button does.
const (
	// runStateRunning is written when a compare starts. It stays on disk when the window
	// or the diff inspector dies, which is how an abnormal interruption is detected.
	runStateRunning = "running"
	// runStateCompleted is a compare which ran to the end, its differences don't matter.
	runStateCompleted = "completed"
	// runStateStopped is a compare the user stopped. The next run starts from scratch
	// because the user asked for a new compare.
	runStateStopped = "stopped"
	// runStateInterrupted is a compare which died without being stopped. The next run
	// continues it and keeps the checkpoints and the sql which were already written.
	runStateInterrupted = "interrupted"
)

// DBConfig is the config of one database.
type DBConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
}

// Scripts defines which kinds of sql should be generated.
type Scripts struct {
	Insert bool `json:"insert"`
	Update bool `json:"update"`
	Delete bool `json:"delete"`
}

// DiffConfig is the content of diff.json.
type DiffConfig struct {
	OutDir        string   `json:"outDir"`
	LogFile       string   `json:"logFile"`
	Source        DBConfig `json:"source"`
	Target        DBConfig `json:"target"`
	IncludeTable  []string `json:"includeTable"`
	IgnoreColumns []string `json:"ignoreColumns"`
	Scripts       Scripts  `json:"scripts"`

	// ChunkSize is the rows checked in one chunk.
	ChunkSize int `json:"chunk-size"`
	// CheckThreadCount is the goroutines created to check the data.
	CheckThreadCount int `json:"check-thread-count"`
	// UseChecksum compares the data by checksum before checking the rows.
	UseChecksum bool `json:"use-checksum"`
	// UseCheckpoint continues the check from the latest checkpoint.
	UseCheckpoint bool `json:"use-checkpoint"`
}

// AppInfo describes the paths which are used by the application.
type AppInfo struct {
	// ProjectRoot is the directory of the executable, diff.json, the sql files and
	// the log file live next to it.
	ProjectRoot string `json:"projectRoot"`
	ConfigPath  string `json:"configPath"`
	CLIPath     string `json:"cliPath"`
	CLIExists   bool   `json:"cliExists"`
}

// LogLine is one line of the output.
type LogLine struct {
	Source string `json:"source"`
	Line   string `json:"line"`
}

// TableStat is the compare result of one table.
type TableStat struct {
	Table  string `json:"table"`
	Insert int    `json:"insert"`
	Update int    `json:"update"`
	Delete int    `json:"delete"`
	Cost   string `json:"cost"`
	// Status is the table level status written by the diff inspector: ok means the table
	// was compared completely, fail means a part of it was not compared, skipped means
	// the data compare was turned off by the config. The window shows every status
	// which is not ok as failed.
	Status string `json:"status"`
	// Reason explains a status which is not ok.
	Reason string `json:"reason"`
}

// SQLPreview is a part of the generated sql of one dml type.
type SQLPreview struct {
	Content   string `json:"content"`
	Lines     int    `json:"lines"`
	Truncated bool   `json:"truncated"`
}

// TableSQL is the generated sql of one table.
type TableSQL struct {
	Table  string     `json:"table"`
	Insert SQLPreview `json:"insert"`
	Update SQLPreview `json:"update"`
	Delete SQLPreview `json:"delete"`
}

// SQLFiles is the content of the generated sql files, the sql is grouped by table.
type SQLFiles struct {
	OutDir string     `json:"outDir"`
	Tables []TableSQL `json:"tables"`
}

// RunResult is the result of one compare task.
type RunResult struct {
	ExitCode int         `json:"exitCode"`
	Cost     string      `json:"cost"`
	Tables   []TableStat `json:"tables"`
	SQL      SQLFiles    `json:"sql"`
	LogFile  string      `json:"logFile"`
	// State is how this compare ended: completed, stopped or interrupted. The window
	// shows 继续对比 instead of 开始对比 when the last run was interrupted.
	State string `json:"state"`
}

// LastRun is the result of the last compare, it is saved next to the config file so the
// window shows the previous result after the program is opened again.
type LastRun struct {
	ExitCode   int         `json:"exitCode"`
	Cost       string      `json:"cost"`
	FinishedAt string      `json:"finishedAt"`
	Tables     []TableStat `json:"tables"`
	Logs       []LogLine   `json:"logs"`
	LogFile    string      `json:"logFile"`
	State      string      `json:"state"`
}

// RunState is how the last compare ended, it is kept in the log directory.
type RunState struct {
	Status     string `json:"status"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt"`
}

// ConfigService provides the config edit and the compare task for the frontend.
type ConfigService struct {
	app *application.App

	mu     sync.Mutex
	cancel context.CancelFunc
	// stopped is set when the user stops the running compare, so the run is not reported
	// as an interruption and the next click starts a new compare.
	stopped bool
	// root is the directory of the executable, the config file, the sql files and
	// the log file are resolved based on it.
	root string
	// sourceRoot is the directory which contains the diff inspector source code,
	// it is only used to compile the cli when the binary is absent.
	sourceRoot string
	binPath    string
	cfgPath    string
	lastLogs   []string
	// hub forwards the events to the browsers which are connected to the web server.
	hub *eventHub
	// webMu serializes the browser access toggling, it is not shared with the
	// lock of the compare task.
	webMu sync.Mutex
	// webSrv is the browser server, it is nil until main injects the transport.
	webSrv webServer
}

// webServer is the browser server the service toggles, it is an interface so the
// toggle logic can be tested without listening on a port.
type webServer interface {
	Enable() error
	Disable() error
	Enabled() bool
}

// NewConfigService creates the service and resolves the program paths.
func NewConfigService() *ConfigService {
	sourceRoot := findProjectRoot()
	root := resolveConfigDir(sourceRoot)
	binPath := resolveCLIPath()

	return &ConfigService{
		root:       root,
		sourceRoot: sourceRoot,
		binPath:    binPath,
		cfgPath:    filepath.Join(root, configFileName),
		hub:        newEventHub(),
	}
}

// emitLog sends one log line to the desktop window and to the browsers.
func (s *ConfigService) emitLog(source, line string) {
	payload := LogLine{Source: source, Line: line}
	if s.app != nil {
		s.app.Event.Emit(eventLog, payload)
	}
	s.hub.publish(eventLog, payload)
}

// emitRunState tells the window and the browsers whether a compare is running, so a
// browser which is opened during a compare shows the same button as the window which
// started it.
func (s *ConfigService) emitRunState(state string) {
	if s.app != nil {
		s.app.Event.Emit(eventRunState, state)
	}
	s.hub.publish(eventRunState, state)
}

// resolveConfigDir returns the directory which owns diff.json, the sql files and
// the log file.
func resolveConfigDir(sourceRoot string) string {
	return pickConfigDir(findExecDir(), sourceRoot)
}

// pickConfigDir returns the directory of the executable, unless it has no config
// file yet and the source tree does (the executable of `wails3 dev` lives in a
// temporary directory, its config file is in the source tree).
func pickConfigDir(exeDir, sourceRoot string) string {
	if _, err := os.Stat(filepath.Join(exeDir, configFileName)); err == nil {
		return exeDir
	}
	if sourceRoot == "" {
		return exeDir
	}
	if _, err := os.Stat(filepath.Join(sourceRoot, configFileName)); err != nil {
		return exeDir
	}

	return sourceRoot
}

// resolveCLIPath returns the path of the diff inspector.
func resolveCLIPath() string {
	return pickCLIPath(findExecDir(), findWorkDir(), findProjectRoot())
}

// pickCLIPath returns the cli which belongs to this executable. It lives next to the
// executable, so the same binary is used no matter which directory the app is started
// from; the working directory and the source tree are only fallbacks for `wails3 dev`.
func pickCLIPath(dirs ...string) string {
	var fallback string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}

		path := filepath.Join(dir, cliBinaryName)
		if fallback == "" {
			fallback = path
		}
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}

	if fallback == "" {
		return cliBinaryName
	}

	return fallback
}

// SetApp saves the application, it is used to emit events.
func (s *ConfigService) SetApp(app *application.App) {
	s.app = app
}

// setWebServer saves the browser server which the toggle drives. It is not
// exported, otherwise the wails bindings would expose it to the frontend.
func (s *ConfigService) setWebServer(srv webServer) {
	s.webMu.Lock()
	s.webSrv = srv
	s.webMu.Unlock()
}

// WebStatus reports whether the browser access is on.
func (s *ConfigService) WebStatus() bool {
	s.webMu.Lock()
	defer s.webMu.Unlock()

	if s.webSrv == nil {
		return false
	}

	return s.webSrv.Enabled()
}

// ToggleWeb switches the browser access and returns the new status, the access
// is off by default and is never restored on startup.
func (s *ConfigService) ToggleWeb() (bool, error) {
	s.webMu.Lock()
	defer s.webMu.Unlock()

	if s.webSrv == nil {
		return false, fmt.Errorf("web 服务未初始化")
	}
	if s.webSrv.Enabled() {
		if err := s.webSrv.Disable(); err != nil {
			return false, fmt.Errorf("关闭浏览器访问失败: %v", err)
		}

		return false, nil
	}
	if err := s.webSrv.Enable(); err != nil {
		return false, fmt.Errorf("开启浏览器访问失败: %v", err)
	}

	return true, nil
}

// Info returns the paths which are used by the application.
func (s *ConfigService) Info() AppInfo {
	info := AppInfo{
		ProjectRoot: s.root,
		ConfigPath:  s.cfgPath,
		CLIPath:     s.binPath,
	}
	if _, err := os.Stat(s.binPath); err == nil {
		info.CLIExists = true
	}

	return info
}

// LoadConfig loads the config file, the default config is returned if it doesn't exist.
func (s *ConfigService) LoadConfig() (*DiffConfig, error) {
	return s.loadConfigFile()
}

// SaveConfig writes the config into the config file.
func (s *ConfigService) SaveConfig(cfg DiffConfig) (string, error) {
	if err := s.saveConfigFile(cfg); err != nil {
		return "", err
	}

	return s.cfgPath, nil
}

// RunDiff saves the config and runs the diff inspector, the output is streamed by the `diff:log` event.
//
// 上次是异常中断时这次是「继续对比」：保留上次的 SQL、日志和检查点，cli 从断点接着跑。
// 其它情况（正常跑完、用户主动停止、没有记录）都是「开始对比」：清掉上次的产物与记录，
// 并且不复用上次的检查点，保证是一次全新的对比。
func (s *ConfigService) RunDiff(cfg DiffConfig) (*RunResult, error) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("对比任务正在运行，请等待结束或先停止")
	}
	resume := s.lastRunState() == runStateInterrupted
	s.stopped = false
	// 先把窗口上的配置写进 diff.json，再按文件重新读一次，本次对比以文件内容为准，
	// 这次运行不会带着上一次留在内存里的配置跑。
	if err := s.saveConfigFile(cfg); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	runCfg, err := s.loadConfigFile()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	if _, err := os.Stat(s.binPath); err != nil {
		if _, err = s.buildCLI(); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()

	startTime := time.Now()
	startedAt := startTime.Format("2006-01-02 15:04:05")

	logPath := s.absPath(runCfg.LogFile)
	if !resume {
		// 全新对比：上次的 SQL、日志和上次的结果记录都不会留到这次，也不复用上次的检查点
		if err := s.clearRunOutputs(runCfg.OutDir, logPath); err != nil {
			s.setRunState(runStateCompleted, startedAt)
			return nil, err
		}
	}
	// 清理会删掉上一次的运行状态，所以 running 必须写在清理之后
	s.setRunState(runStateRunning, startedAt)

	lines := make([]string, 0, 64)
	logLines := make([]LogLine, 0, 64)
	var linesMu sync.Mutex

	appendLine := func(source, line string) {
		linesMu.Lock()
		lines = append(lines, line)
		logLines = append(logLines, LogLine{Source: source, Line: line})
		linesMu.Unlock()

		s.emitLog(source, line)
	}

	pr, pw := io.Pipe()
	args := []string{"-config", s.cfgPath}
	if !resume {
		// a new compare never continues the chunks which were saved by the last run
		args = append(args, "-use-checkpoint=false")
	}

	cmd := exec.CommandContext(ctx, s.binPath, args...)
	// the compare dies with the gui, a leftover process would keep scanning tables and
	// block the next run.
	cmd.SysProcAttr = sysProcAttr()
	cmd.Dir = s.root
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		// 启动就失败不算中断，下一次仍然是全新的对比
		s.setRunState(runStateCompleted, startedAt)
		return nil, fmt.Errorf("启动对比程序失败: %v", err)
	}

	go s.scanLines(pr, "process", appendLine)
	if logPath != "" {
		go s.tailLogFile(ctx, logPath, appendLine)
		// 进度行在单独的文件里，两个文件一起 tail，界面上的进度才不会断
		go s.tailLogFile(ctx, progressLogPath(logPath), appendLine)
	}

	waitErr := cmd.Wait()
	_ = pw.Close()
	// give the log tail a chance to flush the last lines.
	time.Sleep(300 * time.Millisecond)

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if ok := asExitError(waitErr, &exitErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
			appendLine("process", waitErr.Error())
		}
	}

	// 0 一致 / 1 有差异 / 2 配置或初始化错误都是正常结束；被信号杀死等才是异常中断
	state := runStateCompleted
	switch {
	case s.takeStopped():
		state = runStateStopped
	case exitCode != 0 && exitCode != 1 && exitCode != 2:
		state = runStateInterrupted
	}
	s.setRunState(state, startedAt)

	linesMu.Lock()
	s.lastLogs = lines
	result := &RunResult{
		ExitCode: exitCode,
		Cost:     formatCost(time.Since(startTime)),
		Tables:   parseTableStats(lines),
		SQL:      s.readSQLFiles(runCfg.OutDir),
		LogFile:  logPath,
		State:    state,
	}
	logs := append([]LogLine(nil), logLines...)
	linesMu.Unlock()

	s.saveLastRun(result, logs)

	return result, nil
}

// LastResult returns the result of the last compare, nil is returned when nothing has
// been compared yet.
func (s *ConfigService) LastResult() (*LastRun, error) {
	content, err := os.ReadFile(s.lastRunPath())
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("读取上次对比结果失败: %v", err)
		}

		// the result of an older version sits in the project root, keep reading it so an
		// upgrade doesn't lose the last compare.
		content, err = os.ReadFile(s.legacyLastRunPath())
		if err != nil {
			if os.IsNotExist(err) {
				// 没有结果文件：可能正在对比，也可能上一次被中断了，窗口据此决定按钮
				if state := s.currentRunState(); state != "" && state != runStateCompleted {
					return &LastRun{State: state}, nil
				}

				return nil, nil
			}

			return nil, fmt.Errorf("读取上次对比结果失败: %v", err)
		}
	}

	last := &LastRun{}
	if err := json.Unmarshal(content, last); err != nil {
		return nil, fmt.Errorf("解析上次对比结果失败: %v", err)
	}

	// 上一次是怎么结束的以 runstate.json 为准，窗口据此显示「继续对比」还是「开始对比」
	last.State = s.currentRunState()
	if last.State == "" {
		// 没有记录（老版本或首次运行）按正常结束处理，也就是下一次是全新的对比
		last.State = runStateCompleted
	}

	return last, nil
}

// ClearLastResult removes the saved result, the window starts with an empty list again.
func (s *ConfigService) ClearLastResult() error {
	for _, path := range []string{s.lastRunPath(), s.legacyLastRunPath(), s.runStatePath()} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清除上次对比结果失败: %v", err)
		}
	}

	return nil
}

// saveLastRun stores the result next to the config file, a failed write never breaks the
// compare task which has already finished.
func (s *ConfigService) saveLastRun(result *RunResult, logs []LogLine) {
	if len(logs) > maxLogLines {
		logs = logs[len(logs)-maxLogLines:]
	}

	last := LastRun{
		ExitCode:   result.ExitCode,
		Cost:       result.Cost,
		FinishedAt: time.Now().Format("2006-01-02 15:04:05"),
		Tables:     result.Tables,
		Logs:       logs,
		LogFile:    result.LogFile,
		State:      result.State,
	}

	content, err := json.MarshalIndent(last, "", "  ")
	if err != nil {
		return
	}

	_ = s.writeLastRun(content)
}

// updateLastRun replaces the saved stat of one table, it is used after a single table is
// compared again so the restored window shows the new numbers.
func (s *ConfigService) updateLastRun(stat *TableStat) {
	last, err := s.LastResult()
	if err != nil || last == nil {
		return
	}

	key := normalizeTableKey(stat.Table)
	replaced := false
	for i := range last.Tables {
		if normalizeTableKey(last.Tables[i].Table) == key {
			last.Tables[i] = *stat
			replaced = true
			break
		}
	}
	if !replaced {
		last.Tables = append(last.Tables, *stat)
	}
	last.FinishedAt = time.Now().Format("2006-01-02 15:04:05")

	content, err := json.MarshalIndent(last, "", "  ")
	if err != nil {
		return
	}

	_ = s.writeLastRun(content)
}

// writeLastRun writes the saved result, the log directory is created first because the
// result lives there and the directory may not exist in a fresh project.
func (s *ConfigService) writeLastRun(content []byte) error {
	path := s.lastRunPath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	return os.WriteFile(path, append(content, '\n'), 0644)
}

// runStatePath is the file which keeps how the last compare ended.
func (s *ConfigService) runStatePath() string {
	return filepath.Join(s.root, logDirName, runStateFileName)
}

// writeRunState stores how the compare ended. A failed write only loses the hint of the
// next button, so it never breaks the compare.
func (s *ConfigService) writeRunState(state, startedAt string) {
	runState := RunState{Status: state, StartedAt: startedAt}
	if state != runStateRunning {
		runState.FinishedAt = time.Now().Format("2006-01-02 15:04:05")
	}

	content, err := json.MarshalIndent(runState, "", "  ")
	if err != nil {
		return
	}
	path := s.runStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return
	}

	_ = os.WriteFile(path, append(content, '\n'), 0644)
}

// setRunState stores the state of the compare and tells every window about it, the
// buttons of a browser which was opened during the compare follow the same state.
func (s *ConfigService) setRunState(state, startedAt string) {
	s.writeRunState(state, startedAt)
	s.emitRunState(state)
}

// currentRunState returns the state which the windows should show. A compare which is
// running in this process is reported as running instead of an interruption, the
// `running` left on disk only means an interruption when nothing runs any more.
func (s *ConfigService) currentRunState() string {
	state := s.lastRunState()
	if s.IsRunning() {
		return runStateRunning
	}

	return state
}

// lastRunState returns how the last compare ended. A run which is still marked as running
// while nothing is running means the window or the diff inspector died before it could
// write the result, that run is an interruption the user may continue.
func (s *ConfigService) lastRunState() string {
	content, err := os.ReadFile(s.runStatePath())
	if err != nil && !os.IsNotExist(err) {
		return ""
	}
	if len(content) == 0 {
		return ""
	}

	runState := RunState{}
	if err := json.Unmarshal(content, &runState); err != nil {
		return ""
	}
	if runState.Status == runStateRunning {
		return runStateInterrupted
	}

	return runState.Status
}

// takeStopped reports whether the user stopped the run and clears the flag.
func (s *ConfigService) takeStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	stopped := s.stopped
	s.stopped = false

	return stopped
}

// lastRunPath is the file which keeps the result of the last compare, it lives in the
// log directory together with the logs of the run.
func (s *ConfigService) lastRunPath() string {
	return filepath.Join(s.root, logDirName, lastRunFileName)
}

// legacyLastRunPath is the place of the saved result of the older versions, it is still
// read so an upgrade doesn't lose the result of the last compare.
func (s *ConfigService) legacyLastRunPath() string {
	return filepath.Join(s.root, lastRunFileName)
}

// clearRunOutputs removes the sql files, the log files and the saved result of the last
// run, so that neither the window nor the files on disk keep anything of it. A new
// compare always starts from an empty state.
func (s *ConfigService) clearRunOutputs(outDir, logFile string) error {
	dir := s.sqlDir(outDir)
	// 输出目录里的 sql 都是本工具的产物：三类 DML 文件，以及从它们导出的 `<table>_<type>_ids.sql`
	names, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return fmt.Errorf("清理上次对比的 SQL 失败: %v", err)
	}

	for _, name := range names {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清理上次对比的 SQL 失败: %v", err)
		}
	}

	// the logger of the cli starts a new file, no line of the last run stays in it
	for _, path := range []string{logFile, progressLogPath(logFile)} {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清理上次对比的日志失败: %v", err)
		}
	}

	// 上次的结果记录（表列表、日志快照）与运行状态也不再保留，运行结束后重新写入
	for _, path := range []string{s.lastRunPath(), s.legacyLastRunPath(), s.runStatePath()} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清理上次对比的记录失败: %v", err)
		}
	}

	return nil
}

// RecompareTable runs the diff inspector for one table again and returns the new
// stat. The sql of the table is generated into a temporary directory first,
// because the sql writer truncates all the sql files of the output directory, and
// then the files of this table replace the ones of the last run.
func (s *ConfigService) RecompareTable(cfg DiffConfig, table string) (*TableStat, error) {
	plain := plainTableName(table)
	if plain == "" {
		return nil, fmt.Errorf("非法的表名: %s", table)
	}

	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("对比任务正在运行，请等待结束或先停止")
	}
	if _, err := os.Stat(s.binPath); err != nil {
		if _, err = s.buildCLI(); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()

	tmpDir, err := os.MkdirTemp("", "dbdiff-recompare-")
	if err != nil {
		return nil, fmt.Errorf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// the checkpoint is disabled so that the whole table is compared again.
	runCfg := cfg
	// 保留 includeTable 里的 `,123` 过滤值，单表重跑和整表对比的范围一致
	runCfg.IncludeTable = []string{includeTableFor(cfg.IncludeTable, plain)}
	runCfg.UseCheckpoint = false
	runCfg.OutDir = filepath.Join(tmpDir, "sql")
	runCfg.LogFile = filepath.Join(tmpDir, "recompare.log")

	cfgPath := filepath.Join(tmpDir, configFileName)
	if err := writeConfigFile(cfgPath, runCfg); err != nil {
		return nil, err
	}

	lines := make([]string, 0, 64)
	var linesMu sync.Mutex
	appendLine := func(source, line string) {
		linesMu.Lock()
		lines = append(lines, line)
		linesMu.Unlock()

		s.emitLog(source, line)
	}

	pr, pw := io.Pipe()
	cmd := exec.CommandContext(ctx, s.binPath, "-config", cfgPath)
	cmd.SysProcAttr = sysProcAttr()
	cmd.Dir = s.root
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		return nil, fmt.Errorf("启动对比程序失败: %v", err)
	}

	go s.scanLines(pr, "recompare", appendLine)
	go s.tailLogFile(ctx, runCfg.LogFile, appendLine)
	// 进度行在单独的文件里，两个文件一起 tail，界面上的进度才不会断
	go s.tailLogFile(ctx, progressLogPath(runCfg.LogFile), appendLine)

	waitErr := cmd.Wait()
	_ = pw.Close()
	// give the log tail a chance to flush the last lines.
	time.Sleep(300 * time.Millisecond)

	linesMu.Lock()
	stats := parseTableStats(lines)
	linesMu.Unlock()

	if len(stats) == 0 {
		if waitErr != nil {
			return nil, fmt.Errorf("对比 %s 失败: %v", plain, waitErr)
		}
		return nil, fmt.Errorf("未获取到 %s 的对比结果，请查看日志", plain)
	}

	stat := stats[0]
	if err := s.replaceTableSQL(runCfg.OutDir, cfg.OutDir, stat.Table); err != nil {
		return nil, err
	}
	// keep the saved result in sync, the window shows it again after a restart.
	s.updateLastRun(&stat)

	return &stat, nil
}

// replaceTableSQL copies the sql files of one table from the temporary directory
// into the output directory, the stale file is removed when the table has no sql
// of this kind any more.
func (s *ConfigService) replaceTableSQL(tmpOutDir, outDir, tableName string) error {
	dir := s.sqlDir(outDir)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建输出目录失败: %v", err)
	}

	base := sqlFileBase(tableName)
	for _, dmlType := range []string{"insert", "update", "delete"} {
		src := filepath.Join(tmpOutDir, base+"_"+dmlType+".sql")
		dst := filepath.Join(dir, base+"_"+dmlType+".sql")

		if _, err := os.Stat(src); err != nil {
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("删除旧 SQL 失败: %v", err)
			}
			continue
		}
		if err := copyFile(src, dst); err != nil {
			return err
		}

		// 从旧 SQL 导出的 ID 文件已经过期，删掉后由用户重新导出
		if err := os.Remove(filepath.Join(dir, base+"_"+dmlType+"_ids.sql")); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除旧的 ID 文件失败: %v", err)
		}
	}

	return nil
}

// Stop stops the running compare task. The run is recorded as stopped instead of
// interrupted, so the next click starts a new compare instead of continuing this one.
func (s *ConfigService) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cancel != nil {
		s.stopped = true
		s.cancel()
	}
}

// IsRunning returns true if a compare task is running.
func (s *ConfigService) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.cancel != nil
}

// BuildCLI compiles the diff inspector.
func (s *ConfigService) BuildCLI() (*AppInfo, error) {
	if _, err := s.buildCLI(); err != nil {
		return nil, err
	}

	info := s.Info()

	return &info, nil
}

// LoadSQL re-reads the generated sql files.
func (s *ConfigService) LoadSQL(outDir string) SQLFiles {
	if outDir == "" {
		outDir = "sql"
	}

	return s.readSQLFiles(outDir)
}

// OpenOutDir opens the sql output directory in the file manager.
func (s *ConfigService) OpenOutDir(outDir string) {
	dir := s.absPath(outDir)
	if dir == "" {
		return
	}

	_ = exec.Command("xdg-open", dir).Start()
}

// loadConfigFile loads the config from the config file.
func (s *ConfigService) loadConfigFile() (*DiffConfig, error) {
	content, err := os.ReadFile(s.cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultConfig(), nil
		}
		return nil, fmt.Errorf("读取配置文件失败: %v", err)
	}

	cfg := &DiffConfig{}
	if err := json.Unmarshal(content, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %v", err)
	}
	if cfg.OutDir == "" {
		cfg.OutDir = "sql"
	}
	if cfg.IncludeTable == nil {
		cfg.IncludeTable = []string{}
	}
	if cfg.IgnoreColumns == nil {
		cfg.IgnoreColumns = []string{}
	}
	applyConfigDefaults(cfg, content)

	return cfg, nil
}

// applyConfigDefaults fills the advanced options which are absent in the config file,
// a config file written by an older version doesn't contain them.
func applyConfigDefaults(cfg *DiffConfig, content []byte) {
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = defaultChunkSize
	}
	if cfg.CheckThreadCount <= 0 {
		cfg.CheckThreadCount = defaultCheckThreadCount
	}

	keys := make(map[string]json.RawMessage)
	if err := json.Unmarshal(content, &keys); err != nil {
		return
	}
	// the checksum is off by default, its BIT_XOR aggregate cancels duplicated rows.
	if _, ok := keys["use-checksum"]; !ok {
		cfg.UseChecksum = false
	}
	if _, ok := keys["use-checkpoint"]; !ok {
		cfg.UseCheckpoint = true
	}
}

// saveConfigFile writes the config into the config file.
func (s *ConfigService) saveConfigFile(cfg DiffConfig) error {
	return writeConfigFile(s.cfgPath, cfg)
}

// writeConfigFile validates the config and writes it into the path, the path can
// be a temporary config file of the single table compare.
func writeConfigFile(path string, cfg DiffConfig) error {
	if err := validateConfig(cfg); err != nil {
		return err
	}

	if cfg.IncludeTable == nil {
		cfg.IncludeTable = []string{}
	}
	if cfg.IgnoreColumns == nil {
		cfg.IgnoreColumns = []string{}
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = defaultChunkSize
	}
	if cfg.CheckThreadCount <= 0 {
		cfg.CheckThreadCount = defaultCheckThreadCount
	}

	content, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %v", err)
	}

	if err := os.WriteFile(path, append(content, '\n'), 0644); err != nil {
		return fmt.Errorf("写入配置文件失败: %v", err)
	}

	return nil
}

// buildCLI compiles the diff inspector with the linker flag which the old tidb dependency needs.
func (s *ConfigService) buildCLI() (string, error) {
	if s.sourceRoot == "" {
		return "", fmt.Errorf("找不到对比程序源码目录（sync_diff_inspector/），请把 %s 放到 %s", cliBinaryName, filepath.Dir(s.binPath))
	}
	if err := os.MkdirAll(filepath.Dir(s.binPath), 0755); err != nil {
		return "", fmt.Errorf("创建输出目录失败: %v", err)
	}

	pr, pw := io.Pipe()
	args := []string{"build"}
	// Go 1.23+ 的链接器才支持 -checklinkname，旧版本加上会报 "flag provided but not defined"
	if goSupportsChecklinkname(s.sourceRoot) {
		args = append(args, "-ldflags=-checklinkname=0")
	}
	args = append(args, "-o", s.binPath, "./sync_diff_inspector/")
	cmd := exec.Command("go", args...)
	cmd.Dir = s.sourceRoot
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		return "", fmt.Errorf("启动编译失败: %v", err)
	}

	go s.scanLines(pr, "build", s.emitLog)

	if err := cmd.Wait(); err != nil {
		_ = pw.Close()
		return "", fmt.Errorf("编译对比程序失败: %v", err)
	}
	_ = pw.Close()

	return s.binPath, nil
}

// goSupportsChecklinkname reports whether the local Go linker accepts -checklinkname (Go 1.23+).
// The old tidb dependency needs the linkname check disabled on those versions, while older
// toolchains reject the flag outright.
func goSupportsChecklinkname(dir string) bool {
	cmd := exec.Command("go", "env", "GOVERSION")
	// 在同一个模块目录下探测，保证与后续 go build 使用的工具链一致
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	ver := strings.TrimPrefix(strings.TrimSpace(string(out)), "go")
	parts := strings.SplitN(ver, ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	if major > 1 {
		return true
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return minor >= 23
}

// scanLines reads the output line by line and sends it to the frontend.
func (s *ConfigService) scanLines(r io.Reader, source string, appendLine func(source, line string)) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		appendLine(source, line)
	}
}

// tailLogFile follows the log file and sends the new lines to the frontend.
func (s *ConfigService) tailLogFile(ctx context.Context, path string, appendLine func(source, line string)) {
	var offset int64
	if file, err := os.Open(path); err == nil {
		if stat, err := file.Stat(); err == nil {
			offset = stat.Size()
		}
		_ = file.Close()
	}

	pending := ""
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.readNewLines(path, &offset, &pending, appendLine)
			return
		case <-ticker.C:
			s.readNewLines(path, &offset, &pending, appendLine)
		}
	}
}

// readNewLines reads the new content of the log file since the last offset.
func (s *ConfigService) readNewLines(path string, offset *int64, pending *string, appendLine func(source, line string)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return
	}

	if stat.Size() < *offset {
		// the log file is rotated
		*offset = 0
		*pending = ""
	}
	if stat.Size() == *offset {
		return
	}

	chunk := make([]byte, stat.Size()-*offset)
	n, err := file.ReadAt(chunk, *offset)
	if n <= 0 || err != nil {
		return
	}
	*offset += int64(n)

	lines := strings.Split(*pending+string(chunk[:n]), "\n")
	*pending = lines[len(lines)-1]
	for _, line := range lines[:len(lines)-1] {
		line = strings.TrimRight(line, "\r")
		if line != "" {
			appendLine("log", line)
		}
	}
}

// readSQLFiles reads the generated sql files.
func (s *ConfigService) readSQLFiles(outDir string) SQLFiles {
	dir := s.sqlDir(outDir)

	return SQLFiles{OutDir: dir, Tables: readTableSQLFiles(dir)}
}

// readTableSQLFiles reads the sql files of every table, the files are named as
// `<table>_<dmlType>.sql` and they are grouped by table.
func readTableSQLFiles(dir string) []TableSQL {
	tables := make(map[string]*TableSQL)
	for _, dmlType := range []string{"insert", "update", "delete"} {
		names, err := filepath.Glob(filepath.Join(dir, "*_"+dmlType+".sql"))
		if err != nil {
			continue
		}
		sort.Strings(names)

		for _, name := range names {
			table := strings.TrimSuffix(filepath.Base(name), "_"+dmlType+".sql")
			entry, ok := tables[table]
			if !ok {
				entry = &TableSQL{Table: table}
				tables[table] = entry
			}

			switch dmlType {
			case "insert":
				entry.Insert = readSQLPreview(name)
			case "update":
				entry.Update = readSQLPreview(name)
			case "delete":
				entry.Delete = readSQLPreview(name)
			}
		}
	}

	result := make([]TableSQL, 0, len(tables))
	for _, entry := range tables {
		if entry.Insert.Lines == 0 && entry.Update.Lines == 0 && entry.Delete.Lines == 0 {
			continue
		}
		result = append(result, *entry)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Table < result[j].Table })

	return result
}

// readSQLPreview reads the first sqlPreviewLines lines of the sql file and counts
// all the lines, so a huge sql file won't be loaded into the memory at once.
func readSQLPreview(path string) SQLPreview {
	file, err := os.Open(path)
	if err != nil {
		return SQLPreview{}
	}
	defer file.Close()

	preview := SQLPreview{}
	var builder strings.Builder
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		preview.Lines++
		if preview.Lines <= sqlPreviewLines {
			builder.WriteString(line)
			builder.WriteString("\n")
		}
	}

	preview.Content = builder.String()
	preview.Truncated = preview.Lines > sqlPreviewLines

	return preview
}

// progressLogPath returns the file which keeps the progress lines, the diff inspector
// writes them apart from the table results: log/ndsdiff.log -> log/ndsdiff.progress.log
func progressLogPath(logFile string) string {
	if logFile == "" {
		return ""
	}

	ext := filepath.Ext(logFile)

	return strings.TrimSuffix(logFile, ext) + ".progress" + ext
}

// absPath returns the absolute path based on the project root.
func (s *ConfigService) absPath(path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(s.root, path)
}

// sqlDir returns the absolute directory of the generated sql files.
func (s *ConfigService) sqlDir(outDir string) string {
	if outDir == "" {
		outDir = "sql"
	}

	return s.absPath(outDir)
}

// plainTableName returns the plain table name of `db`.`table`.
func plainTableName(name string) string {
	plain := strings.ReplaceAll(strings.TrimSpace(name), "`", "")
	if index := strings.LastIndex(plain, "."); index >= 0 {
		plain = plain[index+1:]
	}

	return strings.TrimSpace(plain)
}

// tableIncludeName returns the table name of an includeTable entry without the `,123`
// primary key limit.
func tableIncludeName(entry string) string {
	text := strings.TrimSpace(entry)
	index := strings.LastIndex(text, ",")
	if index < 0 {
		return text
	}
	if !isIntegerLimit(strings.TrimSpace(text[index+1:])) {
		return text
	}

	return strings.TrimSpace(text[:index])
}

// isIntegerLimit reports whether the text is the integer limit of an includeTable entry.
func isIntegerLimit(text string) bool {
	if text == "" {
		return false
	}
	if text[0] == '-' {
		text = text[1:]
	}
	if text == "" {
		return false
	}

	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}

	return true
}

// includeTableFor returns the entry of includeTable which matches the table. The `,123`
// limit of the entry is kept, so comparing one table alone checks the same rows as the
// whole run.
func includeTableFor(entries []string, table string) string {
	target := normalizeTableKey(table)
	for _, entry := range entries {
		name := tableIncludeName(entry)
		if normalizeTableKey(name) == target || normalizeTableKey(plainTableName(name)) == target {
			return entry
		}
	}

	return table
}

// normalizeTableKey returns the comparable form of a table name, the saved result may
// hold `db`.`table` while the log prints the same name in another case.
func normalizeTableKey(name string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), "`", ""))
}

// sqlFileBase returns the file name base of the sql files of one table, it is the
// qualified table name without the backticks.
func sqlFileBase(name string) string {
	return strings.ReplaceAll(strings.TrimSpace(name), "`", "")
}

// copyFile replaces the destination file with the content of the source file.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("读取 %s 失败: %v", filepath.Base(src), err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("写入 %s 失败: %v", filepath.Base(dst), err)
	}

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("写入 %s 失败: %v", filepath.Base(dst), err)
	}

	return out.Close()
}

// parseTableStats parses the table statistics from the log lines. The status and the
// reason are appended after the cost, so an older log line without them still parses.
func parseTableStats(lines []string) []TableStat {
	stats := make([]TableStat, 0, 4)
	for _, line := range lines {
		matches := tableStatRegexp.FindStringSubmatch(line)
		if len(matches) != 6 {
			continue
		}

		insert, _ := strconv.Atoi(matches[2])
		update, _ := strconv.Atoi(matches[3])
		deleteNum, _ := strconv.Atoi(matches[4])
		stat := TableStat{
			Table:  matches[1],
			Insert: insert,
			Update: update,
			Delete: deleteNum,
			Cost:   matches[5],
		}
		stat.Status, stat.Reason = parseStatStatus(line, matches[0])
		stats = append(stats, stat)
	}

	return stats
}

// parseStatStatus reads the ` 状态 ok 原因 ...` part which the diff inspector writes
// after the numbers of a table.
func parseStatStatus(line, matched string) (status, reason string) {
	index := strings.Index(line, matched)
	if index < 0 {
		return "", ""
	}

	tail := line[index+len(matched):]
	// the log line is a quoted string of the logger, the tail ends with `"]`
	tail = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(tail), `"]`), `"`))
	if !strings.HasPrefix(tail, statStatusMark) {
		return "", ""
	}

	rest := strings.TrimSpace(strings.TrimPrefix(tail, statStatusMark))
	pos := strings.Index(rest, statReasonMark)
	if pos < 0 {
		return rest, ""
	}

	return strings.TrimSpace(rest[:pos]), strings.ReplaceAll(strings.TrimSpace(rest[pos+len(statReasonMark):]), `\"`, `"`)
}

// formatCost formats the duration as xxhxxmxxs.
func formatCost(d time.Duration) string {
	if d < 0 {
		d = 0
	}

	return fmt.Sprintf("%dh%dm%ds", int64(d.Hours()), int64(d.Minutes())%60, int64(d.Seconds())%60)
}

// validateConfig checks the config before it is saved.
func validateConfig(cfg DiffConfig) error {
	for name, db := range map[string]DBConfig{"source": cfg.Source, "target": cfg.Target} {
		if db.Host == "" || db.Port == 0 || db.Database == "" {
			return fmt.Errorf("%s 数据库的 host、port、database 不能为空", name)
		}
	}
	if len(cfg.IncludeTable) == 0 {
		return fmt.Errorf("includeTable 不能为空")
	}
	for _, table := range cfg.IncludeTable {
		if strings.TrimSpace(table) == "" {
			return fmt.Errorf("includeTable 中存在空表名")
		}
	}

	return nil
}

// defaultConfig returns the default config when the config file doesn't exist.
func defaultConfig() *DiffConfig {
	return &DiffConfig{
		OutDir:           "sql",
		LogFile:          "log/ndsdiff.log",
		Source:           DBConfig{Host: "127.0.0.1", Port: 3306, User: "root"},
		Target:           DBConfig{Host: "127.0.0.1", Port: 3306, User: "root"},
		IncludeTable:     []string{},
		Scripts:          Scripts{Insert: true, Update: true, Delete: true},
		ChunkSize:        defaultChunkSize,
		CheckThreadCount: defaultCheckThreadCount,
		UseChecksum:      false,
		// the default account is read only, the checkpoint needs existing tables and
		// write privilege on them, so it is off unless the user turns it on.
		UseCheckpoint: false,
	}
}

// readFile returns the content of the file, empty string is returned if read failed.
func readFile(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	return string(content)
}

// findWorkDir returns the directory where the application was started, an empty
// string is returned when it can not be resolved.
func findWorkDir() string {
	if wd, err := os.Getwd(); err == nil {
		return wd
	}

	return ""
}

// findExecDir returns the directory which contains the executable, diff.json and
// the generated sql and log files live next to it.
func findExecDir() string {
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}

		return filepath.Dir(exe)
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}

	return "."
}

// findProjectRoot finds the directory which contains the diff inspector source code,
// an empty string is returned when it is not found.
func findProjectRoot() string {
	candidates := make([]string, 0, 2)
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, wd)
	}

	for _, candidate := range candidates {
		dir := candidate
		for i := 0; i < 6; i++ {
			if isProjectRoot(dir) {
				return dir
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}

	return ""
}

// isProjectRoot returns true if the directory is the root of the diff inspector project.
func isProjectRoot(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "sync_diff_inspector", "main.go")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, configFileName)); err != nil {
		return false
	}

	return true
}

// asExitError converts the error to *exec.ExitError.
func asExitError(err error, target **exec.ExitError) bool {
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	*target = exitErr

	return true
}
