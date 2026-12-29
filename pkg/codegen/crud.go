package codegen

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
)

// CRUDOptions configures codegen.GenerateCRUD.
type CRUDOptions struct {
	ProjectRoot string
	Target      string // "<app>:<Model>[,<Model>...]"
	Views       bool
	Templates   bool // Retained for CLI/API compatibility; views.NewResource renders ui/kit natively.
	Admin       bool
	API         bool
	Tests       bool
	Actions     []string
	Prefix      string
	DryRun      bool
	Force       bool
}

// DefaultCRUDOptions returns CRUDOptions with Views and Tests enabled.
func DefaultCRUDOptions(target string) CRUDOptions {
	return CRUDOptions{
		Target: target,
		Views:  true,
		Tests:  true,
	}
}

// GenerateCRUD inspects <app>:<Model>[,<Model>...] statically and emits
// declarative views.NewResource[T] CRUD code, optional admin.RegisterResource
// and api.RegisterWebResource bridges, and apptest.AssertCRUD tests.
func GenerateCRUD(opts CRUDOptions) (GenerateReport, error) {
	if opts.ProjectRoot == "" {
		opts.ProjectRoot = "."
	}
	if !opts.Views && !opts.Admin && !opts.API && !opts.Tests {
		return GenerateReport{}, fmt.Errorf("codegen: enable at least one output (views, admin, api, or tests)")
	}
	appName, modelNames, err := parseCRUDTargets(opts.Target)
	if err != nil {
		return GenerateReport{}, err
	}
	if len(modelNames) > 1 && strings.TrimSpace(opts.Prefix) != "" {
		return GenerateReport{}, fmt.Errorf("codegen: --prefix cannot be used when generating multiple models (%s)", strings.Join(modelNames, ","))
	}

	allModels, err := InspectAppModels(opts.ProjectRoot, appName)
	if err != nil {
		return GenerateReport{}, err
	}
	byName := make(map[string]ModelInfo, len(allModels))
	avail := make([]string, 0, len(allModels))
	for _, m := range allModels {
		byName[m.ModelName] = m
		avail = append(avail, m.ModelName)
	}

	actions, err := normalizeActions(opts.Actions)
	if err != nil {
		return GenerateReport{}, err
	}

	var planned []plannedFile
	var guide []EditHint
	var nextCmds []string
	seenCmds := map[string]bool{}
	addNextCmd := func(cmd string) {
		if !seenCmds[cmd] {
			seenCmds[cmd] = true
			nextCmds = append(nextCmds, cmd)
		}
	}

	for _, modelName := range modelNames {
		model, ok := byName[modelName]
		if !ok {
			if len(avail) == 0 {
				return GenerateReport{}, fmt.Errorf("codegen: model %q not found in app %q (available models: none)", modelName, appName)
			}
			return GenerateReport{}, fmt.Errorf("codegen: model %q not found in app %q (available models: %s)", modelName, appName, strings.Join(avail, ", "))
		}
		if model.PrimaryKey == "" {
			return GenerateReport{}, fmt.Errorf("codegen: model %s.%s has no primary key", appName, modelName)
		}
		editable := model.EditableFields()
		if len(editable) == 0 {
			return GenerateReport{}, fmt.Errorf("codegen: model %s.%s has no editable fields", appName, modelName)
		}

		snake := toSnakeCase(model.ModelName)
		pluralSnake := pluralize(snake)
		prefix := strings.TrimSpace(opts.Prefix)
		if prefix == "" {
			prefix = "/" + pluralSnake
		}
		if !strings.HasPrefix(prefix, "/") {
			return GenerateReport{}, fmt.Errorf("codegen: prefix %q must start with /", prefix)
		}
		prefix = strings.TrimRight(prefix, "/")
		if prefix == "" {
			prefix = "/" + pluralSnake
		}

		ctx := crudGenContext{
			model:         model,
			allModels:     allModels,
			editable:      editable,
			snake:         snake,
			camel:         toCamelCase(model.ModelName),
			pluralSnake:   pluralSnake,
			singularTitle: toTitleLabel(model.ModelName),
			pluralTitle:   titlePlural(model.ModelName),
			namespace:     model.App + "_" + snake,
			permModel:     model.App + "_" + snake,
			workflowID:    strings.ToUpper(model.App) + "_" + strings.ToUpper(snake) + "-01",
			prefix:        prefix,
			actions:       actions,
			hasViews:      opts.Views,
		}

		if opts.Views {
			viewsBytes := renderCRUDViews(ctx)
			viewsPath := filepath.ToSlash(filepath.Join(model.AppDir, "views_"+snake+".go"))
			planned = append(planned, plannedFile{
				relPath: viewsPath,
				role:    "views",
				content: viewsBytes,
			})
			guide = append(guide,
				EditHint{
					File:        viewsPath,
					Section:     model.ModelName + "Scope / " + model.ModelName + "Policy",
					Instruction: fmt.Sprintf("Tighten tenant/owner filtering in %sScope and object-level checks in %sPolicy.Allows (currently fail-closed via accounts.WebPolicy for %s.* permissions).", model.ModelName, model.ModelName, ctx.permModel),
				},
				EditHint{
					File:        viewsPath,
					Section:     "Wiring routes",
					Instruction: fmt.Sprintf("Mount %sURLs(cfg) or Register%sRoutes(&routes, cfg) in apps/%s/app.go (with deps.Browser.Middleware on cicadel.App.Middleware) and register %s in project/apps.go's InstalledAppsWithDeps(deps Deps).", model.ModelName, model.ModelName, model.App, model.App),
				},
			)
			if len(actions) > 0 {
				guide = append(guide, EditHint{
					File:        viewsPath,
					Section:     "Custom actions",
					Instruction: "Implement domain state transitions inside each views.Action.Run callback and declare custom permissions in apps/" + model.App + "/app.go.",
				})
			}
		}

		if opts.Admin {
			adminBytes := renderCRUDAdmin(ctx)
			adminPath := filepath.ToSlash(filepath.Join(model.AppDir, "admin_"+snake+".go"))
			planned = append(planned, plannedFile{
				relPath: adminPath,
				role:    "admin",
				content: adminBytes,
			})
			guide = append(guide, EditHint{
				File:        adminPath,
				Section:     "Register" + model.ModelName + "Admin",
				Instruction: fmt.Sprintf("Call %s.Register%sAdmin(deps.Admin, deps.DB, deps.Accounts) when deps.Admin != nil from apps/%s/app.go wired in project/apps.go's InstalledAppsWithDeps(deps Deps).", model.App, model.ModelName, model.App),
			})
		}

		if opts.API {
			apiBytes := renderCRUDAPI(ctx)
			apiPath := filepath.ToSlash(filepath.Join(model.AppDir, "api_"+snake+".go"))
			planned = append(planned, plannedFile{
				relPath: apiPath,
				role:    "api",
				content: apiBytes,
			})
			guide = append(guide, EditHint{
				File:        apiPath,
				Section:     "Register" + model.ModelName + "API",
				Instruction: fmt.Sprintf("Call %s.Register%sAPI(deps.API, deps.DB, deps.Accounts) when deps.API != nil from apps/%s/app.go wired in project/apps.go's InstalledAppsWithDeps(deps Deps).", model.App, model.ModelName, model.App),
			})
		}

		if opts.Tests {
			testBytes := renderCRUDTest(ctx)
			testPath := filepath.ToSlash(filepath.Join(model.AppDir, snake+"_crud_test.go"))
			planned = append(planned, plannedFile{
				relPath: testPath,
				role:    "tests",
				content: testBytes,
			})
			guide = append(guide, EditHint{
				File:        testPath,
				Section:     "Test" + model.ModelName + "CRUD",
				Instruction: "Adjust CreateForm/UpdateForm sample values, permission grants, and MaxQueries ceiling as your model and policies evolve.",
			})
		}

		addNextCmd(fmt.Sprintf("go run manage.go makemigrations %s --name %s", model.App, snake))
	}

	fileActions, notes, err := applyPlannedFiles(opts.ProjectRoot, planned, opts.DryRun, opts.Force)
	if err != nil {
		return GenerateReport{}, err
	}
	if !opts.DryRun {
		wfNotes, err := refreshWorkflowCatalog(opts.ProjectRoot)
		if err != nil {
			return GenerateReport{}, err
		}
		notes = append(notes, wfNotes...)
	}

	addNextCmd("go run manage.go migrate")
	addNextCmd("go run manage.go syncpermissions")
	addNextCmd("go tool cicadel workflows generate")
	addNextCmd("go tool cicadel workflows check --json")
	addNextCmd(fmt.Sprintf("go test -race ./apps/%s/...", appName))
	addNextCmd("go tool cicadel verify --json")

	return GenerateReport{
		Generator:    "crud",
		Target:       fmt.Sprintf("%s:%s", appName, strings.Join(modelNames, ",")),
		DryRun:       opts.DryRun,
		Files:        fileActions,
		NextCommands: nextCmds,
		EditGuide:    guide,
		Notes:        notes,
	}, nil
}

