package kit_test

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/internal/tailwind"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func render(t *testing.T, ctx context.Context, c ui.Content) string {
	t.Helper()
	b, err := (ui.Renderer{}).Render(ctx, c)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	return string(b)
}

func renderErr(t *testing.T, ctx context.Context, c ui.Content) error {
	t.Helper()
	_, err := (ui.Renderer{}).Render(ctx, c)
	return err
}

func TestShellsRenderAndRTL(t *testing.T) {
	ctx := t.Context()
	shell := kit.ShellConfig{
		Brand:      "Acme",
		BrandHref:  "/app",
		Stylesheet: "/static/project/app.css",
		Nav: []kit.NavItem{
			{Label: "Dashboard", Href: "/app", Active: true},
			{Label: "Tasks", Href: "/tasks"},
		},
		AccountNav: []kit.NavItem{
			{Label: "Profile", Href: "/accounts"},
		},
		FooterText: "Acme Corp",
	}

	// AppShell topbar + RTL + CSRF + FlashBanner
	topOut := render(t, ctx, kit.AppShell.Call(
		kit.AppShellProps{
			Title:     "ލިޔެކިޔުން",
			Shell:     shell,
			CSRFToken: "csrf-123",
			Lang:      "dv",
			Dir:       "rtl",
			Messages:  []flash.Message{{Level: flash.Success, Text: "Saved item"}},
		},
		kit.AppShellSlots{
			Header:   ui.Text("HeaderExtra"),
			Children: ui.Text("MainBody"),
			Footer:   ui.Text("FooterExtra"),
			Scripts:  ui.Text(""),
		},
	))
	for _, want := range []string{
		`<html lang="dv" dir="rtl">`,
		`href="/static/project/app.css"`,
		`hx-headers:inherited="{&#34;X-CSRF-Token&#34;:&#34;csrf-123&#34;}"`,
		`aria-current="page"`,
		`data-level="success"`,
		`Saved item`,
		`<details`,
		`Toggle navigation`,
		`HeaderExtra`,
		`MainBody`,
		`Acme Corp`,
		`FooterExtra`,
	} {
		if !strings.Contains(topOut, want) {
			t.Errorf("AppShell topbar missing %q in:\n%s", want, topOut)
		}
	}

	// AppShell sidebar
	sideOut := render(t, ctx, kit.AppShell.Call(
		kit.AppShellProps{
			Title:  "Tasks",
			Shell:  shell,
			Layout: "sidebar",
		},
		kit.AppShellSlots{Children: ui.Text("SidebarBody")},
	))
	for _, want := range []string{`aria-label="Sidebar navigation"`, `SidebarBody`} {
		if !strings.Contains(sideOut, want) {
			t.Errorf("AppShell sidebar missing %q", want)
		}
	}

	// AuthShell
	authOut := render(t, ctx, kit.AuthShell.Call(
		kit.AuthShellProps{
			Title:      "Sign in",
			Heading:    "Welcome back",
			Subtitle:   "Enter your credentials",
			Brand:      "Acme",
			BrandHref:  "/",
			Lang:       "ar",
			Dir:        "rtl",
			CSRFToken:  "tok-auth",
			Messages:   []flash.Message{{Level: flash.Error, Text: "Invalid login"}},
			FooterText: "Need help?",
		},
		kit.AuthShellSlots{
			Children: ui.Text("AuthFormHere"),
			Footer:   ui.Text("Reset password"),
		},
	))
	for _, want := range []string{
		`<html lang="ar" dir="rtl">`,
		`Welcome back`,
		`Enter your credentials`,
		`data-level="error"`,
		`Invalid login`,
		`AuthFormHere`,
		`Need help?`,
		`Reset password`,
	} {
		if !strings.Contains(authOut, want) {
			t.Errorf("AuthShell missing %q", want)
		}
	}

	// MarketingShell
	mktOut := render(t, ctx, kit.MarketingShell.Call(
		kit.MarketingShellProps{
			Title: "Landing",
			Shell: shell,
			Lang:  "en",
			Dir:   "rtl",
		},
		kit.MarketingShellSlots{
			Header:   kit.LinkButton.Call(kit.LinkButtonProps{Label: "Get Started", Href: "/signup"}, ui.NoSlots{}),
			Hero:     ui.Text("HeroBanner"),
			Children: ui.Text("FeaturesSection"),
			Footer:   ui.Text("Privacy"),
		},
	))
	for _, want := range []string{`<html lang="en" dir="rtl">`, `Get Started`, `HeroBanner`, `FeaturesSection`, `Privacy`} {
		if !strings.Contains(mktOut, want) {
			t.Errorf("MarketingShell missing %q", want)
		}
	}
}

