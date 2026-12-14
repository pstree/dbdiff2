// Copyright 2018 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package diff

import (
	"container/heap"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pingcap/errors"
	"github.com/pingcap/log"
	"github.com/pingcap/parser/model"
	"github.com/pingcap/tidb-tools/pkg/dbutil"
	"github.com/pingcap/tidb-tools/pkg/utils"
	"go.uber.org/zap"
)

// TableInstance record a table instance
type TableInstance struct {
	Conn       *sql.DB `json:"-"`
	Schema     string  `json:"schema"`
	Table      string  `json:"table"`
	InstanceID string  `json:"instance-id"`
	info       *model.TableInfo
	SQLMode    string `json:"sql-mode"`
}

// DMLType is the type of the sql which is used to fix the different data.
type DMLType string

const (
	// InsertSQL means the target database lacks some rows, the sql should insert them.
	InsertSQL DMLType = "insert"
	// UpdateSQL means the row exists in both databases but the data is different.
	UpdateSQL DMLType = "update"
	// DeleteSQL means the target database has some extra rows, the sql should delete them.
	DeleteSQL DMLType = "delete"
)

// fixSQL saves one sql and it's type.
type fixSQL struct {
	Type DMLType
	SQL  string
}

// TableDiff saves config for diff table
type TableDiff struct {
	// source tables
	SourceTables []*TableInstance `json:"source-tables"`
	// target table
	TargetTable *TableInstance `json:"target-table"`

	// columns be ignored
	IgnoreColumns []string `json:"-"`

	// field should be the primary key, unique key or field with index
	Fields string `json:"fields"`

	// select range, for example: "age > 10 AND age < 20"
	Range string `json:"range"`

	// for example, the whole data is [1...100]
	// we can split these data to [1...10], [11...20], ..., [91...100]
	// the [1...10] is a chunk, and it's chunk size is 10
	// size of the split chunk
	ChunkSize int `json:"chunk-size"`

	// sampling check percent, for example 10 means only check 10% data
	Sample int `json:"sample"`

	// how many goroutines are created to check data
	CheckThreadCount int `json:"-"`

	// set false if want to comapre the data directly
	UseChecksum bool `json:"-"`

	// set true if just want compare data by checksum, will skip select data when checksum is not equal
	OnlyUseChecksum bool `json:"-"`

	// collation config in mysql/tidb, should corresponding to charset.
	Collation string `json:"collation"`

	// ignore check table's struct
	IgnoreStructCheck bool `json:"-"`

	// ignore check table's data
	IgnoreDataCheck bool `json:"-"`

	// set true will continue check from the latest checkpoint
	UseCheckpoint bool `json:"-"`

	// get tidb statistics information from which table instance. if is nil, will split chunk by random.
	TiDBStatsSource *TableInstance `json:"tidb-stats-source"`

	sqlCh chan fixSQL

	wg sync.WaitGroup

	configHash string

	CpDB *sql.DB `json:"-"`

	// 1 means true, 0 means false
	checkpointLoaded int32

	// checkpointOff is set when the checkpoint must not be touched, either because it is
	// disabled by the config or because the account can't create the checkpoint tables.
	// The compare then runs without checkpoint and writes nothing to the database.
	checkpointOff bool

	// create after all chunks is splited, or load from checkpoint
	summaryInfo *tableSummaryInfo

	// ignoreColumnSet is the set of the columns which are skipped when comparing rows,
	// the columns are still selected so the insert sql can contain all the columns
	ignoreColumnSet map[string]struct{} `json:"-"`

	// compareColumns are the columns which the target table and every source table have
	// in common, in the target's order. The rows are read and compared by these columns
	// only, so a column which only one side has doesn't abort the compare of the whole
	// table: the table is compared by the rest of the columns and reported as failed by
	// the struct check.
	compareColumns []*model.ColumnInfo `json:"-"`

	// orderKeyCols are the columns which sort and match the rows, they always belong to
	// compareColumns so the order by and the where clause can run on both sides.
	orderKeyCols []*model.ColumnInfo `json:"-"`

	// structReason is the reason why the struct check failed, it is empty when the
	// struct of the tables is equal.
	structReason string `json:"-"`

	// chunkErrs keeps the errors of the chunks which failed, such a chunk writes no fix
	// sql, so the table has to be reported as failed instead of 0 rows of difference.
	chunkErrMu sync.Mutex
	chunkErrs  []string

	// progressMu protects the fields below, they are only used by the progress log
	progressMu       sync.Mutex
	tableBegin       time.Time
	checkedRows      int64
	lastProgressTime time.Time
}

func (t *TableDiff) setConfigHash() error {
	jsonBytes, err := json.Marshal(t)
	if err != nil {
		return errors.Trace(err)
	}

	t.configHash = fmt.Sprintf("%x", md5.Sum(jsonBytes))
	log.Debug("sync-diff-inspector config", zap.ByteString("config", jsonBytes), zap.String("hash", t.configHash))

	return nil
}

