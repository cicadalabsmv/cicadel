# Cicadel Codegen Cookbook

Concise, copy-pasteable reference for Cicadel's canonical application stack.
Open offline anytime with `go tool cicadel docs codegen`.

## 1. Web CRUD Resource (`views.NewResource[T]`)

Define one fail-closed `views.Resource[T]` and reuse it across web routes, `/admin/`, and `/api/v1/`.
`Searchable`/`Filterable` accept explicit PostgreSQL `gorm:"type:..."` tags (`varchar(N)`, `text`, `boolean`, `integer`, `bigint`, etc.),
and `VersionField` accepts `int` or `int64`.
`views.NewResource` also accepts `DB: nil` (and nil `CSRFToken`) for offline route/OpenAPI introspection
(`manage.go routes`, `describe`, `openapi`) without a running database; serving any HTTP request on a nil-DB
resource fails closed with HTTP `503`. Guard `deps.Browser` before reading `deps.Browser.CSRFToken` when wiring
apps that run in offline commands.

- **Choices:** use `[]forms.Choice{{Value: "open", Label: "Open"}}`.
- **Date fields:** `Widget: "date"` parses `"2006-01-02"` (and RFC3339) and renders `"2006-01-02"` in `<input type="date">`; supply `Format` when you also want `"2006-01-02"` in list/detail cells.
- **Related fields:** `views.RelatedConfig[R]` automatically uses `R`'s single primary key (there is no `KeyField` option). `OrderBy` takes a Go field name or column name with an optional `"-"` prefix (for example `"Name"` or `"-CreatedAt"`), never SQL `asc`/`desc`.

```go
statusChoices := []forms.Choice{
	{Value: "open", Label: "Open"},
	{Value: "done", Label: "Done"},
}

res, err := views.NewResource(views.ResourceConfig[Task]{
	DB:           deps.DB,
	Shell:        deps.Shell,
	CSRFToken:    deps.Browser.CSRFToken,
	Prefix:       "/tasks",
	Namespace:    "tasks",
	Title:        "Tasks",
	Singular:     "Task",
	VersionField: "Version",
	DefaultOrder: "-ID",
	LoginURL:     "/accounts/login",
	IsAuthenticated: func(r *http.Request) bool {
		return accounts.CurrentUser(r.Context()).IsAuthenticated()
	},
	Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
		u, ok := accounts.UserFromContext(r.Context())
		if !ok || u.ID <= 0 {
			return nil // fail closed
		}
		return q.Where("owner_id = ?", u.ID)
	},
	Policy: views.PolicyOwner(
		func(r *http.Request) int64 {
			if u, ok := accounts.UserFromContext(r.Context()); ok {
				return u.ID
			}
			return 0
		},
		func(t *Task) int64 { return t.OwnerID },
	),
	// Or combine model permissions + object policy:
	// Policy: accounts.WebPolicy(deps.Accounts, "tasks_task", myObjectPolicy),
	Seed: func(r *http.Request) Task {
		u, _ := accounts.UserFromContext(r.Context())
		return Task{OwnerID: u.ID, Status: "open"}
	},
	BeforeSave: func(ctx context.Context, tx *gorm.DB, t *Task) error {
		t.Title = strings.TrimSpace(t.Title)
		return nil
	},
	Fields: []views.Field{
		{Name: "Title", Required: true, MaxRunes: 160, InList: true, Searchable: true, Sortable: true},
		{Name: "Status", Required: true, InList: true, Filterable: true, Choices: statusChoices},
		{
			Name:     "DueDate",
			Label:    "Due Date",
			Widget:   "date",
			InList:   true,
			InDetail: true,
			Format: func(v any) string {
				if t, ok := v.(time.Time); ok && !t.IsZero() {
					return t.UTC().Format("2006-01-02")
				}
				return ""
			},
		},
		{Name: "ProjectID", Label: "Project", InList: true, Related: views.RelatedFor(views.RelatedConfig[Project]{
			Scope:   projectScope,
			Label:   func(p *Project) string { return p.Name },
			OrderBy: "Name", // or "-CreatedAt"
		})},
	},
	Actions: []views.Action[Task]{{
		Name:    "archive",
		Label:   "Archive",
		Tone:    kit.ToneWarning,
		Confirm: "Archive this task?",
		Flash:   "Task archived.",
		Run: func(ctx context.Context, tx *gorm.DB, t *Task) error {
			t.Status = "archived"
			return tx.Omit(clause.Associations).Save(t).Error
		},
	}},
})
```

