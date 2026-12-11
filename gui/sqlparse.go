package main

import "strings"

// 本文件是生成 SQL 的解析工具，只依赖 pkg/diff 生成的固定格式：
//
//	INSERT INTO `t`(`id`,`name`) VALUES (7,'a');
//	DELETE FROM `t` WHERE `id` = 10 AND `name` = 'x';
//	UPDATE `t` SET `a` = 1 WHERE `id` = 10 AND `name` = 'x';
//
// 只看行首关键字和括号/引号，不做完整的 SQL 语法分析。

// splitTopLevel splits the text by the separator which is not in a quote or a bracket.
func splitTopLevel(s string, sep byte) []string {
	parts := make([]string, 0, 4)
	var builder strings.Builder
	depth := 0
	inQuote := byte(0)

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			builder.WriteByte(c)
			if c == '\\' && inQuote != '`' && i+1 < len(s) {
				i++
				builder.WriteByte(s[i])
				continue
			}
			if c == inQuote {
				// '' is an escaped quote
				if inQuote == '\'' && i+1 < len(s) && s[i+1] == '\'' {
					i++
					builder.WriteByte(s[i])
					continue
				}
				inQuote = 0
			}
			continue
		}

		switch c {
		case '\'', '"', '`':
			inQuote = c
			builder.WriteByte(c)
		case '(':
			depth++
			builder.WriteByte(c)
		case ')':
			if depth > 0 {
				depth--
			}
			builder.WriteByte(c)
		case sep:
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(builder.String()))
				builder.Reset()
				continue
			}
			builder.WriteByte(c)
		default:
			builder.WriteByte(c)
		}
	}

	parts = append(parts, strings.TrimSpace(builder.String()))
	return parts
}

// matchParen returns the index of the ')' which matches the '(' at open, -1 if not found.
func matchParen(s string, open int) int {
	depth := 0
	inQuote := byte(0)

	for i := open; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == '\\' && inQuote != '`' {
				i++
				continue
			}
			if c == inQuote {
				if inQuote == '\'' && i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				inQuote = 0
			}
			continue
		}

		switch c {
		case '\'', '"', '`':
			inQuote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}

	return -1
}

// trimOuterParens removes the brackets which wrap the whole text.
func trimOuterParens(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > 1 && s[0] == '(' {
		if matchParen(s, 0) != len(s)-1 {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}

	return s
}

// trimIdentifier removes the blanks and the back quotes of a column name.
func trimIdentifier(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "`")
	s = strings.TrimSuffix(s, "`")

	return strings.TrimSpace(s)
}

// clauseAfter returns the text after the keyword, the trailing ';' is removed.
func clauseAfter(sql, keyword string) (string, bool) {
	index := strings.Index(strings.ToUpper(sql), strings.ToUpper(keyword))
	if index < 0 {
		return "", false
	}

	clause := strings.TrimSpace(sql[index+len(keyword):])
	clause = strings.TrimSuffix(clause, ";")

	return strings.TrimSpace(clause), true
}

// sqlLineStart returns the first keyword of the sql line.
func sqlLineStart(sql string) string {
	sql = strings.TrimSpace(sql)
	if index := strings.IndexAny(sql, " \t("); index > 0 {
		return strings.ToUpper(sql[:index])
	}

	return strings.ToUpper(sql)
}

