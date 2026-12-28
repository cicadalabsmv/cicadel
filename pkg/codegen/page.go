package codegen

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PageOptions configures codegen.GeneratePage.
type PageOptions struct {
	ProjectRoot string
	Target      string // "<app>:<Name>"
	Shell       string // app, auth, marketing
	Route       string // defaults to /<app>/<snake>
	DryRun      bool
	Force       bool
}

// GeneratePage generates a page handler, a .templ view wrapped in kit.AppShell /
// kit.AuthShell / kit.MarketingShell + kit.PageHeader + kit.Card, its compiled
// *_templ.go file, and an HTTP test.
func GeneratePage(opts PageOptions) (GenerateReport, error) {
	if opts.ProjectRoot == "" {
		opts.ProjectRoot = "."
	}
	appName, pageName, err := parseTarget(opts.Target)
	if err != nil {
		return GenerateReport{}, err
	}
	appRelDir := filepath.ToSlash(filepath.Join("apps", appName))
	appAbsDir := filepath.Join(opts.ProjectRoot, "apps", appName)
	if info, err := os.Stat(appAbsDir); err != nil || !info.IsDir() {
		return GenerateReport{}, fmt.Errorf("codegen: app directory %s not found", appRelDir)
	}

	shell := strings.ToLower(strings.TrimSpace(opts.Shell))
	if shell == "" {
		shell = "app"
	}
	switch shell {
	case "app", "auth", "marketing":
	default:
		return GenerateReport{}, fmt.Errorf("codegen: unknown shell %q (want app, auth, or marketing)", opts.Shell)
	}

	snake := toSnakeCase(pageName)
	camel := toCamelCase(pageName)
	route := strings.TrimSpace(opts.Route)
	if route == "" {
		route = fmt.Sprintf("/%s/%s", appName, snake)
	}
	if !strings.HasPrefix(route, "/") {
		return GenerateReport{}, fmt.Errorf("codegen: route %q must start with /", route)
	}

	title := toTitleLabel(pageName)
	workflowID := strings.ToUpper(appName) + "_PAGE_" + strings.ToUpper(snake) + "-01"
	goBytes := renderPageGo(appName, pageName, snake, camel, route, title, shell, workflowID)
	templBytes := renderPageTempl(appName, camel, title, shell)
	testBytes := renderPageTest(appName, pageName, route, title, shell, workflowID)

	goRel := filepath.ToSlash(filepath.Join(appRelDir, "page_"+snake+".go"))
	templRel := filepath.ToSlash(filepath.Join(appRelDir, "page_"+snake+".templ"))
	testRel := filepath.ToSlash(filepath.Join(appRelDir, "page_"+snake+"_test.go"))

	planned := []plannedFile{
		{relPath: goRel, role: "page", content: goBytes},
		{relPath: templRel, role: "template", content: templBytes, isTempl: true},
		{relPath: testRel, role: "test", content: testBytes},
	}
	actions, notes, err := applyPlannedFiles(opts.ProjectRoot, planned, opts.DryRun, opts.Force)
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

	routeInstruction := fmt.Sprintf("Mount %sPageRoute(cfg) in apps/%s/urls.go (or project/urls.go) and supply Authorize if access should be restricted further. Projects enable LoginRequiredMiddleware by default; wrap with urls.LoginNotRequired(%sPageRoute(cfg)) only if this page should be accessible anonymously.", pageName, appName, pageName)
	if shell == "marketing" || shell == "auth" {
		routeInstruction = fmt.Sprintf("Mount %sPageRoute(cfg) in apps/%s/urls.go (or project/urls.go). %sPageRoute already wraps this public %s page with urls.LoginNotRequired(...); remove it if authentication should be required.", pageName, appName, pageName, shell)
	}
	return GenerateReport{
		Generator: "page",
		Target:    fmt.Sprintf("%s:%s", appName, pageName),
		DryRun:    opts.DryRun,
		Files:     actions,
		NextCommands: []string{
			"go tool cicadel ui build",
			"go tool cicadel ui check --json",
			"go tool cicadel workflows generate",
			"go tool cicadel workflows check --json",
			fmt.Sprintf("go test -race -run Test%sPage ./apps/%s", pageName, appName),
		},
		EditGuide: []EditHint{
			{
				File:        goRel,
				Section:     pageName + "PageHandler / " + pageName + "PageRoute",
				Instruction: routeInstruction,
			},
			{
				File:        templRel,
				Section:     camel + "PageBody",
				Instruction: "Customize the ui/kit layout, PageHeader actions, and Card content, then run `go tool cicadel ui build`.",
			},
		},
		Notes: notes,
	}, nil
}