// sqlChannelSize is the buffer of the sql channel, a buffered channel keeps the
// compare goroutines from being blocked by the sql writer.
const sqlChannelSize = 1024

// Equal tests whether two database have same data and schema.
func (t *TableDiff) Equal(ctx context.Context, writeFixSQL func(dmlType DMLType, sql string) error) (bool, bool, error) {
	t.adjustConfig()
	t.sqlCh = make(chan fixSQL, sqlChannelSize)

	err := t.getTableInfo(ctx)
	if err != nil {
		return false, false, errors.Trace(err)
	}

	structEqual := true
	dataEqual := true

	if !t.IgnoreStructCheck {
		structEqual, err = t.CheckTableStruct(ctx)
		if err != nil {
			return false, false, errors.Trace(err)
		}

		// a different struct is reported as failed but doesn't stop the compare any more:
		// the data is still compared by the columns which both sides have, otherwise all
		// the differences of such a table are silently lost.
	}

	if !t.IgnoreDataCheck {
		stopWriteSqlsCh := t.WriteSqls(ctx, writeFixSQL)
		stopUpdateSummaryCh := t.UpdateSummaryInfo(ctx)

		dataEqual, err = t.CheckTableData(ctx)
		if err != nil {
			return false, false, errors.Trace(err)
		}

		select {
		case <-ctx.Done():
		case stopWriteSqlsCh <- true:
		}

		select {
		case <-ctx.Done():
		case stopUpdateSummaryCh <- true:
		}
	}

	t.wg.Wait()
	return structEqual, dataEqual, nil
}

// CheckTableStruct checks table's struct
func (t *TableDiff) CheckTableStruct(ctx context.Context) (bool, error) {
	for _, sourceTable := range t.SourceTables {
		eq, msg := dbutil.EqualTableInfo(sourceTable.info, t.TargetTable.info)
		if !eq {
			log.Warn("table struct is not equal", zap.String("reason", msg))
			t.structReason = msg
			return false, nil
		}
	}

	return true, nil
}

// StructCheckReason returns the reason why the struct check failed, it is empty when the
// struct of the tables is equal.
func (t *TableDiff) StructCheckReason() string {
	return t.structReason
}

// ChunkErrors returns the errors of the chunks which failed to be compared, a table with
// such a chunk is not compared completely and must be reported as failed.
func (t *TableDiff) ChunkErrors() []string {
	t.chunkErrMu.Lock()
	defer t.chunkErrMu.Unlock()

	return append([]string(nil), t.chunkErrs...)
}

// recordChunkError keeps the error of a chunk, the chunk writes no fix sql, so the table
// has to be reported as failed instead of 0 rows of difference.
func (t *TableDiff) recordChunkError(chunk *ChunkRange, err error) {
	t.chunkErrMu.Lock()
	defer t.chunkErrMu.Unlock()

	t.chunkErrs = append(t.chunkErrs, fmt.Sprintf("chunk %d: %v", chunk.ID, err))
}

// 检查校验数据相同配置
func (t *TableDiff) adjustConfig() {
	if t.ChunkSize <= 0 {
		log.Debug("chunk size is less than 0, will use default value 1000", zap.Int("chunk size", t.ChunkSize))
		t.ChunkSize = 1000
	}

	if t.ChunkSize < 1000 || t.ChunkSize > 10000 {
		log.Debug("chunk size is recommend in range [1000, 10000]", zap.Int("chunk size", t.ChunkSize))
	}

	if len(t.Range) == 0 {
		t.Range = "TRUE"
	}
	if t.Sample <= 0 {
		t.Sample = 100
	}

	if t.CheckThreadCount <= 0 {
		t.CheckThreadCount = 4
	}
}

func (t *TableDiff) getTableInfo(ctx context.Context) error {
	tableInfo, err := dbutil.GetTableInfo(ctx, t.TargetTable.Conn, t.TargetTable.Schema, t.TargetTable.Table, t.TargetTable.SQLMode)
	if err != nil {
		return errors.Trace(err)
	}
	t.TargetTable.info = tableInfo

	for _, sourceTable := range t.SourceTables {
		tableInfo, err := dbutil.GetTableInfo(ctx, sourceTable.Conn, sourceTable.Schema, sourceTable.Table, sourceTable.SQLMode)
		if err != nil {
			return errors.Trace(err)
		}
		sourceTable.info = tableInfo
	}

	t.buildIgnoreColumnSet()
	t.buildCompareColumns()

	return nil
}

