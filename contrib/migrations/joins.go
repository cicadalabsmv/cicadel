package migrations

import (
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm/schema"
)

// joinTables returns the implicit many-to-many join tables declared by the
// registered models, keyed by table name. A registered model with the join
// table's name is an explicit join model and takes precedence. When both sides
// declare the same relation, their join tables must agree.
func joinTables(registered map[string]*schema.Schema, external map[string]bool) (map[string]*schema.Schema, error) {
	names := make([]string, 0, len(registered))
	for name := range registered {
		names = append(names, name)
	}
	sort.Strings(names)
	joins := map[string]*schema.Schema{}
	declared := map[string]string{}
	signatures := map[string]string{}
	for _, name := range names {
		sc := registered[name]
		for _, rel := range sc.Relationships.Relations {
			if rel.Field.IgnoreMigration || rel.JoinTable == nil || rel.Polymorphic != nil {
				continue
			}
			join := rel.JoinTable
			where := sc.Table + "." + rel.Name
			if explicit := rel.Field.TagSettings["MANY2MANY"]; len(explicit) > 63 {
				return nil, fmt.Errorf("%s: explicit many-to-many join table %q is %d bytes; PostgreSQL identifiers must be at most 63 bytes", where, explicit, len(explicit))
			}
			if _, explicit := registered[join.Table]; explicit {
				continue
			}
			if err := runtimeNameError("join table", join.Table, where, `set a shorter name with gorm:"many2many:..."`); err != nil {
				return nil, err
			}
			for _, field := range join.Fields {
				if err := runtimeNameError("join column", field.DBName, where+" join table "+join.Table, `set shorter join column names with gorm:"joinForeignKey:...;joinReferences:..."`); err != nil {
					return nil, err
				}
			}
			if err := validIdentifier(join.Table); err != nil {
				return nil, fmt.Errorf("%s: many-to-many join table: %w", where, err)
			}
			if external[join.Table] {
				return nil, fmt.Errorf("%s: many-to-many join table %s is recorded by another app; declare the relation in one app and ignore the other side with gorm:\"-:migration\"", where, join.Table)
			}
			signature, err := joinSignature(join)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", where, err)
			}
			if prior, ok := signatures[join.Table]; ok {
				if prior != signature {
					return nil, fmt.Errorf("%s and %s declare different join tables %s; give both sides the same join columns and constraint, or ignore one side with gorm:\"-:migration\"", declared[join.Table], where, join.Table)
				}
				continue
			}
			signatures[join.Table] = signature
			declared[join.Table] = where
			joins[join.Table] = join
		}
	}
	return joins, nil
}

// joinSignature describes the schema a join table would record, so the two
// sides of one relation can be compared.
func joinSignature(join *schema.Schema) (string, error) {
	var parts []string
	for _, field := range join.Fields {
		if field.DBName == "" || field.IgnoreMigration {
			continue
		}
		if !field.PrimaryKey {
			return "", fmt.Errorf("join table %s: unexpected column %s; register an explicit join model for extra columns", join.Table, field.DBName)
		}
		parts = append(parts, fmt.Sprintf("column %s %s %d %v", field.DBName, field.DataType, field.Size, field.TagSettings))
	}
	for _, rel := range join.Relationships.Relations {
		if c := rel.ParseConstraint(); c != nil {
			var columns []string
			for _, f := range c.ForeignKeys {
				columns = append(columns, f.DBName)
			}
			parts = append(parts, fmt.Sprintf("fk %s %s %v %s %s", c.Name, c.ReferenceSchema.Table, columns, strings.ToUpper(c.OnDelete), strings.ToUpper(c.OnUpdate)))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n"), nil
}

// joinIndexes indexes each join column that does not lead the composite
// primary key, so lookups from the other side of the relation (and foreign
// key checks when a referenced row is deleted) do not scan the table.
func joinIndexes(join *schema.Schema, indexes map[string]Index) error {
	var primary []string
	for _, field := range join.PrimaryFields {
		primary = append(primary, field.DBName)
	}
	sort.Strings(primary)
	for _, column := range primary[1:] {
		name := generatedName("idx_" + join.Table + "_" + column)
		if err := validIdentifier(name); err != nil {
			return fmt.Errorf("join table %s: index for %s: %w", join.Table, column, err)
		}
		if _, exists := indexes[name]; exists {
			return fmt.Errorf("join table %s: duplicate index %s", join.Table, name)
		}
		indexes[name] = Index{Name: name, Columns: []string{column}}
	}
	return nil
}