func TestActiveNavigationWithURLsContext(t *testing.T) {
	routes := append(
		urls.Include("/tasks", "tasks",
			urls.Path("GET", "/", "list", func(w http.ResponseWriter, r *http.Request) {
				out := render(t, r.Context(), kit.AppShell.Call(
					kit.AppShellProps{
						Title: "Tasks",
						Shell: kit.ShellConfig{
							Brand: "App",
							Nav: []kit.NavItem{
								{Label: "Tasks", RouteName: "tasks:list"},
								{Label: "Settings", Href: "/settings", RouteName: "settings:index"},
							},
						},
					},
					kit.AppShellSlots{Children: ui.Text("ok")},
				))
				_, _ = io.WriteString(w, out)
			}),
			urls.Path("GET", "/{id:int}", "detail", func(w http.ResponseWriter, r *http.Request) {
				out := render(t, r.Context(), kit.AppShell.Call(
					kit.AppShellProps{
						Title: "Task Detail",
						Shell: kit.ShellConfig{
							Brand: "App",
							Nav: []kit.NavItem{
								{Label: "Tasks", Href: "/tasks/", Namespace: "tasks"},
								{Label: "Settings", Href: "/settings", Namespace: "settings"},
							},
						},
					},
					kit.AppShellSlots{Children: ui.Text("detail")},
				))
				_, _ = io.WriteString(w, out)
			}),
		),
		urls.Path("GET", "/settings", "settings:index", func(w http.ResponseWriter, r *http.Request) {}),
	)
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}

	// RouteName exact match + Href reversed from ctx
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/tasks/", nil)
	req = req.WithContext(urls.WithRouter(req.Context(), router))
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/tasks/" aria-current="page"`) {
		t.Fatalf("expected active Tasks link via RouteName, got:\n%s", body)
	}
	if strings.Contains(body, `href="/settings" aria-current="page"`) {
		t.Fatalf("unexpected active Settings link:\n%s", body)
	}

	// Namespace match on child route
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/tasks/42", nil)
	req2 = req2.WithContext(urls.WithRouter(req2.Context(), router))
	router.ServeHTTP(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("status %d", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), `href="/tasks/" aria-current="page"`) {
		t.Fatalf("expected active Tasks link via Namespace:\n%s", rec2.Body.String())
	}
}