func renderPageGo(pkg, pageName, snake, camel, route, title, shell, workflowID string) []byte {
	role := "member"
	story := fmt.Sprintf("As a member, I want to view %s so that I can access the %s page.", title, strings.ToLower(title))
	denyBoundary := "Anonymous visitors redirect to /accounts/login; unauthorized users receive HTTP 403."
	if shell == "marketing" || shell == "auth" {
		role = "public"
		story = fmt.Sprintf("As a public visitor, I want to view %s so that I can access the %s page.", title, strings.ToLower(title))
		denyBoundary = "Unauthorized mutation requests are rejected; page serves public read-only content."
	}

	var b bytes.Buffer
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"net/http\"\n\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/flash\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/response\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/static\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui/kit\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/urls\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/workflows\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "// %sPageConfig configures the %s page handler and route.\n", pageName, pageName)
	fmt.Fprintf(&b, "type %sPageConfig struct {\n", pageName)
	b.WriteString("\tShell     kit.ShellConfig\n")
	b.WriteString("\tCSRFToken func(context.Context) string\n")
	b.WriteString("\tAuthorize func(*http.Request) bool\n")
	b.WriteString("}\n\n")

	fmt.Fprintf(&b, "// %sPageHandler renders the %s page using ui/kit %s shell.\n", pageName, pageName, shell)
	b.WriteString("//\n")
	fmt.Fprintf(&b, "// cicadel:workflow %s role=%s cadence=on-demand\n", workflowID, role)
	fmt.Fprintf(&b, "// %s\n", story)
	fmt.Fprintf(&b, "// cicadel:deny %s\n", denyBoundary)
	fmt.Fprintf(&b, "func %sPageHandler(cfg %sPageConfig) http.HandlerFunc {\n", pageName, pageName)
	b.WriteString("\treturn func(w http.ResponseWriter, r *http.Request) {\n")
	b.WriteString("\t\tw.Header().Set(\"Cache-Control\", \"no-store\")\n")
	b.WriteString("\t\tif cfg.Authorize != nil && !cfg.Authorize(r) {\n")
	b.WriteString("\t\t\tresponse.Error(w, http.StatusForbidden)\n")
	b.WriteString("\t\t\treturn\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tshell := cfg.Shell\n")
	b.WriteString("\t\tif shell.Brand == \"\" {\n")
	fmt.Fprintf(&b, "\t\t\tshell.Brand = %q\n", toTitleLabel(pkg))
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tif shell.BrandHref == \"\" {\n")
	b.WriteString("\t\t\tshell.BrandHref = \"/\"\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tif shell.Stylesheet == \"\" {\n")
	b.WriteString("\t\t\tif css, err := static.URL(r.Context(), \"project\", \"app.css\"); err == nil {\n")
	b.WriteString("\t\t\t\tshell.Stylesheet = css\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tcsrf := \"\"\n")
	b.WriteString("\t\tif cfg.CSRFToken != nil {\n")
	b.WriteString("\t\t\tcsrf = cfg.CSRFToken(r.Context())\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tvar messages []flash.Message\n")
	b.WriteString("\t\tif store := flash.From(r.Context()); store != nil {\n")
	b.WriteString("\t\t\tif popped, err := store.Pop(r.Context()); err == nil {\n")
	b.WriteString("\t\t\t\tmessages = popped\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t}\n")
	fmt.Fprintf(&b, "\t\tcontent := ui.Fragment(%sPageBody(shell, %q, csrf, messages))\n", camel, title)
	b.WriteString("\t\tif err := (ui.Renderer{}).HTML(r.Context(), w, http.StatusOK, content); err != nil && !ui.Committed(err) {\n")
	b.WriteString("\t\t\tresponse.Error(w, http.StatusInternalServerError)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("}\n\n")

	fmt.Fprintf(&b, "// %sPageRoute registers GET %s for %s.\n", pageName, route, pageName)
	if shell == "marketing" || shell == "auth" {
		fmt.Fprintf(&b, "// Wrapped with urls.LoginNotRequired(...) so this public %s page is accessible anonymously.\n", shell)
	} else {
		fmt.Fprintf(&b, "// Protected by LoginRequiredMiddleware by default; wrap with\n// urls.LoginNotRequired(...) only if anonymous access is intended.\n")
	}
	fmt.Fprintf(&b, "func %sPageRoute(cfg %sPageConfig) urls.Route {\n", pageName, pageName)
	b.WriteString("\tspec := workflows.Spec{\n")
	fmt.Fprintf(&b, "\t\tID:                 %q,\n", workflowID)
	fmt.Fprintf(&b, "\t\tRoles:              []string{%q},\n", role)
	fmt.Fprintf(&b, "\t\tTitle:              %q,\n", title)
	fmt.Fprintf(&b, "\t\tStory:              %q,\n", story)
	b.WriteString("\t\tCadence:            \"on-demand\",\n")
	fmt.Fprintf(&b, "\t\tModule:             %q,\n", pkg)
	fmt.Fprintf(&b, "\t\tNegativeBoundaries: []string{%q},\n", denyBoundary)
	b.WriteString("\t}\n")
	if shell == "marketing" || shell == "auth" {
		fmt.Fprintf(&b, "\treturn urls.LoginNotRequired(urls.WithWorkflow(urls.Path(http.MethodGet, %q, %q, %sPageHandler(cfg)), spec))\n", route, pkg+":"+snake, pageName)
	} else {
		fmt.Fprintf(&b, "\treturn urls.WithWorkflow(urls.Path(http.MethodGet, %q, %q, %sPageHandler(cfg)), spec)\n", route, pkg+":"+snake, pageName)
	}
	b.WriteString("}\n")
	return b.Bytes()
}

