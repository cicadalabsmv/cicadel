package migrations

import (
	"fmt"
	"slices"
	"strings"
)

// SQLiteRenderer renders portable changes from the same immutable model states
// as PostgreSQL. Never interpret a PostgreSQL SQL string as SQLite DDL.
type SQLiteRenderer struct{}

func (SQLiteRenderer) Capabilities() Capabilities {
	return Capabilities{Provider: "sqlite", ContractVersion: 1, TransactionalDDL: true, Operations: []string{"create_table", "add_column", "create_index", "add_unique"}}
}

func (SQLiteRenderer) Render(before, after State, opts RenderOptions) (SchemaSQL, error) {
	if opts.Version < 0 || opts.Version > 1 || len(opts.Changes) > 0 || opts.ConcurrentIndex != "" {
		return SchemaSQL{}, fmt.Errorf("sqlite: unsupported renderer version, declared change or concurrent operation")
	}
	if err := after.validateGenerated(); err != nil {
		return SchemaSQL{}, err
	}
	ops, err := Diff(before, after)
	if err != nil {
		return SchemaSQL{}, err
	}
	created := map[string]bool{}
	var up, down []string
	for _, op := range ops {
		table := quote(op.Table)
		switch op.Kind {
		case "create_table":
			created[op.Table] = true
			ddl, err := sqliteTable(*op.Definition)
			if err != nil {
				return SchemaSQL{}, err
			}
			up = append(up, ddl)
			down = append(down, "DROP TABLE "+table)
		case "create_index":
			ddl, err := sqliteIndex(op.Table, *op.Index)
			if err != nil {
				return SchemaSQL{}, err
			}
			up = append(up, ddl)
			down = append(down, "DROP INDEX "+quote(op.Index.Name))
		case "add_column":
			var timed bool
			for _, t := range before.Tables {
				if t.Name == op.Table {
					timed = hasTimestamp(t)
				}
			}
			if op.Column.Type == "time" && !timed {
				return SchemaSQL{}, fmt.Errorf("sqlite: adding the first timestamp requires a table rebuild")
			}
			col, err := sqliteColumn(*op.Column, timed)
			if err != nil {
				return SchemaSQL{}, err
			}
			up = append(up, "ALTER TABLE "+table+" ADD COLUMN "+col)
			down = append(down, "ALTER TABLE "+table+" DROP COLUMN "+quote(op.Column.Name))
		case "add_check", "add_foreign_key":
			// Included inline by CREATE TABLE. SQLite has no ADD CONSTRAINT.
			if !created[op.Table] {
				return SchemaSQL{}, fmt.Errorf("sqlite: %s on existing table %s requires a rebuild", op.Kind, op.Table)
			}
		default:
			return SchemaSQL{}, fmt.Errorf("sqlite: unsupported operation %s", op.Kind)
		}
	}
	slices.Reverse(down)
	return SchemaSQL{Up: strings.Join(up, ";\n"), Down: strings.Join(down, ";\n")}, nil
}

func hasTimestamp(t Table) bool {
	return slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Type == "time" })
}

func sqliteTable(t Table) (string, error) {
	if len(t.Exclusions) > 0 {
		return "", fmt.Errorf("sqlite: exclusion constraints require PostgreSQL")
	}
	timed := hasTimestamp(t)
	var parts, pk []string
	identity := false
	for _, c := range t.Columns {
		col, err := sqliteColumn(c, timed)
		if err != nil {
			return "", fmt.Errorf("%s.%s: %w", t.Name, c.Name, err)
		}
		parts = append(parts, col)
		if c.Primary {
			pk = append(pk, c.Name)
		}
		identity = identity || c.Identity || c.Serial
	}
	if !identity {
		parts = append(parts, "PRIMARY KEY ("+quotedList(pk)+")")
	} else if len(pk) != 1 {
		return "", fmt.Errorf("sqlite: composite identity keys require PostgreSQL")
	}
	for _, check := range t.Checks {
		if strings.Contains(check.Expression, "::") {
			return "", fmt.Errorf("sqlite: unsupported check %s", check.Name)
		}
		parts = append(parts, "CONSTRAINT "+quote(check.Name)+" CHECK ("+check.Expression+")")
	}
	for _, fk := range t.ForeignKeys {
		part := "CONSTRAINT " + quote(fk.Name) + " FOREIGN KEY (" + quotedList(fk.columns()) + ") REFERENCES " + quote(fk.Table) + " (" + quotedList(fk.references()) + ")"
		if fk.OnDelete != "" {
			part += " ON DELETE " + fk.OnDelete
		}
		if fk.OnUpdate != "" {
			part += " ON UPDATE " + fk.OnUpdate
		}
		if fk.Deferrable {
			part += " DEFERRABLE"
		}
		if fk.InitiallyDeferred {
			part += " INITIALLY DEFERRED"
		}
		parts = append(parts, part)
	}
	ddl := "CREATE TABLE " + quote(t.Name) + " (" + strings.Join(parts, ", ") + ")"
	if !timed {
		ddl += " STRICT"
	}
	return ddl, nil
}

