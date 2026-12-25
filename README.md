# Cicadel

**Django’s structure and batteries — compiled to Go.**

A full-stack Go web framework with Django’s project/app layout, recorded SQL
migrations, forms, auth, `/admin/`, and JSON/OpenAPI APIs — delivering **6.1×**
default and **8.0×** tuned 1-vCPU JSON API throughput over vanilla Django,
built-in transactional PostgreSQL background jobs (River), and reactive
server-rendered UI (`.templ`, server TSX, Tailwind CSS v4, htmx, SSE, and
opt-in `"use client"` React islands).

[Documentation](https://cicadel.dev/en/dev/) · [Get started](docs/tutorial.md) · [Benchmarks](docs/benchmarks.md) · [API reference](docs/api.md) · [Releases](docs/releases.md) · [MIT license](LICENSE)

---

## Why Cicadel

Web applications move faster when projects, apps, settings, routing, migrations,
auth, admin, background jobs, and APIs follow one coherent convention. Cicadel
brings that convention to compiled Go:

- **Django’s structure brought to compiled Go** — Familiar projects, apps,
  models, recorded SQL migrations, routing, forms, sessions, auth, `/admin/`,
  and JSON/OpenAPI APIs, backed by Go’s static types and single-binary deploys.
- **Significantly faster than vanilla Django** — **6.1×** throughput at
  out-of-the-box defaults (`8,547 req/s`) and **8.0×** tuned (`11,218 req/s`)
  compared to vanilla Django 6.1.3 (`1,396 req/s`) on a 1-vCPU PostgreSQL JSON
  API benchmark ([Benchmarks](docs/benchmarks.md)).
- **Built-in transactional background tasks & queues on day one** — River
  queues run directly on PostgreSQL, so background jobs commit or roll back
  atomically with your database writes — no separate broker required.
- **Reactive server-rendered UI built in** — Typed `.templ` and server TSX
  components, the Tailwind CSS v4 `pkg/ui/kit` library, first-party **htmx**
  fragment swaps, **Server-Sent Events (SSE)** live streams, and opt-in
  **`"use client"`** React islands.
- **Focused scope** — PostgreSQL and pure-Go SQLite for general web and
  application development, rather than dozens of database engines or
  specialized extensions like GeoDjango.

The current release is **v0.1.0**, the initial public release of Cicadel,
following the [stability guarantee](docs/releases.md#stability-guarantee).

## Quick start

Cicadel requires **Go 1.26.12+**. Pure-Go SQLite works out of the box for local
development and isolated application tests; PostgreSQL 14+ (tested on
PostgreSQL 18) is supported for production and full feature parity.

```sh
go run github.com/cicadalabsmv/cicadel/cmd/cicadel@v0.1.0 startproject myapp example.com/myapp
cd myapp
go mod tidy
cp .env.example .env
go tool cicadel secretkey
```

Set `DATABASE_URL` (PostgreSQL or SQLite) and `CICADEL_SECRET_KEY` in `.env`,
then migrate and boot:

```sh
go run manage.go migrate
go run manage.go runserver
```

Run `go test ./...` or `go tool cicadel test` without a database server to test
against isolated SQLite files. Set `CICADEL_TEST_DATABASE_URL` to a dedicated
PostgreSQL server to run the same suite there.

Open `http://127.0.0.1:8000` (and `/admin/` after
`go run manage.go createsuperuser`). Follow the [tutorial](docs/tutorial.md)
for the full walkthrough. Optional editor/assistant references live in
[`docs/ai.md`](docs/ai.md) and
[`llms.txt`](https://cicadel.dev/en/dev/llms.txt).

## What’s in the box

- **PostgreSQL & SQLite models with recorded migrations** — GORM runtime with
  multiple database routing, composite keys, custom fields, full-text search &
  JSONB scopes (PostgreSQL), typed query generation (`contrib/querygen`), and
  reviewable, deterministic SQL migrations (`contrib/migrations`, no startup
  `AutoMigrate`). ([Migrations](docs/migrations.md) · [Queries](docs/queries.md))
- **Typed `.templ`, server TSX, Tailwind v4, htmx, SSE & React islands** —
  Composable components with typed props and named slots, the Tailwind v4
  `pkg/ui/kit` library, first-party htmx fragment swaps, Server-Sent Events
  (SSE) live streams, opt-in `"use client"` React islands, and a pinned
  standalone Tailwind CSS v4 toolchain with zero Node runtime for server-only
  builds. ([Components](docs/component-authoring.md) · [Tailwind](docs/tailwind.md) · [htmx](docs/htmx.md))
- **Forms, formsets & uploads** — Typed forms and model forms (`pkg/forms`)
  with validation, stale-edit checks, atomic inline formsets
  (`contrib/formsets`), bounded uploads, and safe image validation.
  ([Forms](docs/forms-completion.md) · [Model forms](docs/model-forms.md))
- **Accounts & security** — `contrib/accounts` provides Argon2id passwords,
  verified registration and recovery, Google/OIDC sign-in, server-side sessions,
  groups, RBAC permissions, object policies, and audited impersonation.
  `pkg/security`, `pkg/signing`, and `pkg/middleware/*` provide CSRF
  origin/Fetch Metadata defense, HSTS/CSP, rate limiting, and rotating signed
  tokens. ([Authentication](docs/authentication.md))
- **First-party admin site** — `pkg/admin` serves `/admin/` with staff policies,
  Users & Groups, transactional change logs and history, search, filters, bulk
  actions, inlines, and autocomplete. ([Admin](docs/extensions.md#admin))
- **Typed JSON API & OpenAPI 3.1** — `pkg/api` offers distinct input/output
  projections, versioned resources, page and signed cursor pagination, scoped
  API tokens, throttling, CORS, and deterministic OpenAPI 3.1 generation.
  ([JSON API](docs/api-framework.md))
- **Production batteries** — Memory and Redis caches with HTTP/fragment caching
  (`pkg/cache`), transactional River background jobs and periodic schedules
  (`pkg/jobs`, PostgreSQL — committed or rolled back atomically with database
  writes), local and S3-compatible storage (`pkg/storage`, `contrib/s3`),
  document generation (`contrib/docgen`), verified-TLS SMTP email (`pkg/mail`),
  structured logging and query diagnostics (`pkg/observability`), sitemaps,
  managed redirects, SSE, and hashed/precompressed static files.
  ([Cache](docs/cache.md) · [Jobs & storage](docs/extensions.md#jobs) · [Email](docs/email.md) · [Logging](docs/logging.md))
- **Real-stack application testing** — `pkg/apptest` runs ordinary `go test`
  suites against isolated SQLite files by default (or PostgreSQL via
  `CICADEL_TEST_DATABASE_URL`) with cookie/multipart/JSON clients, live
  HTTP/TLS servers, `AssertCRUD`, `AssertSiteSmoke`, and query budgets.
  ([Testing](docs/testing.md))
- **CLI & scaffolding** — `cmd/cicadel` includes `startproject`, `startapp`
  (`--api`, `--crud`, `--fullstack`), `startpackage`, `generate`, `ui`, `dev`
  (with browser checks and snapshots), `test`, `verify`, offline `docs`, and a
  local stdio `mcp` server. ([Docs](docs/ai.md))
- **Installable Go-module apps** — First-party capabilities and third-party
  extensions share the same `cicadel.App` contract (`startpackage`), with
  manifests, typed per-package settings, migrations, static assets, and typed
  events. ([Installable apps](docs/installable-apps.md))

## Repository layout

Core packages live under `pkg/` (including `pkg/middleware/*`). Standalone
first-party modules live under `contrib/`: `accounts`, `docgen`, `formsets`,
`migrations`, `querygen`, and `s3`. Portable agent skills live in
`docs/skills/`.

## Documentation & links

- **Docs site:** [cicadel.dev](https://cicadel.dev/en/dev/)
- **Start building:** [Get started](docs/tutorial.md) · [Benchmarks](docs/benchmarks.md) · [API reference](docs/api.md) · [Architecture](docs/architecture.md) · [AI guide](docs/ai.md)
- **Releases:** [Releases & stability](docs/releases.md) · [Changelog](CHANGELOG.md)
- **Contributing:** [Contributing](docs/contributing.md) · [Security](SECURITY.md)
- **Scope:** PostgreSQL and pure-Go SQLite share the portable application APIs.
  PostgreSQL-specific features (`pgsearch`, River jobs, and `inspectdb`) require
  PostgreSQL.