func renderPageTempl(pkg, camel, title, shell string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/flash\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui/kit\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "templ %sPageContent(title string) {\n", camel)
	b.WriteString("\t<div class=\"space-y-6\">\n")
	b.WriteString("\t\t@kit.PageHeader.Call(kit.PageHeaderProps{Title: title, Subtitle: \"Generated page starter.\"}, kit.PageHeaderSlots{})\n")
	b.WriteString("\t\t@kit.Card.Call(kit.CardProps{Title: title, Subtitle: \"Replace this card with your page sections.\"}, kit.CardSlots{\n")
	b.WriteString("\t\t\tChildren: ui.Text(\"Edit this template and run go tool cicadel ui build.\"),\n")
	b.WriteString("\t\t})\n")
	b.WriteString("\t</div>\n")
	b.WriteString("}\n\n")

	fmt.Fprintf(&b, "templ %sPageBody(shell kit.ShellConfig, title string, csrf string, messages []flash.Message) {\n", camel)
	switch shell {
	case "auth":
		b.WriteString("\t@kit.AuthShell.Call(kit.AuthShellProps{Title: title, Heading: title, Brand: shell.Brand, BrandHref: shell.BrandHref, Stylesheet: shell.Stylesheet, Lang: shell.Lang, Dir: shell.Dir, CSRFToken: csrf, Messages: messages}, kit.AuthShellSlots{\n")
		fmt.Fprintf(&b, "\t\tChildren: ui.Fragment(%sPageContent(title)),\n", camel)
		b.WriteString("\t})\n")
	case "marketing":
		b.WriteString("\t@kit.MarketingShell.Call(kit.MarketingShellProps{Title: title, Shell: shell, CSRFToken: csrf, Messages: messages}, kit.MarketingShellSlots{\n")
		fmt.Fprintf(&b, "\t\tChildren: ui.Fragment(%sPageContent(title)),\n", camel)
		b.WriteString("\t})\n")
	default:
		b.WriteString("\t@kit.AppShell.Call(kit.AppShellProps{Title: title, Shell: shell, CSRFToken: csrf, Messages: messages}, kit.AppShellSlots{\n")
		fmt.Fprintf(&b, "\t\tChildren: ui.Fragment(%sPageContent(title)),\n", camel)
		b.WriteString("\t})\n")
	}
	b.WriteString("}\n")
	return b.Bytes()
}

func renderPageTest(pkg, pageName, route, title, shell, workflowID string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n")
	b.WriteString("\t\"net/http\"\n")
	b.WriteString("\t\"testing\"\n\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/apptest\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/urls\"\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/workflows\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "// cicadel:e2e %s\n", workflowID)
	fmt.Fprintf(&b, "func Test%sPage(t *testing.T) {\n", pageName)
	b.WriteString("\tt.Parallel()\n")
	fmt.Fprintf(&b, "\t_ = workflows.Link(%q)\n", workflowID)
	fmt.Fprintf(&b, "\tapp := apptest.New(t, apptest.Settings(), []cicadel.App{{\n\t\tName:   %q,\n\t\tRoutes: []urls.Route{%sPageRoute(%sPageConfig{})},\n\t}})\n",
		pkg, pageName, pageName)
	b.WriteString("\tclient := apptest.NewClient(app)\n")
	fmt.Fprintf(&b, "\tclient.Get(t, %q).Status(t, http.StatusOK).Header(t, \"Cache-Control\", \"no-store\").Contains(t, %q)\n", route, title)

	if shell == "app" {
		fmt.Fprintf(&b, "\tdenied := apptest.New(t, apptest.Settings(), []cicadel.App{{\n\t\tName:   %q,\n\t\tRoutes: []urls.Route{%sPageRoute(%sPageConfig{Authorize: func(*http.Request) bool { return false }})},\n\t}})\n",
			pkg, pageName, pageName)
		fmt.Fprintf(&b, "\tapptest.NewClient(denied).Get(t, %q).Status(t, http.StatusForbidden)\n", route)
	}
	b.WriteString("}\n")
	return b.Bytes()
}
