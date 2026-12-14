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

package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"io/ioutil"

	"github.com/BurntSushi/toml"
	"github.com/pingcap/errors"
	"github.com/pingcap/log"
	"github.com/pingcap/parser/model"
	"github.com/pingcap/tidb-tools/pkg/dbutil"
	router "github.com/pingcap/tidb-tools/pkg/table-router"
	"go.uber.org/zap"
)

const (
	percent0   = 0
	percent100 = 100

	// defaultConfigFile is used when the `-config` flag is not specified.
	defaultConfigFile = "diff.json"

	// defaultOutDir is the default directory to save the fix sql files.
	defaultOutDir = "sql"
)

var sourceInstanceMap map[string]interface{} = make(map[string]interface{})

// DBInstance is the config of one database in the config file.
type DBInstance struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
}

// Valid returns true if the database's config is valide.
func (d *DBInstance) Valid(name string) bool {
	if d.Host == "" || d.Port == 0 || d.Database == "" {
		log.Error("host, port and database must be specified", zap.String("database", name))
		return false
	}

	return true
}

// toDBConfig converts the config to dbutil.DBConfig.
func (d *DBInstance) toDBConfig() dbutil.DBConfig {
	return dbutil.DBConfig{
		Host:     d.Host,
		Port:     d.Port,
		User:     d.User,
		Password: d.Password,
		Schema:   d.Database,
	}
}

// Scripts defines which kinds of sql should be generated.
type Scripts struct {
	Insert bool `json:"insert"`
	Update bool `json:"update"`
	Delete bool `json:"delete"`
}

// FileConfig is the config which is loaded from the json config file.
type FileConfig struct {
	// the directory to save the sql files
	OutDir string `json:"outDir"`

	// the file to save the log
	LogFile string `json:"logFile"`

	// source database
	Source DBInstance `json:"source"`

	// target database
	Target DBInstance `json:"target"`

	// tables need to be checked
	IncludeTable []string `json:"includeTable"`

	// columns be ignored, will not check this column's data
	IgnoreColumns []string `json:"ignoreColumns"`

	// which kinds of sql should be generated
	Scripts Scripts `json:"scripts"`

	// the options below are pointers so that the flags keep their default value
	// when the config file doesn't specify them.

	// size of one chunk, 0 or absent means use the flag's value
	ChunkSize *int `json:"chunk-size"`

	// how many goroutines are created to check data, 0 or absent means use the flag's value
	CheckThreadCount *int `json:"check-thread-count"`

	// compare the data by checksum before checking the rows
	UseChecksum *bool `json:"use-checksum"`

	// continue the check from the latest checkpoint
	UseCheckpoint *bool `json:"use-checkpoint"`
}

// DBConfig is the config of database, and keep the connection.
type DBConfig struct {
	dbutil.DBConfig

	InstanceID string `toml:"instance-id" json:"instance-id"`

	Conn *sql.DB
}

// Valid returns true if database's config is valide.
func (c *DBConfig) Valid() bool {
	if c.InstanceID == "" {
		log.Error("must specify source database's instance id")
		return false
	}
	sourceInstanceMap[c.InstanceID] = struct{}{}

	return true
}

// CheckTables saves the tables need to check.
type CheckTables struct {
	// schema name
	Schema string `toml:"schema" json:"schema"`

	// table list
	Tables []string `toml:"tables" json:"tables"`

	ExcludeTables []string `toml:"exclude-tables" json:"exclude-tables"`
}

// TableConfig is the config of table.
type TableConfig struct {
	// table's origin information
	TableInstance
	// columns be ignored, will not check this column's data
	IgnoreColumns []string `toml:"ignore-columns"`
	// field should be the primary key, unique key or field with index
	Fields string `toml:"index-fields"`
	// select range, for example: "age > 10 AND age < 20"
	Range string `toml:"range"`
	// set true if comparing sharding tables with target table, should have more than one source tables.
	IsSharding bool `toml:"is-sharding"`
	// saves the source tables's info.
	// may have more than one source for sharding tables.
	// or you want to compare table with different schema and table name.
	// SourceTables can be nil when source and target is one-to-one correspondence.
	SourceTables    []TableInstance `toml:"source-tables"`
	TargetTableInfo *model.TableInfo

	// collation config in mysql/tidb
	Collation string `toml:"collation"`
}

// Valid returns true if table's config is valide.
func (t *TableConfig) Valid() bool {
	if t.Schema == "" || t.Table == "" {
		log.Error("schema and table's name can't be empty")
		return false
	}

	if t.IsSharding {
		if len(t.SourceTables) <= 1 {
			log.Error("must have more than one source tables if comparing sharding tables")
			return false
		}

	} else {
		if len(t.SourceTables) > 1 {
			log.Error("have more than one source table in no sharding mode")
			return false
		}
	}

	for _, sourceTable := range t.SourceTables {
		if !sourceTable.Valid() {
			return false
		}
	}

	return true
}