// buildCompareColumns keeps the columns which the target table and every source table
// have in common, in the target's order. A column which only one side has is dropped
// from the compare instead of failing the whole table.
func (t *TableDiff) buildCompareColumns() {
	common := make(map[string]struct{}, len(t.TargetTable.info.Columns))
	for _, col := range t.TargetTable.info.Columns {
		common[col.Name.O] = struct{}{}
	}

	for _, sourceTable := range t.SourceTables {
		for name := range common {
			if dbutil.FindColumnByName(sourceTable.info.Columns, name) == nil {
				delete(common, name)
			}
		}
	}

	columns := make([]*model.ColumnInfo, 0, len(common))
	for _, col := range t.TargetTable.info.Columns {
		if _, ok := common[col.Name.O]; ok {
			columns = append(columns, col)
		}
	}
	t.compareColumns = columns

	// the order key comes from the primary/unique key of the target, the same rule as
	// dbutil.SelectUniqueOrderKey uses; when one of its columns is not compared the whole
	// set of compared columns is used instead.
	_, keyCols := dbutil.SelectUniqueOrderKey(t.TargetTable.info)
	for _, keyCol := range keyCols {
		if _, ok := common[keyCol.Name.O]; !ok {
			keyCols = columns
			break
		}
	}
	t.orderKeyCols = keyCols
}

// hasCompareColumn reports whether the column takes part in the compare.
func (t *TableDiff) hasCompareColumn(name string) bool {
	for _, col := range t.compareColumns {
		if col.Name.O == name {
			return true
		}
	}

	return false
}

// splitFields returns the columns which split the table into chunks. They have to exist
// in the target and in every source table, otherwise the where clause of the chunk can't
// be run on the source, so the first column of the order key is used when the config
// doesn't specify the fields.
func (t *TableDiff) splitFields() string {
	if len(t.Fields) != 0 {
		fields := make([]string, 0, len(t.compareColumns))
		for _, field := range strings.Split(t.Fields, ",") {
			name := strings.TrimSpace(field)
			if name == "" || !t.hasCompareColumn(name) {
				continue
			}
			fields = append(fields, name)
		}
		if len(fields) != 0 {
			return strings.Join(fields, ",")
		}
	}

	if len(t.orderKeyCols) == 0 {
		return ""
	}

	return t.orderKeyCols[0].Name.O
}

// buildIgnoreColumnSet builds the set of the columns which are ignored when comparing
// the rows. The columns are kept in the table info so the generated insert sql can
// contain all the columns of the table.
func (t *TableDiff) buildIgnoreColumnSet() {
	if len(t.IgnoreColumns) == 0 {
		t.ignoreColumnSet = nil
		return
	}

	set := make(map[string]struct{}, len(t.IgnoreColumns))
	for _, column := range t.IgnoreColumns {
		set[column] = struct{}{}
	}
	t.ignoreColumnSet = set
}

func (t *TableDiff) isIgnoredColumn(column string) bool {
	if len(t.ignoreColumnSet) == 0 {
		return false
	}

	_, ok := t.ignoreColumnSet[column]
	return ok
}

