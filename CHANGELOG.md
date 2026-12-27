# Changelog

All notable changes to Cicadel are documented in this file.

Releases follow [semantic versioning](https://semver.org/) and the
[stability guarantee](docs/releases.md#stability-guarantee).

## v0.1.2 — 2026-12-28

- **Documentation cleanup:** Removed internal pre-release planning and implementation reports under `docs/internals/` and updated repository and website version-test fixtures accordingly.
- **Scrubbed stale pre-release references:** Removed obsolete internal tracker IDs, acceptance checklists, and pre-public version numbers from guides, contrib READMEs, and benchmark documentation.

## v0.1.1 — 2026-12-27

- **Authentication by default (#115):** Added `(*accounts.Browser).LoginRequiredMiddleware`, `urls.LoginNotRequired` / `urls.LoginNotRequiredRoutes`, `(*urls.Router).Match`, and `login_not_required` in `manage.go routes` / `describe --json`; enabled `LoginRequiredMiddleware` by default in `cicadel startproject` with one-line disable support, explicit opt-outs on anonymous `contrib/accounts` endpoints, idempotent `Browser.Middleware`, and preserved `pkg/api` / static asset / 404 behavior.
- **Built-in UI design guidelines:** Added proactive, component-first `DESIGN.md` scaffolded into every new project by `cicadel startproject`, embedded offline at `docs/design.md` (`cicadel docs design`), and referenced across starter `AGENTS.md`, `README.md`, and agent skills.
- **Documentation & website:** Refreshed `README.md` for the public release and redesigned the `cicadel.dev` landing page following `docs/design.md`.

## v0.1.0 — 2026-12-26

Initial public release of Cicadel: a Go web framework with Django-familiar
structure, PostgreSQL and pure-Go SQLite support, recorded migrations, typed
server-rendered UI, and first-party batteries packaged as clean Go modules.

### Core framework (`github.com/cicadalabsmv/cicadel`)

- **Application composition (`cicadel`, `pkg/settings`, `pkg/management`, `pkg/events`):**
  Explicit `cicadel.App` registration with dependency ordering, versioned
  manifests (`AppAPIVersion = 1`), typed settings with `.env` loading and
  per-package settings (`settings.NewPackage`), management commands, read-only
  and deployment system checks, lifecycle hooks, and typed events.
- **Routing, views & responses (`pkg/urls`, `pkg/views`, `pkg/response`, `pkg/htmx`, `pkg/paginate`, `pkg/flash`, `pkg/timezone`, `pkg/sitemap`, `pkg/redirects`):**
  `net/http.ServeMux` routing with named reversal, typed converters, and
  multi-segment paths; declarative generic CRUD resources (`views.NewResource[T]`)
  and reusable policies/scopes; RFC 9110 content negotiation, conditional
  responses, signed cookies, streaming, downloads, and Server-Sent Events;
  bundled htmx 4 helpers; pagination, flash messages, explicit IANA time zones,
  XML sitemaps, and database-managed redirects.
- **HTTP middleware & security (`pkg/security`, `pkg/signing`, `pkg/middleware/*`):**
  Server-side sessions, CSRF protection with `Origin` and `Sec-Fetch-Site`
  validation, HSTS/CSP/security headers, rotating signed tokens, and
  `http.ResponseController`-preserving middleware packages: `bodylimit`,
  `canonical`, `compress`, `cors`, `errorpages`, `ratelimit`, and `timeouts`.
- **Database, queries & fixtures (`pkg/database`, `pkg/fields`, `pkg/fixtures`, `pkg/inspectdb`, `pkg/pgsearch`):**
  GORM runtime supporting both PostgreSQL and pure-Go SQLite
  (`modernc.org/sqlite`), multiple database routing, structured error
  classification, `Atomic`/`AtomicRetry` with post-commit hooks, custom field
  types (`Decimal`, `JSON[T]`, `UUID`, arrays), safe SQL identifier quoting,
  natural-key secret-safe fixtures, database shell and legacy PostgreSQL schema
  introspection, and PostgreSQL full-text search & JSONB scopes.
- **Forms & uploads (`pkg/forms`, `pkg/forms/model`, `pkg/forms/upload`, `pkg/forms/image`):**
  Typed form binding and validation, model forms with optimistic-locking
  version checks, bounded multipart uploads with compensating storage cleanup,
  and pixel-bomb-safe image validation.
- **Typed UI & styling (`pkg/ui`, `pkg/ui/layout`, `pkg/ui/form`, `pkg/ui/kit`, `pkg/uic`):**
  Compiled `.templ` components with typed props and explicit slots, registry
  overrides, deferred/streamed fragment responses, safe escape hatches for
  inline SVG/icons/computed styles/scripts/data islands/embeds, server TSX
  compilation, the Tailwind CSS v4 `ui/kit` component library and application
  shells, and checksum-verified standalone Tailwind CSS v4 tooling.
- **Admin & typed JSON API (`pkg/admin`, `pkg/api`):**
  Staff-scoped `/admin/` site with search, filters, ordering, bulk actions,
  inlines, autocomplete, and transactional change logs; typed JSON API
  registry with distinct input/output projections, resource bridging, scoped
  API tokens, throttling, CORS, and deterministic OpenAPI 3.1 generation.
- **Operations & runtime batteries (`pkg/cache`, `pkg/jobs`, `pkg/mail`, `pkg/observability`, `pkg/static`, `pkg/storage`):**
  Memory and Redis caches with HTTP/fragment caching, River background jobs and
  periodic schedules (PostgreSQL), verified-TLS SMTP email, structured logging
  and per-request query diagnostics, hashed/precompressed static files, and
  local object storage.
- **Testing & code generation (`pkg/apptest`, `pkg/apptest/postgres`, `pkg/codegen`):**
  Real-stack `go test` harnesses defaulting to isolated SQLite files (with
  PostgreSQL conformance via `CICADEL_TEST_DATABASE_URL`), cookie/multipart/JSON
  clients, live HTTP/TLS servers, `AssertCRUD`, `AssertSiteSmoke`, test mail and
  cache backends, query capture, and deterministic CRUD/component/page
  generators.

### First-party `contrib/` modules

- **`contrib/accounts`:** Argon2id password hashing, verified registration and
  recovery, Google/OIDC sign-in, server-side browser sessions, groups, RBAC
  permissions, object policies, scoped API tokens, audited impersonation,
  admin integration, typed `accountui`, and `accountstest` helpers.
- **`contrib/migrations`:** Recorded, reviewable SQL migrations for PostgreSQL
  and pure-Go SQLite with dependency graphs, historical state, data migrations,
  cross-app foreign keys, branch merges, squashing, retirement, and checksum
  verification (no startup `AutoMigrate`).
- **`contrib/formsets`:** Atomic inline and standalone formset collections
  with per-row revision checks and admin inline adapters.
- **`contrib/querygen`:** Typed query generation from registered GORM models.
- **`contrib/docgen`:** DOCX, XLSX, and PDF document generation (`docx`,
  `xlsx`, `pdf` subpackages).
- **`contrib/s3`:** S3-compatible object storage backend with SHA-256 checksum
  uploads and presigned PUT URLs.

### CLI & agent tooling (`cmd/cicadel`)

- Project and package scaffolding: `startproject`, `startapp` (`--api`, `--crud`,
  `--fullstack`), `startpackage`, and `secretkey`.
- Code generation: `generate <crud|component|page>` with `--dry-run` and JSON
  reporting.
- UI toolchain: `ui [new|generate|build|check|list|css]`.
- Development & verification: `dev` (live rebuild/restart proxy, status, logs,
  requests, browser audits, snapshots, screenshots, and interactions), `test`
  (SQLite default with `--require-integration` for PostgreSQL), and `verify`.
- Offline docs & MCP: `docs` (embedded guides and skills under `docs/skills/`)
  and `mcp` (read-only by default stdio JSON-RPC server with optional
  `--allow-mutate`).
