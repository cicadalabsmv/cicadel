package migrations

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"unicode/utf8"

	"gorm.io/gorm/schema"
)

// generatedName preserves recorded short names and shortens long implicit names
// on a UTF-8 boundary. The suffix is derived from the entire original name.
func generatedName(name string) string {
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	suffix := "_" + hex.EncodeToString(sum[:8])
	limit := 63 - len(suffix)
	cut := 0
	for i := range name {
		if i <= limit {
			cut = i
		}
	}
	if utf8.RuneStart(name[limit]) {
		cut = limit
	}
	return name[:cut] + suffix
}

func primaryName(table string) string { return generatedName(table + "_pkey") }
func sequenceName(table, column string) string {
	return generatedName(table + "_" + column + "_seq")
}

// snapshotNamer shortens implicit names that only migrations use: constraint
// and index names (and, through primaryName and sequenceName, primary keys and
// sequences). Table, column and join-table names are left alone: GORM derives
// them again at runtime and never shortens them, so a shortened name in the
// schema would not match the application's queries. Overlong ones are rejected
// with a request for an explicit name (see runtimeNameError).
type snapshotNamer struct{ schema.Namer }

// runtimeNameError rejects a table, column or join-table name longer than
// PostgreSQL's 63-byte limit, naming the explicit setting that fixes it.
func runtimeNameError(kind, name, where, fix string) error {
	if len(name) <= 63 {
		return nil
	}
	return fmt.Errorf("%s: %s name %q is %d bytes; PostgreSQL identifiers are at most 63 bytes and GORM does not shorten %s names at runtime, so %s", where, kind, name, len(name), kind, fix)
}

func (n snapshotNamer) RelationshipFKName(rel schema.Relationship) string {
	return generatedName(n.Namer.RelationshipFKName(rel))
}
func (n snapshotNamer) CheckerName(table, column string) string {
	return generatedName(n.Namer.CheckerName(table, column))
}
func (n snapshotNamer) IndexName(table, column string) string {
	return generatedName(n.Namer.IndexName(table, column))
}
func (n snapshotNamer) UniqueName(table, column string) string {
	return generatedName(n.Namer.UniqueName(table, column))
}

type nameRegistry struct{ names map[string]string }

func (r *nameRegistry) add(namespace, name, source string) error {
	if r.names == nil {
		r.names = make(map[string]string)
	}
	key := namespace + "\x00" + name
	if prior, ok := r.names[key]; ok {
		return fmt.Errorf("PostgreSQL name collision %q: %s and %s in %s namespace", name, prior, source, namespace)
	}
	r.names[key] = source
	return nil
}

// Relations (tables, indexes and sequences) share a schema namespace. Check
// constraints and foreign keys are scoped to their owning table.
func validateNamespaceNames(state State) error {
	r := &nameRegistry{}
	seen := map[string]bool{}
	all := append([]Table(nil), state.Tables...)
	for _, ref := range state.References {
		all = append(all, ref.Tables...)
	}
	for _, table := range all {
		if seen[table.Name] {
			continue // repeated identical references are checked by State.validate
		}
		seen[table.Name] = true
		if err := r.add("relations", table.Name, "table "+table.Name); err != nil {
			return err
		}
		if err := r.add("relations", primaryName(table.Name), "primary key of "+table.Name); err != nil {
			return err
		}
		if err := r.add("constraints:"+table.Name, primaryName(table.Name), "primary key of "+table.Name); err != nil {
			return err
		}
		for _, column := range table.Columns {
			if column.Identity || column.Serial {
				if err := r.add("relations", sequenceName(table.Name, column.Name), "sequence of "+table.Name+"."+column.Name); err != nil {
					return err
				}
			}
		}
		for _, index := range table.Indexes {
			if err := r.add("relations", index.Name, "index "+table.Name+"."+index.Name); err != nil {
				return err
			}
			if index.Constraint {
				if err := r.add("constraints:"+table.Name, index.Name, "unique constraint "+table.Name+"."+index.Name); err != nil {
					return err
				}
			}
		}
		for _, exclusion := range table.Exclusions {
			if err := r.add("relations", exclusion.Name, "exclusion index "+table.Name+"."+exclusion.Name); err != nil {
				return err
			}
			if err := r.add("constraints:"+table.Name, exclusion.Name, "exclusion constraint "+table.Name+"."+exclusion.Name); err != nil {
				return err
			}
		}
		for _, check := range table.Checks {
			if err := r.add("constraints:"+table.Name, check.Name, "check constraint "+table.Name+"."+check.Name); err != nil {
				return err
			}
		}
		for _, fk := range table.ForeignKeys {
			if err := r.add("constraints:"+table.Name, fk.Name, "foreign key "+table.Name+"."+fk.Name); err != nil {
				return err
			}
		}
	}
	return nil
}
