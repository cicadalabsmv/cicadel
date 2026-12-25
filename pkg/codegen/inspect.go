package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// ModelInfo describes a GORM model inspected statically from Go AST.
type ModelInfo struct {
	App          string      `json:"app"`
	Package      string      `json:"package"`
	AppDir       string      `json:"app_dir"`
	ModelName    string      `json:"model_name"`
	TableName    string      `json:"table_name"`
	PrimaryKey   string      `json:"primary_key"`
	VersionField string      `json:"version_field,omitempty"`
	Fields       []FieldInfo `json:"fields"`
}

// FieldInfo describes one model struct field and its form/UI/GORM metadata.
type FieldInfo struct {
	Name         string `json:"name"`
	GoType       string `json:"go_type"`
	Column       string `json:"column"`
	Input        string `json:"input"`
	Label        string `json:"label"`
	Widget       string `json:"widget"`
	Required     bool   `json:"required"`
	MaxRunes     int    `json:"max_runes,omitempty"`
	ReadOnly     bool   `json:"read_only"`
	IsForeignKey bool   `json:"is_foreign_key"`
	IsTimestamp  bool   `json:"is_timestamp"`
	IsSoftDelete bool   `json:"is_soft_delete"`
	SkipForm     bool   `json:"skip_form"`
	GormTag      string `json:"gorm_tag,omitempty"`

	isAssociation bool
}

// EditableFields returns the fields eligible for model form binding and input DTOs.
func (m ModelInfo) EditableFields() []FieldInfo {
	var out []FieldInfo
	for _, f := range m.Fields {
		if !f.SkipForm && !f.isAssociation {
			out = append(out, f)
		}
	}
	return out
}

// InspectAppModels statically inspects all GORM model structs in apps/<appName>/.
func InspectAppModels(projectRoot, appName string) ([]ModelInfo, error) {
	if projectRoot == "" {
		projectRoot = "."
	}
	if !appNameRe.MatchString(appName) {
		return nil, fmt.Errorf("codegen: invalid app name %q", appName)
	}
	appDir := filepath.Join(projectRoot, "apps", appName)
	info, err := os.Stat(appDir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("codegen: app directory %s not found", filepath.ToSlash(filepath.Join("apps", appName)))
	}

	entries, err := os.ReadDir(appDir)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	var parsedFiles []*ast.File
	var pkgName string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_templ.go") {
			continue
		}
		filePath := filepath.Join(appDir, name)
		af, err := parser.ParseFile(fset, filePath, nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("codegen: parse %s: %w", filepath.ToSlash(filepath.Join("apps", appName, name)), err)
		}
		if pkgName == "" {
			pkgName = af.Name.Name
		}
		parsedFiles = append(parsedFiles, af)
	}
	if len(parsedFiles) == 0 {
		return nil, fmt.Errorf("codegen: no Go source files found in %s", filepath.ToSlash(filepath.Join("apps", appName)))
	}

	registeredModels := findRegisteredModels(parsedFiles)
	tableNames := findTableNames(parsedFiles)
	structs := map[string]*ast.StructType{}
	for _, af := range parsedFiles {
		for _, decl := range af.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				structs[ts.Name.Name] = st
			}
		}
	}

	var models []ModelInfo
	for name, st := range structs {
		if !isLikelyModel(name, st, registeredModels, tableNames) {
			continue
		}
		m := buildModelInfo(fset, appName, pkgName, filepath.ToSlash(filepath.Join("apps", appName)), name, st, tableNames[name])
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool {
		return models[i].ModelName < models[j].ModelName
	})
	return models, nil
}

// InspectModel inspects a specific named model struct in apps/<appName>/.
func InspectModel(projectRoot, appName, modelName string) (ModelInfo, error) {
	models, err := InspectAppModels(projectRoot, appName)
	if err != nil {
		return ModelInfo{}, err
	}
	for _, m := range models {
		if m.ModelName == modelName {
			return m, nil
		}
	}
	avail := make([]string, 0, len(models))
	for _, m := range models {
		avail = append(avail, m.ModelName)
	}
	if len(avail) == 0 {
		return ModelInfo{}, fmt.Errorf("codegen: model %q not found in app %q (available models: none)", modelName, appName)
	}
	return ModelInfo{}, fmt.Errorf("codegen: model %q not found in app %q (available models: %s)", modelName, appName, strings.Join(avail, ", "))
}

func findRegisteredModels(files []*ast.File) map[string]bool {
	out := map[string]bool{}
	for _, af := range files {
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			idx, ok := call.Fun.(*ast.IndexExpr)
			if !ok {
				return true
			}
			sel, ok := idx.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "ModelOf" {
				return true
			}
			if ident, ok := idx.Index.(*ast.Ident); ok {
				out[ident.Name] = true
			}
			return true
		})
	}
	return out
}

