// Package migrations generates reviewable migrations from registered
// GORM model state. Generation is offline; applying SQL is a separate operation.
package migrations

import (
	"fmt"
	"gorm.io/gorm/schema"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// FormatVersion versions the recorded schema and generator semantics. Old
// artifacts must remain readable before a future version may be introduced.
const FormatVersion = 3

type State struct {
	References []ReferenceState `json:"references,omitempty"`
	Tables     []Table          `json:"tables"`
}
type Table struct {
	Name        string                `json:"name"`
	Columns     []Column              `json:"columns"`
	Indexes     []Index               `json:"indexes"`
	ForeignKeys []ForeignKey          `json:"foreign_keys"`
	Checks      []CheckConstraint     `json:"checks,omitempty"`
	Exclusions  []ExclusionConstraint `json:"exclusions,omitempty"`
}
type Column struct {
	Custom   *CustomType `json:"custom,omitempty"`
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Size     int         `json:"size,omitempty"`
	Primary  bool        `json:"primary,omitempty"`
	Serial   bool        `json:"serial,omitempty"`
	Identity bool        `json:"identity,omitempty"`
	NotNull  bool        `json:"not_null,omitempty"`
	Default  *Literal    `json:"default,omitempty"`
}
type Literal struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}
type Index struct {
	Constraint bool     `json:"constraint,omitempty"`
	Name       string   `json:"name"`
	Unique     bool     `json:"unique,omitempty"`
	Columns    []string `json:"columns"`
	// Method is the PostgreSQL access method; empty means btree.
	Method string `json:"method,omitempty"`
	// OpClasses parallels Columns; an empty entry uses the default operator class.
	OpClasses   []string `json:"op_classes,omitempty"`
	Expressions []string `json:"expressions,omitempty"`
	Collations  []string `json:"collations,omitempty"`
	Sorts       []string `json:"sorts,omitempty"`
	Include     []string `json:"include,omitempty"`
	// Where is the authored predicate of a partial index.
	Where string `json:"where,omitempty"`
	// Deferrable and InitiallyDeferred apply to unique constraints only.
	Deferrable        bool `json:"deferrable,omitempty"`
	InitiallyDeferred bool `json:"initially_deferred,omitempty"`
	NullsNotDistinct  bool `json:"nulls_not_distinct,omitempty"`
}

// ExclusionConstraint records a PostgreSQL EXCLUDE constraint. Elements are
// trusted, validated SQL expressions with corresponding PostgreSQL operators.
type ExclusionConstraint struct {
	Name        string   `json:"name"`
	Method      string   `json:"method,omitempty"`
	Expressions []string `json:"expressions"`
	Operators   []string `json:"operators"`
	Where       string   `json:"where,omitempty"`
}
type CheckConstraint struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}
type ForeignKey struct {
	Name, Column, Table, Reference, OnDelete, OnUpdate string
	Columns                                            []string `json:"columns,omitempty"`
	References                                         []string `json:"references,omitempty"`
	Deferrable                                         bool     `json:"deferrable,omitempty"`
	InitiallyDeferred                                  bool     `json:"initially_deferred,omitempty"`
}

func (f ForeignKey) columns() []string {
	if len(f.Columns) > 0 {
		return f.Columns
	}
	return []string{f.Column}
}
func (f ForeignKey) references() []string {
	if len(f.References) > 0 {
		return f.References
	}
	return []string{f.Reference}
}

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

func validIdentifier(s string) error {
	if !identifier.MatchString(s) {
		return fmt.Errorf("unsupported explicit identifier %q (%d bytes); use lowercase PostgreSQL identifiers up to 63 bytes", s, len(s))
	}
	return nil
}

// Snapshot reads compiled/registered structs, so models may live in any Go files
// or imported model packages. It does not discover unregistered declarations.
func Snapshot(models []any, namer schema.Namer) (State, error) {
	return SnapshotWithReferences(models, namer, nil)
}