// TableInstance saves the base information of table.
type TableInstance struct {
	// database's instance id
	InstanceID string `toml:"instance-id" json:"instance-id"`
	// schema name
	Schema string `toml:"schema"`
	// table name
	Table string `toml:"table"`
}

// Valid returns true if table instance's info is valide.
// should be executed after source database's check.
func (t *TableInstance) Valid() bool {
	if t.InstanceID == "" {
		log.Error("must specify the database's instance id for source table")
		return false
	}

	if _, ok := sourceInstanceMap[t.InstanceID]; !ok {
		log.Error("unknown database instance id", zap.String("instance id", t.InstanceID))
		return false
	}

	if t.Schema == "" || t.Table == "" {
		log.Error("schema and table's name can't be empty")
		return false
	}

	return true
}

// Config is the configuration.
type Config struct {
	*flag.FlagSet `json:"-"`

	// log level
	LogLevel string `toml:"log-level" json:"log-level"`

	// source database's config
	SourceDBCfg []DBConfig `toml:"source-db" json:"source-db"`

	// target database's config
	TargetDBCfg DBConfig `toml:"target-db" json:"target-db"`

	// for example, the whole data is [1...100]
	// we can split these data to [1...10], [11...20], ..., [91...100]
	// the [1...10] is a chunk, and it's chunk size is 10
	// size of the split chunk
	ChunkSize int `toml:"chunk-size" json:"chunk-size"`

	// sampling check percent, for example 10 means only check 10% data
	Sample int `toml:"sample-percent" json:"sample-percent"`

	// how many goroutines are created to check data
	CheckThreadCount int `toml:"check-thread-count" json:"check-thread-count"`

	// set false if want to comapre the data directly
	UseChecksum bool `toml:"use-checksum" json:"use-checksum"`

	// set true if just want compare data by checksum, will skip select data when checksum is not equal.
	OnlyUseChecksum bool `toml:"only-use-checksum" json:"only-use-checksum"`

	// the tables to be checked
	Tables []*CheckTables `toml:"check-tables" json:"check-tables"`

	// TableRules defines table name and database name's conversion relationship between source database and target database
	TableRules []*router.TableRule `toml:"table-rules" json:"table-rules"`

	// the config of table
	TableCfgs []*TableConfig `toml:"table-config" json:"table-config"`

	// ignore check table's struct
	IgnoreStructCheck bool `toml:"ignore-struct-check" json:"ignore-struct-check"`

	// ignore check table's data
	IgnoreDataCheck bool `toml:"ignore-data-check" json:"ignore-data-check"`

	// set true will continue check from the latest checkpoint
	UseCheckpoint bool `toml:"use-checkpoint" json:"use-checkpoint"`

	// the directory to save the fix sql files, every kind of sql is saved in a single file
	OutDir string `toml:"out-dir" json:"out-dir"`

	// the file to save the log
	LogFile string `toml:"log-file" json:"log-file"`

	// columns be ignored for all the checked tables
	IgnoreColumns []string `toml:"ignore-columns" json:"ignore-columns"`

	// which kinds of sql should be generated
	Scripts Scripts `toml:"scripts" json:"scripts"`

	// config file
	ConfigFile string

	// print version if set true
	PrintVersion bool
}

// NewConfig creates a new config.
func NewConfig() *Config {
	cfg := &Config{}
	cfg.FlagSet = flag.NewFlagSet("diff", flag.ContinueOnError)
	fs := cfg.FlagSet

	fs.StringVar(&cfg.ConfigFile, "config", defaultConfigFile, "Config file")
	fs.StringVar(&cfg.LogLevel, "L", "info", "log level: debug, info, warn, error, fatal")
	fs.IntVar(&cfg.ChunkSize, "chunk-size", 1000, "diff check chunk size")
	fs.IntVar(&cfg.Sample, "sample", 100, "the percent of sampling check")
	fs.IntVar(&cfg.CheckThreadCount, "check-thread-count", 1, "how many goroutines are created to check data")
	// the checksum is off by default: its BIT_XOR aggregate cancels duplicated rows and
	// the rows are compared directly anyway, which gives the exact result.
	fs.BoolVar(&cfg.UseChecksum, "use-checksum", false, "compare the data by checksum before checking the rows")
	fs.BoolVar(&cfg.PrintVersion, "V", false, "print version of sync_diff_inspector")
	fs.BoolVar(&cfg.IgnoreDataCheck, "ignore-data-check", false, "ignore check table's data")
	fs.BoolVar(&cfg.IgnoreStructCheck, "ignore-struct-check", false, "ignore check table's struct")
	fs.BoolVar(&cfg.UseCheckpoint, "use-checkpoint", true, "set true will continue check from the latest checkpoint")

	return cfg
}