Starter projects install `browser.LoginRequiredMiddleware("/accounts/login")` globally so every matched route requires authentication by default (wrap intentionally public routes with `urls.LoginNotRequired(...)`). Wrap `res.Routes()` with `deps.Browser.Middleware` for CSRF protection on browser form mutations (it composes idempotently with global `LoginRequiredMiddleware`); setting `LoginURL` + `IsAuthenticated` on `ResourceConfig` also keeps redirect behavior intact if global login enforcement is disabled.

## 2. JSON API (`api.Resource` & `api.RegisterWebResource`)

Bridge an existing `views.Resource[T]` onto `deps.API` under `/api/v1/` with `api.RegisterWebResource` (forwards `Seed` and `BeforeSave`,
maps `model.Errors`/`forms.Errors` to `422 validation_error`, and omits GORM associations on `Create`/`Save`).
Standalone `api.Resource[M, I, O]` also supports `Seed` and `BeforeSave`.

**`accounts.UserFromContext` on API routes:** Both `accounts.Service.APIBearer()` and `accounts.Browser.APICookie()`
populate `accounts.UserFromContext(r.Context())` and `accounts.CurrentUser(r.Context())` after authentication,
route permission, and scope checks succeed (unauthenticated or rejected requests never populate user context).
Your bridged `views.Resource` hooks (`Scope`, `Policy`/`PolicyOwner`, `Seed`, `BeforeSave`) therefore work
identically on browser session routes and `/api/v1/` Bearer/Cookie routes without dual-context boilerplate.

Return `*api.RequestError` from `Seed`, `Apply`, or `BeforeSave` for client-safe error envelopes:

```go
err := api.RegisterWebResource(deps.API, res, api.ResourceBridge[Task, TaskInput, TaskOutput]{
	Prefix:           "/api/v1/",
	Name:             "tasks",
	PermissionPrefix: "tasks_task", // .view, .add, .change, .delete
	Projection: api.Projection[Task, TaskOutput]{
		Map: func(t Task) TaskOutput { return TaskOutput{ID: t.ID, Title: t.Title, Status: t.Status} },
	},
	Apply: func(t *Task, in TaskInput, partial bool) error {
		if !partial || in.Title != nil {
			if strings.TrimSpace(*in.Title) == "" {
				return &api.RequestError{
					Status:  http.StatusUnprocessableEntity,
					Code:    "validation_error",
					Message: "Validation failed",
					Fields:  map[string]string{"title": "Title is required."},
				}
			}
			t.Title = *in.Title
		}
		return nil
	},
	// Optional extra API-only hooks (run after res.Config().Seed / BeforeSave):
	Seed: func(r *http.Request, t *Task) error { return nil },
	BeforeSave: func(ctx context.Context, tx *gorm.DB, r *http.Request, t *Task, isCreate bool) error {
		return nil
	},
})
```

**API token scopes:** When `Route.Scopes` is empty and `Route.Permission` is set, the required token scope defaults
to `[]string{Route.Permission}`. In tests, grant permissions and mint a scoped Bearer header in one call:

```go
hdr := accountstest.TokenFor(t, svc, &user, "tasks_task.view", "tasks_task.add")
```

On `403`, enable `slog.LevelDebug` to inspect `reason` (`missing_permission` vs `missing_scope`).

## 3. Admin Registration (`admin.RegisterResource`)

