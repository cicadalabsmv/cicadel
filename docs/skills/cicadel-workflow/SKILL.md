---
name: cicadel-workflow
description: Deliver complete, secure, tested Cicadel web applications from an idea or existing project using recorded migrations, PostgreSQL or SQLite, views, .templ/Tailwind UI, accounts/CSRF/policies, and machine-readable verification. Use for end-to-end Cicadel application delivery.
---

# Cicadel application delivery workflow

Take a product idea or feature request to a styled, secure, tested Cicadel web application.
Deliver working Go, `.templ`, Tailwind CSS, recorded migrations, and passing `apptest` integration tests.

## 1. Inspect the project and pinned docs first

Read `AGENTS.md`, `agentdocs/README.md` (if present), `DESIGN.md`, `go.mod`, and the concise codegen cookbook (`docs/codegen-cookbook.md`, via `go tool cicadel docs codegen`) to confirm the pinned Cicadel version, UI standards, and canonical APIs. Place any new agent-authored Markdown files (codebase nuances, plans, audits, and workflow/requirement catalogs such as `agentdocs/workflows/{role}.md`) inside `agentdocs/`, keeping `docs/` for user-facing or site documentation. Never guess APIs or rely on stale web memory—inspect the running project and offline framework docs directly:

```sh
go tool cicadel docs codegen
go run manage.go describe --json
go tool cicadel docs --list
go tool cicadel docs --search "<query>" --json
go doc github.com/cicadalabsmv/cicadel/pkg/<package>
```

If `describe --json` is absent in an older patch release, fall back to `go run manage.go apps` and `go run manage.go models --json`. Use `go list -m -f '{{.Dir}}' github.com/cicadalabsmv/cicadel` to open guide files directly.

## 2. Scaffold and wire apps explicitly

- New project: `go tool cicadel startproject DIR MODULE` (accepts a new path or an existing empty directory; accepts standard single-segment or domain-style Go module paths such as `myapp` or `example.com/myapp`; wires typed `project.Deps` in `project/deps.go` and `InstalledAppsWithDeps(deps Deps)` in `project/apps.go`).
- Batch file reads and writes across `apps/<name>/` and `project/` rather than inspecting one file per turn. Always start with `startapp` / `generate` before hand-editing.
- New vertical-slice app:
  - `go tool cicadel startapp NAME --crud MODEL` — scaffolds `models.go`, `views.go` (`views.NewResource[MODEL]` + `ui/kit` + `accounts.WebPolicy`), `app.go` (web + `/admin/`), and `apptest.StartProject` + `apptest.AssertCRUD` tests, wired in one line in `project/apps.go` (`// CICADEL_APPS`).
  - `go tool cicadel startapp NAME --fullstack MODEL` — same as `--crud MODEL` plus `api.go` (`api.Resource` sharing `Scope` and `Policy`) wired into OpenAPI (`project/api.go`) and API tests.
  - `go tool cicadel startapp NAME` (or `--api` for a standalone JSON resource app).
- Register apps explicitly in `project/apps.go` (`InstalledAppsWithDeps` receiving `project.Deps`). Never rely on `init()` side effects or global registries.

## 3. Model data and record migrations

- Use PostgreSQL or pure-Go SQLite. Define GORM structs in `apps/<name>/models.go` with explicit column types, constraints, foreign keys, and an integer `Version` field when editing concurrently.
- Return every owned model from `Models()` using `cicadel.ModelOf[YourModel]("name", "table")`.
- Generate and verify recorded migrations; never use GORM `AutoMigrate`:

```sh
go run . makemigrations <app> [--name <slug>]
go run . sqlmigrate <app> 00001_initial.sql
go run . migrate
```

## 4. Generate or build views, forms, auth, policies, and CSRF

- After authoring a GORM model struct in `apps/<app>/models.go`, use `cicadel generate` to emit editable, `gofmt`-formatted Go views, `ui/kit` `.templ` templates (already `uic`-compiled), optional `/admin/` and `/api/v1/` resources, and `apptest.AssertCRUD` tests:

```sh
go tool cicadel generate crud <app>:<Model> --admin --api --actions publish --json
go tool cicadel generate component <app>:<Name> --props "Title:string,Count:int" --slots "Header,Children" --kind card --json
go tool cicadel generate page <app>:<Name> --shell app --route /<app>/<path> --json
```

