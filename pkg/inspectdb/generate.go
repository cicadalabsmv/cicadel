package inspectdb

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// GenerateOptions controls Go model declaration generation from an introspected Schema.
type GenerateOptions struct {
	// Package is the Go package name emitted at the top of the file. Defaults to "models".
	Package string
	// IncludeViews emits read-only structs for introspected views and materialized views.
	IncludeViews bool
	// EmitRegistry emits a Models() []cicadel.Model helper listing generated table structs.
	EmitRegistry bool
}

// ModelSpec summarizes one generated Go struct.
type ModelSpec struct {
	Table      string   `json:"table"`
	StructName string   `json:"struct_name"`
	Kind       string   `json:"kind"`
	Fields     []string `json:"fields"`
}

// Output holds the formatted Go source and structured diagnostics produced by Generate.
type Output struct {
	Source      []byte       `json:"-"`
	Models      []ModelSpec  `json:"models"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

var (
	validTableIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	numericWithScale     = regexp.MustCompile(`^numeric\(([0-9]+),([0-9]+)\)$`)
	varcharWithSize      = regexp.MustCompile(`^(?:character varying|character)\(([0-9]+)\)$`)
)

// Generate emits deterministic, gofmt-formatted Go model declarations from s,
// preserving unmapped PostgreSQL features as review comments and diagnostics.
func Generate(s *Schema, opts GenerateOptions) (*Output, error) {
	if s == nil {
		return nil, errors.New("inspectdb: schema is required")
	}
	pkg := strings.TrimSpace(opts.Package)
	if pkg == "" {
		pkg = "models"
	}
	if !token.IsIdentifier(pkg) || token.Lookup(pkg).IsKeyword() {
		return nil, fmt.Errorf("inspectdb: invalid Go package name %q", pkg)
	}

	out := &Output{}
	out.Diagnostics = append(out.Diagnostics, s.Diagnostics...)

	enumValues := map[string][]string{}
	for _, e := range s.Enums {
		enumValues[e.Name] = e.Values
	}

	// First pass: choose unique Go struct names for every emitted table/view.
	var tables []Table
	for _, t := range s.Tables {
		if (t.Kind == "view" || t.Kind == "materialized_view") && !opts.IncludeViews {
			continue
		}
		tables = append(tables, t)
	}

	structByTable := map[string]string{}
	usedStructs := map[string]string{}
	for _, t := range tables {
		name := tableToStructName(t.Name)
		if prev, exists := usedStructs[name]; exists {
			base := name
			suffix := 2
			for usedStructs[fmt.Sprintf("%s%d", base, suffix)] != "" {
				suffix++
			}
			name = fmt.Sprintf("%s%d", base, suffix)
			out.Diagnostics = append(out.Diagnostics, Diagnostic{
				Severity: SeverityWarning,
				Code:     "struct_name_collision",
				Table:    t.Name,
				Message:  fmt.Sprintf("table %q collides with %q for Go struct %s; renamed to %s", t.Name, prev, base, name),
			})
		}
		usedStructs[name] = t.Name
		structByTable[t.Name] = name
	}

	imports := map[string]bool{}
	var body bytes.Buffer

	type regEntry struct {
		modelName  string
		tableName  string
		structName string
	}
	var registryEntries []regEntry

	for _, t := range tables {
		structName := structByTable[t.Name]
		isView := t.Kind == "view" || t.Kind == "materialized_view"
		if isView {
			out.Diagnostics = append(out.Diagnostics, Diagnostic{
				Severity: SeverityInfo,
				Code:     "read_only_view",
				Table:    t.Name,
				Message:  fmt.Sprintf("%s %q is read-only; fields are tagged gorm:\"->\"", t.Kind, t.Name),
			})
		}
		if t.Kind == "partitioned_table" {
			out.Diagnostics = append(out.Diagnostics, Diagnostic{
				Severity: SeverityInfo,
				Code:     "partitioned_table",
				Table:    t.Name,
				Message:  fmt.Sprintf("table %q is partitioned; partition definitions require manual review", t.Name),
			})
		}
		if !isView && len(t.PrimaryKey) == 0 {
			out.Diagnostics = append(out.Diagnostics, Diagnostic{
				Severity: SeverityWarning,
				Code:     "missing_primary_key",
				Table:    t.Name,
				Message:  fmt.Sprintf("table %q has no primary key; GORM updates, forms/model and fixtures require a primary key", t.Name),
			})
		}
		if len(t.PrimaryKey) > 1 {
			out.Diagnostics = append(out.Diagnostics, Diagnostic{
				Severity: SeverityWarning,
				Code:     "composite_primary_key",
				Table:    t.Name,
				Message:  fmt.Sprintf("table %q has a composite primary key (%s); forms/model, admin and fixtures require a single primary key", t.Name, strings.Join(t.PrimaryKey, ", ")),
			})
		}

		// Map single-column and multi-column indexes per column.
		colIndexes := map[string][]string{}
		var tableNotes []string
		for _, idx := range t.Indexes {
			if idx.Primary {
				continue
			}
			if idx.HasExpressions || len(idx.Columns) == 0 {
				out.Diagnostics = append(out.Diagnostics, Diagnostic{
					Severity: SeverityWarning,
					Code:     "expression_index",
					Table:    t.Name,
					Message:  fmt.Sprintf("index %q uses SQL expressions and cannot be represented in GORM struct tags: %s", idx.Name, idx.Definition),
				})
				tableNotes = append(tableNotes, fmt.Sprintf("Expression index %s (manual review): %s", idx.Name, idx.Definition))
				continue
			}
			if len(idx.IncludeColumns) > 0 {
				out.Diagnostics = append(out.Diagnostics, Diagnostic{
					Severity: SeverityWarning,
					Code:     "include_index",
					Table:    t.Name,
					Message:  fmt.Sprintf("index %q uses INCLUDE (%s); covering columns are not represented in GORM struct tags", idx.Name, strings.Join(idx.IncludeColumns, ", ")),
				})
				tableNotes = append(tableNotes, fmt.Sprintf("Covering index %s includes (%s): %s", idx.Name, strings.Join(idx.IncludeColumns, ", "), idx.Definition))
			}
			for pos, colName := range idx.Columns {
				tag := formatIndexTag(idx, pos, len(idx.Columns))
				colIndexes[colName] = append(colIndexes[colName], tag)
			}
		}

		// Collect check constraints as table notes (safe against GORM semicolon parsing issues).
		for _, chk := range t.CheckConstraints {
			tableNotes = append(tableNotes, fmt.Sprintf("CHECK %s: (%s)", chk.Name, chk.Expression))
			out.Diagnostics = append(out.Diagnostics, Diagnostic{
				Severity: SeverityInfo,
				Code:     "check_constraint",
				Table:    t.Name,
				Message:  fmt.Sprintf("check constraint %q (%s) preserved as review comment", chk.Name, chk.Expression),
			})
		}

		// Inspect foreign keys: single-column same-schema FKs become Go relation fields;
		// composite or external-schema FKs become explicit review notes + diagnostics.
		type relPlan struct {
			fk         ForeignKey
			localCol   Column
			localField string
			refStruct  string
			refCol     string
		}
		var relations []relPlan
		colByName := map[string]Column{}
		for _, c := range t.Columns {
			colByName[c.Name] = c
		}
		for _, fk := range t.ForeignKeys {
			if len(fk.Columns) != 1 || len(fk.RefColumns) != 1 {
				out.Diagnostics = append(out.Diagnostics, Diagnostic{
					Severity: SeverityWarning,
					Code:     "composite_foreign_key",
					Table:    t.Name,
					Message:  fmt.Sprintf("composite foreign key %q (%s -> %s.%s(%s)) requires manual review", fk.Name, strings.Join(fk.Columns, ", "), fk.RefSchema, fk.RefTable, strings.Join(fk.RefColumns, ", ")),
				})
				tableNotes = append(tableNotes, fmt.Sprintf("Composite FK %s: (%s) REFERENCES %s.%s(%s)", fk.Name, strings.Join(fk.Columns, ", "), fk.RefSchema, fk.RefTable, strings.Join(fk.RefColumns, ", ")))
				continue
			}
			refStruct, ok := structByTable[fk.RefTable]
			if fk.RefSchema != s.Name || !ok {
				out.Diagnostics = append(out.Diagnostics, Diagnostic{
					Severity: SeverityWarning,
					Code:     "external_foreign_key",
					Table:    t.Name,
					Message:  fmt.Sprintf("foreign key %q references %s.%s(%s) which is outside the generated model set", fk.Name, fk.RefSchema, fk.RefTable, fk.RefColumns[0]),
				})
				tableNotes = append(tableNotes, fmt.Sprintf("External FK %s: (%s) REFERENCES %s.%s(%s)", fk.Name, fk.Columns[0], fk.RefSchema, fk.RefTable, fk.RefColumns[0]))
				continue
			}
			relations = append(relations, relPlan{
				fk:        fk,
				localCol:  colByName[fk.Columns[0]],
				refStruct: refStruct,
				refCol:    fk.RefColumns[0],
			})
		}

		// Emit struct comment block.
		fmt.Fprintf(&body, "// %s maps PostgreSQL %s %q.%q.\n", structName, strings.ReplaceAll(t.Kind, "_", " "), t.Schema, t.Name)
		if t.Comment != "" {
			for _, line := range strings.Split(strings.TrimSpace(t.Comment), "\n") {
				fmt.Fprintf(&body, "// %s\n", strings.TrimSpace(line))
			}
		}
		if !isView && len(t.PrimaryKey) == 0 {
			fmt.Fprintf(&body, "// TODO(inspectdb): table %q has no primary key.\n", t.Name)
		}
		if len(t.PrimaryKey) > 1 {
			fmt.Fprintf(&body, "// TODO(inspectdb): composite primary key (%s); review before using forms/model or admin.\n", strings.Join(t.PrimaryKey, ", "))
		}
		for _, note := range tableNotes {
			fmt.Fprintf(&body, "// %s\n", sanitizeComment(note))
		}
		fmt.Fprintf(&body, "type %s struct {\n", structName)

		usedFields := map[string]bool{"TableName": true}
		fieldByCol := map[string]string{}
		spec := ModelSpec{Table: t.Name, StructName: structName, Kind: t.Kind}

		for _, col := range t.Columns {
			fieldName := columnToFieldName(col.Name)
			origField := fieldName
			if usedFields[fieldName] {
				suffix := 2
				for usedFields[fmt.Sprintf("%s%d", fieldName, suffix)] {
					suffix++
				}
				fieldName = fmt.Sprintf("%s%d", fieldName, suffix)
				out.Diagnostics = append(out.Diagnostics, Diagnostic{
					Severity: SeverityWarning,
					Code:     "field_name_collision",
					Table:    t.Name,
					Column:   col.Name,
					Message:  fmt.Sprintf("column %q collides with Go identifier %s; renamed to %s", col.Name, origField, fieldName),
				})
			}
			usedFields[fieldName] = true
			fieldByCol[col.Name] = fieldName
			spec.Fields = append(spec.Fields, fieldName)

			mapped := mapColumnType(t.Name, col, enumValues, &out.Diagnostics)
			for _, imp := range mapped.imports {
				imports[imp] = true
			}

			var tags []string
			tags = append(tags, "column:"+col.Name)
			if isView || col.Generated != "" {
				tags = append(tags, "->")
				if col.Generated != "" {
					out.Diagnostics = append(out.Diagnostics, Diagnostic{
						Severity: SeverityInfo,
						Code:     "generated_column",
						Table:    t.Name,
						Column:   col.Name,
						Message:  fmt.Sprintf("generated column %q (%s) marked read-only (gorm:\"->\")", col.Name, col.Default),
					})
				}
			}
			if col.PrimaryKey {
				tags = append(tags, "primaryKey")
				if !col.Serial && col.Identity == "" {
					tags = append(tags, "autoIncrement:false")
				}
			}
			if mapped.gormType != "" {
				tags = append(tags, "type:"+mapped.gormType)
			}
			if mapped.size > 0 {
				tags = append(tags, fmt.Sprintf("size:%d", mapped.size))
			}
			if col.NotNull && !col.PrimaryKey && mapped.goType != "gorm.DeletedAt" {
				tags = append(tags, "not null")
			}

			var fieldComment string
			if col.Default != "" && !col.Serial && col.Identity == "" && col.Generated == "" {
				if defTag, ok := safeDefaultTag(col.Default); ok {
					tags = append(tags, "default:"+defTag)
				} else {
					fieldComment = fmt.Sprintf("default: %s", sanitizeComment(col.Default))
				}
			}
			tags = append(tags, colIndexes[col.Name]...)

			if mapped.todo != "" {
				fmt.Fprintf(&body, "\t// TODO(inspectdb): %s\n", sanitizeComment(mapped.todo))
			}
			if col.Comment != "" {
				fmt.Fprintf(&body, "\t// %s\n", sanitizeComment(col.Comment))
			}
			tagLiteral := formatStructTag(strings.Join(tags, ";"))
			if fieldComment != "" {
				fmt.Fprintf(&body, "\t%s %s %s // %s\n", fieldName, mapped.goType, tagLiteral, fieldComment)
			} else {
				fmt.Fprintf(&body, "\t%s %s %s\n", fieldName, mapped.goType, tagLiteral)
			}
		}

		// Emit single-column BelongsTo relation fields.
		for _, rel := range relations {
			localField := fieldByCol[rel.localCol.Name]
			relName := relationFieldName(rel.localCol.Name, rel.refStruct)
			if usedFields[relName] {
				relName = relName + "Ref"
				suffix := 2
				for usedFields[relName] {
					relName = fmt.Sprintf("%sRef%d", relationFieldName(rel.localCol.Name, rel.refStruct), suffix)
					suffix++
				}
			}
			usedFields[relName] = true
			spec.Fields = append(spec.Fields, relName)

			// Use pointer for nullable or self-referencing FKs so Go struct size stays finite.
			relType := rel.refStruct
			if !rel.localCol.NotNull || rel.refStruct == structName {
				relType = "*" + rel.refStruct
			}
			refField := columnToFieldName(rel.refCol)
			var relTags []string
			relTags = append(relTags, "foreignKey:"+localField)
			relTags = append(relTags, "references:"+refField)
			var constraints []string
			if rel.fk.OnUpdate != "" && rel.fk.OnUpdate != "NO ACTION" {
				constraints = append(constraints, "OnUpdate:"+rel.fk.OnUpdate)
			}
			if rel.fk.OnDelete != "" && rel.fk.OnDelete != "NO ACTION" {
				constraints = append(constraints, "OnDelete:"+rel.fk.OnDelete)
			}
			if len(constraints) > 0 {
				relTags = append(relTags, "constraint:"+strings.Join(constraints, ","))
			}
			fmt.Fprintf(&body, "\t%s %s %s\n", relName, relType, formatStructTag(strings.Join(relTags, ";")))
		}

		fmt.Fprintf(&body, "}\n\n")
		fmt.Fprintf(&body, "// TableName returns the explicit PostgreSQL table name.\n")
		fmt.Fprintf(&body, "func (%s) TableName() string { return %q }\n\n", structName, t.Name)

		out.Models = append(out.Models, spec)
		if opts.EmitRegistry && !isView {
			if validTableIdentifier.MatchString(t.Name) {
				registryEntries = append(registryEntries, regEntry{
					modelName:  modelRegistryName(t.Name),
					tableName:  t.Name,
					structName: structName,
				})
			} else {
				out.Diagnostics = append(out.Diagnostics, Diagnostic{
					Severity: SeverityWarning,
					Code:     "non_standard_table_name",
					Table:    t.Name,
					Message:  fmt.Sprintf("table %q is not a lowercase cicadel.Model identifier; omitted from Models()", t.Name),
				})
			}
		}
	}

	if opts.EmitRegistry {
		imports["github.com/cicadalabsmv/cicadel"] = true
		fmt.Fprintf(&body, "// Models returns the generated models for registration on cicadel.App.Models.\n")
		fmt.Fprintf(&body, "func Models() []cicadel.Model {\n\treturn []cicadel.Model{\n")
		for _, entry := range registryEntries {
			fmt.Fprintf(&body, "\t\tcicadel.ModelOf[%s](%q, %q),\n", entry.structName, entry.modelName, entry.tableName)
		}
		fmt.Fprintf(&body, "\t}\n}\n")
	}

	var file bytes.Buffer
	fmt.Fprintf(&file, "// Code generated by cicadel inspectdb from PostgreSQL schema %q for manual review.\n", s.Name)
	fmt.Fprintf(&file, "// Review types, relations, constraints, and TODO comments before registering models.\n\n")
	fmt.Fprintf(&file, "package %s\n\n", pkg)

	if len(imports) > 0 {
		sortedImports := make([]string, 0, len(imports))
		for imp := range imports {
			sortedImports = append(sortedImports, imp)
		}
		slices.Sort(sortedImports)
		fmt.Fprintf(&file, "import (\n")
		for _, imp := range sortedImports {
			fmt.Fprintf(&file, "\t%q\n", imp)
		}
		fmt.Fprintf(&file, ")\n\n")
	}
	file.Write(body.Bytes())

	formatted, err := format.Source(file.Bytes())
	if err != nil {
		return nil, fmt.Errorf("inspectdb: format generated Go source: %w", err)
	}
	out.Source = formatted
	return out, nil
}

type columnMapping struct {
	goType   string
	gormType string
	size     int
	imports  []string
	todo     string
}

func mapColumnType(table string, col Column, enums map[string][]string, diags *[]Diagnostic) columnMapping {
	nullable := !col.NotNull && !col.PrimaryKey
	ptr := func(base string) string {
		if nullable {
			return "*" + base
		}
		return base
	}
	sqlLower := strings.ToLower(strings.TrimSpace(col.SQLType))

	// Special case: nullable timestamptz deleted_at maps cleanly to gorm.DeletedAt.
	if col.Name == "deleted_at" && nullable && (sqlLower == "timestamp with time zone" || col.TypeName == "timestamptz") {
		return columnMapping{
			goType:  "gorm.DeletedAt",
			imports: []string{"gorm.io/gorm"},
		}
	}

	if col.TypeKind == "e" {
		vals := enums[col.TypeName]
		msg := fmt.Sprintf("PostgreSQL enum %q (%s) mapped to string; native enum lifecycle is outside inferred migrations", col.TypeName, strings.Join(vals, ", "))
		*diags = append(*diags, Diagnostic{
			Severity: SeverityWarning,
			Code:     "enum_type",
			Table:    table,
			Column:   col.Name,
			Message:  msg,
		})
		return columnMapping{
			goType:   ptr("string"),
			gormType: col.TypeName,
			todo:     msg,
		}
	}
	if col.TypeKind == "d" {
		msg := fmt.Sprintf("PostgreSQL domain %q mapped to string; verify Go type and domain constraints", col.TypeName)
		*diags = append(*diags, Diagnostic{
			Severity: SeverityWarning,
			Code:     "domain_type",
			Table:    table,
			Column:   col.Name,
			Message:  msg,
		})
		return columnMapping{
			goType:   ptr("string"),
			gormType: col.TypeName,
			todo:     msg,
		}
	}

	if m := numericWithScale.FindStringSubmatch(sqlLower); m != nil {
		return columnMapping{
			goType:   ptr("fields.Decimal"),
			gormType: fmt.Sprintf("numeric(%s,%s)", m[1], m[2]),
			imports:  []string{"github.com/cicadalabsmv/cicadel/pkg/fields"},
		}
	}
	if m := varcharWithSize.FindStringSubmatch(sqlLower); m != nil {
		n := 0
		fmt.Sscanf(m[1], "%d", &n)
		return columnMapping{
			goType: ptr("string"),
			size:   n,
		}
	}

	switch col.TypeName {
	case "int2":
		return columnMapping{goType: ptr("int16")}
	case "int4":
		return columnMapping{goType: ptr("int32")}
	case "int8":
		return columnMapping{goType: ptr("int64")}
	case "float4":
		return columnMapping{goType: ptr("float32")}
	case "float8":
		return columnMapping{goType: ptr("float64")}
	case "bool":
		return columnMapping{goType: ptr("bool")}
	case "text", "varchar", "bpchar", "name":
		return columnMapping{goType: ptr("string")}
	case "bytea":
		return columnMapping{goType: "[]byte"}
	case "timestamptz":
		return columnMapping{goType: ptr("time.Time"), gormType: "timestamptz", imports: []string{"time"}}
	case "timestamp":
		return columnMapping{goType: ptr("time.Time"), gormType: "timestamp", imports: []string{"time"}}
	case "date":
		return columnMapping{goType: ptr("time.Time"), gormType: "date", imports: []string{"time"}}
	case "uuid":
		return columnMapping{goType: ptr("fields.UUID"), gormType: "uuid", imports: []string{"github.com/cicadalabsmv/cicadel/pkg/fields"}}
	case "jsonb":
		return columnMapping{goType: ptr("fields.JSON[map[string]any]"), gormType: "jsonb", imports: []string{"github.com/cicadalabsmv/cicadel/pkg/fields"}}
	case "json":
		*diags = append(*diags, Diagnostic{
			Severity: SeverityInfo,
			Code:     "json_type",
			Table:    table,
			Column:   col.Name,
			Message:  fmt.Sprintf("column %q uses PostgreSQL json (rather than jsonb); mapped with explicit type:json", col.Name),
		})
		return columnMapping{goType: ptr("fields.JSON[map[string]any]"), gormType: "json", imports: []string{"github.com/cicadalabsmv/cicadel/pkg/fields"}}
	case "numeric":
		return columnMapping{goType: ptr("fields.Decimal"), gormType: "numeric", imports: []string{"github.com/cicadalabsmv/cicadel/pkg/fields"}}
	case "_int8":
		return columnMapping{goType: ptr("fields.Int64Array"), gormType: "bigint[]", imports: []string{"github.com/cicadalabsmv/cicadel/pkg/fields"}}
	case "_text":
		return columnMapping{goType: ptr("fields.TextArray"), gormType: "text[]", imports: []string{"github.com/cicadalabsmv/cicadel/pkg/fields"}}
	case "inet", "cidr", "macaddr", "time", "timetz", "interval":
		return columnMapping{goType: ptr("string"), gormType: sqlLower}
	default:
		msg := fmt.Sprintf("unmapped PostgreSQL type %q (%s) mapped to string; review custom Scanner/Valuer type", col.SQLType, col.TypeName)
		*diags = append(*diags, Diagnostic{
			Severity: SeverityWarning,
			Code:     "unmapped_type",
			Table:    table,
			Column:   col.Name,
			Message:  msg,
		})
		return columnMapping{
			goType:   ptr("string"),
			gormType: sanitizeTagValue(col.SQLType),
			todo:     msg,
		}
	}
}

func formatIndexTag(idx Index, pos, total int) string {
	key := "index"
	if idx.Unique {
		key = "uniqueIndex"
	}
	parts := []string{idx.Name}
	if idx.Method != "" && idx.Method != "btree" {
		parts = append(parts, "type:"+idx.Method)
	}
	if total > 1 {
		parts = append(parts, fmt.Sprintf("priority:%d", pos+1))
	}
	if idx.Where != "" && !strings.ContainsAny(idx.Where, ";\"`") {
		parts = append(parts, "where:"+idx.Where)
	}
	if idx.Constraint && idx.Deferrable {
		if idx.Deferred {
			parts = append(parts, "option:DEFERRABLE INITIALLY DEFERRED")
		} else {
			parts = append(parts, "option:DEFERRABLE")
		}
	}
	return key + ":" + strings.Join(parts, ",")
}