func findTableNames(files []*ast.File) map[string]string {
	out := map[string]string{}
	for _, af := range files {
		for _, decl := range af.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "TableName" || fn.Body == nil {
				continue
			}
			recvType := receiverBaseName(fn.Recv.List[0].Type)
			if recvType == "" {
				continue
			}
			for _, stmt := range fn.Body.List {
				ret, ok := stmt.(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					continue
				}
				lit, ok := ret.Results[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				if v, err := strconv.Unquote(lit.Value); err == nil && v != "" {
					out[recvType] = v
				}
			}
		}
	}
	return out
}

func receiverBaseName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

func isLikelyModel(name string, st *ast.StructType, registered map[string]bool, tableNames map[string]string) bool {
	if registered[name] {
		return true
	}
	if _, ok := tableNames[name]; ok {
		return true
	}
	if !isExportedIdent(name) {
		return false
	}
	for _, suffix := range []string{"Input", "Output", "Props", "Slots", "Config", "CRUDConfig", "PageConfig", "State"} {
		if strings.HasSuffix(name, suffix) {
			return false
		}
	}
	if st.Fields == nil {
		return false
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if exprString(nil, field.Type) == "gorm.Model" {
				return true
			}
			continue
		}
		tag := parseGormTag(field.Tag)
		if hasGormDirective(tag, "primaryKey") || hasGormDirective(tag, "primary_key") {
			return true
		}
		for _, ident := range field.Names {
			if ident.Name == "ID" {
				return true
			}
		}
	}
	return false
}

func buildModelInfo(fset *token.FileSet, appName, pkgName, appDir, modelName string, st *ast.StructType, explicitTable string) ModelInfo {
	tableName := explicitTable
	if tableName == "" {
		tableName = appName + "_" + pluralize(toSnakeCase(modelName))
	}
	m := ModelInfo{
		App:       appName,
		Package:   pkgName,
		AppDir:    appDir,
		ModelName: modelName,
		TableName: tableName,
	}

	if st.Fields == nil {
		return m
	}

	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if exprString(fset, field.Type) == "gorm.Model" {
				m.PrimaryKey = "ID"
				m.Fields = append(m.Fields,
					FieldInfo{Name: "ID", GoType: "uint", Column: "id", Input: "id", Label: "ID", Widget: "number", ReadOnly: true, SkipForm: true},
					FieldInfo{Name: "CreatedAt", GoType: "time.Time", Column: "created_at", Input: "created_at", Label: "Created At", Widget: "datetime-local", ReadOnly: true, IsTimestamp: true, SkipForm: true},
					FieldInfo{Name: "UpdatedAt", GoType: "time.Time", Column: "updated_at", Input: "updated_at", Label: "Updated At", Widget: "datetime-local", ReadOnly: true, IsTimestamp: true, SkipForm: true},
					FieldInfo{Name: "DeletedAt", GoType: "gorm.DeletedAt", Column: "deleted_at", Input: "deleted_at", Label: "Deleted At", Widget: "datetime-local", ReadOnly: true, IsTimestamp: true, IsSoftDelete: true, SkipForm: true},
				)
			}
			continue
		}
		gormTag := parseGormTag(field.Tag)
		if strings.TrimSpace(gormTag) == "-" {
			continue
		}
		goType := exprString(fset, field.Type)
		isAssoc := isAssociationType(field.Type, goType)
		for _, ident := range field.Names {
			if !ident.IsExported() {
				continue
			}
			fi := inspectField(ident.Name, goType, gormTag, isAssoc)
			if isPrimaryKeyField(fi, gormTag) && m.PrimaryKey == "" {
				m.PrimaryKey = fi.Name
				fi.ReadOnly = true
				fi.SkipForm = true
			}
			if fi.Name == "Version" && (fi.GoType == "int" || fi.GoType == "int64") {
				m.VersionField = "Version"
				fi.ReadOnly = true
				fi.SkipForm = true
				fi.Required = false
			}
			m.Fields = append(m.Fields, fi)
		}
	}
	if m.PrimaryKey == "" {
		for i := range m.Fields {
			if m.Fields[i].Name == "ID" {
				m.PrimaryKey = "ID"
				m.Fields[i].ReadOnly = true
				m.Fields[i].SkipForm = true
				break
			}
		}
	}
	return m
}

func inspectField(name, goType, gormTag string, isAssoc bool) FieldInfo {
	col := gormDirectiveValue(gormTag, "column")
	if col == "" {
		col = toSnakeCase(name)
	}
	fi := FieldInfo{
		Name:          name,
		GoType:        goType,
		Column:        col,
		Input:         col,
		Label:         toTitleLabel(name),
		GormTag:       gormTag,
		isAssociation: isAssoc,
	}

	isPK := name == "ID" || hasGormDirective(gormTag, "primaryKey") || hasGormDirective(gormTag, "primary_key")
	isTS := name == "CreatedAt" || name == "UpdatedAt" || hasGormDirective(gormTag, "autoCreateTime") || hasGormDirective(gormTag, "autoUpdateTime")
	isSoftDel := name == "DeletedAt" || goType == "gorm.DeletedAt" || strings.HasSuffix(goType, ".DeletedAt")
	isOwner := name == "OwnerID"

	if isSoftDel {
		isTS = true
		fi.IsSoftDelete = true
	}
	fi.IsTimestamp = isTS

	if isPK || isTS || isSoftDel || isOwner || isAssoc || hasGormDirectiveValue(gormTag, "<-", "false") {
		fi.ReadOnly = true
		fi.SkipForm = true
	}
	if strings.HasSuffix(name, "ID") && name != "ID" && isForeignKeyType(goType) {
		fi.IsForeignKey = true
	}
	if !fi.SkipForm && !hasGormDirectiveKey(gormTag, "default") && (hasGormDirective(gormTag, "not null") || hasGormDirective(gormTag, "notnull")) {
		fi.Required = true
	}
	if size := parseGormSize(gormTag); size > 0 {
		fi.MaxRunes = size
	}
	fi.Widget = inferWidget(name, goType, gormTag)
	return fi
}

