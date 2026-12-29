<div align="center">

<img src="website/static/favicon.svg" alt="Cicadel logo" width="80" height="80" />

# Cicadel

**Django's batteries. Go's speed and hosting economics.**

Cicadel is a full-stack Go web framework built for modern product teams and AI-assisted delivery: Django's app layout, typed `.templ`/TSX components, recorded SQL migrations, auth by default, zero-broker PostgreSQL River queues, static site generation, and a built-in pure-Go browser E2E engine that records chaptered review and showcase videos across desktop and mobile. Everything compiles to a single binary.

[![CI](https://img.shields.io/github/actions/workflow/status/cicadalabsmv/cicadel/ci.yml?branch=main&label=CI)](.github/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/cicadalabsmv/cicadel?label=release&color=16a34a)](https://github.com/cicadalabsmv/cicadel/releases)
[![Go Version](https://img.shields.io/badge/Go-1.26.12%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Go Reference](https://pkg.go.dev/badge/github.com/cicadalabsmv/cicadel.svg)](https://pkg.go.dev/github.com/cicadalabsmv/cicadel)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

[Docs](https://cicadel.dev/en/dev/) · [Tutorial](docs/tutorial.md) · [Workflows & Video E2E](docs/workflows-and-e2e.md) · [Benchmarks](docs/benchmarks.md) · [Design Guide](docs/design.md) · [API Reference](docs/api.md) · [Releases](docs/releases.md)

</div>

---

## What you get

- **Video-first agentic delivery.** Annotate routes with `// cicadel:workflow` specs, enforce RBAC parity and role catalogs with `cicadel workflows check --strict`, and record per-role chaptered MP4 review reels across desktop (`macos`) and mobile (`iphone`, `pixel`) viewports with `cicadel e2e record`—complete with smooth cursor choreography, click ripples, progressive typing, native `<select>` rendering, and runtime health/security checks. Re-run the exact same tests with `--profile showcase` to export branded launch videos ([Workflows & Browser E2E](docs/workflows-and-e2e.md)).
- **Django's batteries with Go's hosting economics.** Modular apps, GORM + reviewable SQL migrations, authentication enabled by default (`LoginRequiredMiddleware` with `urls.LoginNotRequired` opt-outs), built-in admin, forms, typed JSON APIs, and static site generation (`contrib/staticsite`)—compiled into one small, fast binary.
- **Zero-broker PostgreSQL background jobs.** Built-in River queues live inside PostgreSQL alongside your tables, so data writes and job enqueues commit or roll back atomically without running Redis or Celery.
- **Component-based, reactive UI.** Build interfaces from compile-checked `.templ` or server TSX components using Tailwind CSS v4 (`pkg/ui/kit`), htmx, Server-Sent Events, and opt-in React islands. Every new project includes a starter `DESIGN.md`.
- **Compiled Go speed.** On our 1-vCPU PostgreSQL JSON API benchmark, Cicadel reached `8,547 req/s` with default settings (6.1×) and `11,218 req/s` tuned (8.0×), compared to `1,396 req/s` for vanilla Django ([Benchmarks](docs/benchmarks.md)).
- **SQLite for development, PostgreSQL for production.** Running `go test ./...` uses isolated pure-Go SQLite files automatically with no database setup required. PostgreSQL 14+ is supported for production (`pgsearch` and River jobs require PostgreSQL).

The current release is **v0.1.2**, which follows our [stability guarantee](docs/releases.md#stability-guarantee).

## Quick start

Cicadel requires **Go 1.26.12+**.

```sh
go run github.com/cicadalabsmv/cicadel/cmd/cicadel@v0.1.2 startproject myapp example.com/myapp
cd myapp && go mod tidy && cp .env.example .env
go tool cicadel secretkey            # add to .env along with DATABASE_URL (SQLite or PostgreSQL)
go run manage.go migrate
CICADEL_USER_PASSWORD="choose-a-strong-passphrase" go run manage.go createsuperuser you@example.com
CICADEL_DEBUG=true CICADEL_SECURE_COOKIES=false go run manage.go runserver
```

You can scaffold a full feature with models, migrations, views, admin, JSON API, and tests in one command:

```sh
go tool cicadel startapp invoices --fullstack Invoice
go run manage.go makemigrations invoices --name initial && go run manage.go migrate
go test -race ./...
```

<div align="center">
  <img src="docs/diagrams/request-lifecycle.svg" alt="Cicadel request lifecycle" width="720" />
</div>

## Performance

These results come from a 1-vCPU PostgreSQL 18.4 JSON API benchmark. See the [full 7-framework comparison and methodology](docs/benchmarks.md) for details.

| Framework | Pagination | Peak 10s RPS | Pre-Knee p50 / p99 | vs. Django |
| :--- | :---: | ---: | ---: | ---: |
| **Cicadel** (Go, tuned) | Cursor | **14,134** | 0.17 / 6.88 ms | **10.1×** |
| **Cicadel** (Go, tuned) | Offset | **11,218** | 0.69 / 70.77 ms | **8.0×** |
| **Cicadel** (Go, default) | Offset | **8,547** | 0.57 / 98.95 ms | **6.1×** |
| **Django 6.1.3** (Python) | Offset | 1,396 | 4.31 / 104.04 ms | 1.0× |

## Documentation

- **Start here:** [cicadel.dev](https://cicadel.dev/en/dev/) · [Tutorial](docs/tutorial.md) · [Codegen Cookbook](docs/codegen-cookbook.md) · [Design Guide](docs/design.md)
- **Guides:** [Migrations](docs/migrations.md) · [Components](docs/component-authoring.md) · [Authentication](docs/authentication.md) · [Testing](docs/testing.md) · [Workflows & E2E](docs/workflows-and-e2e.md) · [Static Sites](docs/static-sites.md) · [Architecture](docs/architecture.md) · [AI Tools](docs/ai.md)
- **Project:** [Releases](docs/releases.md) · [Changelog](CHANGELOG.md) · [Contributing](docs/contributing.md) · [Security](SECURITY.md) · [MIT License](LICENSE)