// CheckTableData checks table's data
func (t *TableDiff) CheckTableData(ctx context.Context) (equal bool, err error) {
	if len(t.compareColumns) == 0 {
		return false, errors.Errorf("%s has no column in common with the source tables, the data can't be compared",
			dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table))
	}

	table := t.TargetTable

	useTiDB := false
	if t.TiDBStatsSource != nil {
		table = t.TiDBStatsSource
		useTiDB = true
	}

	fromCheckpoint := true
	chunks, err := t.LoadCheckpoint(ctx)
	if err != nil {
		return false, errors.Trace(err)
	}

	if len(chunks) == 0 {
		log.Debug("don't have checkpoint info, or the last check success, or config changed, will split chunks")

		fromCheckpoint = false
		// a nil checkpoint db tells SplitChunks not to save the chunks, they can't be
		// resumed when the checkpoint tables are unusable.
		cpDB := t.CpDB
		if t.checkpointOff {
			cpDB = nil
		}
		chunks, err = SplitChunks(ctx, table, t.splitFields(), t.Range, t.ChunkSize, t.Collation, useTiDB, cpDB)
		if err != nil {
			return false, errors.Trace(err)
		}
	}

	if len(chunks) == 0 {
		log.Debug("get 0 chunks, table is not checked", zap.String("table", dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table)))
		return true, nil
	}

	t.summaryInfo = newTableSummaryInfo(int64(len(chunks)))
	t.startProgress(len(chunks))

	checkResultCh := make(chan bool, t.CheckThreadCount)
	defer close(checkResultCh)

	checkWorkerCh := make([]chan *ChunkRange, 0, t.CheckThreadCount)
	for i := 0; i < t.CheckThreadCount; i++ {
		checkWorkerCh = append(checkWorkerCh, make(chan *ChunkRange, 10))
		go t.checkChunksDataEqual(ctx, t.Sample < 100 && !fromCheckpoint, checkWorkerCh[i], checkResultCh)
	}

	go func() {
		defer func() {
			for _, ch := range checkWorkerCh {
				close(ch)
			}
		}()

		for _, chunk := range chunks {
			select {
			case checkWorkerCh[chunk.ID%t.CheckThreadCount] <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()

	checkedNum := 0
	equal = true

CheckResult:
	for {
		select {
		case eq := <-checkResultCh:
			checkedNum++
			if !eq {
				equal = false
			}
			if len(chunks) == checkedNum {
				break CheckResult
			}
		case <-ctx.Done():
			return equal, nil
		}
	}
	return equal, nil
}

// LoadCheckpoint do some prepare work before check data, like adjust config and create checkpoint table
func (t *TableDiff) LoadCheckpoint(ctx context.Context) ([]*ChunkRange, error) {
	ctx1, cancel1 := context.WithTimeout(ctx, 5*dbutil.DefaultTimeout)
	defer cancel1()

	err := t.setConfigHash()
	if err != nil {
		return nil, errors.Trace(err)
	}

	// a disabled checkpoint means nothing is created or updated at all, so a read only
	// account can compare data without any write privilege.
	if !t.UseCheckpoint {
		t.checkpointOff = true
		return nil, nil
	}

	if t.UseCheckpoint {
		useCheckpoint, err := loadFromCheckPoint(ctx1, t.CpDB, t.TargetTable.Schema, t.TargetTable.Table, t.configHash)
		if err != nil {
			return nil, errors.Trace(err)
		}

		if useCheckpoint {
			log.Debug("use checkpoint to load chunks")
			chunks, err := loadChunks(ctx1, t.CpDB, t.TargetTable.InstanceID, t.TargetTable.Schema, t.TargetTable.Table)
			if err != nil {
				log.Error("load chunks info", zap.Error(err))
				return nil, errors.Trace(err)
			}

			atomic.StoreInt32(&t.checkpointLoaded, 1)
			return chunks, nil
		}
	}

	// clean old checkpoint infomation, and initial table summary
	err = cleanCheckpoint(ctx1, t.CpDB, t.TargetTable.Schema, t.TargetTable.Table)
	if err != nil {
		return nil, errors.Trace(err)
	}

	err = initTableSummary(ctx1, t.CpDB, t.TargetTable.Schema, t.TargetTable.Table, t.configHash)
	if err != nil {
		return nil, errors.Trace(err)
	}

	atomic.StoreInt32(&t.checkpointLoaded, 1)
	return nil, nil
}

func (t *TableDiff) getSourceTableChecksum(ctx context.Context, chunk *ChunkRange) (int64, error) {
	var checksum int64

	for _, sourceTable := range t.SourceTables {
		checksumTmp, err := dbutil.GetCRC32Checksum(ctx, sourceTable.Conn, sourceTable.Schema, sourceTable.Table, t.TargetTable.info, chunk.Where, utils.StringsToInterfaces(chunk.Args))
		if err != nil {
			return -1, errors.Trace(err)
		}

		checksum ^= checksumTmp
	}
	return checksum, nil
}

func (t *TableDiff) checkChunksDataEqual(ctx context.Context, filterByRand bool, chunks chan *ChunkRange, resultCh chan bool) {
	for {
		select {
		case chunk, ok := <-chunks:
			if !ok {
				return
			}
			if chunk.State == successState || chunk.State == ignoreState {
				resultCh <- true
				t.logProgress()
				continue
			}
			eq, err := t.checkChunkDataEqual(ctx, filterByRand, chunk)
			if err != nil {
				log.Error("check chunk data equal failed", zap.String("chunk", chunk.String()), zap.Error(err))
				t.recordChunkError(chunk, err)
				resultCh <- false
			} else {
				if !eq {
					log.Debug("check chunk data not equal", zap.String("chunk", chunk.String()))
				}
				resultCh <- eq
			}
			t.logProgress()
		case <-ctx.Done():
			return
		}
	}
}

// progressInterval is the min interval between two progress log lines.
const progressInterval = 500 * time.Millisecond

// formatDuration formats a duration as `0h0m1s`.
func formatDuration(d time.Duration) string {
	return fmt.Sprintf("%dh%dm%ds", int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60)
}

// progressLogger writes the progress lines of every table, they are kept in a file of
// their own so the table results of the main log file are not buried under them.
var progressLogger *zap.Logger

// SetProgressLogger sets the logger which keeps the progress lines, a nil logger makes
// the progress lines go to the main log.
func SetProgressLogger(lg *zap.Logger) {
	progressLogger = lg
}

// ProgressLogFileName returns the file which keeps the progress lines, it sits next to
// the main log file: log/ndsdiff.log -> log/ndsdiff.progress.log
func ProgressLogFileName(logFile string) string {
	ext := filepath.Ext(logFile)

	return strings.TrimSuffix(logFile, ext) + ".progress" + ext
}

// progressLog writes one progress line, the table results keep going to the main logger.
func progressLog(msg string) {
	if progressLogger == nil {
		log.Info(msg)
		return
	}

	progressLogger.Info(msg)
}

// startProgress resets the progress of the table and logs the begin line.
func (t *TableDiff) startProgress(totalChunks int) {
	t.progressMu.Lock()
	t.tableBegin = time.Now()
	t.checkedRows = 0
	t.lastProgressTime = time.Time{}
	t.progressMu.Unlock()

	progressLog(fmt.Sprintf("进度：%s 开始比对，共 %d 块",
		dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table), totalChunks))
}

// addCheckedRows accumulates the rows read from the target table.
func (t *TableDiff) addCheckedRows(rows int) {
	t.progressMu.Lock()
	t.checkedRows += int64(rows)
	t.progressMu.Unlock()
}

// logProgress logs the progress of the current table, the line is throttled and it is
// consumed by the GUI to show which table is being read and how many rows are done.
func (t *TableDiff) logProgress() {
	if t.summaryInfo == nil {
		return
	}

	now := time.Now()
	t.progressMu.Lock()
	if now.Sub(t.lastProgressTime) < progressInterval {
		t.progressMu.Unlock()
		return
	}
	t.lastProgressTime = now
	rows := t.checkedRows
	begin := t.tableBegin
	t.progressMu.Unlock()

	total, success, failed, ignore := t.summaryInfo.get()
	progressLog(fmt.Sprintf("进度：%s 已比对 %d/%d 块 共 %d 行 耗时 %s",
		dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table),
		success+failed+ignore, total, rows, formatDuration(time.Since(begin))))
}

