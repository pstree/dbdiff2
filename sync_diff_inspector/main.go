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
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	_ "github.com/go-sql-driver/mysql"
	"github.com/pingcap/errors"
	"github.com/pingcap/log"
	"github.com/pingcap/tidb-tools/pkg/diff"
	"github.com/pingcap/tidb-tools/pkg/utils"
	"go.uber.org/zap"
)

func main() {
	//初始化配置信息
	cfg := NewConfig()
	err := cfg.Parse(os.Args[1:])
	switch errors.Cause(err) {
	case nil:
	case flag.ErrHelp:
		os.Exit(0)
	default:
		log.Error("parse cmd flags", zap.Error(err))
		os.Exit(2)
	}

	if cfg.PrintVersion {
		fmt.Printf("version: \n%s", utils.GetRawInfo("sync_diff_inspector"))
		return
	}

	if err = initLogger(cfg.LogFile, cfg.LogLevel); err != nil {
		log.Error("invalide log config", zap.String("log file", cfg.LogFile), zap.Error(err))
		os.Exit(2)
	}

	ok := cfg.checkConfig()
	if !ok {
		log.Error("there is something wrong with your config, please check it!")
		return
	}

	log.Debug("", zap.Stringer("config", cfg))

	ctx := context.Background()
	if !checkSyncState(ctx, cfg) {
		os.Exit(1)
	}
}

// initLogger initializes the logger by the log file and log level in the config.
//
// The progress lines are written to a file of their own, so the table results of the
// main log file can be found without searching through all the progress lines.
func initLogger(logFile, logLevel string) error {
	if logFile == "" {
		l := zap.NewAtomicLevel()
		if err := l.UnmarshalText([]byte(logLevel)); err != nil {
			return errors.Trace(err)
		}
		log.SetLevel(l.Level())
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(logFile), 0755); err != nil {
		return errors.Trace(err)
	}

	lg, props, err := log.InitLogger(&log.Config{
		Level: logLevel,
		File:  log.FileLogConfig{Filename: logFile},
	})
	if err != nil {
		return errors.Trace(err)
	}
	log.ReplaceGlobals(lg, props)

	if err = initProgressLogger(logFile, logLevel); err != nil {
		return errors.Trace(err)
	}

	return nil
}

// initProgressLogger initializes the logger of the progress lines, they are written next
// to the main log file as `<name>.progress<ext>`.
func initProgressLogger(logFile, logLevel string) error {
	progressFile := diff.ProgressLogFileName(logFile)
	if err := os.MkdirAll(filepath.Dir(progressFile), 0755); err != nil {
		return errors.Trace(err)
	}

	progressLg, _, err := log.InitLogger(&log.Config{
		Level: logLevel,
		File:  log.FileLogConfig{Filename: progressFile},
	})
	if err != nil {
		return errors.Trace(err)
	}
	diff.SetProgressLogger(progressLg)

	return nil
}

func checkSyncState(ctx context.Context, cfg *Config) bool {
	d, err := NewDiff(ctx, cfg)
	if err != nil {
		log.Fatal("fail to initialize diff process", zap.Error(err))
	}

	err = d.Equal()
	if err != nil {
		log.Fatal("check data difference failed", zap.Error(err))
	}

	d.report.Print()

	return d.report.Result == Pass
}
