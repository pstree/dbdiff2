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
	"fmt"
	"math/big"
	"strings"

	"github.com/pingcap/parser/model"
	"github.com/pingcap/tidb-tools/pkg/dbutil"
	"github.com/pingcap/tidb/types"
)

func equalStrings(str1, str2 []string) bool {
	if len(str1) != len(str2) {
		return false
	}
	for i := 0; i < len(str1); i++ {
		if str1[i] != str2[i] {
			return false
		}
	}
	return true
}

func getColumnsFromIndex(index *model.IndexInfo, tableInfo *model.TableInfo) []*model.ColumnInfo {
	indexColumns := make([]*model.ColumnInfo, 0, len(index.Columns))
	for _, indexColumn := range index.Columns {
		for _, column := range tableInfo.Columns {
			if column.Name.O == indexColumn.Name.O {
				indexColumns = append(indexColumns, column)
			}
		}
	}

	return indexColumns
}

func needQuotes(ft types.FieldType) bool {
	return !(dbutil.IsNumberType(ft.Tp) || dbutil.IsFloatType(ft.Tp))
}

// compareColumnData compares the value of one column in two rows and returns -1, 0 or 1.
// The values are compared exactly: a bigint id beyond 2^53 keeps all its digits and a
// decimal keeps its scale, so two different keys are never taken for the same row by a
// rounding. NULL sorts before any value, which is how MySQL orders it.
func compareColumnData(col *model.ColumnInfo, left, right *dbutil.ColumnData) int {
	leftNull := left == nil || left.IsNull
	rightNull := right == nil || right.IsNull

	switch {
	case leftNull && rightNull:
		return 0
	case leftNull:
		return -1
	case rightNull:
		return 1
	}

	if needQuotes(col.FieldType) {
		return strings.Compare(string(left.Data), string(right.Data))
	}

	return compareNumber(string(left.Data), string(right.Data))
}

// compareNumber compares two numbers written as text. A value which is not a number,
// such as the empty text of a NULL column, is compared as a string instead of failing
// the whole chunk.
func compareNumber(left, right string) int {
	if left == right {
		return 0
	}

	if cmp, ok := compareInteger(left, right); ok {
		return cmp
	}

	var leftRat, rightRat big.Rat
	if _, ok := leftRat.SetString(left); ok {
		if _, ok := rightRat.SetString(right); ok {
			return leftRat.Cmp(&rightRat)
		}
	}

	return strings.Compare(left, right)
}

// compareInteger compares two integers by value, an int64 is not enough for the unsigned
// bigint ids which are used as primary keys.
func compareInteger(left, right string) (int, bool) {
	var leftInt, rightInt big.Int
	if _, ok := leftInt.SetString(left, 10); !ok {
		return 0, false
	}
	if _, ok := rightInt.SetString(right, 10); !ok {
		return 0, false
	}

	return leftInt.Cmp(&rightInt), true
}

func rowContainsCols(row map[string]*dbutil.ColumnData, cols []*model.ColumnInfo) bool {
	for _, col := range cols {
		if _, ok := row[col.Name.O]; !ok {
			return false
		}
	}

	return true
}

func rowToString(row map[string]*dbutil.ColumnData) string {
	var s strings.Builder
	s.WriteString("{ ")
	for key, val := range row {
		if val.IsNull {
			s.WriteString(fmt.Sprintf("%s: IsNull, ", key))
		} else {
			s.WriteString(fmt.Sprintf("%s: %s, ", key, val.Data))
		}
	}
	s.WriteString(" }")

	return s.String()
}

func stringSliceToInterfaceSlice(sli []string) []interface{} {
	iSli := make([]interface{}, len(sli))
	for i, item := range sli {
		iSli[i] = item
	}

	return iSli
}

func minLenInSlices(slices [][]string) int {
	min := 0
	for i, slice := range slices {
		if i == 0 || len(slice) < min {
			min = len(slice)
		}
	}

	return min
}