func (t *TableDiff) checkChunkDataEqual(ctx context.Context, filterByRand bool, chunk *ChunkRange) (equal bool, err error) {
	update := func() {
		if t.checkpointOff {
			return
		}

		ctx1, cancel1 := context.WithTimeout(ctx, dbutil.DefaultTimeout)
		defer cancel1()

		err1 := saveChunk(ctx1, t.CpDB, chunk.ID, t.TargetTable.InstanceID, t.TargetTable.Schema, t.TargetTable.Table, "", chunk)
		if err1 != nil {
			log.Warn("update chunk info", zap.Error(err1))
		}
	}

	defer func() {
		if chunk.State == ignoreState {
			t.summaryInfo.addIgnoreNum()
		} else {
			if err != nil {
				chunk.State = errorState
				t.summaryInfo.addFailedNum()
			} else {
				if equal {
					chunk.State = successState
					t.summaryInfo.addSuccessNum()
				} else {
					chunk.State = failedState
					t.summaryInfo.addFailedNum()
				}
			}
		}
		update()
	}()

	if filterByRand {
		rand.Seed(time.Now().UnixNano())
		r := rand.Intn(100)
		if r > t.Sample {
			chunk.State = ignoreState
			return true, nil
		}
	}

	chunk.State = checkingState
	update()

	if t.UseChecksum {
		// first check the checksum is equal or not
		equal, err = t.compareChecksum(ctx, chunk)
		if err != nil {
			return false, errors.Trace(err)
		}
		if equal {
			return true, nil
		}
	}

	if t.UseChecksum && t.OnlyUseChecksum {
		return false, nil
	}

	// if checksum is not equal or don't need compare checksum, compare the data
	log.Debug("select data and then check data", zap.String("table", dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table)), zap.String("where", chunk.Where), zap.Reflect("args", chunk.Args))

	equal, err = t.compareRows(ctx, chunk)
	if err != nil {
		return false, errors.Trace(err)
	}

	return equal, nil
}

func (t *TableDiff) compareChecksum(ctx context.Context, chunk *ChunkRange) (bool, error) {
	// first check the checksum is equal or not
	getSourceChecksumTime := time.Now()
	sourceChecksum, err := t.getSourceTableChecksum(ctx, chunk)
	if err != nil {
		return false, errors.Trace(err)
	}
	getSourceChecksumDuration := time.Since(getSourceChecksumTime)

	getTargetChecksumTime := time.Now()
	targetChecksum, err := dbutil.GetCRC32Checksum(ctx, t.TargetTable.Conn, t.TargetTable.Schema, t.TargetTable.Table, t.TargetTable.info, chunk.Where, utils.StringsToInterfaces(chunk.Args))
	if err != nil {
		return false, errors.Trace(err)
	}
	getTargetChecksumDuration := time.Since(getTargetChecksumTime)

	if sourceChecksum == targetChecksum {
		log.Debug("checksum is equal", zap.String("table", dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table)), zap.String("where", dbutil.ReplacePlaceholder(chunk.Where, chunk.Args)), zap.Int64("checksum", sourceChecksum), zap.Duration("get source checksum cost", getSourceChecksumDuration), zap.Duration("get target checksum cost", getTargetChecksumDuration))
		return true, nil
	}

	log.Debug("checksum is not equal", zap.String("table", dbutil.TableName(t.TargetTable.Schema, t.TargetTable.Table)), zap.String("where", dbutil.ReplacePlaceholder(chunk.Where, chunk.Args)), zap.Int64("source checksum", sourceChecksum), zap.Int64("target checksum", targetChecksum), zap.Duration("get source checksum cost", getSourceChecksumDuration), zap.Duration("get target checksum cost", getTargetChecksumDuration))

	return false, nil
}