func TestStructureComponents(t *testing.T) {
	ctx := t.Context()

	header := render(t, ctx, kit.PageHeader.Call(
		kit.PageHeaderProps{
			Title:    "Projects",
			Subtitle: "Manage active workspaces",
			Breadcrumbs: []kit.Breadcrumb{
				{Label: "Home", Href: "/"},
				{Label: "Projects"},
			},
		},
		kit.PageHeaderSlots{
			Actions: kit.LinkButton.Call(kit.LinkButtonProps{Label: "New Project", Href: "/projects/new"}, ui.NoSlots{}),
		},
	))
	for _, want := range []string{`aria-label="Breadcrumb"`, `href="/"`, `aria-current="page"`, `<h1`, `Projects`, `Manage active workspaces`, `New Project`} {
		if !strings.Contains(header, want) {
			t.Errorf("PageHeader missing %q", want)
		}
	}

	tabs := render(t, ctx, kit.Tabs.Call(
		kit.TabsProps{
			Items: []kit.TabItem{
				{Label: "Overview", Href: "/overview", Active: true},
				{Label: "Members", Href: "/members"},
			},
		},
		ui.NoSlots{},
	))
	if !strings.Contains(tabs, `href="/overview" aria-current="page"`) || !strings.Contains(tabs, `href="/members"`) {
		t.Errorf("Tabs unexpected: %s", tabs)
	}

	sec := render(t, ctx, kit.Section.Call(
		kit.SectionProps{Title: "Settings", Description: "Configure alerts"},
		kit.SectionSlots{
			Actions:  kit.Button.Call(kit.ButtonProps{Label: "Reset", Variant: "outline"}, ui.NoSlots{}),
			Children: ui.Text("SectionContent"),
		},
	))
	for _, want := range []string{`Settings`, `Configure alerts`, `Reset`, `SectionContent`} {
		if !strings.Contains(sec, want) {
			t.Errorf("Section missing %q", want)
		}
	}

	card := render(t, ctx, kit.Card.Call(
		kit.CardProps{Title: "Summary", Subtitle: "Last 7 days", Compact: true},
		kit.CardSlots{
			Actions:  kit.Badge.Call(kit.BadgeProps{Label: "Live", Tone: kit.ToneSuccess}, ui.NoSlots{}),
			Children: ui.Text("CardBody"),
			Footer:   ui.Text("CardFooter"),
		},
	))
	for _, want := range []string{`Summary`, `Last 7 days`, `Live`, `CardBody`, `CardFooter`} {
		if !strings.Contains(card, want) {
			t.Errorf("Card missing %q", want)
		}
	}

	stats := render(t, ctx, kit.StatGrid.Call(
		kit.StatGridProps{
			Columns: 3,
			Items: []kit.StatItem{
				{Label: "Users", Value: "1,240", Delta: "+12%", Tone: kit.ToneSuccess},
				{Label: "Errors", Value: "3", Delta: "-2", Tone: kit.ToneDanger},
			},
		},
		ui.NoSlots{},
	))
	for _, want := range []string{`lg:grid-cols-3`, `Users`, `1,240`, `+12%`, `Errors`, `3`, `-2`} {
		if !strings.Contains(stats, want) {
			t.Errorf("StatGrid missing %q", want)
		}
	}
}

