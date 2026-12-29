# Working on Cicadel

Cicadel is a Go web framework offering Django's structure and batteries in Go:
built-in transactional PostgreSQL River jobs and queues, PostgreSQL and
pure-Go SQLite parity, recorded migrations, typed server-rendered components,
secure defaults, and deterministic code generation heavily optimized for
agentic development.

## Repository layout

Root `package cicadel` lives in `application.go`, `apps.go`, and `checks.go`,
with unexported-symbol tests in `cicadel_test.go`. Do not add root directories
or extra root Markdown files; `internal/repocheck` enforces this layout.

The repository has exactly ten root directories:

- `.github/` — CI, module, docs, and release workflows
- `agentdocs/` — agent-authored Markdown documents, framework development
  processes, codebase nuances, plans, and internal playbooks/catalogs (see
  [agentdocs/README.md](agentdocs/README.md) and
  [agentdocs/codebase-nuances.md](agentdocs/codebase-nuances.md))
- `benchmarks/` — performance and codegen benchmark suites
- `cmd/cicadel/` — the `cicadel` CLI entrypoint
- `contrib/` — standalone Go modules sharing `go.work`: `accounts`, `docgen`,
  `formsets`, `migrations`, `querygen`, `s3`, `staticsite`
- `docs/` — public user-facing framework documentation (published via
  `website/` and embedded by `docs/embed.go`) and portable agent skills in
  `docs/skills/`
- `examples/` — sample applications and the independent `component-library`
  module
- `internal/` — private framework implementation (scaffolding, dev server,
  browser audits, MCP server, docs CLI, Tailwind runner, verification, hygiene
  and release checks)
- `pkg/` — public core packages (`admin`, `api`, `apptest`, `cache`,
  `codegen`, `database`, `events`, `fields`, `fixtures`, `flash`, `forms`, `htmx`,
  `inspectdb`, `jobs`, `mail`, `management`, `middleware/*`, `observability`,
  `paginate`, `pgsearch`, `redirects`, `response`, `security`, `settings`,
  `signing`, `sitemap`, `static`, `storage`, `templates`, `timezone`, `ui`,
  `uic`, `urls`, `views`, `workflows`)
- `website/` — Cicadel static documentation site published to `cicadel.dev`

Only `AGENTS.md`, `CHANGELOG.md`, `CLAUDE.md`, `README.md`, and `SECURITY.md`
belong at the repository root as Markdown. Put black-box tests of the root
package in `internal/cicadeltest/`.

## Documentation convention (`agentdocs/` vs. `docs/`)

- **`agentdocs/` is the default home for any Markdown file an agent creates**
  (codebase nuances, internal development processes, contributor gotchas,
  implementation plans, audit notes, and workflow/requirement catalogs such as
  `agentdocs/workflows/{role}.md`). Read
  [agentdocs/codebase-nuances.md](agentdocs/codebase-nuances.md) for detailed
  internal invariants.
- **`docs/` is for public, user-facing framework documentation** (and the
  documentation site in `website/`). Keep `docs/` focused on understanding and
  using Cicadel cleanly without leaking internal repo nuances or agent process
  notes.
- Generated projects (`cicadel startproject`) also adopt this convention by
  scaffolding `agentdocs/README.md` and documenting it in generated `AGENTS.md`
  and `CLAUDE.md`.

## Architecture & conventions

- **Module boundaries:** Core packages live under `github.com/cicadalabsmv/cicadel/pkg/<name>`
  (HTTP middleware under `pkg/middleware/<name>`). First-party installable
  capabilities live under `contrib/<name>` as separate Go modules wired into
  `go.work`. Preserve `cicadel.App`, `Manifest`, and `AppAPIVersion` contracts.
- **Database parity:** Support both PostgreSQL and pure-Go SQLite
  (`modernc.org/sqlite`). Keep PostgreSQL semantics for portable operations,
  reject unsupported features explicitly (such as `pgsearch` and River jobs on
  SQLite), and test matching assertions on both backends. Application tests
  default to isolated SQLite files; set `CICADEL_TEST_DATABASE_URL` for
  PostgreSQL conformance.
