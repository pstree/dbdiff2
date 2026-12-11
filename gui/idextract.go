package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// idPreviewLines is the max lines of the generated id file which are sent to the frontend.
	idPreviewLines = 20
	// maxSQLLineSize is the max length of one sql line which the scanner accepts.
	maxSQLLineSize = 8 * 1024 * 1024
	// maxIDErrors is the max number of the errors kept by the batch extraction.
	maxIDErrors = 5
)

// IDFile is the generated id file of one table and one sql type.
type IDFile struct {
	Type string `json:"type"`
	// File is the absolute path of the generated file.
	File string `json:"file"`
	// Count is the number of the extracted ids.
	Count int `json:"count"`
	// Groups is the number of the field groups, it is only used by the update sql.
	Groups int `json:"groups"`
	// Preview is the first lines of the generated file.
	Preview string `json:"preview"`
}

// IDSummary is the result of extracting the ids of all the tables.
type IDSummary struct {
	Tables int `json:"tables"`
	Files  int `json:"files"`
	IDs    int `json:"ids"`
	// Failures is the number of the files which failed to be extracted.
	Failures int `json:"failures"`
	// Errors is a part of the failures.
	Errors []string `json:"errors"`
}

// ExtractIDs extracts the ids from the generated sql of one table and writes them
// into `<table>_<type>_ids.sql` in the same directory:
//
//	insert: one line, the ids joined by ','
//	delete: one line, the ids joined by ','
//	update: one field group per two lines, the updated columns then the ids
func (s *ConfigService) ExtractIDs(outDir, table, dmlType string) (*IDFile, error) {
	if err := validateIDTarget(table, dmlType); err != nil {
		return nil, err
	}

	return extractIDFile(s.sqlDir(outDir), table, dmlType)
}

// ExtractAllIDs extracts the ids of every table in the sql directory, the
// generated `<table>_<type>_ids.sql` files are written next to the sql files.
func (s *ConfigService) ExtractAllIDs(outDir string) (*IDSummary, error) {
	dir := s.sqlDir(outDir)
	names, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return nil, fmt.Errorf("读取 %s 目录失败: %v", dir, err)
	}
	sort.Strings(names)

	summary := &IDSummary{}
	tables := make(map[string]struct{}, len(names))
	for _, name := range names {
		table, dmlType, ok := parseSQLFileName(filepath.Base(name))
		if !ok {
			continue
		}

		file, err := extractIDFile(dir, table, dmlType)
		if err != nil {
			summary.Failures++
			if len(summary.Errors) < maxIDErrors {
				summary.Errors = append(summary.Errors, err.Error())
			}
			continue
		}

		tables[table] = struct{}{}
		summary.Files++
		summary.IDs += file.Count
	}
	summary.Tables = len(tables)

	return summary, nil
}

// validateIDTarget checks the table and the dml type of the extracted ids.
func validateIDTarget(table, dmlType string) error {
	if table == "" || strings.ContainsAny(table, `/\`) || strings.Contains(table, "..") {
		return fmt.Errorf("非法的表名: %s", table)
	}
	switch dmlType {
	case "insert", "update", "delete":
	default:
		return fmt.Errorf("未知的 SQL 类型: %s", dmlType)
	}

	return nil
}

// parseSQLFileName returns the table and the dml type of a generated sql file,
// the file is named as `<table>_<dmlType>.sql`.
func parseSQLFileName(name string) (string, string, bool) {
	for _, dmlType := range []string{"insert", "update", "delete"} {
		suffix := "_" + dmlType + ".sql"
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, suffix), dmlType, true
		}
	}

	return "", "", false
}

// extractIDFile extracts the ids of one table and one sql type.
func extractIDFile(dir, table, dmlType string) (*IDFile, error) {
	srcPath := filepath.Join(dir, fmt.Sprintf("%s_%s.sql", table, dmlType))
	file, err := os.Open(srcPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败: %v", filepath.Base(srcPath), err)
	}
	defer file.Close()

	content, count, groups, err := extractIDs(file, dmlType)
	if err != nil {
		return nil, err
	}

	dstPath := filepath.Join(dir, fmt.Sprintf("%s_%s_ids.sql", table, dmlType))
	if err := os.WriteFile(dstPath, []byte(content), 0644); err != nil {
		return nil, fmt.Errorf("写入 %s 失败: %v", filepath.Base(dstPath), err)
	}

	return &IDFile{
		Type:    dmlType,
		File:    dstPath,
		Count:   count,
		Groups:  groups,
		Preview: previewContent(content, idPreviewLines),
	}, nil
}

// extractIDs returns the content of the id file, the number of the ids and the
// number of the field groups.
func extractIDs(r io.Reader, dmlType string) (string, int, int, error) {
	switch dmlType {
	case "insert":
		content, count := collectIDs(r, insertID)
		return content, count, 0, nil
	case "delete":
		content, count := collectIDs(r, whereID)
		return content, count, 0, nil
	default:
		return extractUpdateIDs(r)
	}
}

// collectIDs reads the sql line by line and joins the ids by ','.
func collectIDs(r io.Reader, pick func(string) (string, bool)) (string, int) {
	var builder strings.Builder
	count := 0

	scanner := newSQLScanner(r)
	for scanner.Scan() {
		id, ok := pick(scanner.Text())
		if !ok {
			continue
		}
		if count > 0 {
			builder.WriteByte(',')
		}
		builder.WriteString(id)
		count++
	}
	if count > 0 {
		builder.WriteByte('\n')
	}

	return builder.String(), count
}

// idGroup collects the ids whose rows are updated by the same columns.
type idGroup struct {
	fields string
	ids    strings.Builder
	count  int
}

func (g *idGroup) add(id string) {
	if g.count > 0 {
		g.ids.WriteByte(',')
	}
	g.ids.WriteString(id)
	g.count++
}

// extractUpdateIDs groups the ids by the updated columns, every group is two lines:
// the columns and the ids.
func extractUpdateIDs(r io.Reader) (string, int, int, error) {
	groups := make([]*idGroup, 0, 4)
	byFields := make(map[string]*idGroup)

	scanner := newSQLScanner(r)
	for scanner.Scan() {
		sql := scanner.Text()
		if sqlLineStart(sql) != "UPDATE" {
			continue
		}

		fields, ok := updateSetFields(sql)
		if !ok {
			continue
		}
		id, ok := whereID(sql)
		if !ok {
			continue
		}

		group, ok := byFields[fields]
		if !ok {
			group = &idGroup{fields: fields}
			byFields[fields] = group
			groups = append(groups, group)
		}
		group.add(id)
	}

	var builder strings.Builder
	total := 0
	for _, group := range groups {
		builder.WriteString(group.fields)
		builder.WriteByte('\n')
		builder.WriteString(group.ids.String())
		builder.WriteByte('\n')
		total += group.count
	}

	return builder.String(), total, len(groups), nil
}

// newSQLScanner creates a scanner which accepts a long sql line.
func newSQLScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSQLLineSize)

	return scanner
}

// previewContent returns the first lines of the content.
func previewContent(content string, lines int) string {
	scanner := newSQLScanner(strings.NewReader(content))

	var builder strings.Builder
	for i := 0; i < lines && scanner.Scan(); i++ {
		builder.WriteString(scanner.Text())
		builder.WriteByte('\n')
	}

	return builder.String()
}