Reuse `views.Resource[T]` in `/admin/`. By default, admin inherits `views.Resource.Scope` (fail closed).
Use `AdminScope` to override that scope for admin queries (for example, letting superusers view all rows while
restricting non-superuser staff); returning `nil` fails closed. Note the field on `accounts.User` is `u.Superuser` (not `IsSuperuser`).

```go
err := admin.RegisterResource(deps.Admin, res, admin.ResourceBridge[Task]{
	Slug:            "tasks",
	PermissionModel: "tasks_task",
	Actions:         []admin.BulkAction[Task]{admin.DeleteSelected[Task]()},
	AdminScope: func(r *http.Request, q *gorm.DB) *gorm.DB {
		u, ok := accounts.UserFromContext(r.Context())
		if !ok || u.ID <= 0 {
			return nil // fail closed
		}
		if u.Superuser {
			return q
		}
		return q.Where("owner_id = ?", u.ID)
	},
})
```

Use `Scope` on `ResourceBridge[T]` when you only want to narrow the bridged scope further.

## 4. Starter Dashboard Wiring (`project/urls.go`)

`startproject` wires `project/application.go` to call `RootURLsWithDeps(deps)` in `project/urls.go`
(keeping `RootURLs()` and `RootURLsWithAPI(registry)` backward-compatible), and configures `deps.API`
with `service.APIBearer()` and `browser.APICookie()`.
To replace `/` with a DB-backed authenticated dashboard using `deps.DB`, `deps.Browser.Middleware`, and `deps.Shell`,
edit only `project/urls.go` and `project/home.templ`.

## 5. `ui/kit` Component Catalog

All components are `ui.Definition[Props, Slots]` with Tailwind v4 tokens.
Rebuild after `.templ` or CSS edits: `go tool cicadel ui build && go tool cicadel ui check --json`.

| Category | Components |
|---|---|
| Shells | `AppShell`, `AuthShell`, `MarketingShell` |
| Layout & Navigation | `PageHeader`, `Section`, `Card`, `CardGrid`, `Tabs`, `Breadcrumbs`, `Pagination` |
| Data & Metrics | `DataTable`, `DetailList`, `StatGrid`, `EmptyState` |
| Forms & Actions | `ModelForm`, `FormCard`, `SearchFilterBar`, `SubmitBar`, `Button`, `LinkButton`, `ConfirmAction` |
| Feedback & Identity | `Alert`, `FlashBanner`, `Badge`, `Avatar` |

Common prop/slot structs:

```go
stats := kit.StatGrid.Call(kit.StatGridProps{
	Columns: 3,
	Items: []kit.StatItem{
		{Label: "Open Tasks", Value: "12", Delta: "+3", Tone: kit.ToneBrand},
		{Label: "Completed", Value: "48", Tone: kit.ToneSuccess},
		{Label: "Overdue", Value: "1", Tone: kit.ToneDanger},
	},
}, ui.NoSlots{})

card := kit.Card.Call(kit.CardProps{
	Title:    "Overview",
	Subtitle: "Current sprint",
	Compact:  false,
}, kit.CardSlots{
	Children: ui.Fragment(stats),
})

page := kit.AppShell.Call(kit.AppShellProps{
	Title:     "Dashboard",
	Shell:     deps.Shell,
	CSRFToken: deps.Browser.CSRFToken(r.Context()),
	Messages:  messages,
	Layout:    "topbar",
}, kit.AppShellSlots{
	Children: ui.Fragment(card),
})
// Render with: (ui.Renderer{}).HTML(r.Context(), w, http.StatusOK, ui.Fragment(page))
```

## 6. Generator & Offline CLI Workflow

In a fresh `startproject` directory, offline schema and introspection commands (`makemigrations`, `sqlmigrate`,
`models`, `apps`, `routes`, `describe`, `findstatic`, `openapi`, `check --skip-db`) work immediately without a `.env`
file; online runtime commands (`runserver`, `worker`, `migrate`, `check --deploy`) remain strictly fail-closed.

Scaffold a fullstack app (canonical `views.NewResource` + `admin.RegisterResource` + `api.RegisterWebResource` on `deps.API`):