func TestDataDisplayComponents(t *testing.T) {
	ctx := t.Context()

	page, err := paginate.Slice([]int{1, 2, 3, 4, 5, 6}, paginate.Request{Number: 2, Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	pager := kit.Pagination.Call(kit.PaginationProps{
		Nav:       paginate.Navigation(page),
		HXTarget:  "#tasks-table",
		HXPushURL: "true",
	}, ui.NoSlots{})

	rows := ui.Fragment(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, `<tr><td>Write tests</td><td>Done</td></tr>`)
		return err
	}))

	table := render(t, ctx, kit.DataTable.Call(
		kit.DataTableProps{
			ID:      "tasks-table",
			Caption: "Task list",
			Columns: []kit.Column{
				{Key: "title", Label: "Title", Sortable: true, SortURL: "?o=-title", SortDir: "asc"},
				{Key: "status", Label: "Status"},
			},
		},
		kit.DataTableSlots{
			Rows:       rows,
			Pagination: pager,
		},
	))
	for _, want := range []string{
		`id="tasks-table"`,
		`<caption class="sr-only">Task list</caption>`,
		`aria-sort="ascending"`,
		`href="?o=-title"`,
		`Write tests`,
		`aria-label="Pagination"`,
		`rel="prev"`,
		`rel="next"`,
		`aria-current="page"`,
		`hx-target="#tasks-table"`,
	} {
		if !strings.Contains(table, want) {
			t.Errorf("DataTable missing %q in:\n%s", want, table)
		}
	}

	emptyTable := render(t, ctx, kit.DataTable.Call(
		kit.DataTableProps{
			Empty:      true,
			EmptyTitle: "No tasks yet",
			EmptyBody:  "Create your first task.",
		},
		kit.DataTableSlots{Rows: rows},
	))
	if !strings.Contains(emptyTable, `No tasks yet`) || strings.Contains(emptyTable, `Write tests`) {
		t.Errorf("DataTable empty fallback unexpected: %s", emptyTable)
	}

	grid := render(t, ctx, kit.CardGrid.Call(
		kit.CardGridProps{ID: "cards-grid", Columns: 2},
		kit.CardGridSlots{Children: ui.Text("Item1")},
	))
	if !strings.Contains(grid, `id="cards-grid"`) || !strings.Contains(grid, `sm:grid-cols-2`) || !strings.Contains(grid, `Item1`) {
		t.Errorf("CardGrid unexpected: %s", grid)
	}

	emptyGrid := render(t, ctx, kit.CardGrid.Call(
		kit.CardGridProps{EmptyTitle: "Empty grid"},
		kit.CardGridSlots{},
	))
	if !strings.Contains(emptyGrid, `Empty grid`) {
		t.Errorf("CardGrid empty unexpected: %s", emptyGrid)
	}

	details := render(t, ctx, kit.DetailList.Call(
		kit.DetailListProps{
			Columns: 2,
			Items: []kit.DetailItem{
				{Label: "Title", Value: "Launch"},
				{Label: "State", Content: kit.Badge.Call(kit.BadgeProps{Label: "Active", Tone: kit.ToneBrand}, ui.NoSlots{})},
			},
		},
		ui.NoSlots{},
	))
	for _, want := range []string{`sm:grid-cols-2`, `Title`, `Launch`, `State`, `Active`} {
		if !strings.Contains(details, want) {
			t.Errorf("DetailList missing %q", want)
		}
	}

	searchBar := render(t, ctx, kit.SearchFilterBar.Call(
		kit.SearchFilterBarProps{
			Action:      "/tasks/",
			SearchValue: "bug",
			Filters: []kit.FilterOption{{
				Name:    "status",
				Label:   "Status",
				Value:   "open",
				Choices: []forms.Choice{{Value: "open", Label: "Open"}, {Value: "closed", Label: "Closed"}},
			}},
			OrderValue: "-created_at",
			ResetHref:  "/tasks/",
			HXGet:      "/tasks/",
			HXTarget:   "#tasks-table",
			HXPushURL:  "true",
		},
		ui.NoSlots{},
	))
	for _, want := range []string{
		`method="get"`,
		`action="/tasks/"`,
		`role="search"`,
		`value="bug"`,
		`name="status"`,
		`value="open" selected`,
		`name="o" value="-created_at"`,
		`href="/tasks/"`,
		`hx-get="/tasks/"`,
		`hx-target="#tasks-table"`,
		`hx-push-url="true"`,
	} {
		if !strings.Contains(searchBar, want) {
			t.Errorf("SearchFilterBar missing %q in:\n%s", want, searchBar)
		}
	}

	plainSearchBar := render(t, ctx, kit.SearchFilterBar.Call(
		kit.SearchFilterBarProps{Action: "/tasks/"},
		ui.NoSlots{},
	))
	if strings.Contains(plainSearchBar, "hx-get") {
		t.Errorf("SearchFilterBar emitted hx-get when unconfigured: %s", plainSearchBar)
	}

	// PaginationFrom helper
	pFrom := render(t, ctx, kit.Pagination.Call(kit.PaginationFrom(page), ui.NoSlots{}))
	if !strings.Contains(pFrom, `aria-label="Pagination"`) {
		t.Errorf("PaginationFrom unexpected: %s", pFrom)
	}
}