// Parse parses flag definitions from the argument list.
func (c *Config) Parse(arguments []string) error {
	// Parse first to get config file.
	err := c.FlagSet.Parse(arguments)
	if err != nil {
		return errors.Trace(err)
	}

	// Load config file if specified.
	if c.ConfigFile != "" {
		err = c.configFromFile(c.ConfigFile)
		if err != nil {
			return errors.Trace(err)
		}
	}

	// Parse again to replace with command line options.
	err = c.FlagSet.Parse(arguments)
	if err != nil {
		return errors.Trace(err)
	}

	if len(c.FlagSet.Args()) != 0 {
		return errors.Errorf("'%s' is an invalid flag", c.FlagSet.Arg(0))
	}

	return nil
}

func (c *Config) String() string {
	cfg, err := json.Marshal(c)
	if err != nil {
		return "<nil>"
	}
	return string(cfg)
}

// configFromFile loads config from file, the json config file is preferred,
// and the toml config file is also supported.
func (c *Config) configFromFile(path string) error {
	content, err := ioutil.ReadFile(path)
	if err != nil {
		return errors.Trace(err)
	}

	fileCfg := &FileConfig{}
	if err = json.Unmarshal(content, fileCfg); err == nil && fileCfg.Source.Host != "" {
		return errors.Trace(c.adjustFileConfig(fileCfg))
	}

	// fall back to the toml config file
	if _, err = toml.Decode(string(content), c); err != nil {
		return errors.Annotatef(err, "load config file %s failed, it should be a json or toml file", path)
	}

	return nil
}

// adjustFileConfig converts the json config to the config used by the inspector.
func (c *Config) adjustFileConfig(fileCfg *FileConfig) error {
	if !fileCfg.Source.Valid("source") || !fileCfg.Target.Valid("target") {
		return errors.New("invalid database config, host, port and database must be specified")
	}

	c.SourceDBCfg = []DBConfig{{
		DBConfig:   fileCfg.Source.toDBConfig(),
		InstanceID: "source",
	}}
	c.TargetDBCfg = DBConfig{
		DBConfig:   fileCfg.Target.toDBConfig(),
		InstanceID: "target",
	}

	// the tables are checked in the target database, the source tables are found by the table rule.
	c.Tables = []*CheckTables{{
		Schema: fileCfg.Target.Database,
		Tables: fileCfg.IncludeTable,
	}}

	// source and target use different database name, need a table rule to map them.
	if fileCfg.Source.Database != "" && fileCfg.Source.Database != fileCfg.Target.Database {
		c.TableRules = []*router.TableRule{{
			SchemaPattern: fileCfg.Source.Database,
			TargetSchema:  fileCfg.Target.Database,
		}}
	}

	c.IgnoreColumns = fileCfg.IgnoreColumns
	c.Scripts = fileCfg.Scripts
	c.LogFile = fileCfg.LogFile
	c.OutDir = fileCfg.OutDir

	if fileCfg.ChunkSize != nil && *fileCfg.ChunkSize > 0 {
		c.ChunkSize = *fileCfg.ChunkSize
	}
	if fileCfg.CheckThreadCount != nil && *fileCfg.CheckThreadCount > 0 {
		c.CheckThreadCount = *fileCfg.CheckThreadCount
	}
	if fileCfg.UseChecksum != nil {
		c.UseChecksum = *fileCfg.UseChecksum
	}
	if fileCfg.UseCheckpoint != nil {
		c.UseCheckpoint = *fileCfg.UseCheckpoint
	}

	return nil
}

func (c *Config) checkConfig() bool {
	if c.Sample > percent100 || c.Sample < percent0 {
		log.Error("sample must be greater than 0 and less than or equal to 100!")
		return false
	}

	if c.CheckThreadCount <= 0 {
		log.Error("check-thcount must greater than 0!")
		return false
	}

	if len(c.SourceDBCfg) == 0 {
		log.Error("must have at least one source database")
		return false
	}

	for i := range c.SourceDBCfg {
		if !c.SourceDBCfg[i].Valid() {
			return false
		}
	}

	if c.TargetDBCfg.InstanceID == "" {
		c.TargetDBCfg.InstanceID = "target"
	}
	if _, ok := sourceInstanceMap[c.TargetDBCfg.InstanceID]; ok {
		log.Error("target has same instance id in source", zap.String("instance id", c.TargetDBCfg.InstanceID))
		return false
	}

	if len(c.Tables) == 0 {
		log.Error("must specify check tables")
		return false
	}

	for _, schemaTables := range c.Tables {
		if len(schemaTables.Tables) == 0 {
			log.Error("must specify check tables, `includeTable` can't be empty")
			return false
		}
		for _, table := range schemaTables.Tables {
			if table == "" {
				log.Error("table's name in `includeTable` can't be empty")
				return false
			}
		}
	}

	for _, tableCfg := range c.TableCfgs {
		if !tableCfg.Valid() {
			return false
		}
	}

	if c.OnlyUseChecksum && !c.UseChecksum {
		log.Error("need set use-checksum = true")
		return false
	}

	if c.OutDir == "" {
		c.OutDir = defaultOutDir
	}

	return true
}
