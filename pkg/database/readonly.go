package database

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"gorm.io/gorm"
)

var readOnlyGuardSeq atomic.Uint64

// ReadOnlyGuard enforces read-only execution on an already-open *gorm.DB handle
// until cleanup is called.
//
// On SQLite, it enables PRAGMA query_only = ON on the underlying connection and
// registers reversible GORM callbacks blocking Create, Update, Delete, and Raw
// write SQL. cleanup removes the callbacks and restores the previous
// query_only setting.
//
// On PostgreSQL, it registers reversible GORM callbacks blocking Create,
// Update, Delete, and Raw write SQL. For pool-wide PostgreSQL protocol-level
// enforcement (including direct database/sql or pgxpool callers), open the
// handle with OpenReadOnly or OpenAliasesReadOnly.
func ReadOnlyGuard(db *gorm.DB) (cleanup func() error, err error) {
	if db == nil {
		return func() error { return nil }, errors.New("database: nil database handle")
	}

	id := readOnlyGuardSeq.Add(1)
	cbCreate := fmt.Sprintf("cicadel:readonly:%d:create", id)
	cbUpdate := fmt.Sprintf("cicadel:readonly:%d:update", id)
	cbDelete := fmt.Sprintf("cicadel:readonly:%d:delete", id)
	cbRaw := fmt.Sprintf("cicadel:readonly:%d:raw", id)

	isSQLite := Dialect(db) == "sqlite"
	var prevQueryOnly int
	if isSQLite {
		sqlDB, sqlErr := db.DB()
		if sqlErr != nil {
			return func() error { return nil }, fmt.Errorf("database: read-only guard: %w", sqlErr)
		}
		if scanErr := sqlDB.QueryRow("PRAGMA query_only").Scan(&prevQueryOnly); scanErr != nil {
			prevQueryOnly = 0
		}
		if _, execErr := sqlDB.Exec("PRAGMA query_only = ON"); execErr != nil {
			return func() error { return nil }, fmt.Errorf("database: enable sqlite query_only: %w", execErr)
		}
	}

	blockWrite := func(tx *gorm.DB) {
		_ = tx.AddError(ErrReadOnly)
	}
	blockRawWrite := func(tx *gorm.DB) {
		if tx.Error != nil {
			return
		}
		sqlText := tx.Statement.SQL.String()
		if !isReadOnlySQL(sqlText) {
			_ = tx.AddError(ErrReadOnly)
		}
	}

	type reg struct {
		fn     func() error
		remove func() error
	}
	regs := []reg{
		{
			fn:     func() error { return db.Callback().Create().Before("gorm:before_create").Register(cbCreate, blockWrite) },
			remove: func() error { return db.Callback().Create().Remove(cbCreate) },
		},
		{
			fn:     func() error { return db.Callback().Update().Before("gorm:before_update").Register(cbUpdate, blockWrite) },
			remove: func() error { return db.Callback().Update().Remove(cbUpdate) },
		},
		{
			fn:     func() error { return db.Callback().Delete().Before("gorm:before_delete").Register(cbDelete, blockWrite) },
			remove: func() error { return db.Callback().Delete().Remove(cbDelete) },
		},
		{
			fn:     func() error { return db.Callback().Raw().Before("gorm:raw").Register(cbRaw, blockRawWrite) },
			remove: func() error { return db.Callback().Raw().Remove(cbRaw) },
		},
	}

	registered := 0
	for _, r := range regs {
		if regErr := r.fn(); regErr != nil {
			for i := registered - 1; i >= 0; i-- {
				_ = regs[i].remove()
			}
			if isSQLite && prevQueryOnly == 0 {
				if sqlDB, sqlErr := db.DB(); sqlErr == nil {
					_, _ = sqlDB.Exec("PRAGMA query_only = OFF")
				}
			}
			return func() error { return nil }, fmt.Errorf("database: register read-only callback: %w", regErr)
		}
		registered++
	}

	var once sync.Once
	var cleanupErr error
	cleanup = func() error {
		once.Do(func() {
			for i := len(regs) - 1; i >= 0; i-- {
				if rmErr := regs[i].remove(); rmErr != nil {
					cleanupErr = errors.Join(cleanupErr, rmErr)
				}
			}
			if isSQLite && prevQueryOnly == 0 {
				sqlDB, sqlErr := db.DB()
				if sqlErr != nil {
					cleanupErr = errors.Join(cleanupErr, sqlErr)
					return
				}
				if _, execErr := sqlDB.Exec("PRAGMA query_only = OFF"); execErr != nil {
					cleanupErr = errors.Join(cleanupErr, execErr)
				}
			}
		})
		return cleanupErr
	}
	return cleanup, nil
}