func (t *TableDiff) compareRows(ctx context.Context, chunk *ChunkRange) (bool, error) {
	sourceRows := make(map[string][]map[string]*dbutil.ColumnData)
	args := utils.StringsToInterfaces(chunk.Args)

	orderKeyCols := t.orderKeyCols

	targetRows, err := getChunkRows(ctx, t.TargetTable.Conn, t.TargetTable.Schema, t.TargetTable.Table, t.compareColumns, orderKeyCols, chunk.Where, args, t.Collation)
	if err != nil {
		return false, errors.Trace(err)
	}
	t.addCheckedRows(len(targetRows))

	// judge rows have all order keys to avoid panic
	if len(targetRows) > 0 {
		if !rowContainsCols(targetRows[0], orderKeyCols) {
			return false, errors.Errorf("%s.%s.%s's data don't contain all keys %v", t.TargetTable.InstanceID, t.TargetTable.Schema, t.TargetTable.Table, orderKeyCols)
		}
	}

	for i, sourceTable := range t.SourceTables {
		rows, err := getChunkRows(ctx, sourceTable.Conn, sourceTable.Schema, sourceTable.Table, t.compareColumns, orderKeyCols, chunk.Where, args, t.Collation)
		if err != nil {
			return false, errors.Trace(err)
		}

		// judge rows have all order keys to avoid panic
		if len(rows) > 0 {
			if !rowContainsCols(rows[0], orderKeyCols) {
				return false, errors.Errorf("%s.%s.%s's data don't contain all keys %v", sourceTable.InstanceID, sourceTable.Schema, sourceTable.Table, orderKeyCols)
			}
		}

		sourceRows[fmt.Sprintf("source-%d", i)] = rows
	}

	var (
		equal     = true
		rowsData1 = make([]map[string]*dbutil.ColumnData, 0, 100)
		rowsData2 = make([]map[string]*dbutil.ColumnData, 0, 100)
	)

	rowDatas := &RowDatas{
		Rows:         make([]RowData, 0, len(sourceRows)),
		OrderKeyCols: orderKeyCols,
	}
	heap.Init(rowDatas)
	sourceMap := make(map[string]interface{})
	sourceOffset := make(map[string]int)
	for {
		for source, rows := range sourceRows {
			if _, ok := sourceMap[source]; ok {
				continue
			}
			if sourceOffset[source] == len(rows) {
				delete(sourceRows, source)
				continue
			}

			data := rows[sourceOffset[source]]
			heap.Push(rowDatas, RowData{
				Data:   data,
				Source: source,
			})
			sourceMap[source] = struct{}{}
			sourceOffset[source]++
		}

		if rowDatas.Len() == 0 {
			break
		}

		rowData := heap.Pop(rowDatas).(RowData)
		rowsData1 = append(rowsData1, rowData.Data)
		delete(sourceMap, rowData.Source)
	}

	rowsData2 = targetRows

	var index1, index2 int
	for {
		if index1 == len(rowsData1) {
			// all the rowsData2's data should be deleted
			for ; index2 < len(rowsData2); index2++ {
				t.sendFixSQL(DeleteSQL, generateDeleteDML(rowsData2[index2], t.TargetTable.info, orderKeyCols, t.ignoreColumnSet))
				equal = false
			}
			break
		}
		if index2 == len(rowsData2) {
			// rowsData2 lack some data, should insert them
			for ; index1 < len(rowsData1); index1++ {
				t.sendFixSQL(InsertSQL, generateDML("insert", rowsData1[index1], t.TargetTable.info))
				equal = false
			}
			break
		}
		eq, cmp, err := t.compareData(rowsData1[index1], rowsData2[index2], orderKeyCols)
		if err != nil {
			return false, errors.Trace(err)
		}
		if eq {
			index1++
			index2++
			continue
		}
		equal = false
		switch cmp {
		case 1:
			// delete
			t.sendFixSQL(DeleteSQL, generateDeleteDML(rowsData2[index2], t.TargetTable.info, orderKeyCols, t.ignoreColumnSet))
			index2++
		case -1:
			// insert
			t.sendFixSQL(InsertSQL, generateDML("insert", rowsData1[index1], t.TargetTable.info))
			index1++
		case 0:
			// update
			t.sendFixSQL(UpdateSQL, generateUpdateDML(rowsData1[index1], rowsData2[index2], t.TargetTable.info, orderKeyCols, t.ignoreColumnSet))
			index1++
			index2++
		}
	}

	return equal, nil
}

// sendFixSQL sends the sql to the writer if it is valid.
func (t *TableDiff) sendFixSQL(dmlType DMLType, sql string) {
	if sql == "" {
		return
	}

	log.Debug("["+string(dmlType)+"]", zap.String("sql", sql))
	t.wg.Add(1)
	t.sqlCh <- fixSQL{Type: dmlType, SQL: sql}
}

// WriteSqls write sqls to file
func (t *TableDiff) WriteSqls(ctx context.Context, writeFixSQL func(dmlType DMLType, sql string) error) chan bool {
	t.wg.Add(1)
	stopWriteCh := make(chan bool)

	go func() {
		defer t.wg.Done()

		stop := false
		for {
			select {
			case dml, ok := <-t.sqlCh:
				if !ok {
					return
				}

				err := writeFixSQL(dml.Type, dml.SQL)
				if err != nil {
					log.Error("write sql failed", zap.String("type", string(dml.Type)), zap.String("sql", dml.SQL), zap.Error(err))
				}
				t.wg.Done()
			case <-stopWriteCh:
				stop = true
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
				// the wait is cancelled as soon as a sql arrives, so a pending sql
				// is never delayed by the idle tick.
				if stop {
					return
				}
			}
		}
	}()

	return stopWriteCh
}

