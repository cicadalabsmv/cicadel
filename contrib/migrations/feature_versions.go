package migrations

import "fmt"

// OperationMinimumVersion is the server floor for each supported operation.
// The current operation grammar is available on every supported server; options
// with a newer floor are checked separately.
var OperationMinimumVersion = map[string]int{
	"create_table": 14, "create_join_table": 14, "add_column": 14, "add_backfilled_column": 14, "backfill_column": 14,
	"create_index": 14, "drop_index": 14, "create_index_concurrently": 14, "drop_index_concurrently": 14,
	"add_unique": 14, "drop_unique": 14, "add_foreign_key": 14, "drop_foreign_key": 14,
	"add_check": 14, "drop_check": 14, "add_exclusion": 14, "drop_exclusion": 14,
	"change_primary_key": 14, "add_identity": 14, "drop_identity": 14,
	"rename_table": 14, "rename_column": 14, "rename_table_declared": 14, "rename_column_declared": 14,
	"drop_table": 14, "drop_column": 14, "alter_column": 14, "comment_table": 14, "comment_column": 14,
}

// validatePendingFeatures is pure so each supported server version can be
// exercised without running multiple PostgreSQL instances.
func validatePendingFeatures(steps []Step, serverVersion int) error {
	// Only pending operations are checked; with nothing to execute, no server
	// version is refused (v0.5.3 had no version gate).
	if len(steps) == 0 {
		return nil
	}
	if err := ValidateServerVersion(serverVersion); err != nil {
		return err
	}
	for _, step := range steps {
		for _, op := range step.Migration.Operations {
			floor, ok := OperationMinimumVersion[op.Kind]
			if !ok {
				return fmt.Errorf("migration %s operation %s has no PostgreSQL version declaration", step.Migration.Ref, op.Kind)
			}
			if serverVersion/10000 < floor {
				return fmt.Errorf("migration %s operation %s requires PostgreSQL %d for %s", step.Migration.Ref, op.Kind, floor, op.Kind)
			}
			check := func(idx Index) error {
				if idx.NullsNotDistinct && serverVersion < 150000 {
					return fmt.Errorf("migration %s operation %s feature NULLS NOT DISTINCT requires PostgreSQL 15", step.Migration.Ref, op.Kind)
				}
				return nil
			}
			if op.Index != nil {
				if err := check(*op.Index); err != nil {
					return err
				}
			}
			if op.Definition != nil {
				for _, idx := range op.Definition.Indexes {
					if err := check(idx); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}