- **GORM + recorded migrations:** Use GORM at runtime and recorded, reviewable
  migrations via `contrib/migrations` for schema changes. Never substitute
  `AutoMigrate`. Use transactional DDL except for explicitly supported
  nontransactional SQL operations.
- **UI workflow:** Read [docs/skills/cicadel-components/SKILL.md](docs/skills/cicadel-components/SKILL.md),
  [docs/component-authoring.md](docs/component-authoring.md), and
  [docs/component-ui.md](docs/component-ui.md) before changing components.
  Author typed props and explicit slots in `.templ` (or supported server TSX)
  with Tailwind CSS v4 (`ui/kit`) as the default styling workflow, preserving
  explicit alternative CSS choices. Avoid decorative uppercase eyebrow or
  kicker subtext lines above headings (e.g., `— SECTION LABEL` above an
  `<h1>`/`<h2>`/`<h3>`); let the heading and main content carry the hierarchy
  directly. Run `ui build` and `ui check --json` with
  the matching CLI and commit authored and generated files (`*_templ.go`,
  compiled CSS, islands) together.
- **Security defaults:** Fail closed on authorization and tenant scopes, keep
  CSRF origin/Fetch Metadata and session checks enabled, escape output
  contextually, bound uploads and request bodies, and keep secrets out of
  code, logs, diagnostics, and docs.
- **CLI surface (`cmd/cicadel`):** `startproject`, `startapp` (`--api`,
  `--crud`, `--fullstack`), `startpackage`, `generate <crud|component|page>`,
  `workflows <generate|check|backfill>`, `e2e <install|test|record|gallery>`,
  `ui [new|generate|build|check|list|css]`, `static [build|check|serve]`, `dev`
  (including browser checks and `dev browser install`), `test`, `verify`,
  `docs`, `mcp`, and `secretkey`.

## Deterministic Code Generation & Agentic Development

Cicadel's core codegen principle is **deterministic, non-LLM generation first**,
heavily optimized for agentic development:
projects, installable packages, apps, CRUD surfaces, typed `.templ`/TSX
components, pages, recorded migrations, and smoke/CRUD tests are emitted by Go
AST and template generators with zero LLM calls. Agents spend turns only on
targeted edits to domain logic, authorization/scoping rules, and UI markup —
minimizing tool calls, authored LOC, and compile-fix loops.

### Deterministic generators & scaffolding map

- **`cicadel startproject DIRECTORY MODULE`** (`internal/scaffold/scaffold.go`):
  Creates a project skeleton with `manage.go`, `project/deps.go`
  (`project.Deps`), `project/apps.go` (`InstalledAppsWithDeps` with
  `// CICADEL_APPS` and `// API_RESOURCE_APPS` insertion markers),
  `project/urls.go` (`RootURLsWithDeps`), Tailwind v4
  `project/styles/input.css` + `ui.css.json` (scanning `pkg/ui/kit` by
  default), `agentdocs/README.md`, and starter `AGENTS.md`/`CLAUDE.md` rendered
  from `internal/scaffold/auth/AGENTS.md.txt`.
- **`cicadel startapp NAME [DIRECTORY] [--api | --crud MODEL | --fullstack MODEL]`**
  (`internal/scaffold/crud_app.go`, `internal/scaffold/api_app.go`):
  - Default: bare app skeleton.
  - `--api`: model-backed `/api/v1/` JSON resource wired into
    `project/apps.go` (`// API_RESOURCE_APPS`) and `project/api.go`
    (`// API_RESOURCE_REGISTRATIONS`).
  - `--crud MODEL`: vertical-slice `views.NewResource[T]` app (`models.go`,
    `views.go`, `app.go`, `app_test.go` with `apptest.AssertCRUD`, and an
    initial recorded SQL migration under `migrations/`) wired into
    `// CICADEL_APPS`.
  - `--fullstack MODEL`: same as `--crud`, plus `api.go` wired into OpenAPI.
- **`cicadel startpackage DIRECTORY MODULE NAME`** (`internal/scaffold/package.go`):
  Creates a standalone installable `cicadel.App` module with `Manifest`,
  `settings.NewPackage`, typed `events`, embedded `assets/static`, and
  `apptest` lifecycle tests (no UI engine dependency; components are exported
  explicitly via `App.Components`).