- Pass `--dry-run` to preview the agent handoff report (`files`, `edit_guide`, `next_commands`) without writing files; existing files are never overwritten unless `--force` is passed.
- Review the generated `Scope` and `Authorize` hooks (`TODO(codegen)` comments) and tighten object/tenant policies. Check `go doc github.com/cicadalabsmv/cicadel/pkg/views` and `go tool cicadel docs extensions` for `views.List`, `views.Detail`, `views.Create`, `views.Update`, `views.Delete`, `pkg/forms/model`, `pkg/paginate`, `pkg/flash`, `pkg/htmx`.
- **Authentication by default:** generated projects install `browser.LoginRequiredMiddleware("/accounts/login")` in `project/application.go`, so every route requires login unless explicitly marked with `urls.LoginNotRequired(...)` (or `urls.LoginNotRequiredRoutes(...)`; audited via `manage.go routes --json`). Remove that line in `project/application.go` to disable global login enforcement.
- **Fail closed on every endpoint:** always pass a non-nil tenant/owner `Scope` and explicit `Authorize` check (or `accounts.ObjectPolicy[T]` / `accounts.AuthorizeObject[T]`). Never default to allow-all.
- **Attach workflow requirement specs & EARS acceptance criteria:** model **high-level capability workflows** (for example one `ADMIN-01` `"Manage Projects"` workflow covering full Create -> View -> Edit -> Delete CRUD across all its views, verified by one cohesive E2E test and one video chapter) rather than splitting CRUD into separate micro-workflows. Annotate user-facing handlers, routes (`urls.WithWorkflow`), and `views.ResourceConfig[T]` / `views.Action[T]` (`Workflow`) with unique workflow IDs (`^[A-Z][A-Z0-9_]*-[0-9]{2,}$`), lowercase role slugs, `"As a(n) <role>, I want to <action> so that <outcome>"` stories, and repeatable Kiro-style **EARS** acceptance criteria (`// cicadel:ears` / `// cicadel:accept` or `Spec.AcceptanceCriteria`: `WHEN <trigger>, THE <system> SHALL [NOT] <response>`, `WHILE <state>, THE <system> SHALL [NOT] <response>`, `IF <condition>, THEN THE <system> SHALL [NOT] <response>`, `WHERE <feature>, THE <system> SHALL [NOT] <response>`, or `THE <system> SHALL [NOT] <response>`). When multiple views participate in one capability or user goal, declare one primary workflow and link sibling handlers/routes with `// cicadel:workflow-part <ID> step="..."` or `urls.WithWorkflowPart(...)` instead of creating 1-to-1 workflow IDs per handler; mark non-user routes with `urls.InternalRoute` / `// cicadel:workflow-internal`. **Never hand-author freeform prose paragraphs or Markdown tables in `agentdocs/workflows/*.md`** — `cicadel workflows check` enforces the strict `cicadel.workflows.v1` / `cicadel.workflows.index.v1` YAML frontmatter + EARS schema (`workflow:invalid_doc_schema`, `workflow:invalid_ears`, `workflow:docs_stale`). Put structured specs + EARS criteria in Go source and regenerate deterministically (or run `go tool cicadel workflows backfill [--module MOD]` when upgrading an existing repo):

```sh
go tool cicadel workflows backfill
go tool cicadel workflows generate
go tool cicadel workflows check --strict --json
```
- **API token scopes default to route permissions:** when `api.Route.Scopes` is empty and `Route.Permission` is set, the required token scope defaults to `[]string{Route.Permission}` (e.g. `<app>_<model>.view`, `.add`, `.change`, `.delete`). `accounts.Service.CreateAPIToken` rejects `nil` or empty `scopes`. In tests, use `accountstest.TokenFor` to grant permissions and mint a matching scoped Bearer token in one call; on `403`, enable debug logging (`slog.LevelDebug`) to inspect `reason` (`missing_permission` vs `missing_scope`).
- Import HTTP middleware from `github.com/cicadalabsmv/cicadel/pkg/middleware/<name>` (`bodylimit`, `canonical`, `compress`, `cors`, `errorpages`, `ratelimit`, or `timeouts`).
- Wrap browser mutation routes with `browser.Middleware` and `browser.RequireLogin` where needed. Render `sessions.CSRFToken` inside a hidden `csrf_token` field on every HTML POST form (`ui/form.CSRF`).
- **Sessions (`deps.Sessions` `*security.Sessions`):** embeds `*scs.SessionManager` (`Get`, `Put`, `Remove`, `GetString`, `GetInt`, `PopString`) plus `CSRFToken(ctx)`, `Login(ctx, userID)`, `Logout(ctx)`, and `UserID(ctx)`.
- **File uploads (`pkg/storage` + `pkg/forms/upload`):** store bounded files with `storage.NewLocal(dir, maxBytes)` and parse multipart forms with `upload.Parse(w, r, upload.Config{...})` -> `batch.Save(ctx, store, keyFn)` using application-generated keys (never client filenames).
- Wrap multi-step writes in `database.Atomic` (or `database.AtomicRetry`) and defer side effects such as email or jobs to `database.OnCommit`.

## 5. Build typed `.templ` and Tailwind v4 UI

Follow `DESIGN.md` (`docs/design.md`, via `go tool cicadel docs design`) for proactive UI design standards and `docs/skills/cicadel-components/SKILL.md` for component contracts and Tailwind v4 rules:

- Prefer `pkg/ui/kit` components (`AppShell`, `PageHeader`, `Card`, `DataTable`, `Badge`, `Button`, `FormCard`, `EmptyState`, etc.) and Tailwind v4 `@theme` tokens over raw unstyled HTML. Avoid decorative uppercase eyebrow/kicker subtext above headings.
- Define reusable components as `ui.Definition[Props, Slots]` with `.templ` bodies, explicit `Children`/named `ui.Content` slots, and zero ambient state.
- Use complete literal Tailwind utility classes in `.templ` and Go (never build class names by string concatenation), avoid inline `style="..."` or `<script>`, and reverse URLs with `urls.Reverse`.
- After editing `.templ` or `project/styles/input.css`, rebuild and validate before running Go tests:

```sh
go tool cicadel ui build
go tool cicadel ui check --json
```

Never hand-edit `*_templ.go` or `project/static/app.css`. Commit authored and generated files together.

## 6. Test, verify, and run locally in a closed loop

Run locally with `CICADEL_DEBUG=true DATABASE_URL=sqlite://./dev.sqlite3 go run . runserver --addr 127.0.0.1:8000`, or use `go tool cicadel dev --addr 127.0.0.1:8000` for live rebuilds, CSS swapping, and browser checks.
The dev proxy holds requests during rebuilds, swaps CSS
and reloads pages. Check the overlay for build or startup errors and the
badge for failed pages or htmx requests. Keep the default CSP. For panic
details, see `docs/error-pages.md` on local debug pages.

Use `go tool cicadel mcp --dir DIRECTORY` over stdio for automatic discovery.
For Streamable HTTP at `POST /_cicadel/dev/mcp`, read the loopback URL and
per-run bearer token from the private discovery file as described in
`docs/ai.md`. Never paste the token into prompts or logs.

- Read `cicadel_dev_status` before editing. After saving, call
  `cicadel_dev_wait_ready` with `min_gen` one higher than the previous
  `ready_generation` and `settle_ms: 350`. Check for timeouts or immediate
  build and startup errors. If `running` is false, start the dev server.
- Exercise the route when ready. Read `cicadel_dev_errors` after each edit
  and request. Use `since_seq` to skip old findings, then correlate request
  IDs with `cicadel_dev_requests` and inspect `cicadel_dev_logs`.
- Use `cicadel_dev_browser_check` with `{"paths":["/"],"viewport":"desktop,mobile"}`
  and inspect each entry in `reports` for `issues`. Use `cicadel_dev_dom_snapshot`
  with a local `path` and optional CSS `selector` for semantics, then
  `cicadel_dev_screenshot` for the
  inline PNG and correlated report. CLI equivalents are `dev check-page`,
  `dev snapshot` and `dev screenshot`. Browser installation is explicit with
  `go tool cicadel dev browser install`. Keep external resources blocked unless needed.
- Use `cicadel_dev_interact` only with authorization to mutate test data and
  `--allow-mutate`. Run at most 20 steps and check the final report. For
  authenticated pages use a disposable account with `as` only when local dev
  auth is enabled. Keep credentials and sensitive captures out of prompts.
  See the browser checks in `docs/ai.md` for login and network limits.
- Fix and repeat. Use `cicadel_dev_restart` only when explicitly authorized
  with `--allow-mutate` on the serving command. Finish with verification.

Use `h := apptest.StartProject(t, project.Build)` with `h.Client` (`Get`, `PostForm`, `SubmitForm`, `PostMultipart`, `SubmitMultipart`, `CSRFToken`), `h.AssertCRUD`, and `apptest.AssertSiteSmoke` for HTTP coverage. The harness defaults to an isolated SQLite file. Set `CICADEL_TEST_DATABASE_URL` for PostgreSQL conformance and PostgreSQL-specific behavior.

For real-browser verification without Node.js, write `pkg/apptest/e2e` tests linked to workflow IDs via `suite.Workflow(e2e.WorkflowMeta{ID: "...", ...})` using `e2e.NewSuite`, `WithRoleContext`, semantic locators (`ByRole`, `ByLabel`, `ByText`, `ByTestID`, `page.Kit()`), automatic runtime health monitoring, and security assertions (`AssertPrivateNoStore`, `AssertAnonymousRedirects`, `AssertTenantIsolated`, `AssertRoleDeniedRoute`). See `docs/workflows-and-e2e.md` (`go tool cicadel docs workflows-and-e2e`).

- Test unauthenticated access (redirect/403), unauthorized/cross-tenant access (403), missing/invalid CSRF rejection, invalid form validation (422), optimistic-locking conflicts (409), persisted database state, and query counts (`postgres.Capture`).
- Keep `agentdocs/workflows/` in sync with source specs, check workflow coverage and RBAC/parity anomalies (or inspect via the read-only `cicadel_workflows` MCP tool), and run fast headless E2E tests (and optional chaptered video recording for UI review):

```sh
go tool cicadel workflows generate
go tool cicadel workflows check --strict --json
go tool cicadel e2e install --check --json
go tool cicadel e2e test --race
go tool cicadel e2e record --json
go tool cicadel e2e gallery --serve
```

- Run the unified verification gate (add `--strict --e2e` when enforcing strict workflow specs and running browser E2E tests in one pass):

```sh
go tool cicadel verify --json
go tool cicadel verify --strict --e2e --json
```

Individual fallback checks:

```sh
go tool cicadel ui check --json
go tool cicadel workflows check --json
go run manage.go makemigrations <app> --check
go run manage.go check --skip-db
go run manage.go check
go test -race ./...
go build ./...
```