// SnapshotWithReferences binds cross-app relationships to recorded dependency state.
func SnapshotWithReferences(models []any, namer schema.Namer, references []ReferenceState) (State, error) {
	return snapshot(models, namer, references, nil, nil)
}

// snapshot binds models to local and referenced tables. A non-nil deferred
// collector omits foreign keys to tables owned by a not-yet-recorded deferred
// reference and records their names instead of failing.
func snapshot(models []any, namer schema.Namer, references []ReferenceState, customTypes map[string]CustomType, deferred *[]string) (State, error) {
	if len(models) == 0 {
		return State{}, fmt.Errorf("register at least one model")
	}
	if namer == nil {
		namer = schema.NamingStrategy{}
	}
	if strategy, ok := namer.(schema.NamingStrategy); ok {
		strategy.IdentifierMaxLength = 1 << 20
		namer = strategy
	}
	if strategy, ok := namer.(*schema.NamingStrategy); ok {
		copy := *strategy
		copy.IdentifierMaxLength = 1 << 20
		namer = copy
	}
	namer = snapshotNamer{namer}
	cache := &sync.Map{}
	schemas := map[string]*schema.Schema{}
	modelSources := map[string]string{}
	state := State{References: references}
	external := map[string]bool{}
	for _, ref := range references {
		for _, t := range ref.Tables {
			external[t.Name] = true
		}
	}
	for _, model := range models {
		if model == nil {
			return state, fmt.Errorf("nil model")
		}
		typ := reflect.TypeOf(model)
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct {
			return state, fmt.Errorf("model must be a struct or struct pointer")
		}
		sc, e := schema.Parse(model, cache, namer)
		if e != nil {
			return state, e
		}
		if e = runtimeNameError("table", sc.Table, "model "+typ.Name(), "give the model a shorter TableName"); e != nil {
			return state, e
		}
		if e = validIdentifier(sc.Table); e != nil {
			return state, e
		}
		if _, ok := schemas[sc.Table]; ok {
			return state, fmt.Errorf("PostgreSQL name collision %q: model %s and model %s", sc.Table, modelSources[sc.Table], typ.Name())
		}
		schemas[sc.Table] = sc
		modelSources[sc.Table] = typ.Name()
	}
	joins, err := joinTables(schemas, external)
	if err != nil {
		return state, err
	}
	for name, sc := range joins {
		schemas[name] = sc
	}
	pendingFK := map[string]map[string]ForeignKey{}
	for _, sc := range schemas {
		if len(sc.PrimaryFields) == 0 {
			return state, fmt.Errorf("%s: at least one primary key is required", sc.Table)
		}
		table := Table{Name: sc.Table}
		for name, c := range sc.ParseCheckConstraints() {
			table.Checks = append(table.Checks, CheckConstraint{Name: name, Expression: c.Constraint})
		}
		sort.Slice(table.Checks, func(i, j int) bool { return table.Checks[i].Name < table.Checks[j].Name })
		columns := map[string]bool{}
		for _, field := range sc.Fields {
			if field.IgnoreMigration || field.DBName == "" {
				continue
			}
			if columns[field.DBName] {
				return state, fmt.Errorf("%s: ambiguous embedded/duplicate column %s", sc.Table, field.DBName)
			}
			col, custom, e := customColumn(field, customTypes)
			if !custom {
				col, e = columnFrom(field)
			}
			if e != nil {
				return state, fmt.Errorf("%s.%s: %w", sc.Table, field.Name, e)
			}
			table.Columns = append(table.Columns, col)
			columns[col.Name] = true
		}
		indexes := map[string]Index{}
		for _, idx := range sc.ParseIndexes() {
			index, e := indexFrom(idx, columns)
			if e != nil {
				return state, fmt.Errorf("%s: %w", sc.Table, e)
			}
			indexes[index.Name] = index
		}
		for name, c := range sc.ParseUniqueConstraints() {
			if !columns[c.Field.DBName] {
				return state, fmt.Errorf("unique constraint %s refers to unmanaged column", name)
			}
			if _, exists := indexes[name]; exists {
				return state, fmt.Errorf("duplicate unique/index name %s", name)
			}
			indexes[name] = Index{Name: name, Unique: true, Columns: []string{c.Field.DBName}}
		}
		if joins[sc.Table] != nil {
			if err := joinIndexes(sc, indexes); err != nil {
				return state, err
			}
		}
		for _, idx := range indexes {
			table.Indexes = append(table.Indexes, idx)
		}

		for _, rel := range sc.Relationships.Relations {
			if rel.Field.IgnoreMigration {
				continue
			}
			if rel.Polymorphic != nil {
				return state, fmt.Errorf("%s.%s: polymorphic relationships are unsupported; register an explicit model and ignore the convenience relation for migration", sc.Table, rel.Name)
			}
			if rel.JoinTable != nil {
				// joinTables recorded the implicit join table, or a
				// registered model owns that table explicitly.
				continue
			}
			c := rel.ParseConstraint()
			if c == nil {
				continue
			}
			if _, ok := schemas[c.Schema.Table]; !ok {
				// A has-many declaration can describe a constraint owned by
				// another app. Its owner records that constraint in its history.
				if external[c.Schema.Table] || deferred != nil {
					continue
				}
				return state, fmt.Errorf("register relationship owner %s", c.Schema.Table)
			}
			if _, ok := schemas[c.ReferenceSchema.Table]; !ok && !external[c.ReferenceSchema.Table] {
				if deferred != nil {
					*deferred = append(*deferred, c.Schema.Table+"."+c.Name)
					continue
				}
				return state, fmt.Errorf("register referenced table %s in this app", c.ReferenceSchema.Table)
			}
			fk := ForeignKey{Name: c.Name, Table: c.ReferenceSchema.Table, OnDelete: strings.ToUpper(c.OnDelete), OnUpdate: strings.ToUpper(c.OnUpdate)}
			for _, field := range c.ForeignKeys {
				fk.Columns = append(fk.Columns, field.DBName)
			}
			for _, field := range c.References {
				fk.References = append(fk.References, field.DBName)
			}
			if len(fk.Columns) == 1 && len(fk.References) == 1 {
				fk.Column = fk.Columns[0]
				fk.Reference = fk.References[0]
				fk.Columns = nil
				fk.References = nil
			}
			if pendingFK[c.Schema.Table] == nil {
				pendingFK[c.Schema.Table] = map[string]ForeignKey{}
			}
			if prior, ok := pendingFK[c.Schema.Table][fk.Name]; ok && !reflect.DeepEqual(prior, fk) {
				return state, fmt.Errorf("conflicting relationship %s", fk.Name)
			}
			pendingFK[c.Schema.Table][fk.Name] = fk
		}

		sort.Slice(table.Columns, func(i, j int) bool { return table.Columns[i].Name < table.Columns[j].Name })
		sort.Slice(table.Indexes, func(i, j int) bool { return table.Indexes[i].Name < table.Indexes[j].Name })
		sort.Slice(table.ForeignKeys, func(i, j int) bool { return table.ForeignKeys[i].Name < table.ForeignKeys[j].Name })
		state.Tables = append(state.Tables, table)
	}
	for i := range state.Tables {
		for _, fk := range pendingFK[state.Tables[i].Name] {
			state.Tables[i].ForeignKeys = append(state.Tables[i].ForeignKeys, fk)
		}
		sort.Slice(state.Tables[i].ForeignKeys, func(a, b int) bool { return state.Tables[i].ForeignKeys[a].Name < state.Tables[i].ForeignKeys[b].Name })
	}
	sort.Slice(state.Tables, func(i, j int) bool { return state.Tables[i].Name < state.Tables[j].Name })
	// A snapshot of current models is the input of a new migration, so it
	// gets the generation rules as well.
	return state, state.validateGenerated()
}
func columnFrom(f *schema.Field) (Column, error) {
	c := Column{Name: f.DBName, Primary: f.PrimaryKey, Identity: f.AutoIncrement, NotNull: f.NotNull || f.PrimaryKey}
	if e := runtimeNameError("column", c.Name, f.Schema.Table+"."+f.Name, `set a shorter name with gorm:"column:..."`); e != nil {
		return c, e
	}
	if e := validIdentifier(c.Name); e != nil {
		return c, e
	}
	aliasType, aliasSize, aliased, e := builtinAlias(f)
	if e != nil {
		return c, e
	}
	if f.Serializer != nil || (f.TagSettings["TYPE"] != "" && !aliased) || f.Comment != "" || f.Precision != 0 || f.Scale != 0 {
		return c, unsupportedColumn(f)
	}
	fieldType := f.FieldType
	for fieldType.Kind() == reflect.Pointer {
		fieldType = fieldType.Elem()
	}
	for _, candidate := range []reflect.Type{fieldType, reflect.PointerTo(fieldType)} {
		if _, custom := candidate.MethodByName("GormDBDataType"); custom {
			return c, fmt.Errorf("custom GormDBDataType fields are unsupported")
		}
	}
	// An explicit type tag that spells a built-in mapping, such as type:text
	// or type:varchar(255), records the same column as the untagged field.
	dataType := f.DataType
	if aliased {
		dataType = ""
		c.Type, c.Size = aliasType, aliasSize
	}
	switch dataType {
	case "":
	case schema.Bool:
		c.Type = "bool"
	case schema.Int, schema.Uint:
		c.Type = "int64"
		if f.Size <= 16 {
			c.Type = "int16"
		} else if f.Size <= 32 {
			c.Type = "int32"
		}
		if f.DataType == schema.Uint && f.Size == 16 {
			c.Type = "int32"
		}
		if f.DataType == schema.Uint && f.Size == 32 {
			c.Type = "int64"
		}
	case schema.Float:
		c.Type = "float64"
	case schema.String:
		c.Type = "text"
		if f.Size > 0 {
			c.Type = "varchar"
			c.Size = f.Size
		}
	case schema.Time:
		c.Type = "time"
	case schema.Bytes:
		c.Type = "bytes"
	default:
		return c, fmt.Errorf("unsupported model type %s", f.DataType)
	}
	if c.Identity && (!c.Primary || !strings.HasPrefix(c.Type, "int")) {
		return c, fmt.Errorf("identity is supported only for an integer primary key")
	}
	if f.AutoIncrementIncrement > 1 {
		return c, fmt.Errorf("custom identity increments are unsupported")
	}
	if f.HasDefaultValue && !c.Identity {
		// An explicit typed literal such as '{}'::jsonb is recognized before
		// GORM's quote trimming would turn it into a string literal.
		if raw := strings.TrimSpace(f.TagSettings["DEFAULT"]); typedLiteral.MatchString(raw) {
			value, e := canonicalExpression(raw)
			if e != nil {
				return c, e
			}
			c.Default = &Literal{Kind: "expression", Value: value}
			return c, nil
		}
		if f.DefaultValueInterface == nil {
			if strings.EqualFold(f.DefaultValue, "null") || f.DefaultValue == "" {
				return c, fmt.Errorf("null defaults are unsupported; omit the default")
			}
			value, e := canonicalExpression(f.DefaultValue)
			if e != nil {
				return c, e
			}
			c.Default = &Literal{Kind: "expression", Value: value}
			return c, nil
		}
		v := reflect.ValueOf(f.DefaultValueInterface)
		literal := &Literal{}
		switch v.Kind() {
		case reflect.String:
			literal.Kind = "string"
			literal.Value = v.String()
			if strings.ContainsAny(literal.Value, "\x00\r\n") {
				return c, fmt.Errorf("multiline/control-character defaults are unsupported")
			}
		case reflect.Bool:
			literal.Kind = "bool"
			literal.Value = strconv.FormatBool(v.Bool())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			literal.Kind = "integer"
			literal.Value = strconv.FormatInt(v.Int(), 10)
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			literal.Kind = "integer"
			literal.Value = strconv.FormatUint(v.Uint(), 10)
		case reflect.Float32, reflect.Float64:
			literal.Kind = "float"
			literal.Value = strconv.FormatFloat(v.Float(), 'g', -1, 64)
		default:
			return c, fmt.Errorf("unsupported default literal type")
		}
		c.Default = literal
	}
	return c, nil
}

