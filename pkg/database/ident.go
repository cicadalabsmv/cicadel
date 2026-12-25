package database

import (
	"fmt"
	"strings"
)

// MaxIdentBytes is PostgreSQL's NAMEDATALEN - 1 identifier length limit.
const MaxIdentBytes = 63

// ValidIdent reports whether name is a safe PostgreSQL identifier consisting
// of 1..63 ASCII characters starting with a letter or underscore and followed
// by letters, digits, underscores, or '$'.
func ValidIdent(name string) bool {
	if len(name) == 0 || len(name) > MaxIdentBytes {
		return false
	}
	first := name[0]
	if !(('a' <= first && first <= 'z') || ('A' <= first && first <= 'Z') || first == '_') {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !(('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') || c == '_' || c == '$') {
			return false
		}
	}
	return true
}

// QuoteIdent validates name with ValidIdent and returns it double-quoted for
// safe interpolation as a PostgreSQL schema, table, column, or index identifier
// in raw SQL escape hatches.
func QuoteIdent(name string) (string, error) {
	if !ValidIdent(name) {
		return "", fmt.Errorf("database: invalid PostgreSQL identifier")
	}
	return `"` + name + `"`, nil
}

// QuoteQualified validates 1 to 3 identifier parts (such as schema, table,
// column) and joins them as double-quoted PostgreSQL identifiers (for example
// `"public"."articles"`).
func QuoteQualified(parts ...string) (string, error) {
	if len(parts) == 0 || len(parts) > 3 {
		return "", fmt.Errorf("database: qualified identifier must have 1 to 3 parts")
	}
	quoted := make([]string, len(parts))
	for i, p := range parts {
		q, err := QuoteIdent(p)
		if err != nil {
			return "", err
		}
		quoted[i] = q
	}
	return strings.Join(quoted, "."), nil
}