func TestFormsActionsAndFeedbackComponents(t *testing.T) {
	ctx := t.Context()

	formCard := render(t, ctx, kit.FormCard.Call(
		kit.FormCardProps{
			Title:    "Edit Task",
			Subtitle: "Update details",
			Form: kit.ModelFormProps{
				Action:    "/tasks/1/edit",
				CSRFToken: "csrf-form",
				Version:   "7",
				Conflict:  true,
				Error:     "Fix highlighted fields.",
				Fields: []form.FieldProps{
					{ID: "id_title", Name: "title", Label: "Title", Value: "Draft", Required: true, Error: "Too short"},
					{ID: "id_notes", Name: "notes", Label: "Notes", Multiline: true, Value: "Body"},
				},
				SubmitLabel: "Save Changes",
				CancelHref:  "/tasks/1",
				HXPost:      "/tasks/1/edit",
				HXTarget:    "#task-panel",
			},
		},
		kit.FormCardSlots{
			Actions: kit.Button.Call(kit.ButtonProps{Label: "Preview", Variant: "secondary"}, ui.NoSlots{}),
		},
	))
	for _, want := range []string{
		`Edit Task`,
		`Update details`,
		`role="alert"`,
		`Edit conflict`,
		`Fix highlighted fields.`,
		`name="csrf_token" value="csrf-form"`,
		`name="_version" value="7"`,
		`for="id_title"`,
		`Too short`,
		`for="id_notes"`,
		`<textarea`,
		`Save Changes`,
		`href="/tasks/1"`,
		`Preview`,
		`hx-post="/tasks/1/edit"`,
		`hx-target="#task-panel"`,
	} {
		if !strings.Contains(formCard, want) {
			t.Errorf("FormCard missing %q in:\n%s", want, formCard)
		}
	}

	confirm := render(t, ctx, kit.ConfirmAction.Call(
		kit.ConfirmActionProps{
			Action:       "/tasks/1/delete",
			CSRFToken:    "csrf-del",
			Version:      "7",
			Hidden:       []kit.HiddenInput{{Name: "next", Value: "/tasks"}},
			TriggerLabel: "Delete task",
			Title:        "Delete this task?",
			Message:      "This cannot be undone.",
			ConfirmLabel: "Yes, delete",
			HXPost:       "/tasks/1/delete",
			HXTarget:     "#tasks-table",
		},
		ui.NoSlots{},
	))
	for _, want := range []string{
		`<details`,
		`<summary`,
		`Delete task`,
		`Delete this task?`,
		`This cannot be undone.`,
		`method="post"`,
		`action="/tasks/1/delete"`,
		`name="csrf_token" value="csrf-del"`,
		`name="_version" value="7"`,
		`name="next" value="/tasks"`,
		`Yes, delete`,
		`hx-post="/tasks/1/delete"`,
	} {
		if !strings.Contains(confirm, want) {
			t.Errorf("ConfirmAction missing %q in:\n%s", want, confirm)
		}
	}
	for _, forbidden := range []string{"<script", "style=", "onclick="} {
		if strings.Contains(strings.ToLower(confirm), forbidden) {
			t.Fatalf("ConfirmAction violated CSP/uic guardrail (%s): %s", forbidden, confirm)
		}
	}

	// Buttons & tones
	for _, variant := range []string{"primary", "secondary", "outline", "ghost", "danger"} {
		for _, size := range []string{"sm", "md", "lg"} {
			out := render(t, ctx, kit.Button.Call(kit.ButtonProps{
				Label:    "Click",
				Variant:  variant,
				Size:     size,
				Disabled: true,
				Name:     "op",
				Value:    "go",
			}, ui.NoSlots{}))
			if !strings.Contains(out, `disabled`) || !strings.Contains(out, `name="op"`) {
				t.Fatalf("Button %s/%s unexpected: %s", variant, size, out)
			}
		}
	}

	// Alerts & Badges & Avatars
	for _, tone := range []kit.Tone{kit.ToneNeutral, kit.ToneBrand, kit.ToneSuccess, kit.ToneWarning, kit.ToneDanger} {
		alertOut := render(t, ctx, kit.Alert.Call(kit.AlertProps{Tone: tone, Title: "Notice", Message: "Details"}, kit.AlertSlots{}))
		if !strings.Contains(alertOut, "Notice") {
			t.Fatalf("Alert %s failed", tone)
		}
		badgeOut := render(t, ctx, kit.Badge.Call(kit.BadgeProps{Label: "Tag", Tone: tone}, ui.NoSlots{}))
		if !strings.Contains(badgeOut, "Tag") {
			t.Fatalf("Badge %s failed", tone)
		}
	}

	avInitials := render(t, ctx, kit.Avatar.Call(kit.AvatarProps{Name: "Amina Ali", Size: "lg"}, ui.NoSlots{}))
	if !strings.Contains(avInitials, ">AA<") || !strings.Contains(avInitials, `aria-label="Amina Ali"`) {
		t.Errorf("Avatar initials unexpected: %s", avInitials)
	}
	avImg := render(t, ctx, kit.Avatar.Call(kit.AvatarProps{Name: "Amina", Src: "/static/avatar.png", Size: "sm"}, ui.NoSlots{}))
	if !strings.Contains(avImg, `<img src="/static/avatar.png" alt="Amina"`) {
		t.Errorf("Avatar image unexpected: %s", avImg)
	}
}

