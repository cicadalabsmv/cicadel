package migrations

import (
	"fmt"
	"strings"
	"unicode"
)

// validateDataSQL limits authored data declarations to transactional DML. It is
// a conservative lexical guard, not a sandbox: trusted SQL can call functions.
// In particular transaction commands must never escape the runner's transaction.
func validateDataSQL(sql string) error { return validateAuthoredSQL(sql, false) }
func validateAuthoredSQL(sql string, schema bool) error {
	first := true
	for i := 0; i < len(sql); {
		ch := sql[i]
		if unicode.IsSpace(rune(ch)) {
			i++
			continue
		}
		if strings.HasPrefix(sql[i:], "--") {
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				break
			}
			i += end + 1
			continue
		}
		if strings.HasPrefix(sql[i:], "/*") {
			i += 2
			depth := 1
			for i < len(sql) && depth > 0 {
				if strings.HasPrefix(sql[i:], "/*") {
					depth++
					i += 2
				} else if strings.HasPrefix(sql[i:], "*/") {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth != 0 {
				return fmt.Errorf("unterminated SQL comment")
			}
			continue
		}
		if ch == ';' {
			first = true
			i++
			continue
		}
		if first {
			start := i
			for i < len(sql) && ((sql[i] >= 'a' && sql[i] <= 'z') || (sql[i] >= 'A' && sql[i] <= 'Z')) {
				i++
			}
			keyword := strings.ToUpper(sql[start:i])
			switch keyword {
			case "INSERT", "UPDATE", "DELETE", "SELECT", "WITH":
			case "CREATE", "ALTER", "DROP", "COMMENT", "TRUNCATE":
				if !schema {
					return fmt.Errorf("schema SQL requires an explicit historical schema declaration")
				}
				if strings.Contains(strings.ToUpper(sql), "CONCURRENTLY") {
					return fmt.Errorf("nontransactional concurrent DDL is not supported by the transactional runner")
				}
			default:
				return fmt.Errorf("data SQL requires transactional INSERT/UPDATE/DELETE/SELECT/WITH; found %q", keyword)
			}
			first = false
			continue
		}
		if ch == '\'' || ch == '"' {
			delimiter := ch
			i++
			closed := false
			for i < len(sql) {
				if sql[i] == '\\' {
					return fmt.Errorf("backslash escapes in authored data SQL are unsupported; use dollar-quoted strings")
				}
				if sql[i] == delimiter {
					if i+1 < len(sql) && sql[i+1] == delimiter {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return fmt.Errorf("unterminated SQL quote")
			}
			continue
		}
		if ch == '$' {
			j := i + 1
			for j < len(sql) && ((sql[j] >= 'a' && sql[j] <= 'z') || (sql[j] >= 'A' && sql[j] <= 'Z') || (sql[j] >= '0' && sql[j] <= '9') || sql[j] == '_') {
				j++
			}
			if j < len(sql) && sql[j] == '$' {
				delimiter := sql[i : j+1]
				end := strings.Index(sql[j+1:], delimiter)
				if end < 0 {
					return fmt.Errorf("unterminated SQL dollar quote")
				}
				i = j + 1 + end + len(delimiter)
				continue
			}
		}
		i++
	}
	return nil
}