// ANY in STRICT tables preserves the original storage class. TIMESTAMP is
// needed for database/sql to scan time.Time and is not a STRICT typename.
// Use no-affinity BLOB plus the same storage checks on those tables.
func sqliteColumn(c Column, timed bool) (string, error) {
	name := quote(c.Name)
	typ := "ANY"
	if timed {
		typ = "BLOB"
	}
	var check string
	switch c.Type {
	case "int16", "int32", "int64", "bool":
		check = "typeof(" + name + ") = 'integer'"
		switch c.Type {
		case "int16":
			check += " AND " + name + " BETWEEN -32768 AND 32767"
		case "int32":
			check += " AND " + name + " BETWEEN -2147483648 AND 2147483647"
		case "bool":
			check += " AND " + name + " IN (0,1)"
		}
	case "float64":
		check = "typeof(" + name + ") IN ('integer','real')"
	case "bytes":
		check = "typeof(" + name + ") = 'blob'"
	case "text", "varchar", "custom":
		check = "typeof(" + name + ") = 'text' AND instr(" + name + ",char(0)) = 0"
		if c.Type == "varchar" {
			check += fmt.Sprintf(" AND length(%s) <= %d", name, c.Size)
		}
		if c.Type == "custom" {
			switch strings.ToLower(c.Custom.SQL) {
			case "jsonb", "json":
				check += " AND json_valid(" + name + ")"
			case "text[]", "bigint[]", "uuid":
				check += " AND cicadel_valid_field('" + strings.ToLower(c.Custom.SQL) + "'," + name + ")"
			default:
				return "", fmt.Errorf("sqlite: %s requires PostgreSQL", c.Custom.SQL)
			}
		}
	case "time":
		typ = "TIMESTAMP"
		check = "typeof(" + name + ") = 'text' AND datetime(" + name + ") IS NOT NULL AND date(" + name + ") = substr(" + name + ",1,10)"
	default:
		return "", fmt.Errorf("sqlite: unsupported type %s", c.Type)
	}
	if c.Identity || c.Serial {
		if !c.Primary || !strings.HasPrefix(c.Type, "int") {
			return "", fmt.Errorf("sqlite: identity requires an integer primary key")
		}
		typ = "INTEGER PRIMARY KEY AUTOINCREMENT"
	}
	col := name + " " + typ
	if c.NotNull || c.Primary {
		col += " NOT NULL"
	}
	if c.Default != nil {
		def, err := literalSQL(*c.Default)
		if err != nil {
			return "", err
		}
		if c.Default.Kind == "expression" {
			switch strings.ToLower(def) {
			case "now()", "current_timestamp":
				def = "CURRENT_TIMESTAMP"
			default:
				return "", fmt.Errorf("sqlite: unsupported default %s", def)
			}
		}
		col += " DEFAULT " + def
	}
	// Reserve a non-identifier prefix so Classify can distinguish a
	// storage violation from an application-defined CHECK.
	return col + " CONSTRAINT " + quote("cicadel:type:"+c.Name) + " CHECK (" + name + " IS NULL OR (" + check + "))", nil
}

func sqliteIndex(table string, idx Index) (string, error) {
	if idx.Method != "" && idx.Method != "btree" || len(idx.Include) > 0 || len(idx.OpClasses) > 0 || len(idx.Collations) > 0 || idx.NullsNotDistinct || idx.Deferrable {
		return "", fmt.Errorf("sqlite: index %s requires PostgreSQL", idx.Name)
	}
	var keys []string
	for i, col := range idx.Columns {
		key := quote(col)
		if i < len(idx.Expressions) && idx.Expressions[i] != "" {
			key = strings.ReplaceAll(idx.Expressions[i], "btrim(", "trim(")
		}
		if i < len(idx.Sorts) && idx.Sorts[i] != "" {
			key += " " + idx.Sorts[i]
		}
		keys = append(keys, key)
	}
	prefix := "CREATE "
	if idx.Unique {
		prefix += "UNIQUE "
	}
	ddl := prefix + "INDEX " + quote(idx.Name) + " ON " + quote(table) + " (" + strings.Join(keys, ", ") + ")"
	if idx.Where != "" {
		ddl += " WHERE " + strings.ReplaceAll(idx.Where, "btrim(", "trim(")
	}
	return ddl, nil
}