// validate checks the rules every recorded snapshot must satisfy. It runs when
// history is loaded, planned and verified, so it never gains a rule that could
// reject a snapshot an earlier release recorded; rules for new migrations go in
// validateGenerated.
func (s State) validate() error {
	tables := map[string]Table{}
	names := map[string]bool{}
	for _, reference := range s.References {
		if !reference.Ref.valid() {
			return fmt.Errorf("invalid historical reference")
		}
		for _, table := range reference.Tables {
			if prior, ok := tables[table.Name]; ok && !reflect.DeepEqual(prior, table) {
				return fmt.Errorf("ambiguous external table %s", table.Name)
			}
			if _, seen := tables[table.Name]; seen {
				continue
			}
			tables[table.Name] = table
		}
	}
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
			if c.Identity || c.Serial {
				sequence := sequenceName(t.Name, c.Name)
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
		if primary == 0 {
			return fmt.Errorf("table %s requires a primary key", t.Name)
		}
		// PostgreSQL creates implicit primary-key indexes in the schema namespace.
		implicit := primaryName(t.Name)
		if len(implicit) > 63 || names[implicit] {
			return fmt.Errorf("conflicting/overlong primary-key index %s", implicit)
		}
		names[implicit] = true
		for _, idx := range t.Indexes {
			if e := validIdentifier(idx.Name); e != nil {
				return e
			}
			if err := idx.validate(); err != nil {
				return fmt.Errorf("index %s: %w", idx.Name, err)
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
			for _, c := range idx.Include {
				if _, ok := columns[c]; !ok {
					return fmt.Errorf("unknown INCLUDE column %s", c)
				}
			}
			for _, expr := range idx.Expressions {
				for _, name := range predicateIdentifiers(expr) {
					if _, ok := columns[name]; !ok && !predicateWords[name] {
						return fmt.Errorf("index %s expression refers to unknown column %s", idx.Name, name)
					}
				}
			}
			for _, name := range predicateIdentifiers(idx.Where) {
				if _, ok := columns[name]; !ok && !predicateWords[name] {
					return fmt.Errorf("index %s predicate refers to unknown column %s", idx.Name, name)
				}
			}
		}
		constraints := map[string]bool{implicit: true}
		for _, exclusion := range t.Exclusions {
			constraints[exclusion.Name] = true
		}
		for _, exclusion := range t.Exclusions {
			if err := exclusion.validate(); err != nil {
				return fmt.Errorf("exclusion %s: %w", exclusion.Name, err)
			}
			if names[exclusion.Name] {
				return fmt.Errorf("duplicate schema object %s", exclusion.Name)
			}
			names[exclusion.Name] = true
			for _, expr := range exclusion.Expressions {
				for _, name := range predicateIdentifiers(expr) {
					if _, ok := columns[name]; !ok && !predicateWords[name] {
						return fmt.Errorf("exclusion %s refers to unknown column %s", exclusion.Name, name)
					}
				}
			}
		}
		for _, check := range t.Checks {
			if err := validIdentifier(check.Name); err != nil {
				return err
			}
			if constraints[check.Name] {
				return fmt.Errorf("duplicate constraint %s", check.Name)
			}
			constraints[check.Name] = true
			if strings.TrimSpace(check.Expression) == "" || strings.ContainsAny(check.Expression, ";\x00") || strings.Contains(check.Expression, "-- +goose") {
				return fmt.Errorf("unsupported check expression %s", check.Name)
			}
		}
		for _, fk := range t.ForeignKeys {
			if fk.InitiallyDeferred && !fk.Deferrable {
				return fmt.Errorf("foreign key %s cannot be initially deferred without DEFERRABLE", fk.Name)
			}
			if e := validIdentifier(fk.Name); e != nil {
				return e
			}
			if constraints[fk.Name] {
				return fmt.Errorf("duplicate constraint %s", fk.Name)
			}
			constraints[fk.Name] = true

			cols, refs := fk.columns(), fk.references()
			if len(cols) == 0 || len(cols) != len(refs) {
				return fmt.Errorf("invalid foreign key arity %s", fk.Name)
			}
			if (len(fk.Columns) > 0 && fk.Column != "") || (len(fk.References) > 0 && fk.Reference != "") {
				return fmt.Errorf("ambiguous foreign key encoding")
			}
			target, ok := tables[fk.Table]
			if !ok {
				return fmt.Errorf("unknown reference table %s", fk.Table)
			}
			targetColumns := map[string]Column{}
			var primaryNames []string
			for _, col := range target.Columns {
				targetColumns[col.Name] = col
				if col.Primary {
					primaryNames = append(primaryNames, col.Name)
				}
			}
			sameSet := func(a, b []string) bool {
				if len(a) != len(b) {
					return false
				}
				a = append([]string(nil), a...)
				b = append([]string(nil), b...)
				sort.Strings(a)
				sort.Strings(b)
				return reflect.DeepEqual(a, b)
			}
			unique := sameSet(primaryNames, refs)
			for _, idx := range target.Indexes {
				// PostgreSQL cannot reference partial or deferrable uniqueness.
				if idx.Unique && idx.Where == "" && !idx.Deferrable && len(idx.Expressions) == 0 && sameSet(idx.Columns, refs) {
					unique = true
				}
			}
			if !unique {
				return fmt.Errorf("foreign key %s must reference a complete primary or unique key", fk.Name)
			}
			used := map[string]bool{}
			for i, col := range cols {
				_, ok := columns[col]
				if !ok || used[col] {
					return fmt.Errorf("unknown/duplicate foreign key column %s", col)
				}
				used[col] = true
				if _, ok := targetColumns[refs[i]]; !ok {
					return fmt.Errorf("unknown foreign key reference %s", refs[i])
				}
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

// validateGenerated adds the rules for snapshots that new migrations are built
// from (Generate, Record and RecordOperations). They catch mistakes before SQL
// is published, but earlier releases recorded snapshots without them, so they
// must never run on recorded history:
//   - relations (tables, indexes, sequences, exclusion indexes) share one
//     PostgreSQL namespace with referenced apps' relations, and constraint names
//     are unique per table;
//   - a foreign key cannot SET NULL on a required column, or SET DEFAULT on a
//     required column without a default.
func (s State) validateGenerated() error {
	// The namespace check runs first: it names both sources of a collision.
	if err := validateNamespaceNames(s); err != nil {
		return err
	}
	if err := s.validate(); err != nil {
		return err
	}
	for _, t := range s.Tables {
		columns := map[string]Column{}
		for _, c := range t.Columns {
			columns[c.Name] = c
		}
		for _, fk := range t.ForeignKeys {
			cols := fk.Columns
			if len(cols) == 0 {
				cols = []string{fk.Column}
			}
			for _, col := range cols {
				source := columns[col]
				if (fk.OnDelete == "SET NULL" || fk.OnUpdate == "SET NULL") && source.NotNull {
					return fmt.Errorf("foreign key %s cannot SET NULL on required column %s", fk.Name, col)
				}
				if (fk.OnDelete == "SET DEFAULT" || fk.OnUpdate == "SET DEFAULT") && source.NotNull && source.Default == nil {
					return fmt.Errorf("foreign key %s cannot SET DEFAULT on required column %s without a default", fk.Name, col)
				}
			}
		}
	}
	return nil
}
