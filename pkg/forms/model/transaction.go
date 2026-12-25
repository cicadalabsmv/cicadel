package model

import (
	"fmt"
	"gorm.io/gorm"
)

// InTransaction returns a definition using an existing GORM transaction. Saves
// use nested savepoints; returned models are provisional until the caller commits
// the outer transaction. The transaction must use the same database and naming
// configuration as the definition. This enables atomic multi-form workflows.
// Start tx with database.Atomic so database.OnCommit hooks registered by the
// saves run after the outer commit; a save that fails discards its hooks.
func (f *Form[T]) InTransaction(tx *gorm.DB) (*Form[T], error) {
	if tx == nil || tx.Statement == nil || tx.Dialector == nil || (tx.Dialector.Name() != "postgres" && tx.Dialector.Name() != "sqlite") {
		return nil, fmt.Errorf("a PostgreSQL or SQLite transaction is required")
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return nil, fmt.Errorf("an active transaction is required")
	}
	copy := *f
	copy.db = tx
	return &copy, nil
}
