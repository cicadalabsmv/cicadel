package paginate

import (
	"database/sql"

	"gorm.io/gorm"
)

var readOnlySnapshot = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}

// inTransaction reports a query already bound to a caller's transaction; its
// isolation level is then the caller's choice.
func inTransaction(db *gorm.DB) bool {
	committer, ok := db.Statement.ConnPool.(gorm.TxCommitter)
	return ok && committer != nil
}
