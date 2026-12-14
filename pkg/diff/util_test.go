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
	. "github.com/pingcap/check"
	"github.com/pingcap/parser/model"
	"github.com/pingcap/parser/mysql"
	"github.com/pingcap/tidb-tools/pkg/dbutil"
	"github.com/pingcap/tidb/types"
)

var _ = Suite(&testUtilSuite{})

type testUtilSuite struct{}

func (s *testUtilSuite) TestRowContainsCols(c *C) {
	row := map[string]*dbutil.ColumnData{
		"a": nil,
		"b": nil,
		"c": nil,
	}

	cols := []*model.ColumnInfo{
		{
			Name: model.NewCIStr("a"),
		}, {
			Name: model.NewCIStr("b"),
		}, {
			Name: model.NewCIStr("c"),
		},
	}

	contain := rowContainsCols(row, cols)
	c.Assert(contain, Equals, true)

	delete(row, "a")
	contain = rowContainsCols(row, cols)
	c.Assert(contain, Equals, false)
}

func (s *testUtilSuite) TestRowToString(c *C) {
	row := make(map[string]*dbutil.ColumnData)
	row["id"] = &dbutil.ColumnData{
		Data:   []byte("1"),
		IsNull: false,
	}

	row["name"] = &dbutil.ColumnData{
		Data:   []byte("abc"),
		IsNull: false,
	}

	row["info"] = &dbutil.ColumnData{
		Data:   nil,
		IsNull: true,
	}

	rowStr := rowToString(row)
	c.Assert(rowStr, Matches, ".*id: 1.*")
	c.Assert(rowStr, Matches, ".*name: abc.*")
	c.Assert(rowStr, Matches, ".*info: IsNull.*")
}

func (s *testUtilSuite) TestCompareColumnData(c *C) {
	bigintCol := newTestColumn("id", mysql.TypeLonglong)
	decimalCol := newTestColumn("amount", mysql.TypeNewDecimal)
	varcharCol := newTestColumn("name", mysql.TypeVarchar)

	// two ids beyond 2^53 which differ by one, a float compare would take them for the
	// same value and treat two different rows as one.
	c.Assert(compareColumnData(bigintCol, newTestData("2040678226714419203"), newTestData("2040678226714419204")), Equals, -1)
	c.Assert(compareColumnData(bigintCol, newTestData("2040678226714419206"), newTestData("2040678226714419203")), Equals, 1)
	c.Assert(compareColumnData(bigintCol, newTestData("2040678226714419203"), newTestData("2040678226714419203")), Equals, 0)

	// the scale of a decimal is kept as well
	c.Assert(compareColumnData(decimalCol, newTestData("1.10"), newTestData("1.11")), Equals, -1)
	c.Assert(compareColumnData(decimalCol, newTestData("2.00"), newTestData("2.0000")), Equals, 0)
	c.Assert(compareColumnData(decimalCol, newTestData("-1.00"), newTestData("0.00")), Equals, -1)

	// a text column is compared by its bytes
	c.Assert(compareColumnData(varcharCol, newTestData("a"), newTestData("b")), Equals, -1)

	// NULL sorts before any value and never fails the compare, a table without a primary
	// key has its value columns in the order key and they may be NULL.
	c.Assert(compareColumnData(bigintCol, newTestNull(), newTestData("1")), Equals, -1)
	c.Assert(compareColumnData(bigintCol, newTestData("1"), newTestNull()), Equals, 1)
	c.Assert(compareColumnData(bigintCol, newTestNull(), newTestNull()), Equals, 0)
	c.Assert(compareColumnData(bigintCol, newTestData(""), newTestData("1")), Equals, -1)
}

func newTestColumn(name string, tp byte) *model.ColumnInfo {
	col := &model.ColumnInfo{Name: model.NewCIStr(name)}
	col.FieldType = *types.NewFieldType(tp)

	return col
}

func newTestData(value string) *dbutil.ColumnData {
	return &dbutil.ColumnData{Data: []byte(value)}
}

func newTestNull() *dbutil.ColumnData {
	return &dbutil.ColumnData{IsNull: true}
}

func (s *testUtilSuite) TestMinLenInSlices(c *C) {
	testCases := []struct {
		slices [][]string
		expect int
	}{
		{
			[][]string{
				{"1", "2"},
				{"1", "2", "3"},
			},
			2,
		}, {
			[][]string{
				{"1", "2"},
				{},
			},
			0,
		}, {
			[][]string{},
			0,
		}, {
			[][]string{
				{"1", "2"},
				{},
				{"1", "2", "3"},
			},
			0,
		},
	}

	for _, testCase := range testCases {
		minLen := minLenInSlices(testCase.slices)
		c.Assert(minLen, Equals, testCase.expect)
	}
}