func TestContextualEscaping(t *testing.T) {
	ctx := t.Context()
	xss := `</title><script>alert("xss")</script>" onclick="evil()`
	badURL := `javascript:alert(1)`

	out := render(t, ctx, kit.AppShell.Call(
		kit.AppShellProps{
			Title:     xss,
			CSRFToken: xss,
			Messages:  []flash.Message{{Level: flash.Info, Text: xss}},
			Shell: kit.ShellConfig{
				Brand:      xss,
				BrandHref:  badURL,
				Stylesheet: badURL,
				Nav:        []kit.NavItem{{Label: xss, Href: badURL}},
				FooterText: xss,
			},
		},
		kit.AppShellSlots{
			Children: ui.Group(
				kit.PageHeader.Call(kit.PageHeaderProps{
					Title:       xss,
					Subtitle:    xss,
					Breadcrumbs: []kit.Breadcrumb{{Label: xss, Href: badURL}, {Label: xss}},
				}, kit.PageHeaderSlots{}),
				kit.Tabs.Call(kit.TabsProps{Items: []kit.TabItem{{Label: xss, Href: badURL}}}, ui.NoSlots{}),
				kit.DataTable.Call(kit.DataTableProps{
					Columns: []kit.Column{{Key: "k", Label: xss, Sortable: true, SortURL: badURL}},
				}, kit.DataTableSlots{Rows: ui.Text("row")}),
				kit.SearchFilterBar.Call(kit.SearchFilterBarProps{Action: badURL, SearchValue: xss, ResetHref: badURL}, ui.NoSlots{}),
				kit.ModelForm.Call(kit.ModelFormProps{
					Action:    badURL,
					CSRFToken: xss,
					Version:   xss,
					Error:     xss,
					Fields:    []form.FieldProps{{ID: "f1", Name: "n", Label: xss, Value: xss, Error: xss}},
				}, kit.ModelFormSlots{}),
				kit.ConfirmAction.Call(kit.ConfirmActionProps{
					Action:       badURL,
					CSRFToken:    xss,
					TriggerLabel: xss,
					Title:        xss,
					Message:      xss,
				}, ui.NoSlots{}),
				kit.Avatar.Call(kit.AvatarProps{Name: xss, Src: badURL}, ui.NoSlots{}),
				kit.LinkButton.Call(kit.LinkButtonProps{Label: xss, Href: badURL}, ui.NoSlots{}),
			),
		},
	))

	if strings.Contains(out, "<script>") || strings.Contains(out, `href="javascript:`) || strings.Contains(out, `action="javascript:`) || strings.Contains(out, `src="javascript:`) {
		t.Fatalf("unescaped payload in rendered output:\n%s", out)
	}
	if !strings.Contains(out, "about:invalid#TemplFailedSanitizationURL") {
		t.Fatalf("expected templ URL sanitization marker in output")
	}
}