// insertID returns the value of the column `id` in the insert sql.
func insertID(sql string) (string, bool) {
	if sqlLineStart(sql) != "INSERT" {
		return "", false
	}

	valuesIndex := strings.Index(strings.ToUpper(sql), " VALUES")
	if valuesIndex < 0 {
		return "", false
	}
	columnsPart := sql[:valuesIndex]
	valuesPart := sql[valuesIndex:]

	open := strings.LastIndex(columnsPart, "(")
	if open < 0 {
		return "", false
	}
	closeIndex := matchParen(columnsPart, open)
	if closeIndex < 0 {
		return "", false
	}

	idIndex := -1
	for i, column := range splitTopLevel(columnsPart[open+1:closeIndex], ',') {
		if strings.EqualFold(trimIdentifier(column), "id") {
			idIndex = i
			break
		}
	}
	if idIndex < 0 {
		return "", false
	}

	valueOpen := strings.Index(valuesPart, "(")
	if valueOpen < 0 {
		return "", false
	}
	valueClose := matchParen(valuesPart, valueOpen)
	if valueClose < 0 {
		return "", false
	}

	values := splitTopLevel(valuesPart[valueOpen+1:valueClose], ',')
	if idIndex >= len(values) {
		return "", false
	}

	return strings.TrimSpace(values[idIndex]), true
}

// whereID returns the value of the column `id` in the where clause, `id is NULL` returns NULL.
func whereID(sql string) (string, bool) {
	clause, ok := clauseAfter(sql, " WHERE ")
	if !ok {
		return "", false
	}

	for _, condition := range splitConditions(clause) {
		condition = trimOuterParens(condition)
		if condition == "" || strings.EqualFold(condition, "TRUE") {
			continue
		}

		column, value, ok := conditionValue(condition)
		if !ok || !strings.EqualFold(column, "id") {
			continue
		}

		return value, true
	}

	return "", false
}

// conditionValue splits one condition into the column and the literal value.
func conditionValue(condition string) (string, string, bool) {
	upper := strings.ToUpper(condition)
	if index := strings.Index(upper, " IS NULL"); index > 0 {
		column := trimIdentifier(condition[:index])
		if column == "" {
			return "", "", false
		}

		return column, "NULL", true
	}

	equal := strings.Index(condition, "=")
	if equal <= 0 {
		return "", "", false
	}
	column := trimIdentifier(condition[:equal])
	if column == "" || strings.ContainsAny(column, " <>!") {
		return "", "", false
	}

	return column, strings.TrimSpace(condition[equal+1:]), true
}

// updateSetFields returns the updated columns of the update sql, they are joined by ','.
func updateSetFields(sql string) (string, bool) {
	if sqlLineStart(sql) != "UPDATE" {
		return "", false
	}

	upper := strings.ToUpper(sql)
	setIndex := strings.Index(upper, " SET ")
	whereIndex := strings.Index(upper, " WHERE ")
	if setIndex < 0 || whereIndex < 0 || whereIndex <= setIndex {
		return "", false
	}

	columns := make([]string, 0, 4)
	for _, clause := range splitTopLevel(sql[setIndex+len(" SET "):whereIndex], ',') {
		equal := strings.Index(clause, "=")
		if equal <= 0 {
			continue
		}
		if column := trimIdentifier(clause[:equal]); column != "" {
			columns = append(columns, column)
		}
	}
	if len(columns) == 0 {
		return "", false
	}

	return strings.Join(columns, ","), true
}

// splitConditions splits the where clause by the top level ' AND '.
func splitConditions(clause string) []string {
	const separator = " AND "

	parts := make([]string, 0, 4)
	depth := 0
	inQuote := byte(0)
	start := 0

	for i := 0; i < len(clause); i++ {
		c := clause[i]
		if inQuote != 0 {
			if c == '\\' && inQuote != '`' {
				i++
				continue
			}
			if c == inQuote {
				if inQuote == '\'' && i+1 < len(clause) && clause[i+1] == '\'' {
					i++
					continue
				}
				inQuote = 0
			}
			continue
		}

		switch c {
		case '\'', '"', '`':
			inQuote = c
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && i+len(separator) <= len(clause) &&
				strings.EqualFold(clause[i:i+len(separator)], separator) {
				parts = append(parts, strings.TrimSpace(clause[start:i]))
				i += len(separator) - 1
				start = i + 1
			}
		}
	}

	parts = append(parts, strings.TrimSpace(clause[start:]))

	return parts
}
