package migrations

import (
	"fmt"
	"reflect"
	"strings"
)

// validateOperation rejects missing and contradictory operation fields before SQL rendering.
func validateOperation(op Operation) error {
	if err := validIdentifier(op.Table); err != nil {
		return err
	}
	allowed := map[string]string{
		"create_table": "Definition", "create_join_table": "Definition", "add_column": "Column", "add_backfilled_column": "Column Backfill", "backfill_column": "Name Backfill",
		"create_index": "Index", "drop_index": "Index", "create_index_concurrently": "Index", "drop_index_concurrently": "Index", "add_unique": "Index", "drop_unique": "Index", "add_foreign_key": "ForeignKey", "drop_foreign_key": "ForeignKey",
		"add_check": "Check", "drop_check": "Check", "add_exclusion": "Exclusion", "drop_exclusion": "Exclusion", "add_identity": "Name Before Column", "drop_identity": "Name Before Column",
		"change_primary_key": "SourceState PrimaryKey Column Backfill", "rename_table": "To", "rename_column": "Name To", "rename_table_declared": "To RenameSequences", "rename_column_declared": "Name To RenameSequences",
		"drop_table": "Reason", "drop_column": "Column Reason", "alter_column": "Before Column Using ReverseUsing", "comment_table": "Comment PreviousComment", "comment_column": "Name Comment PreviousComment",
	}[op.Kind]
	if allowed == "" {
		return fmt.Errorf("unsupported operation %q", op.Kind)
	}
	fields := reflect.ValueOf(op)
	typ := fields.Type()
	for i := 0; i < fields.NumField(); i++ {
		name := typ.Field(i).Name
		if name == "Kind" || name == "Table" {
			continue
		}
		if !fields.Field(i).IsZero() && !strings.Contains(" "+allowed+" ", " "+name+" ") {
			return fmt.Errorf("%s: unexpected %s field", op.Kind, name)
		}
	}
	require := func(ok bool, detail string) error {
		if !ok {
			return fmt.Errorf("%s requires %s", op.Kind, detail)
		}
		return nil
	}
	switch op.Kind {
	case "create_table", "create_join_table":
		if err := require(op.Definition != nil && len(op.Definition.Columns) > 0, "nonempty table definition"); err != nil {
			return err
		}
		if op.Definition.Name != "" && op.Definition.Name != op.Table {
			return fmt.Errorf("%s definition names another table", op.Kind)
		}
		primary := 0
		names := map[string]bool{}
		for _, col := range op.Definition.Columns {
			if names[col.Name] {
				return fmt.Errorf("%s: duplicate column %s", op.Kind, col.Name)
			}
			names[col.Name] = true
			if col.Primary {
				primary++
			}
			if err := validIdentifier(col.Name); err != nil {
				return err
			}
			if _, err := columnSQL(col); err != nil {
				return err
			}
		}
		if primary == 0 {
			return fmt.Errorf("%s requires a primary key", op.Kind)
		}
		if op.Kind == "create_join_table" {
			for i := range op.Definition.Indexes {
				if err := validateOperation(Operation{Kind: "create_index", Table: op.Table, Index: &op.Definition.Indexes[i]}); err != nil {
					return err
				}
				for j, name := range op.Definition.Indexes[i].Columns {
					if j < len(op.Definition.Indexes[i].Expressions) && op.Definition.Indexes[i].Expressions[j] != "" {
						continue
					}
					if !names[name] {
						return fmt.Errorf("join index refers to unknown column %s", name)
					}
				}
			}
			for i := range op.Definition.ForeignKeys {
				if err := validateOperation(Operation{Kind: "add_foreign_key", Table: op.Table, ForeignKey: &op.Definition.ForeignKeys[i]}); err != nil {
					return err
				}
				for _, name := range op.Definition.ForeignKeys[i].columns() {
					if !names[name] {
						return fmt.Errorf("join foreign key refers to unknown column %s", name)
					}
				}
			}
			for i := range op.Definition.Checks {
				if err := validateOperation(Operation{Kind: "add_check", Table: op.Table, Check: &op.Definition.Checks[i]}); err != nil {
					return err
				}
			}
			for i := range op.Definition.Exclusions {
				if err := validateOperation(Operation{Kind: "add_exclusion", Table: op.Table, Exclusion: &op.Definition.Exclusions[i]}); err != nil {
					return err
				}
			}
		}
	case "add_column", "add_backfilled_column", "drop_column":
		if err := require(op.Column != nil, "column definition"); err != nil {
			return err
		}
		if op.Kind == "drop_column" && op.Reason == "" {
			return fmt.Errorf("drop_column requires data-loss reason")
		}
		if _, err := columnSQL(*op.Column); err != nil {
			return err
		}
		if op.Kind != "drop_column" && (op.Column.Primary || op.Column.Identity || op.Column.Serial) {
			return fmt.Errorf("%s cannot introduce a primary or identity column", op.Kind)
		}
	case "add_identity", "drop_identity":
		if err := require(op.Before != nil && op.Column != nil, "before and after column definitions"); err != nil {
			return err
		}
		if _, err := columnSQL(*op.Before); err != nil {
			return err
		}
		if _, err := columnSQL(*op.Column); err != nil {
			return err
		}
		if err := validIdentifier(op.Name); err != nil {
			return err
		}
		if op.Before.Name != op.Name || op.Column.Name != op.Name || op.Before.Type != op.Column.Type || op.Before.Primary != op.Column.Primary || !op.Column.Primary || !op.Column.NotNull || op.Before.Serial || op.Column.Serial {
			return fmt.Errorf("%s: contradictory identity transition", op.Kind)
		}
		expected := *op.Before
		expected.Identity = op.Column.Identity
		if !reflect.DeepEqual(expected, *op.Column) || op.Before.Default != nil {
			return fmt.Errorf("%s: identity transition changes another column property", op.Kind)
		}
		if op.Kind == "add_identity" && (op.Before.Identity || !op.Column.Identity) || op.Kind == "drop_identity" && (!op.Before.Identity || op.Column.Identity) {
			return fmt.Errorf("%s: contradictory identity transition", op.Kind)
		}
	case "alter_column":
		if err := require(op.Before != nil && op.Column != nil, "before and after columns"); err != nil {
			return err
		}
		if op.Before.Name != op.Column.Name || op.Before.Primary != op.Column.Primary || op.Before.Identity != op.Column.Identity || op.Before.Serial != op.Column.Serial {
			return fmt.Errorf("alter_column cannot change name, primary key or identity")
		}
	case "create_index", "drop_index", "create_index_concurrently", "drop_index_concurrently", "add_unique", "drop_unique":
		if err := require(op.Index != nil, "index definition"); err != nil {
			return err
		}
		if err := op.Index.validate(); err != nil {
			return err
		}
		if err := validIdentifier(op.Index.Name); err != nil {
			return err
		}
		if len(op.Index.Columns) == 0 {
			return fmt.Errorf("%s requires index columns", op.Kind)
		}
		for i, name := range op.Index.Columns {
			if i < len(op.Index.Expressions) && op.Index.Expressions[i] != "" {
				continue
			}
			if err := validIdentifier(name); err != nil {
				return err
			}
		}
		if (op.Kind == "add_unique" || op.Kind == "drop_unique") && (!op.Index.Constraint || !op.Index.Unique) {
			return fmt.Errorf("%s requires a unique constraint", op.Kind)
		}
		if (op.Kind == "create_index_concurrently" || op.Kind == "drop_index_concurrently") && op.Index.Constraint {
			return fmt.Errorf("%s requires a standalone index", op.Kind)
		}
	case "add_foreign_key", "drop_foreign_key":
		if err := require(op.ForeignKey != nil, "foreign key definition"); err != nil {
			return err
		}
		fk := op.ForeignKey
		if err := validIdentifier(fk.Name); err != nil {
			return err
		}
		if err := validIdentifier(fk.Table); err != nil {
			return err
		}
		if len(fk.columns()) != len(fk.references()) || len(fk.columns()) == 0 || fk.InitiallyDeferred && !fk.Deferrable {
			return fmt.Errorf("%s: invalid foreign key", op.Kind)
		}
		if (len(fk.Columns) > 0 && fk.Column != "") || (len(fk.References) > 0 && fk.Reference != "") {
			return fmt.Errorf("%s: ambiguous foreign key encoding", op.Kind)
		}
		for _, n := range append(fk.columns(), fk.references()...) {
			if err := validIdentifier(n); err != nil {
				return err
			}
		}
		for _, action := range []string{fk.OnDelete, fk.OnUpdate} {
			switch action {
			case "", "CASCADE", "RESTRICT", "NO ACTION", "SET NULL", "SET DEFAULT":
			default:
				return fmt.Errorf("unsupported foreign key action %q", action)
			}
		}
	case "add_check", "drop_check":
		if err := require(op.Check != nil, "check definition"); err != nil {
			return err
		}
		if err := validIdentifier(op.Check.Name); err != nil {
			return err
		}
		if strings.TrimSpace(op.Check.Expression) == "" || strings.ContainsAny(op.Check.Expression, ";\x00") {
			return fmt.Errorf("invalid check expression")
		}
	case "add_exclusion", "drop_exclusion":
		if err := require(op.Exclusion != nil, "exclusion definition"); err != nil {
			return err
		}
		if err := op.Exclusion.validate(); err != nil {
			return err
		}
	case "drop_table":
		if err := require(op.Reason != "", "data-loss reason"); err != nil {
			return err
		}
	case "rename_table", "rename_table_declared":
		if err := validIdentifier(op.To); err != nil {
			return err
		}
		if op.To == op.Table {
			return fmt.Errorf("%s: source equals target", op.Kind)
		}
	case "rename_column", "rename_column_declared":
		if err := validIdentifier(op.Name); err != nil {
			return err
		}
		if err := validIdentifier(op.To); err != nil {
			return err
		}
		if op.Name == op.To {
			return fmt.Errorf("%s: source equals target", op.Kind)
		}
	case "backfill_column", "comment_column":
		if err := validIdentifier(op.Name); err != nil {
			return err
		}
	case "change_primary_key":
		if err := require(op.SourceState != nil && len(op.PrimaryKey) > 0, "source state and target key"); err != nil {
			return err
		}
		if err := op.SourceState.validate(); err != nil {
			return err
		}
	}
	return nil
}