- **`cicadel generate <crud|component|page> <app>:<Name> [flags]`**
  (`cmd/cicadel/generate.go`, `pkg/codegen/`):
  - `crud <app>:<Model>[,<Model>...]`: inspects GORM structs statically from Go
    AST (`pkg/codegen/inspect.go`: `InspectAppModels`, `InspectModel`, `ModelInfo`,
    `FieldInfo`). Emits `views_<snake>.go` (`--views`, default `true`),
    `<snake>_crud_test.go` (`--tests`, default `true`), optional
    `admin_<snake>.go` (`--admin`), and optional `api_<snake>.go` (`--api`).
    Supports `--actions LIST` (comma-separated POST action names),
    `--prefix PATH`, and `--dir DIR` (`--templates=false` is retained for
    compatibility; `views.NewResource` renders `ui/kit` natively).
  - `component <app>:<Name>`: emits a typed `ui.Definition[Props, Slots]`,
    `.templ` (compiled to `*_templ.go` via `uic.Compile`) or `--tsx` (compiled
    to `*_tsx_templ.go` via `uic.CompileTSX`; TSX props accept `string`,
    `bool`/`boolean`, or `float64`/`number`), and render/escaping test. Supports
    `--props SPEC` (`Name:type`), `--slots SPEC` (`PascalCase`),
    `--kind default|card|table|form|modal|page`, `--tsx`, and `--dir DIR`.
    `cicadel ui new` aliases `generate component`.
  - `page <app>:<Name>`: emits a page handler, `ui/kit` shell `.templ` +
    compiled `*_templ.go`, and HTTP test. Supports `--shell app|auth|marketing`,
    `--route PATH`, and `--dir DIR`.
  - **Shared flags & report contract (`pkg/codegen/report.go`):** `--dry-run`
    (preview without writing), `--force` (non-overwrite default: existing files
    are marked `skipped` unless `--force`), and `--json` (emits `GenerateReport`
    with `generator`, `target`, `dry_run`, `files` (`path`/`role`/`action`),
    `next_commands`, `edit_guide` (`file`/`section`/`instruction`), and
    `notes`). All generated `.go` files pass `go/format.Source` and are written
    atomically.
- **`cicadel ui [new|generate|build|check|list|css]`** (`pkg/uic`, `pkg/ui/kit`,
  `internal/tailwind`): `new` aliases `generate component`; `generate` compiles
  `.templ`/`.tsx`; `build` compiles templates and Tailwind CSS; `check [--json]`
  checks template freshness, CSP rules, CSS, and Go compilation; `list [--json]`
  enumerates exported `ui.Definition[Props, Slots]` components across the root
  module and `ui.css.json` packages; `css <install|build|check>` wraps the
  pinned Tailwind v4 binary.

### Declarative runtime & closed-loop tooling

- **`pkg/views` (`views.Resource[T]` in `pkg/views/resource.go`):**
  Fail-closed declarative CRUD requiring `Scope` and `Policy` or `Authorize`
  (plus `CSRFToken` for default UI rendering when `DB != nil`; nil-DB resources
  build routes/schemas for offline introspection and return HTTP `503` if
  served). Customization tiers:
  - Tier 0: default `ui/kit` list/detail/form/delete rendering and actions.
  - Tier 1: slot hooks (`ListItem`, `Card`, `DetailExtra`).
  - Tier 2: view overrides (`RenderList`, `RenderDetail`, `RenderForm`,
    `RenderDelete` receiving `ListContext`, `DetailContext`, `FormContext`,
    and `ActionState`).
  - Tier 3: compose custom `urls.Path` handlers alongside resource routes.
- **`pkg/apptest` & `pkg/apptest/e2e`:** `StartProject` (`project.go`, uses
  `t.Setenv` — do not combine with `t.Parallel()`), `AssertCRUD` (`crud.go`),
  `AssertSiteSmoke` / `AssertSiteSmokeWithOptions` (`smoke.go`), plus the
  pure-Go CDP browser E2E engine (`e2e.NewSuite`, `WithRoleContext`,
  `LoginAs`, strict semantic locators + `UIKit`, automatic `HealthMonitor`,
  security assertions, and `pkg/apptest/e2e/video` per-role chaptered MP4
  compositor and static gallery via `cicadel e2e <install|test|record|gallery>`).