func safeDefaultTag(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 80 {
		return "", false
	}
	if strings.ContainsAny(trimmed, ";\"`\r\n") {
		return "", false
	}
	// Strip simple PostgreSQL type casts like 'active'::text or 0::integer or '{}'::jsonb.
	if base, cast, ok := strings.Cut(trimmed, "::"); ok {
		if !strings.Contains(cast, "(") {
			trimmed = strings.TrimSpace(base)
		}
	}
	lower := strings.ToLower(trimmed)
	if lower == "true" || lower == "false" || lower == "now()" || lower == "current_timestamp" || lower == "gen_random_uuid()" {
		return trimmed, true
	}
	// Plain integers/decimals.
	if regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`).MatchString(trimmed) {
		return trimmed, true
	}
	// Single-quoted literal with no embedded commas/semicolons that could confuse GORM tags.
	if len(trimmed) >= 2 && trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'' && !strings.ContainsAny(trimmed[1:len(trimmed)-1], "'\\,;") {
		return trimmed, true
	}
	return "", false
}

func formatStructTag(gormValue string) string {
	inner := fmt.Sprintf("gorm:%q", gormValue)
	if strings.ContainsAny(inner, "`\r\n") {
		return strconv.Quote(inner)
	}
	return "`" + inner + "`"
}