func TestValidationErrors(t *testing.T) {
	ctx := t.Context()

	cases := []struct {
		name    string
		content ui.Content
	}{
		{"AppShell empty title", kit.AppShell.Call(kit.AppShellProps{}, kit.AppShellSlots{})},
		{"AppShell bad layout", kit.AppShell.Call(kit.AppShellProps{Title: "x", Layout: "floating"}, kit.AppShellSlots{})},
		{"AppShell bad nav", kit.AppShell.Call(kit.AppShellProps{Title: "x", Shell: kit.ShellConfig{Nav: []kit.NavItem{{Label: "Home"}}}}, kit.AppShellSlots{})},
		{"AuthShell empty title", kit.AuthShell.Call(kit.AuthShellProps{}, kit.AuthShellSlots{})},
		{"MarketingShell empty title", kit.MarketingShell.Call(kit.MarketingShellProps{}, kit.MarketingShellSlots{})},
		{"PageHeader empty title", kit.PageHeader.Call(kit.PageHeaderProps{}, kit.PageHeaderSlots{})},
		{"Breadcrumbs empty label", kit.Breadcrumbs.Call(kit.BreadcrumbsProps{Items: []kit.Breadcrumb{{Href: "/"}}}, ui.NoSlots{})},
		{"Tabs empty href", kit.Tabs.Call(kit.TabsProps{Items: []kit.TabItem{{Label: "One"}}}, ui.NoSlots{})},
		{"Section empty children", kit.Section.Call(kit.SectionProps{Title: "S"}, kit.SectionSlots{})},
		{"Card empty children", kit.Card.Call(kit.CardProps{Title: "C"}, kit.CardSlots{})},
		{"StatGrid bad columns", kit.StatGrid.Call(kit.StatGridProps{Columns: 9}, ui.NoSlots{})},
		{"StatGrid bad tone", kit.StatGrid.Call(kit.StatGridProps{Items: []kit.StatItem{{Label: "L", Value: "1", Tone: "neon"}}}, ui.NoSlots{})},
		{"DataTable bad sort dir", kit.DataTable.Call(kit.DataTableProps{Columns: []kit.Column{{Label: "Name", SortDir: "sideways"}}}, kit.DataTableSlots{})},
		{"CardGrid bad columns", kit.CardGrid.Call(kit.CardGridProps{Columns: 5}, kit.CardGridSlots{})},
		{"DetailList bad columns", kit.DetailList.Call(kit.DetailListProps{Columns: 3}, ui.NoSlots{})},
		{"DetailList empty label", kit.DetailList.Call(kit.DetailListProps{Items: []kit.DetailItem{{Value: "v"}}}, ui.NoSlots{})},
		{"SearchFilterBar empty filter name", kit.SearchFilterBar.Call(kit.SearchFilterBarProps{Filters: []kit.FilterOption{{Label: "Status"}}}, ui.NoSlots{})},
		{"EmptyState empty title", kit.EmptyState.Call(kit.EmptyStateProps{}, kit.EmptyStateSlots{})},
		{"Pagination unsafe url", kit.Pagination.Call(kit.PaginationProps{Nav: paginate.NavProps{Next: "https://evil.example/"}}, ui.NoSlots{})},
		{"ModelForm missing CSRF on POST", kit.ModelForm.Call(kit.ModelFormProps{Action: "/save"}, kit.ModelFormSlots{})},
		{"ModelForm bad method", kit.ModelForm.Call(kit.ModelFormProps{Method: "put"}, kit.ModelFormSlots{})},
		{"FormCard empty title", kit.FormCard.Call(kit.FormCardProps{Form: kit.ModelFormProps{CSRFToken: "tok"}}, kit.FormCardSlots{})},
		{"ConfirmAction missing CSRF", kit.ConfirmAction.Call(kit.ConfirmActionProps{Action: "/del", TriggerLabel: "Del"}, ui.NoSlots{})},
		{"ConfirmAction missing action", kit.ConfirmAction.Call(kit.ConfirmActionProps{CSRFToken: "tok", TriggerLabel: "Del"}, ui.NoSlots{})},
		{"Button empty label", kit.Button.Call(kit.ButtonProps{}, ui.NoSlots{})},
		{"Button bad type", kit.Button.Call(kit.ButtonProps{Label: "x", Type: "link"}, ui.NoSlots{})},
		{"Button bad variant", kit.Button.Call(kit.ButtonProps{Label: "x", Variant: "shiny"}, ui.NoSlots{})},
		{"LinkButton empty href", kit.LinkButton.Call(kit.LinkButtonProps{Label: "x"}, ui.NoSlots{})},
		{"Alert empty", kit.Alert.Call(kit.AlertProps{}, kit.AlertSlots{})},
		{"Alert bad tone", kit.Alert.Call(kit.AlertProps{Tone: "loud", Message: "x"}, kit.AlertSlots{})},
		{"Badge empty label", kit.Badge.Call(kit.BadgeProps{}, ui.NoSlots{})},
		{"FlashBanner bad level", kit.FlashBanner.Call(kit.FlashBannerProps{Messages: []flash.Message{{Level: "loud", Text: "x"}}}, ui.NoSlots{})},
		{"Avatar empty name", kit.Avatar.Call(kit.AvatarProps{}, ui.NoSlots{})},
		{"Avatar bad size", kit.Avatar.Call(kit.AvatarProps{Name: "A", Size: "xl"}, ui.NoSlots{})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := renderErr(t, ctx, tc.content); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestProjectOverrideViaAppComponents(t *testing.T) {
	override := kit.Card
	override.Body = func(p kit.CardProps, s kit.CardSlots) templ.Component {
		return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
			if _, err := io.WriteString(w, `<article data-kit-override="true"><h3>`+html.EscapeString(p.Title)+`</h3>`); err != nil {
				return err
			}
			if err := s.Children.Render(ctx, w); err != nil {
				return err
			}
			_, err := io.WriteString(w, `</article>`)
			return err
		})
	}

	kitApp := cicadel.App{
		Name:       "kit",
		Components: kit.Exports(),
	}
	projectApp := cicadel.App{
		Name:               "project",
		DependsOn:          []string{"kit"},
		ComponentOverrides: []ui.Export{override.Override(1)},
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{projectApp, kitApp})
	resolved, err := ui.Resolve(app.Components, kit.Card)
	if err != nil {
		t.Fatalf("ui.Resolve(kit.Card): %v", err)
	}

	out := render(t, t.Context(), resolved.Call(
		kit.CardProps{Title: "Custom <Card>"},
		kit.CardSlots{Children: ui.Text("Body")},
	))
	if !strings.Contains(out, `data-kit-override="true"`) || !strings.Contains(out, `<h3>Custom &lt;Card&gt;</h3>Body</article>`) {
		t.Fatalf("override output mismatch: %s", out)
	}

	// Original Validate hook stays authoritative on the overridden component.
	if err := renderErr(t, t.Context(), resolved.Call(kit.CardProps{Title: "No Children"}, kit.CardSlots{})); err == nil {
		t.Fatal("override bypassed original Validate hook")
	}
}

func TestStarterThemeTokensBuildWithTailwind(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	inputCSS, err := os.ReadFile(filepath.Join(root, "internal/scaffold/starter/input.css"))
	if err != nil {
		t.Fatal(err)
	}
	// Strip the starter's relative @source directives and scan ui/kit directly via packages.
	tmp := t.TempDir()
	var kept []string
	for _, line := range strings.Split(string(inputCSS), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "@source ") {
			continue
		}
		kept = append(kept, line)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "styles"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "styles/input.css"), []byte(strings.Join(kept, "\n")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module example.com/kittheme\n\ngo 1.26.12\nrequire github.com/cicadalabsmv/cicadel v0.0.0\nreplace github.com/cicadalabsmv/cicadel => "+root+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "ui.css.json"), []byte(`{"version":"v4.3.3","input":"styles/input.css","output":"static/app.css","packages":["github.com/cicadalabsmv/cicadel/pkg/ui/kit"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := tailwind.Build(t.Context(), tmp, false); err != nil {
		t.Fatalf("tailwind.Build failed: %v", err)
	}
	cssBytes, err := os.ReadFile(filepath.Join(tmp, "static/app.css"))
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssBytes)
	for _, want := range []string{
		"--color-brand",
		"--color-brand-fg",
		"--color-surface",
		"--color-surface-muted",
		"--color-border",
		"--color-ink",
		"--color-ink-muted",
		"--radius-card",
		".bg-brand",
		".bg-surface",
		".text-ink",
		".rounded-card",
		".account-shell",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("compiled CSS missing %q", want)
		}
	}
}