- **Workflow specs & role catalogs (`pkg/workflows`, `cmd/cicadel/workflows.go`):**
  AST scanner and deterministic generator for `// cicadel:workflow` and
  multi-view `// cicadel:workflow-part` doc comments plus typed
  `urls.WithWorkflow` / `urls.WithWorkflowPart` / `urls.InternalRoute` /
  `views.ResourceConfig[T].Workflow` / `views.Action[T].Workflow` metadata.
  `cicadel workflows generate` writes `agentdocs/workflows/{role}.md` and
  `README.md`; `cicadel workflows check [--strict] [--json]` enforces ID/story
  contracts, part target validity, bidirectional E2E links, pre-E2E RBAC/parity
  checks, and catalog freshness; `cicadel workflows backfill [--module MOD] [--limit N] [--json]`
  provides read-only deterministic backfill guidance for upgrading existing
  repositories. See [docs/workflows-and-e2e.md](docs/workflows-and-e2e.md).
- **Introspection & offline docs:** `manage.go describe --json` (secret-redacted
  `ProjectManifest`: apps, routes with `workflow` metadata, models, migrations,
  API summary, settings keys, commands), `manage.go routes --json` (`--app`,
  `--skip-db`), `manage.go apps --json` (`pkg/management/introspect.go`),
  `cicadel ui list --json` (`pkg/uic/list.go`), and
  `cicadel docs [--list | --search QUERY | TOPIC] [--json]` (`internal/docscli`,
  resolving checkout, Go module cache, or embedded docs/skills).
- **Closed-loop verification (`internal/verify/verify.go`):**
  `cicadel verify [--json] [--fast] [--check-only] [--deploy] [--skip-db] [--strict] [--e2e] [--test PKG]`
  runs `ui_build`, `ui_check`, `workflow_specs` (strict via `--strict` or
  `CICADEL_WORKFLOW_STRICT=1`), `compile_vet`, `migrations_check`,
  `system_checks`, `tests`, and optional `e2e_tests` (`--e2e`,
  `CICADEL_E2E_VIDEO=0`), emitting a secret-scrubbed `Report` (`ok`,
  `stages`, `diagnostics` with `fix_hint` and `command`).
- **Dev server & browser audits (`internal/devserver`, `internal/devbrowser`):**
  `cicadel dev [status|errors|logs|requests|screenshot|snapshot|check-page|interact|browser install]`
  provides correlated build/startup/runtime/browser diagnostics, accessibility
  summaries, CSRF/form checks, and multi-viewport audits (`desktop`, `tablet`,
  `mobile`, or `WxH`).
- **MCP server (`internal/mcp`):** `cicadel mcp [--dir DIRECTORY] [--allow-mutate]`
  is a local JSON-RPC 2.0 server that is **read-only by default**:
  `cicadel_describe`, `cicadel_routes`, `cicadel_models`, `cicadel_check`,
  `cicadel_ui_list`, `cicadel_docs`, `cicadel_verify` (forced
  `check_only=true`), `cicadel_generate` (forced `dry_run=true`),
  `cicadel_workflows` (read-only workflow gate + optional `videos/manifest.json`
  summary), and
  `cicadel_dev_{status,wait_ready,errors,logs,requests,screenshot,dom_snapshot,browser_check}`.
  `--allow-mutate` enables file writes in `cicadel_verify`/`cicadel_generate`,
  `cicadel_dev_restart`, and `cicadel_dev_interact`.
- **Codegen benchmark suite (`benchmarks/codegen/`):** PostgreSQL-backed suite
  (`package codegenbench`) comparing manual `views.*` handlers and `.templ` files
  against `views.Resource[T]`, `pkg/ui/kit`, and `pkg/codegen` across B1 (Blog),
  B2 (Multi-Tenant SaaS), and B3 (Catalog Portal) for authored LOC, file
  touchpoints, SQL query counts (zero N+1), and security invariants. See
  [benchmarks/codegen/README.md](benchmarks/codegen/README.md).

