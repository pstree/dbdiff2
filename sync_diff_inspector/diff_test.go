package main

import (
	"testing"

	"github.com/pingcap/parser/model"
	"github.com/pingcap/parser/mysql"
	"github.com/pingcap/tidb/types"
)

func TestParseTableInclude(t *testing.T) {
	cases := []struct {
		entry string
		name  string
		limit string
	}{
		// 只有表名：全量对比
		{"orders", "orders", ""},
		// `,123` 是主键的下限
		{"orders,123", "orders", "123"},
		{" orders , 456 ", "orders", "456"},
		{"orders,-1", "orders", "-1"},
		{"orders,2040678226714419203", "orders", "2040678226714419203"},
		// 逗号后面不是整数时按原表名处理
		{"orders,abc", "orders,abc", ""},
		{"orders,", "orders,", ""},
	}

	for _, tc := range cases {
		got := parseTableInclude(tc.entry)
		if got.name != tc.name || got.limit != tc.limit {
			t.Fatalf("parseTableInclude(%q) = (%q, %q), expect (%q, %q)",
				tc.entry, got.name, got.limit, tc.name, tc.limit)
		}
	}
}

func TestPrimaryKeyRange(t *testing.T) {
	longCol := newTableTestColumn("id", mysql.TypeLonglong)
	varcharCol := newTableTestColumn("code", mysql.TypeVarchar)

	// 单列整数主键
	pkTable := &model.TableInfo{
		Name:    model.NewCIStr("orders"),
		Columns: []*model.ColumnInfo{longCol, varcharCol},
		Indices: []*model.IndexInfo{{
			Name:    model.NewCIStr("primary"),
			Columns: []*model.IndexColumn{{Name: longCol.Name}},
		}},
	}
	got, err := primaryKeyRange(pkTable, "123")
	if err != nil {
		t.Fatalf("expect a range, got error: %v", err)
	}
	if got != "`id` >= 123" {
		t.Fatalf("unexpected range: %q", got)
	}

	// 主键是字符串时不能按数值比较
	textPK := &model.TableInfo{
		Name:    model.NewCIStr("orders"),
		Columns: []*model.ColumnInfo{varcharCol},
		Indices: []*model.IndexInfo{{
			Name:    model.NewCIStr("primary"),
			Columns: []*model.IndexColumn{{Name: varcharCol.Name}},
		}},
	}
	if _, err := primaryKeyRange(textPK, "123"); err == nil {
		t.Fatal("expect an error for a text primary key")
	}

	// 没有主键
	noPK := &model.TableInfo{
		Name:    model.NewCIStr("orders"),
		Columns: []*model.ColumnInfo{longCol},
	}
	if _, err := primaryKeyRange(noPK, "123"); err == nil {
		t.Fatal("expect an error for a table without a primary key")
	}

	// 复合主键
	secondCol := newTableTestColumn("line_no", mysql.TypeLonglong)
	compositePK := &model.TableInfo{
		Name:    model.NewCIStr("orders"),
		Columns: []*model.ColumnInfo{longCol, secondCol},
		Indices: []*model.IndexInfo{{
			Name:    model.NewCIStr("primary"),
			Columns: []*model.IndexColumn{{Name: longCol.Name}, {Name: secondCol.Name}},
		}},
	}
	if _, err := primaryKeyRange(compositePK, "123"); err == nil {
		t.Fatal("expect an error for a composite primary key")
	}
}

func newTableTestColumn(name string, tp byte) *model.ColumnInfo {
	col := &model.ColumnInfo{Name: model.NewCIStr(name)}
	col.FieldType = *types.NewFieldType(tp)

	return col
}
