package accounts

import (
	"gorm.io/gorm"
	"strings"
)

// lockedSelect runs inside a transaction. The SQLite connector acquires
// the writer reservation at BEGIN IMMEDIATE, before the first read.
func lockedSelect(tx *gorm.DB, query string) string {
	if tx.Dialector.Name() == "sqlite" {
		return query
	}
	return query + " FOR UPDATE"
}

// sessionSQL handles only the fixed interval expressions used by session
// queries. Bind values stay in the same order on both providers.
func sessionSQL(db *gorm.DB, query string) string {
	if db.Dialector.Name() != "sqlite" {
		return query
	}
	return strings.NewReplacer(
		"now() - (?::double precision * interval '1 second')", "datetime('now', '-' || ? || ' seconds')",
		"now()-(?::double precision*interval '1 second')", "datetime('now', '-' || ? || ' seconds')",
		"now()-interval '1 hour'", "datetime('now','-1 hour')",
		"?::double precision", "?",
		"now()", "CURRENT_TIMESTAMP",
		" FOR UPDATE OF u", "",
	).Replace(query)
}