### Contributor invariants for codegen & generators

- Keep `internal/scaffold/auth/AGENTS.md.txt` in sync with `project.Deps`
  fields, `project/apps.go`/`project/urls.go`/`project/api.go` entrypoint
  signatures, and Tailwind v4 `@theme` tokens in `project/styles/input.css`
  (`internal/scaffold/agent_docs_test.go` enforces sync and the 75–145 line
  limit).
- Keep generated Go code `gofmt`-clean, use accurate module imports
  (`github.com/cicadalabsmv/cicadel/pkg/...`), preserve non-overwrite defaults
  (`--dry-run` / `--force`), and emit fail-closed `Scope` + `Authorize`/policy
  stubs.
- Keep `cmd/cicadel/generate.go` flags in sync with `pkg/codegen` option structs,
  and cover changes with `pkg/codegen` and `internal/scaffold` tests.

## Verification

Run repository hygiene first, then the applicable checks from
`.github/workflows/ci.yml` and `.github/workflows/docs.yml`:

```sh
# Hygiene (paths, root layout, middleware imports, Markdown placement)
go test ./internal/repocheck

# Pure-Go SQLite parity (no database server required)
CGO_ENABLED=0 go test ./pkg/database ./pkg/apptest -run 'SQLite|Parity|MigratedDB'
go test -race ./pkg/fixtures ./contrib/formsets ./contrib/migrations -run 'SQLite|Parity'
go test -race ./contrib/accounts/accountstest
go test ./internal/scaffold -run 'Test((CRUD|Fullstack)AppGeneratedProject|GeneratedAPIResourceConsumer|StartProjectWithGeneratedProject)$' -timeout 10m

# UI & standalone component library
go run ./cmd/cicadel ui css install
go run ./cmd/cicadel ui check --json
(cd examples/component-library && go run github.com/cicadalabsmv/cicadel/cmd/cicadel ui check --json && go test -race ./... && go vet ./...)

# Full suite with PostgreSQL integration (CICADEL_TEST_DATABASE_URL required)
go run ./cmd/cicadel test --strict --require-integration --report test-results.json -- -race -timeout=10m ./...
go vet ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
go build ./...

# Nested modules (example shown for contrib/migrations; run affected modules)
(cd contrib/migrations && go test -race ./... && go vet ./... && go run golang.org/x/vuln/cmd/govulncheck@latest ./...)

# Fuzz targets
go test ./pkg/uic -run '^$' -fuzz FuzzCompile -fuzztime 5s
go test ./pkg/ui -run '^$' -fuzz FuzzTextBoundary -fuzztime 5s
go test ./pkg/ui -run '^$' -fuzz FuzzAttributes -fuzztime 5s
go test ./pkg/forms -run '^$' -fuzz FuzzTypedBinding -fuzztime 5s
go test ./pkg/urls -run '^$' -fuzz FuzzReverse -fuzztime 5s
go test ./pkg/settings -run '^$' -fuzz FuzzSettings -fuzztime 5s
go test ./pkg/settings -run '^$' -fuzz FuzzStaticURL -fuzztime 5s
go test ./pkg/settings -run '^$' -fuzz FuzzPackageSettings -fuzztime 5s
go test ./pkg/apptest -run '^$' -fuzz FuzzClientPath -fuzztime 5s
go test ./pkg/signing -run '^$' -fuzz FuzzVerify -fuzztime 5s

# Documentation website (when docs/ or website/ changes)
python3 website/scripts/test-examples.py
(cd website && npm run build && npm run check && python3 scripts/check-urls.py && python3 scripts/test-versions.py && node --check static/app.js && node scripts/test-search.cjs && npx wrangler deploy --dry-run)
```

## Hygiene & delivery

- Use repository-relative paths, environment variables, and portable defaults.
  Never commit local paths, usernames, credentials, or tokens.
- Keep `CLAUDE.md` as the `@AGENTS.md` pointer.
- In a shared checkout, inspect the working tree and preserve unrelated edits.
  Stage only files belonging to the current task.
- Keep changes focused, ship with matching documentation and tests, review the
  final diff, and never bypass a failing check.