// UpdateSummaryInfo updaets summary infomation
func (t *TableDiff) UpdateSummaryInfo(ctx context.Context) chan bool {
	t.wg.Add(1)
	stopUpdateCh := make(chan bool)

	go func() {
		update := func() {
			if t.checkpointOff {
				return
			}

			ctx1, cancel1 := context.WithTimeout(ctx, dbutil.DefaultTimeout)
			defer cancel1()

			err := updateTableSummary(ctx1, t.CpDB, t.TargetTable.InstanceID, t.TargetTable.Schema, t.TargetTable.Table, t.summaryInfo)
			if err != nil {
				log.Warn("save table summary info failed", zap.String("schema", t.TargetTable.Schema), zap.String("table", t.TargetTable.Table), zap.Error(err))
			}
		}
		defer func() {
			update()
			t.wg.Done()
		}()

		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-stopUpdateCh:
				return
			case <-ticker.C:
				if atomic.LoadInt32(&t.checkpointLoaded) == 1 {
					update()
				}
			}
		}
	}()

	return stopUpdateCh
}

func generateDML(tp string, data map[string]*dbutil.ColumnData, table *model.TableInfo) (sql string) {
	switch tp {
	case "insert":
		colNames := make([]string, 0, len(table.Columns))
		values := make([]string, 0, len(table.Columns))
		for _, col := range table.Columns {
			if col.IsGenerated() {
				continue
			}

			// a column which only the target table has can't be taken from the source row,
			// it is left to the default value of the target table instead.
			if _, ok := data[col.Name.O]; !ok {
				continue
			}

			colNames = append(colNames, dbutil.ColumnName(col.Name.O))
			values = append(values, columnValue(col, data[col.Name.O]))
		}

		sql = fmt.Sprintf("INSERT INTO %s(%s) VALUES (%s);", dbutil.ColumnName(table.Name.O), strings.Join(colNames, ","), strings.Join(values, ","))
	default:
		log.Error("unknown sql type", zap.String("type", tp))
	}

	return
}

// generateDeleteDML generates the sql which deletes the target row, the where clause
// only uses the unique key fields so the sql stays short and index friendly.
func generateDeleteDML(data map[string]*dbutil.ColumnData, table *model.TableInfo, orderKeyCols []*model.ColumnInfo, ignored map[string]struct{}) string {
	conditions := make([]string, 0, len(orderKeyCols))
	for _, col := range orderKeyCols {
		columnData, ok := data[col.Name.O]
		if !ok {
			conditions = nil
			break
		}

		conditions = append(conditions, columnCondition(col, columnData))
	}

	if len(conditions) == 0 {
		// the table has no unique key, the row can only be located by all the columns
		// which are compared.
		for _, col := range table.Columns {
			if col.IsGenerated() {
				continue
			}
			if _, ok := ignored[col.Name.O]; ok {
				continue
			}

			conditions = append(conditions, columnCondition(col, data[col.Name.O]))
		}
	}

	return fmt.Sprintf("DELETE FROM %s WHERE %s;", dbutil.ColumnName(table.Name.O), strings.Join(conditions, " AND "))
}

// columnDataEqual reports whether the two column values are the same, the value
// is compared by its text representation which is what the select returns.
func columnDataEqual(left, right *dbutil.ColumnData) bool {
	if left == nil || right == nil {
		return left == right
	}

	return left.IsNull == right.IsNull && string(left.Data) == string(right.Data)
}

// generateUpdateDML generates the sql which updates the target row by the source row,
// only the columns whose values are different are set, so the unchanged columns are
// not overwritten by the fix sql. The where clause only uses the index fields, and the
// ignored columns are never set because they are not compared.
func generateUpdateDML(source, target map[string]*dbutil.ColumnData, table *model.TableInfo, orderKeyCols []*model.ColumnInfo, ignored map[string]struct{}) (sql string) {
	keyColumns := make(map[string]struct{}, len(orderKeyCols))
	for _, col := range orderKeyCols {
		keyColumns[col.Name.O] = struct{}{}
	}

	setClauses := make([]string, 0, len(table.Columns))
	whereClauses := make([]string, 0, len(orderKeyCols))
	for _, col := range table.Columns {
		if col.IsGenerated() {
			continue
		}

		columnData, ok := source[col.Name.O]
		if !ok {
			continue
		}

		if _, ok := keyColumns[col.Name.O]; ok {
			whereClauses = append(whereClauses, columnCondition(col, columnData))
			continue
		}

		if _, ok := ignored[col.Name.O]; ok {
			continue
		}

		if columnDataEqual(columnData, target[col.Name.O]) {
			continue
		}

		setClauses = append(setClauses, fmt.Sprintf("%s = %s", dbutil.ColumnName(col.Name.O), columnValue(col, columnData)))
	}

	if len(setClauses) == 0 || len(whereClauses) == 0 {
		// can't generate a valid update sql, use insert instead to make sure the data can be fixed.
		log.Warn("can't generate update sql, use insert sql instead", zap.String("table", dbutil.ColumnName(table.Name.O)))
		return generateDML("insert", source, table)
	}

	return fmt.Sprintf("UPDATE %s SET %s WHERE %s;", dbutil.ColumnName(table.Name.O), strings.Join(setClauses, ", "), strings.Join(whereClauses, " AND "))
}

