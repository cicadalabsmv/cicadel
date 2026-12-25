// Frozen format-1 validation/diff semantics. Do not modernize this adapter.
package migrations

import (
	"fmt"
	"reflect"
)

func diffV1(before, after State) ([]Operation, error) {
	if len(before.Tables) > 0 {
		if e := before.validateV1(); e != nil {
			return nil, e
		}
	}
	if e := after.validateV1(); e != nil {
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
	for name := range old {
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
					return nil, fmt.Errorf("altering column %s.%s is not supported", table.Name, col.Name)
				}
			} else if exists {
				if col.Primary || col.Identity {
					return nil, fmt.Errorf("adding primary/identity columns to existing tables is not supported")
				}
				if col.NotNull && col.Default == nil {
					return nil, fmt.Errorf("new non-null column %s.%s requires an explicit scalar default; backfill intent cannot be inferred", table.Name, col.Name)
				}
				copy := col
				columns = append(columns, Operation{Kind: "add_column", Table: table.Name, Column: &copy})
			}
		}
		for name := range oldColumns {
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
func (s State) validateV1() error {
	tables := map[string]Table{}
	names := map[string]bool{}
	for _, t := range s.Tables {
		if e := validIdentifier(t.Name); e != nil {
			return e
		}
		if _, ok := tables[t.Name]; ok {
			return fmt.Errorf("duplicate table %s", t.Name)
		}
		tables[t.Name] = t
		names[t.Name] = true
	}
	for _, t := range s.Tables {
		columns := map[string]Column{}
		primary := 0
		for _, c := range t.Columns {
			if e := validIdentifier(c.Name); e != nil {
				return e
			}
			if _, ok := columns[c.Name]; ok {
				return fmt.Errorf("duplicate column %s.%s", t.Name, c.Name)
			}
			columns[c.Name] = c
			if c.Identity {
				sequence := t.Name + "_" + c.Name + "_seq"
				if len(sequence) > 63 || names[sequence] {
					return fmt.Errorf("conflicting/overlong identity sequence %s", sequence)
				}
				names[sequence] = true
			}
			if c.Primary {
				primary++
			}
			if _, e := columnSQL(c); e != nil {
				return e
			}
		}
		if primary != 1 {
			return fmt.Errorf("table %s requires one primary key", t.Name)
		}
		// PostgreSQL creates implicit primary-key indexes in the schema namespace.
		implicit := t.Name + "_pkey"
		if len(implicit) > 63 || names[implicit] {
			return fmt.Errorf("conflicting/overlong primary-key index %s", implicit)
		}
		names[implicit] = true
		for _, idx := range t.Indexes {
			if e := validIdentifier(idx.Name); e != nil {
				return e
			}
			if names[idx.Name] {
				return fmt.Errorf("duplicate schema object %s", idx.Name)
			}
			names[idx.Name] = true
			if len(idx.Columns) == 0 {
				return fmt.Errorf("empty index")
			}
			for _, c := range idx.Columns {
				if _, ok := columns[c]; !ok {
					return fmt.Errorf("unknown index column %s", c)
				}
			}
		}
		constraints := map[string]bool{implicit: true}
		for _, fk := range t.ForeignKeys {
			if e := validIdentifier(fk.Name); e != nil {
				return e
			}
			if constraints[fk.Name] {
				return fmt.Errorf("duplicate constraint %s", fk.Name)
			}
			constraints[fk.Name] = true
			if _, ok := columns[fk.Column]; !ok {
				return fmt.Errorf("unknown foreign key column %s", fk.Column)
			}
			target, ok := tables[fk.Table]
			if !ok {
				return fmt.Errorf("unknown reference table %s", fk.Table)
			}
			found := false
			for _, col := range target.Columns {
				if col.Name == fk.Reference && col.Primary {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("unsupported reference %s.%s", fk.Table, fk.Reference)
			}
			for _, action := range []string{fk.OnDelete, fk.OnUpdate} {
				switch action {
				case "", "CASCADE", "RESTRICT", "NO ACTION", "SET NULL", "SET DEFAULT":
				default:
					return fmt.Errorf("unsupported foreign key action %q", action)
				}
			}
		}
	}
	return nil
}