```sh
go tool cicadel startapp tasks --fullstack Task
go run manage.go makemigrations tasks --name initial
go run manage.go migrate
go run manage.go openapi docs/openapi.json
go tool cicadel verify --strict --json
```

Or generate CRUD/admin/API files for existing models in `apps/<app>/models.go`:

```sh
go tool cicadel generate crud <app>:<Model> --admin --api --actions archive --json
go run manage.go makemigrations <app> --name initial
go run manage.go migrate
go tool cicadel ui build
go tool cicadel verify --strict --json
```

Use `--dry-run` with `generate crud` to preview without writing.

## 7. Integration Testing (`apptest` & `accountstest`)

- `apptest.StartProject(t, project.Build)` provisions a disposable PostgreSQL schema, activates a fast test-only
  password hashing profile (strictly isolated to `go test` harnesses; production defaults remain untouched), sets
  test environment variables via `t.Setenv`, runs migrations, starts the app, and syncs permissions.
  **Do not call `t.Parallel()`** in a test (or parent test) that uses `apptest.StartProject` — Go's `testing`
  package panics when `t.Setenv` and `t.Parallel()` are combined (use `apptest.New` + `postgres.New` /
  `apptest.MigratedDB` for parallel tests).
- Seed accounts in tests with `svc := accountstest.NewService(t, h.DB)` so seeded users share `project.Build`'s
  fast test Argon2id profile, case-insensitive username normalization, and password validators end-to-end.
- Access the default client with the method `h.Client()`, or create isolated per-user clients with `h.NewClient()`.
- Use `resp.BodyString()` on `*apptest.Response` to inspect buffered HTML/JSON bodies as a string.
- **Account creation:** `service.Create(ctx, username, password)` leaves `User.Email` empty even if `username` looks
  like an email address; use `service.CreateUser(ctx, accounts.UserInput{Username, Email, Password, Staff, Superuser})`
  when `User.Email` or flags are needed.
- **Browser sign-in helpers:** use `accountstest.CookieLogin(t, client, username, password)` (or
  `accountstest.CreateAndLogin`, `LoginStaff`, `LoginSuperuser`) for in-process `*apptest.Client` tests; use
  `accountstest.Login(t, httpClient, origin, username, password)` only for a standard `*http.Client` against an
  `httptest.Server` origin.

```go
func TestTasksCRUD(t *testing.T) {
	// Do not call t.Parallel(): StartProject configures DATABASE_URL via t.Setenv.
	h := apptest.StartProject(t, project.Build)
	svc := accountstest.NewService(t, h.DB)

	anon := h.NewClient()
	unauthorized := h.NewClient()
	accountstest.CreateAndLogin(t, unauthorized, svc, "viewer@example.test", "strong-password-1")

	authorized := h.NewClient()
	accountstest.CreateAndLogin(
		t,
		authorized,
		svc,
		"editor@example.test",
		"strong-password-2",
		"tasks_task.view",
		"tasks_task.add",
		"tasks_task.change",
		"tasks_task.delete",
	)

	h.AssertCRUD(t, apptest.CRUDSpec{
		BasePath:            "/tasks/",
		AnonClient:          anon,
		UnauthorizedClient:  unauthorized,
		Client:              authorized,
		CreateForm:          url.Values{"title": {"Ship v1"}, "status": {"open"}},
		UpdateForm:          url.Values{"title": {"Ship v1.1"}, "status": {"open"}},
		InvalidForm:         url.Values{"title": {""}, "status": {"open"}},
		ExpectCreatedText:   "Ship v1",
		ExpectUpdatedText:   "Ship v1.1",
		CheckOptimisticLock: true,
		MaxQueries:          15,
	})

	resp := authorized.Get(t, "/tasks/").Status(t, http.StatusOK)
	if !strings.Contains(resp.BodyString(), "Tasks") {
		t.Fatalf("unexpected body: %s", resp.BodyString())
	}
	apptest.AssertSiteSmoke(t, h.Client(), "/")
}
```