// columnValue returns the value of the column which is used in insert/update sql.
func columnValue(col *model.ColumnInfo, data *dbutil.ColumnData) string {
	if data == nil || data.IsNull {
		return "NULL"
	}

	if needQuotes(col.FieldType) {
		return fmt.Sprintf("'%s'", strings.Replace(string(data.Data), "'", "\\'", -1))
	}

	return string(data.Data)
}

// columnCondition returns the condition of the column which is used in where clause.
func columnCondition(col *model.ColumnInfo, data *dbutil.ColumnData) string {
	if data == nil || data.IsNull {
		return fmt.Sprintf("%s is NULL", dbutil.ColumnName(col.Name.O))
	}

	if needQuotes(col.FieldType) {
		return fmt.Sprintf("%s = '%s'", dbutil.ColumnName(col.Name.O), strings.Replace(string(data.Data), "'", "\\'", -1))
	}

	return fmt.Sprintf("%s = %s", dbutil.ColumnName(col.Name.O), string(data.Data))
}

func (t *TableDiff) compareData(map1, map2 map[string]*dbutil.ColumnData, orderKeyCols []*model.ColumnInfo) (equal bool, cmp int32, err error) {
	var (
		data1, data2 *dbutil.ColumnData
		key          string
		ok           bool
	)

	equal = true

	defer func() {
		if equal || err != nil {
			return
		}

		if cmp == 0 {
			log.Debug("find different row", zap.String("column", key), zap.String("row1", rowToString(map1)), zap.String("row2", rowToString(map2)))
		} else if cmp > 0 {
			log.Debug("target had superfluous data", zap.String("row", rowToString(map2)))
		} else {
			log.Debug("target lack data", zap.String("row", rowToString(map1)))
		}
	}()

	for key, data1 = range map1 {
		if data2, ok = map2[key]; !ok {
			return false, 0, errors.Errorf("don't have key %s", key)
		}
		if t.isIgnoredColumn(key) {
			continue
		}
		if (string(data1.Data) == string(data2.Data)) && (data1.IsNull == data2.IsNull) {
			continue
		}
		equal = false

		break
	}
	if equal {
		return
	}

	for _, col := range orderKeyCols {
		if data1, ok = map1[col.Name.O]; !ok {
			err = errors.Errorf("don't have key %s", col.Name.O)
			return
		}
		if data2, ok = map2[col.Name.O]; !ok {
			err = errors.Errorf("don't have key %s", col.Name.O)
			return
		}

		// the values are compared exactly, a float would round a bigint id and treat two
		// different rows as the same one.
		cmp = int32(compareColumnData(col, data1, data2))
		if cmp == 0 {
			continue
		}
		break
	}

	return
}

// getChunkRows reads the rows of one chunk, the columns are the ones which both sides
// have so the query also runs on a source table whose struct is not equal to the target.
func getChunkRows(ctx context.Context, db *sql.DB, schema, table string, columns, orderKeyCols []*model.ColumnInfo, where string,
	args []interface{}, collation string) ([]map[string]*dbutil.ColumnData, error) {
	columnNames := make([]string, 0, len(columns))
	for _, col := range columns {
		columnNames = append(columnNames, dbutil.ColumnName(col.Name.O))
	}

	orderKeys := make([]string, 0, len(orderKeyCols))
	for _, col := range orderKeyCols {
		orderKeys = append(orderKeys, dbutil.ColumnName(col.Name.O))
	}

	if collation != "" {
		collation = fmt.Sprintf(" COLLATE \"%s\"", collation)
	}

	query := fmt.Sprintf("SELECT /*!40001 SQL_NO_CACHE */ %s FROM %s WHERE %s ORDER BY %s%s",
		strings.Join(columnNames, ", "), dbutil.TableName(schema, table), where, strings.Join(orderKeys, ","), collation)

	log.Debug("select data", zap.String("sql", query), zap.Reflect("args", args))
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Trace(err)
	}
	defer rows.Close()

	datas := make([]map[string]*dbutil.ColumnData, 0, 100)
	for rows.Next() {
		data, err := dbutil.ScanRow(rows)
		if err != nil {
			return nil, errors.Trace(err)
		}
		datas = append(datas, data)
	}

	return datas, errors.Trace(rows.Err())
}