func isPrimaryKeyField(fi FieldInfo, gormTag string) bool {
	return fi.Name == "ID" || hasGormDirective(gormTag, "primaryKey") || hasGormDirective(gormTag, "primary_key")
}

func inferWidget(name, goType, gormTag string) string {
	baseType := strings.TrimPrefix(goType, "*")
	switch baseType {
	case "bool":
		return "checkbox"
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64", "fields.Decimal":
		return "number"
	case "time.Time", "gorm.DeletedAt":
		return "datetime-local"
	case "string":
		lowerTag := strings.ToLower(gormTag)
		if strings.Contains(lowerTag, "type:text") {
			return "textarea"
		}
		lowerName := strings.ToLower(name)
		switch lowerName {
		case "body", "description", "content", "notes", "bio", "summary":
			return "textarea"
		}
		if strings.Contains(lowerName, "email") {
			return "email"
		}
		if lowerName == "url" || strings.HasSuffix(lowerName, "url") || strings.Contains(lowerName, "website") {
			return "url"
		}
		return "text"
	default:
		return "text"
	}
}

func isForeignKeyType(goType string) bool {
	base := strings.TrimPrefix(goType, "*")
	switch base {
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"string", "fields.UUID":
		return true
	default:
		return false
	}
}

func isAssociationType(expr ast.Expr, goType string) bool {
	base := strings.TrimPrefix(goType, "*")
	switch base {
	case "string", "bool",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64",
		"time.Time", "fields.Decimal", "fields.UUID",
		"fields.Int64Array", "fields.TextArray", "gorm.DeletedAt":
		return false
	}
	if strings.HasPrefix(base, "fields.JSON[") {
		return false
	}
	switch expr.(type) {
	case *ast.ArrayType:
		return base != "[]byte"
	case *ast.Ident:
		// Unqualified custom type in the same package (e.g. Author) is a relation struct.
		return true
	case *ast.StarExpr:
		return true
	case *ast.SelectorExpr:
		return true
	}
	return false
}

func exprString(fset *token.FileSet, expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	if fset == nil {
		fset = token.NewFileSet()
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, expr); err != nil {
		return ""
	}
	return buf.String()
}

func parseGormTag(lit *ast.BasicLit) string {
	if lit == nil {
		return ""
	}
	raw, err := strconv.Unquote(lit.Value)
	if err != nil {
		return ""
	}
	return reflect.StructTag(raw).Get("gorm")
}

func splitGormDirectives(tag string) []string {
	if tag == "" {
		return nil
	}
	parts := strings.Split(tag, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func hasGormDirective(tag, want string) bool {
	wantLower := strings.ToLower(want)
	for _, part := range splitGormDirectives(tag) {
		if strings.ToLower(part) == wantLower {
			return true
		}
	}
	return false
}

func hasGormDirectiveValue(tag, key, want string) bool {
	return strings.EqualFold(gormDirectiveValue(tag, key), want)
}

func hasGormDirectiveKey(tag, key string) bool {
	prefix := strings.ToLower(key) + ":"
	for _, part := range splitGormDirectives(tag) {
		if strings.HasPrefix(strings.ToLower(part), prefix) {
			return true
		}
	}
	return false
}

func gormDirectiveValue(tag, key string) string {
	prefix := strings.ToLower(key) + ":"
	for _, part := range splitGormDirectives(tag) {
		lower := strings.ToLower(part)
		if strings.HasPrefix(lower, prefix) {
			return strings.TrimSpace(part[len(prefix):])
		}
	}
	return ""
}

func parseGormSize(tag string) int {
	if raw := gormDirectiveValue(tag, "size"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	if typ := strings.ToLower(gormDirectiveValue(tag, "type")); typ != "" {
		for _, prefix := range []string{"varchar(", "char("} {
			if strings.HasPrefix(typ, prefix) && strings.HasSuffix(typ, ")") {
				inner := strings.TrimSuffix(strings.TrimPrefix(typ, prefix), ")")
				if n, err := strconv.Atoi(strings.TrimSpace(inner)); err == nil && n > 0 {
					return n
				}
			}
		}
	}
	return 0
}