var (
	writeKeywordRe   = regexp.MustCompile(`(?i)\b(insert|update|delete|merge|create|alter|drop|truncate|replace|vacuum|reindex|copy|grant|revoke|lock|do|call|attach|detach)\b`)
	pragmaMutateRe   = regexp.MustCompile(`(?i)^pragma\s+(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)(.*)$`)
	selectIntoRe     = regexp.MustCompile(`(?i)\bselect\b.*\binto\b`)
	forUpdateShareRe = regexp.MustCompile(`(?i)\bfor\s+(?:no\s+key\s+)?update\b`)
)

// isReadOnlySQL reports whether every SQL statement in raw is read-only.
// Comments and string literals are stripped before keyword inspection so
// write keywords inside data values are ignored while comments cannot hide
// leading write verbs.
func isReadOnlySQL(raw string) bool {
	cleaned := stripSQLCommentsAndLiterals(raw)
	stmts := strings.Split(cleaned, ";")
	sawStmt := false
	for _, stmt := range stmts {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		sawStmt = true
		if !isReadOnlyStatement(stmt) {
			return false
		}
	}
	return sawStmt
}

func isReadOnlyStatement(stmt string) bool {
	fields := strings.Fields(stmt)
	if len(fields) == 0 {
		return true
	}
	verb := strings.ToUpper(fields[0])
	switch verb {
	case "SELECT":
		return !selectIntoRe.MatchString(stmt) && !forUpdateShareRe.MatchString(stmt)
	case "VALUES", "SHOW", "TABLE":
		return true
	case "WITH":
		return !writeKeywordRe.MatchString(stmt) && !forUpdateShareRe.MatchString(stmt)
	case "EXPLAIN":
		return !writeKeywordRe.MatchString(stmt)
	case "PRAGMA":
		m := pragmaMutateRe.FindStringSubmatch(stmt)
		if m == nil {
			return false
		}
		name := strings.ToLower(m[1])
		rest := strings.TrimSpace(m[2])
		if name == "query_only" || strings.Contains(rest, "=") {
			return false
		}
		// Allow parameterless reads (PRAGMA journal_mode) and metadata table_info(...)
		if rest == "" {
			return true
		}
		return strings.HasPrefix(name, "table_") || strings.HasPrefix(name, "index_") || name == "foreign_key_list" || name == "database_list"
	default:
		return false
	}
}

func stripSQLCommentsAndLiterals(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		switch {
		case s[i] == '-' && i+1 < n && s[i+1] == '-':
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case s[i] == '/' && i+1 < n && s[i+1] == '*':
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			b.WriteByte(' ')
		case s[i] == '\'':
			i++
			for i < n {
				if s[i] == '\'' {
					if i+1 < n && s[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteByte(' ')
		case s[i] == '$':
			// Check for PostgreSQL dollar-quoted string $tag$...$tag$
			endTag := i + 1
			for endTag < n && (s[endTag] == '_' || (s[endTag] >= 'a' && s[endTag] <= 'z') || (s[endTag] >= 'A' && s[endTag] <= 'Z') || (endTag > i+1 && s[endTag] >= '0' && s[endTag] <= '9')) {
				endTag++
			}
			if endTag < n && s[endTag] == '$' {
				tag := s[i : endTag+1]
				if closeIdx := strings.Index(s[endTag+1:], tag); closeIdx >= 0 {
					i = endTag + 1 + closeIdx + len(tag)
					b.WriteByte(' ')
					continue
				}
			}
			b.WriteByte(s[i])
			i++
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}