func parseCRUDTargets(target string) (appName string, modelNames []string, err error) {
	appName, rawModels, ok := strings.Cut(strings.TrimSpace(target), ":")
	if !ok || appName == "" || strings.TrimSpace(rawModels) == "" {
		return "", nil, fmt.Errorf("codegen: target %q must have the form <app>:<Model>[,<Model>...]", target)
	}
	if !appNameRe.MatchString(appName) {
		return "", nil, fmt.Errorf("codegen: app name %q must be a lowercase identifier", appName)
	}
	seen := map[string]bool{}
	for part := range strings.SplitSeq(rawModels, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if !isExportedIdent(name) {
			return "", nil, fmt.Errorf("codegen: symbol name %q must be an exported PascalCase Go identifier", name)
		}
		if !seen[name] {
			seen[name] = true
			modelNames = append(modelNames, name)
		}
	}
	if len(modelNames) == 0 {
		return "", nil, fmt.Errorf("codegen: target %q must specify at least one model name", target)
	}
	return appName, modelNames, nil
}

func normalizeActions(raw []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, entry := range raw {
		for part := range strings.SplitSeq(entry, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			if !actionNameRe.MatchString(name) {
				return nil, fmt.Errorf("codegen: action %q must be a lowercase identifier", name)
			}
			switch name {
			case "new", "create", "edit", "update", "delete":
				return nil, fmt.Errorf("codegen: action %q conflicts with built-in CRUD route", name)
			}
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out, nil
}

type crudGenContext struct {
	model         ModelInfo
	allModels     []ModelInfo
	editable      []FieldInfo
	snake         string
	camel         string
	pluralSnake   string
	singularTitle string
	pluralTitle   string
	namespace     string
	permModel     string
	workflowID    string
	prefix        string
	actions       []string
	hasViews      bool
}

func (c crudGenContext) listColumns() map[string]bool {
	cols := map[string]bool{}
	count := 0
	for _, f := range c.editable {
		if f.Widget == "textarea" {
			continue
		}
		cols[f.Name] = true
		count++
		if count >= 4 {
			break
		}
	}
	if count == 0 {
		for _, f := range c.editable {
			cols[f.Name] = true
			count++
			if count >= 3 {
				break
			}
		}
	}
	return cols
}

func (c crudGenContext) detailFields() []FieldInfo {
	var out []FieldInfo
	for _, f := range c.model.Fields {
		if f.isAssociation || f.IsSoftDelete {
			continue
		}
		out = append(out, f)
	}
	return out
}

func (c crudGenContext) pkField() FieldInfo {
	for _, f := range c.model.Fields {
		if f.Name == c.model.PrimaryKey {
			return f
		}
	}
	return FieldInfo{Name: c.model.PrimaryKey, Column: "id", GoType: "int64"}
}

func (c crudGenContext) defaultOrder() string {
	for _, f := range c.model.Fields {
		if f.Name == "CreatedAt" && !f.IsSoftDelete {
			return "-" + f.Column
		}
	}
	return "-" + c.pkField().Column
}

func (c crudGenContext) needsParsers() (needsFieldsPkg, needsTimePkg bool) {
	for _, f := range c.editable {
		base := strings.TrimPrefix(f.GoType, "*")
		if strings.HasPrefix(base, "fields.") {
			needsFieldsPkg = true
		}
		if base == "time.Time" {
			needsTimePkg = true
		}
	}
	return needsFieldsPkg, needsTimePkg
}

func renderCRUDViews(c crudGenContext) []byte {
	var b bytes.Buffer
	m := c.model
	needsFieldsPkg, needsTimePkg := c.needsParsers()

	fmt.Fprintf(&b, "package %s\n\n", m.Package)
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"fmt\"\n")
	b.WriteString("\t\"net/http\"\n")
	b.WriteString("\t\"strings\"\n")
	if needsTimePkg {
		b.WriteString("\t\"time\"\n")
	}
	b.WriteString("\n\t\"github.com/cicadalabsmv/cicadel/contrib/accounts\"\n")
	if needsFieldsPkg {
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/fields\"\n")
	}
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/security\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui/kit\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/urls\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/views\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/workflows\"\n")
	b.WriteString("\t\"gorm.io/gorm\"\n")
	if len(c.actions) > 0 {
		b.WriteString("\t\"gorm.io/gorm/clause\"\n")
	}
	b.WriteString(")\n\n")

	// Config struct
	fmt.Fprintf(&b, "// %sCRUDConfig configures %s web CRUD routes.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "type %sCRUDConfig struct {\n", m.ModelName)
	b.WriteString("\tDB        *gorm.DB\n")
	b.WriteString("\tService   *accounts.Service\n")
	b.WriteString("\tBrowser   *accounts.Browser\n")
	b.WriteString("\tSessions  *security.Sessions\n")
	b.WriteString("\tCSRFToken func(context.Context) string\n")
	b.WriteString("\tShell     kit.ShellConfig\n")
	b.WriteString("\tPrefix    string\n")
	b.WriteString("\tScope     views.Scope\n")
	fmt.Fprintf(&b, "\tPolicy    views.Policy[%s]\n", m.ModelName)
	fmt.Fprintf(&b, "\tAuthorize func(r *http.Request, op views.Operation, item *%s) bool\n", m.ModelName)
	b.WriteString("}\n\n")

	// Scope
	fmt.Fprintf(&b, "// %sScope restricts queries to rows visible to the current request.\n", m.ModelName)
	fmt.Fprintf(&b, "// TODO(codegen): filter by tenant or owner, for example q.Where(\"owner_id = ?\", accounts.CurrentUser(r.Context()).ID).\n")
	fmt.Fprintf(&b, "func %sScope(r *http.Request, q *gorm.DB) *gorm.DB {\n", m.ModelName)
	b.WriteString("\t_ = r\n")
	b.WriteString("\treturn q\n")
	b.WriteString("}\n\n")

	// Policy
	fmt.Fprintf(&b, "// %sPolicy enforces fail-closed object authorization for %s.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "// Model-level permissions (%s.view/add/change/delete) are checked before object-level rules.\n", c.permModel)
	fmt.Fprintf(&b, "type %sPolicy struct{}\n\n", m.ModelName)
	fmt.Fprintf(&b, "func (%sPolicy) Allows(_ context.Context, _ accounts.User, _ string, _ *%s) (bool, error) {\n", m.ModelName, m.ModelName)
	b.WriteString("\t// TODO(codegen): enforce object-level ownership or tenant rules.\n")
	b.WriteString("\treturn true, nil\n")
	b.WriteString("}\n\n")

	// New<Model>Resource
	fmt.Fprintf(&b, "// New%sResource builds the declarative ui/kit CRUD resource for %s.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "func New%sResource(cfg %sCRUDConfig) (*views.Resource[%s], error) {\n", m.ModelName, m.ModelName, m.ModelName)
	b.WriteString("\tcsrfToken := cfg.CSRFToken\n")
	b.WriteString("\tif csrfToken == nil && cfg.Browser != nil {\n")
	b.WriteString("\t\tcsrfToken = cfg.Browser.CSRFToken\n")
	b.WriteString("\t}\n")
	b.WriteString("\tif csrfToken == nil && cfg.Sessions != nil {\n")
	b.WriteString("\t\tcsrfToken = cfg.Sessions.CSRFToken\n")
	b.WriteString("\t}\n")
	b.WriteString("\tif csrfToken == nil {\n")
	fmt.Fprintf(&b, "\t\treturn nil, fmt.Errorf(\"%s: New%sResource requires CSRFToken, Browser, or Sessions\")\n", m.App, m.ModelName)
	b.WriteString("\t}\n")
	b.WriteString("\tprefix := strings.TrimSpace(cfg.Prefix)\n")
	b.WriteString("\tif prefix == \"\" {\n")
	fmt.Fprintf(&b, "\t\tprefix = %q\n", c.prefix)
	b.WriteString("\t}\n")
	b.WriteString("\tprefix = strings.TrimRight(prefix, \"/\")\n")
	b.WriteString("\tif !strings.HasPrefix(prefix, \"/\") || prefix == \"\" {\n")
	fmt.Fprintf(&b, "\t\treturn nil, fmt.Errorf(\"%s: invalid prefix %%q\", cfg.Prefix)\n", m.App)
	b.WriteString("\t}\n")
	b.WriteString("\tscope := cfg.Scope\n")
	b.WriteString("\tif scope == nil {\n")
	fmt.Fprintf(&b, "\t\tscope = %sScope\n", m.ModelName)
	b.WriteString("\t}\n")
	b.WriteString("\tpolicy := cfg.Policy\n")
	b.WriteString("\tif policy == nil && cfg.Authorize == nil {\n")
	fmt.Fprintf(&b, "\t\tpolicy = accounts.WebPolicy[%s](cfg.Service, %q, %sPolicy{})\n", m.ModelName, c.permModel, m.ModelName)
	b.WriteString("\t}\n")
	b.WriteString("\tshell := cfg.Shell\n")
	b.WriteString("\tif shell.Brand == \"\" {\n")
	fmt.Fprintf(&b, "\t\tshell.Brand = %q\n", toTitleLabel(m.App))
	b.WriteString("\t}\n")
	b.WriteString("\tif shell.BrandHref == \"\" {\n")
	b.WriteString("\t\tshell.BrandHref = \"/\"\n")
	b.WriteString("\t}\n")
	pluralLower := strings.ToLower(c.pluralTitle)
	story := fmt.Sprintf("As a member, I want to manage %s so that records stay accurate and up to date.", pluralLower)
	denyBoundary := fmt.Sprintf("Users without %s permissions receive HTTP 403; anonymous visitors redirect to /accounts/login.", c.permModel)
	fmt.Fprintf(&b, "\t// cicadel:workflow %s role=member cadence=daily\n", c.workflowID)
	fmt.Fprintf(&b, "\t// %s\n", story)
	fmt.Fprintf(&b, "\t// cicadel:deny %s\n", denyBoundary)
	fmt.Fprintf(&b, "\treturn views.NewResource(views.ResourceConfig[%s]{\n", m.ModelName)
	b.WriteString("\t\tDB:        cfg.DB,\n")
	b.WriteString("\t\tShell:     shell,\n")
	b.WriteString("\t\tCSRFToken: csrfToken,\n")
	b.WriteString("\t\tPrefix:    prefix,\n")
	fmt.Fprintf(&b, "\t\tNamespace: %q,\n", c.namespace)
	fmt.Fprintf(&b, "\t\tTitle:     %q,\n", c.pluralTitle)
	fmt.Fprintf(&b, "\t\tSingular:  %q,\n", c.singularTitle)
	if m.VersionField != "" {
		fmt.Fprintf(&b, "\t\tVersionField: %q,\n", m.VersionField)
	}
	b.WriteString("\t\tWorkflow: &workflows.Spec{\n")
	fmt.Fprintf(&b, "\t\t\tID:                 %q,\n", c.workflowID)
	b.WriteString("\t\t\tRoles:              []string{\"member\"},\n")
	fmt.Fprintf(&b, "\t\t\tTitle:              %q,\n", "Manage "+c.pluralTitle)
	fmt.Fprintf(&b, "\t\t\tStory:              %q,\n", story)
	b.WriteString("\t\t\tCadence:            \"daily\",\n")
	fmt.Fprintf(&b, "\t\t\tModule:             %q,\n", m.App)
	fmt.Fprintf(&b, "\t\t\tNegativeBoundaries: []string{%q},\n", denyBoundary)
	b.WriteString("\t\t},\n")
	b.WriteString("\t\tScope:     scope,\n")
	b.WriteString("\t\tPolicy:    policy,\n")
	b.WriteString("\t\tAuthorize: cfg.Authorize,\n")
	b.WriteString("\t\tLoginURL:  \"/accounts/login\",\n")
	b.WriteString("\t\tIsAuthenticated: func(r *http.Request) bool {\n")
	b.WriteString("\t\t\treturn accounts.CurrentUser(r.Context()).IsAuthenticated()\n")
	b.WriteString("\t\t},\n")
	fmt.Fprintf(&b, "\t\tDefaultOrder: %q,\n", c.defaultOrder())
	writeResourceFields(&b, c)
	if len(c.actions) > 0 {
		writeResourceActions(&b, c)
	}
	b.WriteString("\t})\n")
	b.WriteString("}\n\n")

	// Register<Model>Routes & <Model>URLs
	fmt.Fprintf(&b, "// Register%sRoutes appends %s CRUD routes to dst.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "func Register%sRoutes(dst *[]urls.Route, cfg %sCRUDConfig) error {\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "\troutes, err := %sURLs(cfg)\n", m.ModelName)
	b.WriteString("\tif err != nil {\n")
	b.WriteString("\t\treturn err\n")
	b.WriteString("\t}\n")
	b.WriteString("\t*dst = append(*dst, routes...)\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n\n")

	fmt.Fprintf(&b, "// %sURLs constructs full CRUD routes for %s using views.NewResource.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "func %sURLs(cfg %sCRUDConfig) ([]urls.Route, error) {\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "\tres, err := New%sResource(cfg)\n", m.ModelName)
	b.WriteString("\tif err != nil {\n")
	b.WriteString("\t\treturn nil, err\n")
	b.WriteString("\t}\n")
	b.WriteString("\treturn res.Routes(), nil\n")
	b.WriteString("}\n\n")

	if needsFieldsPkg {
		writeFieldParsers(&b, c.camel, c.editable)
	}
	if needsTimePkg {
		writeTimeParsers(&b, c.camel, c.editable)
	}

	return b.Bytes()
}

func writeResourceFields(b *bytes.Buffer, c crudGenContext) {
	listCols := c.listColumns()
	b.WriteString("\t\tFields: []views.Field{\n")
	for _, f := range c.editable {
		baseType := strings.TrimPrefix(f.GoType, "*")
		b.WriteString("\t\t\t{\n")
		fmt.Fprintf(b, "\t\t\t\tName:  %q,\n", f.Name)
		if f.Input != "" && f.Input != toSnakeCase(f.Name) {
			fmt.Fprintf(b, "\t\t\t\tInput: %q,\n", f.Input)
		}
		fmt.Fprintf(b, "\t\t\t\tLabel: %q,\n", f.Label)
		if f.Widget != "" && f.Widget != "text" {
			fmt.Fprintf(b, "\t\t\t\tWidget: %q,\n", f.Widget)
		}
		if f.Required && f.Widget != "checkbox" {
			b.WriteString("\t\t\t\tRequired: true,\n")
		}
		if f.MaxRunes > 0 {
			fmt.Fprintf(b, "\t\t\t\tMaxRunes: %d,\n", f.MaxRunes)
		}
		switch baseType {
		case "fields.Decimal":
			if strings.HasPrefix(f.GoType, "*") {
				fmt.Fprintf(b, "\t\t\t\tParse: %sParseOptionalDecimal,\n", c.camel)
			} else {
				fmt.Fprintf(b, "\t\t\t\tParse: %sParseDecimal,\n", c.camel)
			}
		case "fields.UUID":
			if strings.HasPrefix(f.GoType, "*") {
				fmt.Fprintf(b, "\t\t\t\tParse: %sParseOptionalUUID,\n", c.camel)
			} else {
				fmt.Fprintf(b, "\t\t\t\tParse: %sParseUUID,\n", c.camel)
			}
		case "time.Time":
			if strings.HasPrefix(f.GoType, "*") {
				fmt.Fprintf(b, "\t\t\t\tParse: %sParseOptionalTime,\n", c.camel)
			} else {
				fmt.Fprintf(b, "\t\t\t\tParse: %sParseTime,\n", c.camel)
			}
		}
		if listCols[f.Name] {
			b.WriteString("\t\t\t\tInList: true,\n")
		}
		b.WriteString("\t\t\t\tInDetail: true,\n")
		if f.GoType == "string" && f.Widget != "textarea" {
			b.WriteString("\t\t\t\tSearchable: true,\n")
		}
		if baseType == "bool" {
			b.WriteString("\t\t\t\tFilterable: true,\n")
		}
		if f.Widget != "textarea" {
			b.WriteString("\t\t\t\tSortable: true,\n")
		}
		if baseType == "bool" {
			b.WriteString("\t\t\t\tBadge: func(v any) kit.Tone {\n")
			b.WriteString("\t\t\t\t\tif b, ok := v.(bool); ok && b {\n")
			b.WriteString("\t\t\t\t\t\treturn kit.ToneSuccess\n")
			b.WriteString("\t\t\t\t\t}\n")
			b.WriteString("\t\t\t\t\treturn kit.ToneNeutral\n")
			b.WriteString("\t\t\t\t},\n")
		}
		b.WriteString("\t\t\t},\n")
	}
	for _, f := range c.model.Fields {
		if !f.IsTimestamp || f.IsSoftDelete {
			continue
		}
		b.WriteString("\t\t\t{\n")
		fmt.Fprintf(b, "\t\t\t\tName:     %q,\n", f.Name)
		fmt.Fprintf(b, "\t\t\t\tLabel:    %q,\n", f.Label)
		b.WriteString("\t\t\t\tReadOnly: true,\n")
		if f.Name == "CreatedAt" {
			b.WriteString("\t\t\t\tInList:   true,\n")
			b.WriteString("\t\t\t\tSortable: true,\n")
		}
		b.WriteString("\t\t\t\tInDetail: true,\n")
		b.WriteString("\t\t\t},\n")
	}
	b.WriteString("\t\t},\n")
}

func writeResourceActions(b *bytes.Buffer, c crudGenContext) {
	lowerSingular := strings.ToLower(c.singularTitle)
	fmt.Fprintf(b, "\t\tActions: []views.Action[%s]{\n", c.model.ModelName)
	for _, act := range c.actions {
		actTitle := toTitleLabel(act)
		b.WriteString("\t\t\t{\n")
		fmt.Fprintf(b, "\t\t\t\tName:       %q,\n", act)
		fmt.Fprintf(b, "\t\t\t\tLabel:      %q,\n", actTitle)
		b.WriteString("\t\t\t\tTone:       kit.ToneBrand,\n")
		fmt.Fprintf(b, "\t\t\t\tConfirm:    %q,\n", actTitle+" "+lowerSingular+"?")
		fmt.Fprintf(b, "\t\t\t\tFlash:      %q,\n", actTitle+" completed.")
		fmt.Fprintf(b, "\t\t\t\tPermission: views.Operation(%q),\n", act)
		fmt.Fprintf(b, "\t\t\t\tRun: func(_ context.Context, tx *gorm.DB, item *%s) error {\n", c.model.ModelName)
		fmt.Fprintf(b, "\t\t\t\t\t// TODO(codegen): apply the %s transition on item inside this transaction.\n", act)
		if c.model.VersionField != "" {
			fmt.Fprintf(b, "\t\t\t\t\titem.%s++\n", c.model.VersionField)
		}
		b.WriteString("\t\t\t\t\treturn tx.Omit(clause.Associations).Save(item).Error\n")
		b.WriteString("\t\t\t\t},\n")
		b.WriteString("\t\t\t},\n")
	}
	b.WriteString("\t\t},\n")
}

func writeFieldParsers(b *bytes.Buffer, camel string, fields []FieldInfo) {
	var hasDec, hasOptDec, hasUUID, hasOptUUID bool
	for _, f := range fields {
		switch f.GoType {
		case "fields.Decimal":
			hasDec = true
		case "*fields.Decimal":
			hasOptDec = true
		case "fields.UUID":
			hasUUID = true
		case "*fields.UUID":
			hasOptUUID = true
		}
	}
	if hasDec {
		fmt.Fprintf(b, "func %sParseDecimal(raw string) (any, error) {\n", camel)
		b.WriteString("\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn fields.Decimal{}, nil\n\t}\n")
		b.WriteString("\treturn fields.ParseDecimal(strings.TrimSpace(raw))\n}\n\n")
	}
	if hasOptDec {
		fmt.Fprintf(b, "func %sParseOptionalDecimal(raw string) (any, error) {\n", camel)
		b.WriteString("\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn (*fields.Decimal)(nil), nil\n\t}\n")
		b.WriteString("\tv, err := fields.ParseDecimal(strings.TrimSpace(raw))\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\treturn &v, nil\n}\n\n")
	}
	if hasUUID {
		fmt.Fprintf(b, "func %sParseUUID(raw string) (any, error) {\n", camel)
		b.WriteString("\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn fields.UUID{}, nil\n\t}\n")
		b.WriteString("\treturn fields.ParseUUID(strings.TrimSpace(raw))\n}\n\n")
	}
	if hasOptUUID {
		fmt.Fprintf(b, "func %sParseOptionalUUID(raw string) (any, error) {\n", camel)
		b.WriteString("\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn (*fields.UUID)(nil), nil\n\t}\n")
		b.WriteString("\tv, err := fields.ParseUUID(strings.TrimSpace(raw))\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\treturn &v, nil\n}\n\n")
	}
}

func writeTimeParsers(b *bytes.Buffer, camel string, fields []FieldInfo) {
	var hasTime, hasOptTime bool
	for _, f := range fields {
		switch f.GoType {
		case "time.Time":
			hasTime = true
		case "*time.Time":
			hasOptTime = true
		}
	}
	if hasTime || hasOptTime {
		fmt.Fprintf(b, "func %sParseTimeValue(raw string) (time.Time, error) {\n", camel)
		b.WriteString("\traw = strings.TrimSpace(raw)\n")
		b.WriteString("\tfor _, layout := range []string{time.RFC3339Nano, time.RFC3339, \"2006-01-02T15:04\", \"2006-01-02\"} {\n")
		b.WriteString("\t\tif t, err := time.Parse(layout, raw); err == nil {\n\t\t\treturn t.UTC(), nil\n\t\t}\n\t}\n")
		b.WriteString("\treturn time.Time{}, fmt.Errorf(\"invalid timestamp\")\n}\n\n")
	}
	if hasTime {
		fmt.Fprintf(b, "func %sParseTime(raw string) (any, error) {\n", camel)
		b.WriteString("\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn time.Time{}, nil\n\t}\n")
		fmt.Fprintf(b, "\treturn %sParseTimeValue(raw)\n}\n\n", camel)
	}
	if hasOptTime {
		fmt.Fprintf(b, "func %sParseOptionalTime(raw string) (any, error) {\n", camel)
		b.WriteString("\tif strings.TrimSpace(raw) == \"\" {\n\t\treturn (*time.Time)(nil), nil\n\t}\n")
		fmt.Fprintf(b, "\tv, err := %sParseTimeValue(raw)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\treturn &v, nil\n}\n\n", camel)
	}
}

func renderCRUDAdmin(c crudGenContext) []byte {
	var b bytes.Buffer
	m := c.model

	fmt.Fprintf(&b, "package %s\n\n", m.Package)
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	if !c.hasViews {
		b.WriteString("\t\"net/http\"\n")
	}
	b.WriteString("\n\t\"github.com/cicadalabsmv/cicadel/pkg/admin\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/contrib/accounts\"\n")
	if !c.hasViews {
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/views\"\n")
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/workflows\"\n")
	}
	b.WriteString("\t\"gorm.io/gorm\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "// Register%sAdmin registers %s in the /admin/ site via admin.RegisterResource,\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "// reusing the declarative views.Resource[%s] fields, scope, and policy.\n", m.ModelName)
	fmt.Fprintf(&b, "func Register%sAdmin(site *admin.Site, db *gorm.DB, service *accounts.Service) error {\n", m.ModelName)
	if c.hasViews {
		fmt.Fprintf(&b, "\tres, err := New%sResource(%sCRUDConfig{\n", m.ModelName, m.ModelName)
		b.WriteString("\t\tDB:        db,\n")
		b.WriteString("\t\tService:   service,\n")
		b.WriteString("\t\tCSRFToken: func(context.Context) string { return \"\" },\n")
		b.WriteString("\t})\n")
	} else {
		writeInlineBridgeResource(&b, c)
	}
	b.WriteString("\tif err != nil {\n")
	b.WriteString("\t\treturn err\n")
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, "\treturn admin.RegisterResource(site, res, admin.ResourceBridge[%s]{\n", m.ModelName)
	fmt.Fprintf(&b, "\t\tSlug:            %q,\n", c.pluralSnake)
	fmt.Fprintf(&b, "\t\tPermissionModel: %q,\n", c.permModel)
	fmt.Fprintf(&b, "\t\tTitle:           %q,\n", c.pluralTitle)
	fmt.Fprintf(&b, "\t\tActions:         []admin.BulkAction[%s]{admin.DeleteSelected[%s]()},\n", m.ModelName, m.ModelName)
	b.WriteString("\t})\n")
	b.WriteString("}\n")
	return b.Bytes()
}

func renderCRUDAPI(c crudGenContext) []byte {
	var b bytes.Buffer
	m := c.model
	needsFieldsPkg := false
	needsTimePkg := false
	for _, f := range m.Fields {
		if f.isAssociation || f.IsSoftDelete {
			continue
		}
		base := strings.TrimPrefix(f.GoType, "*")
		if strings.HasPrefix(base, "fields.") {
			needsFieldsPkg = true
		}
		if base == "time.Time" {
			needsTimePkg = true
		}
	}

	fmt.Fprintf(&b, "package %s\n\n", m.Package)
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	if !c.hasViews {
		b.WriteString("\t\"net/http\"\n")
	}
	if needsTimePkg {
		b.WriteString("\t\"time\"\n")
	}
	b.WriteString("\n\t\"github.com/cicadalabsmv/cicadel/pkg/api\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/contrib/accounts\"\n")
	if needsFieldsPkg {
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/fields\"\n")
	}
	if !c.hasViews {
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/views\"\n")
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/workflows\"\n")
	}
	b.WriteString("\t\"gorm.io/gorm\"\n")
	b.WriteString(")\n\n")

	// Input DTO (editable fields only — excludes ID, OwnerID, Version, timestamps, soft-delete).
	// Pointer fields distinguish omitted PATCH keys from explicit zero values ("", false, 0).
	fmt.Fprintf(&b, "// %sInput is the validated JSON request payload for %s.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "type %sInput struct {\n", m.ModelName)
	for _, f := range c.editable {
		var rules []string
		if f.Required && f.Widget != "checkbox" {
			rules = append(rules, "required")
		}
		if f.Widget == "email" {
			rules = append(rules, "email")
		}
		if f.Widget == "url" {
			rules = append(rules, "url")
		}
		if f.MaxRunes > 0 {
			rules = append(rules, fmt.Sprintf("max=%d", f.MaxRunes))
		}
		inputType := f.GoType
		if !strings.HasPrefix(inputType, "*") {
			inputType = "*" + inputType
		}
		tag := fmt.Sprintf("`json:\"%s,omitempty\"", f.Column)
		if len(rules) > 0 {
			tag += fmt.Sprintf(" api:%q", strings.Join(rules, ","))
		}
		tag += "`"
		fmt.Fprintf(&b, "\t%s %s %s\n", f.Name, inputType, tag)
	}
	b.WriteString("}\n\n")

	// Output DTO
	fmt.Fprintf(&b, "// %sOutput is the serialized JSON projection for %s.\n", m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "type %sOutput struct {\n", m.ModelName)
	for _, f := range c.detailFields() {
		fmt.Fprintf(&b, "\t%s %s `json:%q`\n", f.Name, f.GoType, f.Column)
	}
	b.WriteString("}\n\n")

	resourceName := c.pluralSnake
	if m.App != c.pluralSnake {
		resourceName = m.App + "-" + c.pluralSnake
	}

	fmt.Fprintf(&b, "// Register%sAPI registers the /api/v1/%s/ resource via api.RegisterWebResource,\n", m.ModelName, resourceName)
	fmt.Fprintf(&b, "// reusing the declarative views.Resource[%s] scope, policy, and query allowlists.\n", m.ModelName)
	b.WriteString("// Authenticators are configured once on deps.API in project/application.go.\n")
	fmt.Fprintf(&b, "func Register%sAPI(registry *api.Registry, db *gorm.DB, service *accounts.Service) error {\n", m.ModelName)
	if c.hasViews {
		fmt.Fprintf(&b, "\tres, err := New%sResource(%sCRUDConfig{\n", m.ModelName, m.ModelName)
		b.WriteString("\t\tDB:        db,\n")
		b.WriteString("\t\tService:   service,\n")
		b.WriteString("\t\tCSRFToken: func(context.Context) string { return \"\" },\n")
		b.WriteString("\t})\n")
	} else {
		writeInlineBridgeResource(&b, c)
	}
	b.WriteString("\tif err != nil {\n")
	b.WriteString("\t\treturn err\n")
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, "\treturn api.RegisterWebResource(registry, res, api.ResourceBridge[%s, %sInput, %sOutput]{\n", m.ModelName, m.ModelName, m.ModelName)
	b.WriteString("\t\tPrefix:           \"/api/v1/\",\n")
	fmt.Fprintf(&b, "\t\tName:             %q,\n", resourceName)
	fmt.Fprintf(&b, "\t\tPermissionPrefix: %q,\n", c.permModel)
	fmt.Fprintf(&b, "\t\tProjection: api.Projection[%s, %sOutput]{Map: func(m %s) %sOutput {\n", m.ModelName, m.ModelName, m.ModelName, m.ModelName)
	fmt.Fprintf(&b, "\t\t\treturn %sOutput{\n", m.ModelName)
	for _, f := range c.detailFields() {
		fmt.Fprintf(&b, "\t\t\t\t%s: m.%s,\n", f.Name, f.Name)
	}
	b.WriteString("\t\t\t}\n\t\t}},\n")
	fmt.Fprintf(&b, "\t\tApply: func(m *%s, in %sInput, partial bool) error {\n", m.ModelName, m.ModelName)
	for _, f := range c.editable {
		writeAPIApplyField(&b, f)
	}
	b.WriteString("\t\t\treturn nil\n\t\t},\n")
	b.WriteString("\t})\n")
	b.WriteString("}\n")
	return b.Bytes()
}

func writeInlineBridgeResource(b *bytes.Buffer, c crudGenContext) {
	m := c.model
	fmt.Fprintf(b, "\tres, err := views.NewResource(views.ResourceConfig[%s]{\n", m.ModelName)
	b.WriteString("\t\tDB:        db,\n")
	b.WriteString("\t\tCSRFToken: func(context.Context) string { return \"\" },\n")
	fmt.Fprintf(b, "\t\tPrefix:    %q,\n", c.prefix)
	fmt.Fprintf(b, "\t\tNamespace: %q,\n", c.namespace)
	fmt.Fprintf(b, "\t\tTitle:     %q,\n", c.pluralTitle)
	fmt.Fprintf(b, "\t\tSingular:  %q,\n", c.singularTitle)
	if m.VersionField != "" {
		fmt.Fprintf(b, "\t\tVersionField: %q,\n", m.VersionField)
	}
	b.WriteString("\t\tWorkflow:  &workflows.Spec{Internal: true, InternalReason: \"internal resource bridge\"},\n")
	b.WriteString("\t\tScope: func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },\n")
	fmt.Fprintf(b, "\t\tPolicy: accounts.WebPolicy[%s](service, %q, accounts.ObjectPolicyFunc[%s](func(_ context.Context, _ accounts.User, _ string, _ *%s) (bool, error) { return true, nil })),\n", m.ModelName, c.permModel, m.ModelName, m.ModelName)
	fmt.Fprintf(b, "\t\tDefaultOrder: %q,\n", c.defaultOrder())
	b.WriteString("\t\tFields: []views.Field{\n")
	for _, f := range c.editable {
		baseType := strings.TrimPrefix(f.GoType, "*")
		fmt.Fprintf(b, "\t\t\t{Name: %q, Label: %q", f.Name, f.Label)
		if f.Required && f.Widget != "checkbox" {
			b.WriteString(", Required: true")
		}
		if f.MaxRunes > 0 {
			fmt.Fprintf(b, ", MaxRunes: %d", f.MaxRunes)
		}
		if baseType == "string" {
			b.WriteString(", Searchable: true")
		}
		if baseType == "bool" || (baseType == "string" && f.Widget != "textarea") {
			b.WriteString(", Filterable: true")
		}
		if f.Widget != "textarea" {
			b.WriteString(", Sortable: true")
		}
		b.WriteString("},\n")
	}
	b.WriteString("\t\t},\n")
	b.WriteString("\t})\n")
}

func writeAPIApplyField(b *bytes.Buffer, f FieldInfo) {
	if strings.HasPrefix(f.GoType, "*") {
		fmt.Fprintf(b, "\t\t\tif in.%s != nil {\n\t\t\t\tm.%s = in.%s\n\t\t\t} else if !partial {\n\t\t\t\tm.%s = nil\n\t\t\t}\n", f.Name, f.Name, f.Name, f.Name)
		return
	}
	var zeroExpr string
	switch f.GoType {
	case "string":
		zeroExpr = `""`
	case "bool":
		zeroExpr = "false"
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64":
		zeroExpr = "0"
	default:
		zeroExpr = f.GoType + "{}"
	}
	fmt.Fprintf(b, "\t\t\tif in.%s != nil {\n\t\t\t\tm.%s = *in.%s\n\t\t\t} else if !partial {\n\t\t\t\tm.%s = %s\n\t\t\t}\n", f.Name, f.Name, f.Name, f.Name, zeroExpr)
}

func renderCRUDTest(c crudGenContext) []byte {
	var b bytes.Buffer
	m := c.model
	createVals, updateVals, invalidField, createdText, updatedText := buildSampleForms(c.editable)

	migModels := c.allModels
	if len(migModels) == 0 {
		migModels = []ModelInfo{m}
	}

	fmt.Fprintf(&b, "package %s\n\n", m.Package)
	b.WriteString("import (\n")
	b.WriteString("\t\"io\"\n")
	b.WriteString("\t\"net/http\"\n")
	b.WriteString("\t\"net/url\"\n")
	b.WriteString("\t\"os\"\n")
	b.WriteString("\t\"path/filepath\"\n")
	b.WriteString("\t\"testing\"\n\n")
	b.WriteString("\t\"github.com/alexedwards/scs/v2/memstore\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/apptest\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/contrib/accounts\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest\"\n")
	b.WriteString("\tcicadelmigrations \"github.com/cicadalabsmv/cicadel/contrib/migrations\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/flash\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/security\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui/kit\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/urls\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/workflows\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "// cicadel:e2e %s\n", c.workflowID)
	fmt.Fprintf(&b, "func Test%sCRUD(t *testing.T) {\n", m.ModelName)
	b.WriteString("\tt.Parallel()\n")
	fmt.Fprintf(&b, "\t_ = workflows.Link(%q)\n", c.workflowID)
	b.WriteString("\tfixture := postgres.New(t)\n")
	b.WriteString("\tdb, queries := postgres.Capture(fixture.DB)\n")
	b.WriteString("\tmigDir := filepath.Join(t.TempDir(), " + fmt.Sprintf("%q", m.App) + ")\n")

	anyModels := make([]string, 0, len(migModels))
	cicadelModels := make([]string, 0, len(migModels))
	for _, am := range migModels {
		anyModels = append(anyModels, am.ModelName+"{}")
		cicadelModels = append(cicadelModels, fmt.Sprintf("cicadel.ModelOf[%s](%q, %q)", am.ModelName, toSnakeCase(am.ModelName), am.TableName))
	}

	fmt.Fprintf(&b, "\tif _, err := cicadelmigrations.Generate(cicadelmigrations.Definition{\n\t\tName:      %q,\n\t\tDirectory: migDir,\n\t\tModels:    []any{%s},\n\t}, cicadelmigrations.Options{Name: \"initial\"}); err != nil {\n\t\tt.Fatal(err)\n\t}\n",
		m.App, strings.Join(anyModels, ", "))
	fmt.Fprintf(&b, "\tmigApp := cicadel.App{\n\t\tName:       %q,\n\t\tMigrations: os.DirFS(migDir),\n\t\tModels:     []cicadel.Model{%s},\n\t}\n",
		m.App, strings.Join(cicadelModels, ", "))
	b.WriteString("\tapptest.Migrate(t, fixture.DB, accounts.Descriptor(), migApp)\n\n")

	b.WriteString("\tservice := accountstest.NewService(t, db)\n")
	b.WriteString("\tcustomPerms := []cicadel.Permission{\n")
	for _, act := range c.actions {
		fmt.Fprintf(&b, "\t\t{Model: %q, Action: %q},\n", c.permModel, act)
	}
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, "\tif err := service.SyncPermissions(t.Context(), %q, []string{%q}, customPerms); err != nil {\n\t\tt.Fatal(err)\n\t}\n", m.App, c.permModel)

	b.WriteString("\tsessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)\n")
	b.WriteString("\tbrowser, err := service.Browser(sessions)\n")
	b.WriteString("\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n")
	b.WriteString("\tauthApp, err := browser.HTMLApp(accounts.Pages{Brand: \"Test\"})\n")
	b.WriteString("\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n")
	b.WriteString("\tmessages := flash.New(sessions)\n\n")

	fmt.Fprintf(&b, "\troutes, err := %sURLs(%sCRUDConfig{\n", m.ModelName, m.ModelName)
	b.WriteString("\t\tDB:        db,\n")
	b.WriteString("\t\tService:   service,\n")
	b.WriteString("\t\tBrowser:   browser,\n")
	b.WriteString("\t\tCSRFToken: browser.CSRFToken,\n")
	fmt.Fprintf(&b, "\t\tShell:     kit.ShellConfig{Brand: \"Test\", BrandHref: %q},\n", c.prefix+"/")
	b.WriteString("\t})\n")
	b.WriteString("\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n")
	b.WriteString("\thomeRoute := urls.Path(http.MethodGet, \"/\", \"test:home\", func(w http.ResponseWriter, r *http.Request) {\n")
	b.WriteString("\t\tw.Header().Set(\"Content-Type\", \"text/html; charset=utf-8\")\n")
	b.WriteString("\t\t_, _ = io.WriteString(w, \"<!doctype html><html><head><title>Home</title></head><body>ok</body></html>\")\n")
	b.WriteString("\t})\n")
	fmt.Fprintf(&b, "\tapp := apptest.New(t, apptest.Settings(), []cicadel.App{authApp, {Name: \"test_root\", Routes: []urls.Route{homeRoute}}, {Name: %q, Middleware: []cicadel.Middleware{browser.Middleware}, Routes: routes}}, messages.Middleware)\n\n", m.App)

	b.WriteString("\tanon := apptest.NewClient(app)\n")
	b.WriteString("\tunauthorized := apptest.NewClient(app)\n")
	b.WriteString("\taccountstest.CreateAndLogin(t, unauthorized, service, \"reader@example.test\", \"strong-password-1\")\n")
	b.WriteString("\tauthorized := apptest.NewClient(app)\n")
	perms := []string{
		fmt.Sprintf("%q", c.permModel+".view"),
		fmt.Sprintf("%q", c.permModel+".add"),
		fmt.Sprintf("%q", c.permModel+".change"),
		fmt.Sprintf("%q", c.permModel+".delete"),
	}
	for _, act := range c.actions {
		perms = append(perms, fmt.Sprintf("%q", c.permModel+"."+act))
	}
	fmt.Fprintf(&b, "\taccountstest.CreateAndLogin(t, authorized, service, \"editor@example.test\", \"strong-password-2\", %s)\n\n", strings.Join(perms, ", "))

	fkFields := make(map[string]bool)
	for _, f := range c.editable {
		if isLikelyForeignKey(f) {
			fkFields[f.Input] = true
		}
	}
	b.WriteString("\t// TODO(codegen): adjust sample values for any foreign keys, choices, or CHECK constraints.\n")
	b.WriteString("\tcreateForm := url.Values{\n")
	for _, kv := range createVals {
		if fkFields[kv[0]] {
			fmt.Fprintf(&b, "\t\t%q: {%q}, // TODO(codegen): replace with a seeded foreign-key ID\n", kv[0], kv[1])
		} else {
			fmt.Fprintf(&b, "\t\t%q: {%q},\n", kv[0], kv[1])
		}
	}
	b.WriteString("\t}\n")
	b.WriteString("\tupdateForm := url.Values{\n")
	for _, kv := range updateVals {
		if fkFields[kv[0]] {
			fmt.Fprintf(&b, "\t\t%q: {%q}, // TODO(codegen): replace with a seeded foreign-key ID\n", kv[0], kv[1])
		} else {
			fmt.Fprintf(&b, "\t\t%q: {%q},\n", kv[0], kv[1])
		}
	}
	b.WriteString("\t}\n")
	if invalidField != "" {
		b.WriteString("\tinvalidForm := url.Values{\n")
		for _, kv := range createVals {
			val := kv[1]
			if kv[0] == invalidField {
				val = ""
			}
			fmt.Fprintf(&b, "\t\t%q: {%q},\n", kv[0], val)
		}
		b.WriteString("\t}\n")
	}

	b.WriteString("\tapptest.AssertCRUD(t, apptest.CRUDSpec{\n")
	fmt.Fprintf(&b, "\t\tBasePath:            %q,\n", c.prefix+"/")
	b.WriteString("\t\tAnonClient:          anon,\n")
	b.WriteString("\t\tUnauthorizedClient:  unauthorized,\n")
	b.WriteString("\t\tClient:              authorized,\n")
	b.WriteString("\t\tCreateForm:          createForm,\n")
	b.WriteString("\t\tUpdateForm:          updateForm,\n")
	if invalidField != "" {
		b.WriteString("\t\tInvalidForm:         invalidForm,\n")
	}
	if createdText != "" {
		fmt.Fprintf(&b, "\t\tExpectCreatedText:   %q,\n", createdText)
	}
	if updatedText != "" {
		fmt.Fprintf(&b, "\t\tExpectUpdatedText:   %q,\n", updatedText)
	}
	if m.VersionField != "" {
		b.WriteString("\t\tCheckOptimisticLock: true,\n")
	}
	b.WriteString("\t\tMaxQueries:          15,\n")
	b.WriteString("\t\tQueries:             queries,\n")
	b.WriteString("\t})\n\n")

	b.WriteString("\tsmokeOpts := apptest.DefaultSmokeOptions()\n")
	b.WriteString("\tsmokeOpts.MaxDepth = 1\n")
	b.WriteString("\tsmokeOpts.IgnorePrefixes = []string{\"/accounts/\"}\n")
	fmt.Fprintf(&b, "\tapptest.AssertSiteSmokeWithOptions(t, authorized, smokeOpts, %q, %q)\n", c.prefix+"/", c.prefix+"/new")

	if len(c.actions) > 0 {
		b.WriteString("\n\t// Verify custom POST actions enforce CSRF and return 303 on valid submit.\n")
		fmt.Fprintf(&b, "\tcreated := authorized.SubmitForm(t, %q, %q, createForm).Status(t, http.StatusSeeOther)\n", c.prefix+"/new", c.prefix+"/new")
		b.WriteString("\tdetailURL := created.HTTP.Header.Get(\"Location\")\n")
		for _, act := range c.actions {
			fmt.Fprintf(&b, "\tt.Run(%q, func(t *testing.T) {\n", "action_"+act)
			b.WriteString("\t\tcsrf := authorized.CSRFToken(t, detailURL)\n")
			fmt.Fprintf(&b, "\t\tactionURL := detailURL + %q\n", "/"+act)
			b.WriteString("\t\tauthorized.PostForm(t, actionURL, nil).Status(t, http.StatusForbidden)\n")
			b.WriteString("\t\tauthorized.PostForm(t, actionURL, url.Values{\"csrf_token\": {csrf}}).Status(t, http.StatusSeeOther)\n")
			b.WriteString("\t})\n")
		}
	}

	b.WriteString("}\n")
	return b.Bytes()
}

func buildSampleForms(fields []FieldInfo) (createVals, updateVals [][2]string, invalidField, createdText, updatedText string) {
	for _, f := range fields {
		cVal, uVal := sampleFieldValues(f)
		createVals = append(createVals, [2]string{f.Input, cVal})
		updateVals = append(updateVals, [2]string{f.Input, uVal})
		if invalidField == "" && f.Required && f.Widget != "checkbox" {
			invalidField = f.Input
		}
		if createdText == "" && strings.TrimPrefix(f.GoType, "*") == "string" && f.Widget != "textarea" {
			createdText = cVal
			updatedText = uVal
		}
	}
	if createdText == "" && len(createVals) > 0 {
		createdText = createVals[0][1]
		updatedText = updateVals[0][1]
	}
	return createVals, updateVals, invalidField, createdText, updatedText
}

func sampleFieldValues(f FieldInfo) (string, string) {
	base := strings.TrimPrefix(f.GoType, "*")
	switch base {
	case "bool":
		return "on", "on"
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64":
		return "12", "24"
	case "float32", "float64", "fields.Decimal":
		return "12.50", "24.75"
	case "time.Time":
		return "2026-01-15T10:00:00Z", "2026-02-20T12:30:00Z"
	case "fields.UUID":
		return "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	case "string":
		switch f.Widget {
		case "email":
			return "alpha@example.test", "beta@example.test"
		case "url":
			return "https://example.com/one", "https://example.com/two"
		default:
			cVal := "Sample " + f.Label + " 1"
			uVal := "Updated " + f.Label + " 2"
			if f.MaxRunes > 0 {
				cVal = truncateRunes(cVal, f.MaxRunes)
				uVal = truncateRunes(uVal, f.MaxRunes)
			}
			return cVal, uVal
		}
	default:
		return "value1", "value2"
	}
}

func isLikelyForeignKey(f FieldInfo) bool {
	if f.Name == "ID" {
		return false
	}
	return strings.HasSuffix(f.Name, "ID") || strings.HasSuffix(f.Input, "_id")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
