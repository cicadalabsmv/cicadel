package migrations

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

type Operation struct {
	Kind            string
	Table           string
	Name            string
	To              string
	Comment         string
	PreviousComment *string
	Before          *Column
	Using           string
	ReverseUsing    string
	Reason          string
	Definition      *Table
	Column          *Column
	Index           *Index
	ForeignKey      *ForeignKey
	Check           *CheckConstraint
	Exclusion       *ExclusionConstraint
	Backfill        string
	PrimaryKey      []string
	// SourceState is updated by a declared primary-key transition.
	SourceState     *State
	RenameSequences []string
}

// Diff supports create-table, additive columns/indexes and belongs-to constraints.
// Removal, rename and alteration must never be guessed from missing declarations.
func Diff(before, after State) ([]Operation, error) {
	if len(before.Tables) > 0 {
		if e := before.validate(); e != nil {
			return nil, e
		}
	}
	if e := after.validate(); e != nil {
		return nil, e
	}
	old := map[string]Table{}
	current := map[string]Table{}
	for _, t := range before.Tables {
		old[t.Name] = t
	}
	for _, t := range after.Tables {
		current[t.Name] = t
	}
	oldNames := make([]string, 0, len(old))
	for name := range old {
		oldNames = append(oldNames, name)
	}
	sort.Strings(oldNames)
	for _, name := range oldNames {
		if _, ok := current[name]; !ok {
			return nil, fmt.Errorf("removing/renaming table %s is not supported; no migration was generated", name)
		}
	}
	var creates, columns, indexes, foreign []Operation
	for _, table := range after.Tables {
		previous, exists := old[table.Name]
		if !exists {
			copy := table
			creates = append(creates, Operation{Kind: "create_table", Table: table.Name, Definition: &copy})
		}
		oldColumns := map[string]Column{}
		for _, c := range previous.Columns {
			oldColumns[c.Name] = c
		}
		newColumns := map[string]bool{}
		for _, col := range table.Columns {
			newColumns[col.Name] = true
			if prior, ok := oldColumns[col.Name]; ok {
				if !reflect.DeepEqual(prior, col) {
					if prior.Primary != col.Primary || prior.Identity != col.Identity {
						return nil, fmt.Errorf("primary key change on %s requires a change_primary_key declaration", table.Name)
					}
					return nil, fmt.Errorf("altering column %s.%s is not supported", table.Name, col.Name)
				}
			} else if exists {
				if col.Primary || col.Identity {
					return nil, fmt.Errorf("adding primary/identity column to %s requires a change_primary_key declaration", table.Name)
				}
				if col.NotNull && col.Default == nil {
					return nil, fmt.Errorf("new non-null column %s.%s requires an explicit scalar default; backfill intent cannot be inferred", table.Name, col.Name)
				}
				copy := col
				columns = append(columns, Operation{Kind: "add_column", Table: table.Name, Column: &copy})
			}
		}
		columnNames := make([]string, 0, len(oldColumns))
		for name := range oldColumns {
			columnNames = append(columnNames, name)
		}
		sort.Strings(columnNames)
		for _, name := range columnNames {
			if !newColumns[name] {
				return nil, fmt.Errorf("removing/renaming column %s.%s is not supported", table.Name, name)
			}
		}
		oldIndexes := map[string]Index{}
		for _, idx := range previous.Indexes {
			oldIndexes[idx.Name] = idx
		}
		for _, idx := range table.Indexes {
			if prior, ok := oldIndexes[idx.Name]; ok {
				if !reflect.DeepEqual(prior, idx) {
					return nil, fmt.Errorf("altering index %s is not supported", idx.Name)
				}
				delete(oldIndexes, idx.Name)
			} else {
				copy := idx
				indexes = append(indexes, Operation{Kind: "create_index", Table: table.Name, Index: &copy})
			}
		}
		if len(oldIndexes) > 0 {
			return nil, fmt.Errorf("removing/renaming indexes on %s is not supported", table.Name)
		}
		oldChecks := map[string]CheckConstraint{}
		for _, check := range previous.Checks {
			oldChecks[check.Name] = check
		}
		for _, check := range table.Checks {
			if prior, ok := oldChecks[check.Name]; ok {
				if prior != check {
					return nil, fmt.Errorf("drop changed check %s explicitly", check.Name)
				}
				delete(oldChecks, check.Name)
			} else {
				copy := check
				foreign = append(foreign, Operation{Kind: "add_check", Table: table.Name, Check: &copy})
			}
		}
		if len(oldChecks) > 0 {
			return nil, fmt.Errorf("drop checks on %s explicitly", table.Name)
		}
		oldExclusions := map[string]ExclusionConstraint{}
		for _, e := range previous.Exclusions {
			oldExclusions[e.Name] = e
		}
		for _, e := range table.Exclusions {
			if prior, ok := oldExclusions[e.Name]; ok {
				if !reflect.DeepEqual(prior, e) {
					return nil, fmt.Errorf("drop changed exclusion %s explicitly", e.Name)
				}
				delete(oldExclusions, e.Name)
			} else {
				copy := e
				foreign = append(foreign, Operation{Kind: "add_exclusion", Table: table.Name, Exclusion: &copy})
			}
		}
		if len(oldExclusions) > 0 {
			return nil, fmt.Errorf("drop exclusions on %s explicitly", table.Name)
		}
		oldFK := map[string]ForeignKey{}
		for _, fk := range previous.ForeignKeys {
			oldFK[fk.Name] = fk
		}
		for _, fk := range table.ForeignKeys {
			if prior, ok := oldFK[fk.Name]; ok {
				if !reflect.DeepEqual(prior, fk) {
					return nil, fmt.Errorf("altering foreign key %s is not supported", fk.Name)
				}
				delete(oldFK, fk.Name)
			} else {
				copy := fk
				foreign = append(foreign, Operation{Kind: "add_foreign_key", Table: table.Name, ForeignKey: &copy})
			}
		}
		if len(oldFK) > 0 {
			return nil, fmt.Errorf("removing foreign keys on %s is not supported", table.Name)
		}
	}
	return append(append(append(creates, columns...), indexes...), foreign...), nil
}
func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func quoteComment(s string) string {
	if s == "" {
		return "NULL"
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
func literalSQL(l Literal) (string, error) {
	switch l.Kind {
	case "expression":
		if value, err := canonicalExpression(l.Value); err == nil && value == l.Value {
			return value, nil
		}
	case "string":
		if strings.ContainsAny(l.Value, "\x00\r\n") {
			return "", fmt.Errorf("unsupported control characters in default")
		}
		return "'" + strings.ReplaceAll(l.Value, "'", "''") + "'", nil
	case "bool":
		if l.Value == "true" || l.Value == "false" {
			return strings.ToUpper(l.Value), nil
		}
	case "integer":
		if _, e := strconv.ParseInt(l.Value, 10, 64); e == nil {
			return l.Value, nil
		}
	case "numeric":
		if numericLiteral.MatchString(l.Value) {
			return l.Value, nil
		}
	case "float":
		f, e := strconv.ParseFloat(l.Value, 64)
		if e == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return l.Value, nil
		}
	}
	return "", fmt.Errorf("invalid default literal")
}
func columnSQL(c Column) (string, error) {
	types := map[string]string{"int16": "SMALLINT", "int32": "INTEGER", "int64": "BIGINT", "bool": "BOOLEAN", "text": "TEXT", "time": "TIMESTAMPTZ", "bytes": "BYTEA", "float64": "DOUBLE PRECISION"}
	typ, ok := types[c.Type]
	if c.Type == "custom" {
		if c.Custom == nil {
			return "", fmt.Errorf("missing custom type metadata")
		}
		if err := c.Custom.validate(); err != nil {
			return "", err
		}
		typ = c.Custom.SQL
		ok = true
	} else if c.Custom != nil {
		return "", fmt.Errorf("unexpected custom type metadata")
	}
	if c.Type == "varchar" && c.Size > 0 && c.Size <= 10485760 {
		typ = fmt.Sprintf("VARCHAR(%d)", c.Size)
		ok = true
	}
	if !ok {
		return "", fmt.Errorf("unsupported column type %q", c.Type)
	}
	if c.Type != "varchar" && c.Size != 0 {
		return "", fmt.Errorf("unsupported size")
	}
	if c.Serial {
		if c.Identity || c.Default != nil || !c.Primary {
			return "", fmt.Errorf("invalid serial column")
		}
		serials := map[string]string{"int16": "SMALLSERIAL", "int32": "SERIAL", "int64": "BIGSERIAL"}
		var ok bool
		typ, ok = serials[c.Type]
		if !ok {
			return "", fmt.Errorf("invalid serial type")
		}
	}
	s := quote(c.Name) + " " + typ
	if c.Identity {
		if !c.Primary || !strings.HasPrefix(c.Type, "int") || c.Default != nil {
			return "", fmt.Errorf("invalid identity column")
		}
		s += " GENERATED BY DEFAULT AS IDENTITY"
	}
	if c.NotNull {
		s += " NOT NULL"
	}
	if c.Default != nil {
		v, e := literalSQL(*c.Default)
		if e != nil {
			return "", e
		}
		s += " DEFAULT " + v
	}
	if c.Primary {
		if !c.NotNull {
			return "", fmt.Errorf("primary key must not be nullable")
		}
		s += " PRIMARY KEY"
	}
	return s, nil
}

func identityClause(table, column string) string {
	clause := "GENERATED BY DEFAULT AS IDENTITY"
	if sequenceName(table, column) != table+"_"+column+"_seq" {
		clause += " (SEQUENCE NAME " + quote(sequenceName(table, column)) + ")"
	}
	return clause
}

// PostgreSQL renders validated operations without connecting to a database.
func postgresSQL(ops []Operation) (up, down string, err error) {
	var forward, reverse []string
	for _, op := range ops {
		if err := validIdentifier(op.Table); err != nil {
			return "", "", err
		}
		var u, d string
		switch op.Kind {
		case "create_join_table":
			if op.Definition == nil {
				return "", "", fmt.Errorf("create_join_table requires a table definition")
			}
			parts := []Operation{{Kind: "create_table", Table: op.Table, Definition: op.Definition}}
			for i := range op.Definition.Indexes {
				parts = append(parts, Operation{Kind: "create_index", Table: op.Table, Index: &op.Definition.Indexes[i]})
			}
			for i := range op.Definition.ForeignKeys {
				parts = append(parts, Operation{Kind: "add_foreign_key", Table: op.Table, ForeignKey: &op.Definition.ForeignKeys[i]})
			}
			for i := range op.Definition.Checks {
				parts = append(parts, Operation{Kind: "add_check", Table: op.Table, Check: &op.Definition.Checks[i]})
			}
			for i := range op.Definition.Exclusions {
				parts = append(parts, Operation{Kind: "add_exclusion", Table: op.Table, Exclusion: &op.Definition.Exclusions[i]})
			}
			u, d, err = postgresSQL(parts)
			if err != nil {
				return "", "", err
			}
		case "add_unique", "drop_unique":
			if op.Index == nil || !op.Index.Unique || !op.Index.Constraint {
				return "", "", fmt.Errorf("%s requires a unique constraint definition", op.Kind)
			}
			if err := op.Index.validate(); err != nil {
				return "", "", err
			}
			u, d = indexSQL(op.Table, *op.Index)
			if op.Kind == "drop_unique" {
				u, d = d, u
			}
		case "create_index_concurrently", "drop_index_concurrently":
			if op.Index == nil || op.Index.Constraint {
				return "", "", fmt.Errorf("%s requires a standalone index", op.Kind)
			}
			if err := op.Index.validate(); err != nil {
				return "", "", err
			}
			u, d = indexSQL(op.Table, *op.Index)
			u = strings.Replace(u, "INDEX ", "INDEX CONCURRENTLY ", 1)
			d = strings.Replace(d, "INDEX ", "INDEX CONCURRENTLY ", 1)
			if op.Kind == "drop_index_concurrently" {
				u, d = d, u
			}
		case "add_identity", "drop_identity":
			if err := validIdentifier(op.Name); err != nil {
				return "", "", err
			}
			add := "ALTER TABLE " + quote(op.Table) + " ALTER COLUMN " + quote(op.Name) + " ADD GENERATED BY DEFAULT AS IDENTITY;"
			if sequenceName(op.Table, op.Name) != op.Table+"_"+op.Name+"_seq" {
				add = "ALTER TABLE " + quote(op.Table) + " ALTER COLUMN " + quote(op.Name) + " ADD GENERATED BY DEFAULT AS IDENTITY (SEQUENCE NAME " + quote(sequenceName(op.Table, op.Name)) + ");"
			}
			drop := "ALTER TABLE " + quote(op.Table) + " ALTER COLUMN " + quote(op.Name) + " DROP IDENTITY;"
			if op.Kind == "add_identity" {
				u, d = add, drop
			} else {
				u, d = drop, add
			}
		case "rename_table_declared":
			if err := validIdentifier(op.To); err != nil {
				return "", "", err
			}
			u = "ALTER TABLE " + quote(op.Table) + " RENAME TO " + quote(op.To) + ";"
			d = "ALTER TABLE " + quote(op.To) + " RENAME TO " + quote(op.Table) + ";"
			u += "\nALTER TABLE " + quote(op.To) + " RENAME CONSTRAINT " + quote(primaryName(op.Table)) + " TO " + quote(primaryName(op.To)) + ";"
			d = "ALTER TABLE " + quote(op.To) + " RENAME CONSTRAINT " + quote(primaryName(op.To)) + " TO " + quote(primaryName(op.Table)) + ";\n" + d
			for _, name := range op.RenameSequences {
				if err := validIdentifier(name); err != nil {
					return "", "", err
				}
				u += "\nALTER SEQUENCE " + quote(sequenceName(op.Table, name)) + " RENAME TO " + quote(sequenceName(op.To, name)) + ";"
				d = "ALTER SEQUENCE " + quote(sequenceName(op.To, name)) + " RENAME TO " + quote(sequenceName(op.Table, name)) + ";\n" + d
			}
		case "rename_column_declared":
			if err := validIdentifier(op.Name); err != nil {
				return "", "", err
			}
			if err := validIdentifier(op.To); err != nil {
				return "", "", err
			}
			u = "ALTER TABLE " + quote(op.Table) + " RENAME COLUMN " + quote(op.Name) + " TO " + quote(op.To) + ";"
			d = "ALTER TABLE " + quote(op.Table) + " RENAME COLUMN " + quote(op.To) + " TO " + quote(op.Name) + ";"
			if len(op.RenameSequences) > 0 {
				u += "\nALTER SEQUENCE " + quote(sequenceName(op.Table, op.Name)) + " RENAME TO " + quote(sequenceName(op.Table, op.To)) + ";"
				d = "ALTER SEQUENCE " + quote(sequenceName(op.Table, op.To)) + " RENAME TO " + quote(sequenceName(op.Table, op.Name)) + ";\n" + d
			}
		case "add_backfilled_column":
			if op.Column == nil || op.Backfill == "" || strings.ContainsAny(op.Backfill, ";\x00") {
				return "", "", fmt.Errorf("add_backfilled_column requires a column and a single backfill expression")
			}
			initial := *op.Column
			initial.NotNull = false
			initial.Default = nil
			definition, e := columnSQL(initial)
			if e != nil {
				return "", "", e
			}
			u = "ALTER TABLE " + quote(op.Table) + " ADD COLUMN " + definition + ";\n"
			u += "UPDATE " + quote(op.Table) + " SET " + quote(op.Column.Name) + " = " + op.Backfill + " WHERE " + quote(op.Column.Name) + " IS NULL;"
			if op.Column.Default != nil {
				value, e := literalSQL(*op.Column.Default)
				if e != nil {
					return "", "", e
				}
				u += "\nALTER TABLE " + quote(op.Table) + " ALTER COLUMN " + quote(op.Column.Name) + " SET DEFAULT " + value + ";"
			}
			if op.Column.NotNull {
				u += "\nALTER TABLE " + quote(op.Table) + " ALTER COLUMN " + quote(op.Column.Name) + " SET NOT NULL;"
			}
			d = irreversibleSQL
		case "backfill_column":
			if err := validIdentifier(op.Name); err != nil {
				return "", "", err
			}
			if op.Backfill == "" || strings.ContainsAny(op.Backfill, ";\x00") {
				return "", "", fmt.Errorf("backfill_column requires a single SQL expression")
			}
			u = "UPDATE " + quote(op.Table) + " SET " + quote(op.Name) + " = " + op.Backfill + " WHERE " + quote(op.Name) + " IS NULL;"
			d = irreversibleSQL
		case "change_primary_key":
			if op.SourceState == nil {
				return "", "", fmt.Errorf("change_primary_key requires source state")
			}
			ti := -1
			for i := range op.SourceState.Tables {
				if op.SourceState.Tables[i].Name == op.Table {
					ti = i
					break
				}
			}
			if ti < 0 {
				return "", "", fmt.Errorf("change_primary_key: unknown table %s", op.Table)
			}
			u, d, err = changePrimaryKey(op.SourceState, ti, Change{Kind: op.Kind, Table: op.Table, PrimaryKey: op.PrimaryKey, Column: op.Column, Backfill: op.Backfill})
			if err != nil {
				return "", "", err
			}
		case "create_table":
			if op.Definition == nil {
				return "", "", fmt.Errorf("missing table")
			}
			var cols, primary []string
			for _, c := range op.Definition.Columns {
				if c.Primary {
					primary = append(primary, quote(c.Name))
				}
			}
			var prefix, suffix []string
			for _, c := range op.Definition.Columns {
				sql, e := columnSQL(c)
				if e != nil {
					return "", "", e
				}
				if len(primary) > 1 {
					sql = strings.TrimSuffix(sql, " PRIMARY KEY")
				}
				if c.Identity && sequenceName(op.Table, c.Name) != op.Table+"_"+c.Name+"_seq" {
					sql = strings.Replace(sql, " GENERATED BY DEFAULT AS IDENTITY", " GENERATED BY DEFAULT AS IDENTITY (SEQUENCE NAME "+quote(sequenceName(op.Table, c.Name))+")", 1)
				}
				if c.Serial && sequenceName(op.Table, c.Name) != op.Table+"_"+c.Name+"_seq" {
					typ := map[string]string{"int16": "SMALLINT", "int32": "INTEGER", "int64": "BIGINT"}[c.Type]
					serial := map[string]string{"int16": "SMALLSERIAL", "int32": "SERIAL", "int64": "BIGSERIAL"}[c.Type]
					sql = strings.Replace(sql, " "+serial, " "+typ+" DEFAULT nextval('"+sequenceName(op.Table, c.Name)+"'::regclass)", 1)
					prefix = append(prefix, "CREATE SEQUENCE "+quote(sequenceName(op.Table, c.Name))+";")
					suffix = append(suffix, "ALTER SEQUENCE "+quote(sequenceName(op.Table, c.Name))+" OWNED BY "+quote(op.Table)+"."+quote(c.Name)+";")
				}
				if c.Primary && primaryName(op.Table) != op.Table+"_pkey" {
					sql = strings.TrimSuffix(sql, " PRIMARY KEY")
				}
				cols = append(cols, "    "+sql)
			}
			if len(primary) > 1 || primaryName(op.Table) != op.Table+"_pkey" {
				key := "PRIMARY KEY (" + strings.Join(primary, ", ") + ")"
				if primaryName(op.Table) != op.Table+"_pkey" {
					key = "CONSTRAINT " + quote(primaryName(op.Table)) + " " + key
				}
				cols = append(cols, "    "+key)
			}
			u = strings.Join(prefix, "\n")
			if u != "" {
				u += "\n"
			}
			u += "CREATE TABLE " + quote(op.Table) + " (\n" + strings.Join(cols, ",\n") + "\n);"
			if len(suffix) > 0 {
				u += "\n" + strings.Join(suffix, "\n")
			}
			d = "DROP TABLE " + quote(op.Table) + ";"
		case "add_column":
			if op.Column == nil {
				return "", "", fmt.Errorf("missing column")
			}
			sql, e := columnSQL(*op.Column)
			if e != nil {
				return "", "", e
			}
			if op.Column.Identity && sequenceName(op.Table, op.Column.Name) != op.Table+"_"+op.Column.Name+"_seq" {
				sql = strings.Replace(sql, " GENERATED BY DEFAULT AS IDENTITY", " GENERATED BY DEFAULT AS IDENTITY (SEQUENCE NAME "+quote(sequenceName(op.Table, op.Column.Name))+")", 1)
			}
			u = "ALTER TABLE " + quote(op.Table) + " ADD COLUMN " + sql + ";"
			d = "ALTER TABLE " + quote(op.Table) + " DROP COLUMN " + quote(op.Column.Name) + ";"
		case "create_index":
			if op.Index == nil {
				return "", "", fmt.Errorf("missing index")
			}
			if err := op.Index.validate(); err != nil {
				return "", "", fmt.Errorf("index %s: %w", op.Index.Name, err)
			}
			if err := validIdentifier(op.Index.Name); err != nil {
				return "", "", err
			}
			u, d = indexSQL(op.Table, *op.Index)
		case "add_check":
			if op.Check == nil {
				return "", "", fmt.Errorf("missing check")
			}
			u = "ALTER TABLE " + quote(op.Table) + " ADD CONSTRAINT " + quote(op.Check.Name) + " CHECK (" + op.Check.Expression + ");"
			d = "ALTER TABLE " + quote(op.Table) + " DROP CONSTRAINT " + quote(op.Check.Name) + ";"
		case "add_exclusion":
			if op.Exclusion == nil {
				return "", "", fmt.Errorf("missing exclusion")
			}
			if err := op.Exclusion.validate(); err != nil {
				return "", "", err
			}
			u, d = exclusionSQL(op.Table, *op.Exclusion)
		case "add_foreign_key":
			if op.ForeignKey == nil {
				return "", "", fmt.Errorf("missing foreign key")
			}
			fk := op.ForeignKey
			u = "ALTER TABLE " + quote(op.Table) + " ADD CONSTRAINT " + quote(fk.Name) + " FOREIGN KEY (" + quotedList(fk.columns()) + ") REFERENCES " + quote(fk.Table) + " (" + quotedList(fk.references()) + ")"
			if fk.OnDelete != "" {
				u += " ON DELETE " + fk.OnDelete
			}
			if fk.OnUpdate != "" {
				u += " ON UPDATE " + fk.OnUpdate
			}
			if fk.Deferrable {
				u += " DEFERRABLE"
				if fk.InitiallyDeferred {
					u += " INITIALLY DEFERRED"
				}
			}
			u += ";"
			d = "ALTER TABLE " + quote(op.Table) + " DROP CONSTRAINT " + quote(fk.Name) + ";"
		case "drop_index":
			if op.Index == nil {
				return "", "", fmt.Errorf("drop_index requires the recorded index definition")
			}
			if err := validIdentifier(op.Index.Name); err != nil {
				return "", "", err
			}
			if err := op.Index.validate(); err != nil {
				return "", "", err
			}
			d, u = indexSQL(op.Table, *op.Index)
		case "drop_foreign_key":
			if op.ForeignKey == nil {
				return "", "", fmt.Errorf("drop_foreign_key requires the recorded foreign key definition")
			}
			d, u, err = postgresSQL([]Operation{{Kind: "add_foreign_key", Table: op.Table, ForeignKey: op.ForeignKey}})
			if err != nil {
				return "", "", err
			}
		case "drop_check":
			if op.Check == nil {
				return "", "", fmt.Errorf("drop_check requires the recorded check definition")
			}
			d, u, err = postgresSQL([]Operation{{Kind: "add_check", Table: op.Table, Check: op.Check}})
			if err != nil {
				return "", "", err
			}
		case "drop_exclusion":
			if op.Exclusion == nil {
				return "", "", fmt.Errorf("drop_exclusion requires the recorded exclusion definition")
			}
			d, u, err = postgresSQL([]Operation{{Kind: "add_exclusion", Table: op.Table, Exclusion: op.Exclusion}})
			if err != nil {
				return "", "", err
			}
		case "rename_table":
			if err := validIdentifier(op.Table); err != nil {
				return "", "", err
			}
			if err := validIdentifier(op.To); err != nil {
				return "", "", err
			}
			u = "ALTER TABLE " + quote(op.Table) + " RENAME TO " + quote(op.To) + ";"
			d = "ALTER TABLE " + quote(op.To) + " RENAME TO " + quote(op.Table) + ";"
		case "rename_column":
			if err := validIdentifier(op.Table); err != nil {
				return "", "", err
			}
			if err := validIdentifier(op.Name); err != nil {
				return "", "", err
			}
			if err := validIdentifier(op.To); err != nil {
				return "", "", err
			}
			u = "ALTER TABLE " + quote(op.Table) + " RENAME COLUMN " + quote(op.Name) + " TO " + quote(op.To) + ";"
			d = "ALTER TABLE " + quote(op.Table) + " RENAME COLUMN " + quote(op.To) + " TO " + quote(op.Name) + ";"
		case "drop_table":
			if err := validIdentifier(op.Table); err != nil {
				return "", "", err
			}
			if op.Reason == "" {
				return "", "", fmt.Errorf("drop_table requires a data-loss reason")
			}
			u = "DROP TABLE " + quote(op.Table) + ";"
			d = irreversibleSQL
		case "drop_column":
			if op.Reason == "" || op.Column == nil {
				return "", "", fmt.Errorf("drop_column requires its definition and a data-loss reason")
			}
			if err := validIdentifier(op.Table); err != nil {
				return "", "", err
			}
			if err := validIdentifier(op.Column.Name); err != nil {
				return "", "", err
			}
			u = "ALTER TABLE " + quote(op.Table) + " DROP COLUMN " + quote(op.Column.Name) + ";"
			d = irreversibleSQL
		case "alter_column":
			if op.Before == nil || op.Column == nil {
				return "", "", fmt.Errorf("alter_column requires before and after columns")
			}
			if op.Before.Name != op.Column.Name {
				return "", "", fmt.Errorf("alter_column cannot rename a column")
			}
			if strings.ContainsAny(op.Using, ";\x00") || strings.ContainsAny(op.ReverseUsing, ";\x00") {
				return "", "", fmt.Errorf("conversion must be a single SQL expression")
			}
			if _, err := columnSQL(*op.Before); err != nil {
				return "", "", err
			}
			if _, err := columnSQL(*op.Column); err != nil {
				return "", "", err
			}
			u = alterColumnSQL(op.Table, *op.Before, *op.Column, op.Using)
			d = alterColumnSQL(op.Table, *op.Column, *op.Before, op.ReverseUsing)
			if (op.Before.Type != op.Column.Type || op.Before.Size != op.Column.Size || !reflect.DeepEqual(op.Before.Custom, op.Column.Custom)) && op.ReverseUsing == "" {
				d = irreversibleSQL
			}
		case "comment_table", "comment_column":
			if strings.ContainsRune(op.Comment, 0) || op.PreviousComment != nil && strings.ContainsRune(*op.PreviousComment, 0) {
				return "", "", fmt.Errorf("comment contains NUL")
			}
			if err := validIdentifier(op.Table); err != nil {
				return "", "", err
			}
			target := "TABLE " + quote(op.Table)
			if op.Kind == "comment_column" {
				if err := validIdentifier(op.Name); err != nil {
					return "", "", err
				}
				target = "COLUMN " + quote(op.Table) + "." + quote(op.Name)
			}
			u = "COMMENT ON " + target + " IS " + quoteComment(op.Comment) + ";"
			d = "COMMENT ON " + target + " IS NULL;"
			if op.PreviousComment != nil {
				d = "COMMENT ON " + target + " IS " + quoteComment(*op.PreviousComment) + ";"
			}
		default:
			return "", "", fmt.Errorf("unsupported operation %q", op.Kind)
		}
		forward = append(forward, u)
		reverse = append([]string{d}, reverse...)
	}
	return strings.Join(forward, "\n\n"), strings.Join(reverse, "\n\n"), nil
}

func quotedList(names []string) string {
	var result []string
	for _, name := range names {
		result = append(result, quote(name))
	}
	return strings.Join(result, ", ")
}

func alterColumnSQL(table string, old, next Column, using string) string {
	prefix := "ALTER TABLE " + quote(table) + " ALTER COLUMN " + quote(next.Name) + " "
	var out []string
	// Drop the old default before conversion; its expression may not cast.
	if old.Default != nil {
		out = append(out, prefix+"DROP DEFAULT;")
	}
	if old.Type != next.Type || old.Size != next.Size || !reflect.DeepEqual(old.Custom, next.Custom) {
		typ := next
		typ.Identity = false
		typ.Primary = false
		typ.NotNull = false
		typ.Default = nil
		rendered, _ := columnSQL(typ)
		rendered = strings.TrimPrefix(rendered, quote(next.Name)+" ")
		statement := prefix + "TYPE " + rendered
		if using != "" {
			statement += " USING (" + using + ")"
		}
		out = append(out, statement+";")
	}
	if old.NotNull != next.NotNull {
		action := "DROP"
		if next.NotNull {
			action = "SET"
		}
		out = append(out, prefix+action+" NOT NULL;")
	}
	if next.Default != nil {
		value, _ := literalSQL(*next.Default)
		out = append(out, prefix+"SET DEFAULT "+value+";")
	}
	return strings.Join(out, "\n")
}

// changePrimaryKey performs a declared, transactional key transition. Referencing
// constraints are removed before the key and restored after it on reversal.
// Current model relationships supply their replacements through Diff.
func changePrimaryKey(state *State, ti int, c Change) (string, string, error) {
	t := &state.Tables[ti]
	if len(c.PrimaryKey) == 0 {
		return "", "", fmt.Errorf("change_primary_key requires primary_key column names")
	}
	want := map[string]bool{}
	for _, name := range c.PrimaryKey {
		if err := validIdentifier(name); err != nil {
			return "", "", err
		}
		if want[name] {
			return "", "", fmt.Errorf("duplicate primary key column %s", name)
		}
		want[name] = true
	}
	old := append([]Column(nil), t.Columns...)
	var oldKeys []string
	for _, col := range old {
		if col.Primary {
			oldKeys = append(oldKeys, col.Name)
		}
	}
	if reflect.DeepEqual(oldKeys, c.PrimaryKey) && c.Column == nil {
		return "", "", fmt.Errorf("empty primary key change")
	}
	var up, down []string
	// PostgreSQL does not allow removing a referenced key while its FK exists.
	var dropped []struct {
		table string
		fk    ForeignKey
	}
	for i := range state.Tables {
		owner := &state.Tables[i]
		var keep []ForeignKey
		for _, fk := range owner.ForeignKeys {
			if fk.Table == t.Name && sameKeySet(fk.references(), oldKeys) {
				up = append(up, "ALTER TABLE "+quote(owner.Name)+" DROP CONSTRAINT "+quote(fk.Name)+";")
				dropped = append(dropped, struct {
					table string
					fk    ForeignKey
				}{owner.Name, fk})
			} else {
				keep = append(keep, fk)
			}
		}
		owner.ForeignKeys = keep
	}
	// An explicit Column describes the new or promoted key. Existing candidates
	// must already contain suitable values; a nullable candidate needs Backfill.
	columnFound := false
	if c.Column != nil {
		if c.Column.Serial {
			return "", "", fmt.Errorf("new primary keys use identity, not serial")
		}
		if len(c.PrimaryKey) != 1 || c.Column.Name != c.PrimaryKey[0] || !c.Column.Primary || !c.Column.NotNull {
			return "", "", fmt.Errorf("change_primary_key Column must be the full single-column target key")
		}
		if _, err := columnSQL(*c.Column); err != nil {
			return "", "", err
		}
		for _, col := range t.Columns {
			if col.Name == c.Column.Name {
				columnFound = true
				break
			}
		}
	}
	if c.Column != nil && !columnFound && !c.Column.Identity && c.Backfill == "" {
		return "", "", fmt.Errorf("new primary key column requires identity or Backfill")
	}
	if c.Column != nil && !columnFound {
		added := *c.Column
		added.Primary = false
		added.NotNull = false
		if added.Identity {
			added.Identity = false
		}
		definition, err := columnSQL(added)
		if err != nil {
			return "", "", err
		}
		if c.Column.Identity {
			up = append(up, "ALTER TABLE "+quote(t.Name)+" ADD COLUMN "+definition+" "+identityClause(t.Name, c.Column.Name)+";")
		} else {
			up = append(up, "ALTER TABLE "+quote(t.Name)+" ADD COLUMN "+definition+";")
			up = append(up, "UPDATE "+quote(t.Name)+" SET "+quote(c.Column.Name)+" = "+c.Backfill+" WHERE "+quote(c.Column.Name)+" IS NULL;")
			up = append(up, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(c.Column.Name)+" SET NOT NULL;")
		}
		t.Columns = append(t.Columns, *c.Column)
	}
	up = append(up, "ALTER TABLE "+quote(t.Name)+" DROP CONSTRAINT "+quote(primaryName(t.Name))+";")
	for i := range t.Columns {
		col := &t.Columns[i]
		prior := Column{}
		existed := false
		for _, p := range old {
			if p.Name == col.Name {
				prior = p
				existed = true
				break
			}
		}
		if existed && prior.Serial && !want[col.Name] {
			up = append(up, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" DROP DEFAULT;")
			up = append(up, "DROP SEQUENCE "+quote(sequenceName(t.Name, col.Name))+";")
			col.Serial = false
		}
		if existed && prior.Identity && !want[col.Name] {
			up = append(up, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" DROP IDENTITY;")
			col.Identity = false
		}
		col.Primary = want[col.Name]
		if want[col.Name] {
			if existed && !prior.NotNull {
				if c.Backfill == "" {
					return "", "", fmt.Errorf("nullable primary key candidate %s requires Backfill", col.Name)
				}
				up = append(up, "UPDATE "+quote(t.Name)+" SET "+quote(col.Name)+" = "+c.Backfill+" WHERE "+quote(col.Name)+" IS NULL;")
			}
			if existed && c.Column != nil && c.Column.Name == col.Name {
				if c.Column.Type != prior.Type || c.Column.Size != prior.Size || !reflect.DeepEqual(c.Column.Custom, prior.Custom) {
					return "", "", fmt.Errorf("change_primary_key cannot convert key type; declare alter_column first")
				}
				if c.Column.Identity && !prior.Identity {
					up = append(up, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" ADD "+identityClause(t.Name, col.Name)+";")
					up = append(up, "SELECT setval(pg_get_serial_sequence('"+t.Name+"', '"+col.Name+"'), GREATEST((SELECT COALESCE(MAX("+quote(col.Name)+"), 0) FROM "+quote(t.Name)+"), 1), true);")
					col.Identity = true
				}
			}
			col.NotNull = true
			if existed && !prior.NotNull {
				up = append(up, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" SET NOT NULL;")
			}
		}
	}
	for _, name := range c.PrimaryKey {
		found := false
		for _, col := range t.Columns {
			if col.Name == name {
				found = true
				break
			}
		}
		if !found {
			return "", "", fmt.Errorf("unknown new primary key column %s", name)
		}
	}
	up = append(up, "ALTER TABLE "+quote(t.Name)+" ADD CONSTRAINT "+quote(primaryName(t.Name))+" PRIMARY KEY ("+quotedList(c.PrimaryKey)+");")
	// Reverse runs after inferred reversals, so replacement FKs are gone.
	down = append(down, "ALTER TABLE "+quote(t.Name)+" DROP CONSTRAINT "+quote(primaryName(t.Name))+";")
	for _, col := range t.Columns {
		var prior *Column
		for i := range old {
			if old[i].Name == col.Name {
				prior = &old[i]
				break
			}
		}
		if prior == nil {
			down = append(down, "ALTER TABLE "+quote(t.Name)+" DROP COLUMN "+quote(col.Name)+";")
			continue
		}
		if col.Identity && !prior.Identity {
			down = append(down, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" DROP IDENTITY;")
		}
		if !col.Identity && prior.Identity {
			down = append(down, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" ADD "+identityClause(t.Name, col.Name)+";")
			down = append(down, "SELECT setval(pg_get_serial_sequence('"+t.Name+"', '"+col.Name+"'), GREATEST((SELECT COALESCE(MAX("+quote(col.Name)+"), 0) FROM "+quote(t.Name)+"), 1), true);")
		}
		if !col.Serial && prior.Serial {
			seq := sequenceName(t.Name, col.Name)
			down = append(down, "CREATE SEQUENCE "+quote(seq)+" OWNED BY "+quote(t.Name)+"."+quote(col.Name)+";")
			down = append(down, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" SET DEFAULT nextval('"+seq+"');")
			down = append(down, "SELECT setval('"+seq+"', GREATEST((SELECT COALESCE(MAX("+quote(col.Name)+"), 0) FROM "+quote(t.Name)+"), 1), true);")
		}
		if !prior.NotNull && col.NotNull {
			down = append(down, "ALTER TABLE "+quote(t.Name)+" ALTER COLUMN "+quote(col.Name)+" DROP NOT NULL;")
		}
	}
	down = append(down, "ALTER TABLE "+quote(t.Name)+" ADD CONSTRAINT "+quote(primaryName(t.Name))+" PRIMARY KEY ("+quotedList(oldKeys)+");")
	for _, entry := range dropped {
		sql, _, err := postgresSQL([]Operation{{Kind: "add_foreign_key", Table: entry.table, ForeignKey: &entry.fk}})
		if err != nil {
			return "", "", err
		}
		down = append(down, sql)
	}
	return strings.Join(up, "\n"), strings.Join(down, "\n"), nil
}

func sameKeySet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, s := range a {
		seen[s] = true
	}
	for _, s := range b {
		if !seen[s] {
			return false
		}
	}
	return true
}