func sanitizeTagValue(s string) string {
	return strings.NewReplacer(";", " ", "\"", "", "`", "", "\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
}

func sanitizeComment(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var commonInitialisms = map[string]string{
	"id":    "ID",
	"ids":   "IDs",
	"url":   "URL",
	"urls":  "URLs",
	"uri":   "URI",
	"uris":  "URIs",
	"uuid":  "UUID",
	"uuids": "UUIDs",
	"http":  "HTTP",
	"html":  "HTML",
	"json":  "JSON",
	"xml":   "XML",
	"sql":   "SQL",
	"ip":    "IP",
	"ips":   "IPs",
	"api":   "API",
	"apis":  "APIs",
	"sku":   "SKU",
	"skus":  "SKUs",
}

func toExportedGoName(raw string) string {
	parts := splitIdentParts(raw)
	if len(parts) == 0 {
		return "Field"
	}
	var b strings.Builder
	for _, p := range parts {
		lower := strings.ToLower(p)
		if init, ok := commonInitialisms[lower]; ok {
			b.WriteString(init)
			continue
		}
		b.WriteByte(byte(unicode.ToUpper(rune(lower[0]))))
		b.WriteString(lower[1:])
	}
	out := b.String()
	if out == "" || out[0] < 'A' || out[0] > 'Z' {
		out = "F" + out
	}
	if !token.IsIdentifier(out) || token.Lookup(out).IsKeyword() {
		out += "Field"
	}
	return out
}

func tableToStructName(table string) string {
	parts := splitIdentParts(table)
	if len(parts) > 0 {
		parts[len(parts)-1] = singularizeWord(parts[len(parts)-1])
	}
	return toExportedGoName(strings.Join(parts, "_"))
}

func columnToFieldName(col string) string {
	return toExportedGoName(col)
}

func relationFieldName(fkCol, refStruct string) string {
	if strings.HasSuffix(strings.ToLower(fkCol), "_id") && len(fkCol) > 3 {
		return toExportedGoName(fkCol[:len(fkCol)-3])
	}
	return refStruct
}

func modelRegistryName(table string) string {
	parts := splitIdentParts(strings.ToLower(table))
	if len(parts) == 0 {
		return "model"
	}
	parts[len(parts)-1] = singularizeWord(parts[len(parts)-1])
	name := strings.Join(parts, "_")
	if len(name) > 40 {
		name = name[:40]
	}
	if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(name) {
		return "m_" + strings.TrimLeft(name, "_")
	}
	return name
}

func splitIdentParts(s string) []string {
	var parts []string
	var cur []byte
	flush := func() {
		if len(cur) > 0 {
			parts = append(parts, string(cur))
			cur = cur[:0]
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			cur = append(cur, c)
		} else {
			flush()
		}
	}
	flush()
	return parts
}

func singularizeWord(word string) string {
	lower := strings.ToLower(word)
	if len(lower) <= 3 {
		return lower
	}
	switch lower {
	case "status", "news", "series", "species", "address", "business", "access", "process", "progress", "alias", "canvas", "campus", "focus", "basis", "analysis":
		return lower
	}
	if strings.HasSuffix(lower, "ies") && len(lower) > 4 {
		return lower[:len(lower)-3] + "y"
	}
	if strings.HasSuffix(lower, "ses") || strings.HasSuffix(lower, "xes") || strings.HasSuffix(lower, "ches") || strings.HasSuffix(lower, "shes") {
		return lower[:len(lower)-2]
	}
	if strings.HasSuffix(lower, "s") && !strings.HasSuffix(lower, "ss") && !strings.HasSuffix(lower, "us") && !strings.HasSuffix(lower, "is") {
		return lower[:len(lower)-1]
	}
	return lower
}
