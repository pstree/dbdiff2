package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInsertID(t *testing.T) {
	cases := []struct {
		sql  string
		want string
		ok   bool
	}{
		{"INSERT INTO `t`(`id`,`name`) VALUES (7,'a');", "7", true},
		{"INSERT INTO `t`(`name`,`id`) VALUES ('a, b',8);", "8", true},
		{"INSERT INTO `t`(`id`,`remark`) VALUES (9,'x)');", "9", true},
		{"INSERT INTO `t`(`id`,`amount`) VALUES (10,20.50);", "10", true},
		{"INSERT INTO `t`(`name`) VALUES ('a');", "", false},
	}

	for _, c := range cases {
		got, ok := insertID(c.sql)
		if ok != c.ok || got != c.want {
			t.Fatalf("insertID(%q) = (%q, %v), want (%q, %v)", c.sql, got, ok, c.want, c.ok)
		}
	}
}

func TestWhereID(t *testing.T) {
	cases := []struct {
		sql  string
		want string
		ok   bool
	}{
		{"DELETE FROM `t` WHERE `id` = 10 AND `name` = 'x';", "10", true},
		{"DELETE FROM `t` WHERE `name` = 'a AND b' AND `id` = 11;", "11", true},
		{"DELETE FROM `t` WHERE `id` is NULL AND `name` = 'x';", "NULL", true},
		{"DELETE FROM `t` WHERE (`id` = 12) AND TRUE;", "12", true},
		{"UPDATE `t` SET `a` = 1 WHERE `id` = 13 AND `code` = 'c1';", "13", true},
		{"DELETE FROM `t` WHERE `name` = 'x';", "", false},
	}

	for _, c := range cases {
		got, ok := whereID(c.sql)
		if ok != c.ok || got != c.want {
			t.Fatalf("whereID(%q) = (%q, %v), want (%q, %v)", c.sql, got, ok, c.want, c.ok)
		}
	}
}

func TestExtractAllIDs(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"ztlj_hub.t_insert.sql": "INSERT INTO `t`(`id`,`name`) VALUES (7,'a');\n" +
			"INSERT INTO `t`(`id`,`name`) VALUES (8,'b');\n",
		"ztlj_hub.t_update.sql": "UPDATE `t` SET `name` = 'x' WHERE `id` = 10 AND `name` = 'a';\n",
		"ztlj_hub.t2_delete.sql": "DELETE FROM `t2` WHERE `id` = 10 AND `name` = 'x';\n",
		// the id files of the last extraction must be ignored
		"ztlj_hub.t_insert_ids.sql": "7,8\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatalf("write %s failed: %v", name, err)
		}
	}

	service := NewConfigService()
	summary, err := service.ExtractAllIDs(dir)
	if err != nil {
		t.Fatalf("extract all ids failed: %v", err)
	}
	if summary.Tables != 2 || summary.Files != 3 || summary.IDs != 4 || summary.Failures != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	content := readFile(filepath.Join(dir, "ztlj_hub.t_insert_ids.sql"))
	if strings.TrimSpace(content) != "7,8" {
		t.Fatalf("unexpected insert id file: %q", content)
	}
	content = readFile(filepath.Join(dir, "ztlj_hub.t_update_ids.sql"))
	want := "name\n10\n"
	if content != want {
		t.Fatalf("unexpected update id file: %q, want %q", content, want)
	}
}

func TestUpdateSetFields(t *testing.T) {
	cases := []struct {
		sql  string
		want string
		ok   bool
	}{
		{"UPDATE `t` SET `status` = 1 WHERE `id` = 1;", "status", true},
		{"UPDATE `t` SET `amount` = 1, `name` = 'x' WHERE `id` = 1;", "amount,name", true},
		{"INSERT INTO `t`(`id`) VALUES (1);", "", false},
	}

	for _, c := range cases {
		got, ok := updateSetFields(c.sql)
		if ok != c.ok || got != c.want {
			t.Fatalf("updateSetFields(%q) = (%q, %v), want (%q, %v)", c.sql, got, ok, c.want, c.ok)
		}
	}
}

func TestExtractIDs(t *testing.T) {
	insertSQL := strings.Join([]string{
		"INSERT INTO `t`(`id`,`name`) VALUES (1,'a');",
		"INSERT INTO `t`(`id`,`name`) VALUES (2,'b');",
	}, "\n")

	content, count, groups, err := extractIDs(strings.NewReader(insertSQL), "insert")
	if err != nil {
		t.Fatalf("extract insert ids failed: %v", err)
	}
	if content != "1,2\n" || count != 2 || groups != 0 {
		t.Fatalf("unexpected insert ids: %q, %d, %d", content, count, groups)
	}

	deleteSQL := strings.Join([]string{
		"DELETE FROM `t` WHERE `id` = 10 AND `name` = 'x';",
		"DELETE FROM `t` WHERE `id` is NULL AND `name` = 'y';",
	}, "\n")

	content, count, _, err = extractIDs(strings.NewReader(deleteSQL), "delete")
	if err != nil {
		t.Fatalf("extract delete ids failed: %v", err)
	}
	if content != "10,NULL\n" || count != 2 {
		t.Fatalf("unexpected delete ids: %q, %d", content, count)
	}

	updateSQL := strings.Join([]string{
		"UPDATE `t` SET `status` = 1 WHERE `id` = 1;",
		"UPDATE `t` SET `status` = 2 WHERE `id` = 2;",
		"UPDATE `t` SET `amount` = 3, `name` = 'x' WHERE `id` = 3;",
	}, "\n")

	content, count, groups, err = extractIDs(strings.NewReader(updateSQL), "update")
	if err != nil {
		t.Fatalf("extract update ids failed: %v", err)
	}
	want := "status\n1,2\namount,name\n3\n"
	if content != want || count != 3 || groups != 2 {
		t.Fatalf("unexpected update ids: %q, %d, %d", content, count, groups)
	}
}

func TestExtractIDsWritesFile(t *testing.T) {
	root := t.TempDir()
	outDir := filepath.Join(root, "sql")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatalf("create out dir failed: %v", err)
	}

	srcPath := filepath.Join(outDir, "ztlj_hub.test_delete.sql")
	content := "DELETE FROM `test` WHERE `id` = 10 AND `name` = 'x';\nDELETE FROM `test` WHERE `id` = 11 AND `name` = 'y';\n"
	if err := os.WriteFile(srcPath, []byte(content), 0644); err != nil {
		t.Fatalf("write sql file failed: %v", err)
	}

	service := &ConfigService{root: root}
	file, err := service.ExtractIDs("sql", "ztlj_hub.test", "delete")
	if err != nil {
		t.Fatalf("extract ids failed: %v", err)
	}
	if file.Count != 2 {
		t.Fatalf("expect 2 ids, got %d", file.Count)
	}

	got, err := os.ReadFile(filepath.Join(outDir, "ztlj_hub.test_delete_ids.sql"))
	if err != nil {
		t.Fatalf("read id file failed: %v", err)
	}
	if string(got) != "10,11\n" {
		t.Fatalf("unexpected id file: %q", string(got))
	}
}

func TestExtractIDsRejectsBadInput(t *testing.T) {
	service := &ConfigService{root: t.TempDir()}

	if _, err := service.ExtractIDs("sql", "../etc/passwd", "insert"); err == nil {
		t.Fatalf("expect an error for a path in the table name")
	}
	if _, err := service.ExtractIDs("sql", "test", "truncate"); err == nil {
		t.Fatalf("expect an error for an unknown sql type")
	}
}
