# Codegen Benchmark Suite

Package `codegenbench` in `benchmarks/codegen/` provides a reproducible, PostgreSQL-backed benchmark suite comparing manual `views.*` handlers, `pkg/forms/model`, and hand-authored `.templ` templates against `views.Resource[T]`, `pkg/ui/kit`, and `pkg/codegen` code generation across three canonical full-stack applications.

## Benchmark Applications

1. **B1 — Editorial / Blog Site (`b1_blog_test.go`, `b1_manual.go`, `b1_manual.templ`, `b1_resource.go`)**
   - Models: `BlogCategory` and `BlogPost` (`CategoryID`, `AuthorID`, `Title`, `Slug`, `Body`, `Published`, `Version`).
   - Exercises: `views.PolicyPublicReadAuthWrite`, author-only mutations, search (`?q=`), category/published filtering, sorting (`?o=`), pagination, flash messages, branded `ui/kit` `AppShell`, `apptest.AssertCRUD`, `apptest.AssertSiteSmokeWithOptions`, and `observability.QueryStats` batch-loaded related labels (zero N+1 across 15 posts / 5 categories).
2. **B2 — Multi-Tenant SaaS Tracker (`b2_saas_test.go`, `b2_manual.go`, `b2_manual.templ`, `b2_resource.go`)**
   - Models: `SaasWorkspace`, `SaasProject`, and `SaasTask`.
   - Exercises: strict `views.TenantScope[T]` + `views.PolicyOwner[T]` + editor role check, custom `Complete` member action (`POST` + CSRF + `database.Atomic` + `FOR UPDATE`), optimistic locking (`Version` -> `409 Conflict`), htmx partial swaps (`HX-Request` / `HX-Redirect`), cross-tenant isolation (`404` on other tenant rows, `422` on cross-tenant foreign keys), `apptest.AssertCRUD`, `apptest.AssertSiteSmokeWithOptions`, and `observability.QueryStats` (zero N+1 across 15 tasks / 5 projects).
3. **B3 — Catalog & Generator Portal (`b3_catalog_test.go`, `b3_manual.go`, `b3_manual.templ`)**
   - Model: `Product` (`Name`, `SKU`, `PriceCents`, `Description`, `Published`, `Version`).
   - Exercises: `codegen.InspectModel`, `codegen.GenerateCRUD` (`Admin`, `API`, `Tests`, `Actions: ["publish"]`), `codegen.GenerateComponent` (`ProductCard`), `codegen.GeneratePage` (`CatalogPortal`), `GenerateReport` JSON/text validation, `DryRun` and non-overwrite defaults, deterministic byte-for-byte output, `uic.Compile`, `gofmt`, fail-closed `Scope`/`Authorize`, and end-to-end PostgreSQL execution (`makemigrations`, `migrate`, `go test -race`).

## How to Run

Start PostgreSQL and set `CICADEL_TEST_DATABASE_URL`, then run the suite with `-race`:

```bash
CICADEL_TEST_DATABASE_URL="postgres://localhost:5432/postgres?sslmode=disable" \
  go test -v -race -count=1 ./benchmarks/codegen/...
```

To run only the quantitative measurement harness:

```bash
CICADEL_TEST_DATABASE_URL="postgres://localhost:5432/postgres?sslmode=disable" \
  go test -v -race -count=1 -run TestCodegenBenchmarkMetrics ./benchmarks/codegen/...
```

## Measured Results

Measurements recorded by `TestCodegenBenchmarkMetrics` on PostgreSQL (`-race`, `-count=1`). Authored LOC excludes generated `*_templ.go`, `*_test.go`, and SQL migrations.

| Benchmark App | Resources | Manual LOC (per res) | Resource/Codegen LOC (per res) | LOC Reduction | File Touchpoints (Manual -> Resource) | Routes (Manual / Resource) | SQL Queries List / Detail (Manual vs Resource) | Security Invariants |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **B1 — Editorial / Blog** | 2 | 622 (311/res) | 100 (50/res) | **-83.9%** | 2 -> 1 (`0` `.templ`) | 16 / 16 | `3 / 2` vs `4 / 2` | 6/6 (100%) |
| **B2 — Multi-Tenant SaaS** | 2 | 664 (332/res) | 148 (74/res) | **-77.7%** | 2 -> 1 (`0` `.templ`) | 17 / 17 | `3 / 2` vs `4 / 2` | 6/6 (100%) |
| **B3 — Catalog Portal (`codegen`)** | 1 | 348 (348/res) | 79 (79/res)\* | **-77.3%** | 2 -> 2 hand-authored | 9 / 9 | `2 / 1` vs `4 / 3`\*\* | 1/1 (100%) |

\* For B3 codegen, hand-authored code is `models.go` + `app.go` wiring (79 lines); `codegen.GenerateCRUD` deterministically emits 496 lines (470 non-blank) of editable Go + `.templ` views plus `pages_product_templ.go` and `product_crud_test.go`.  
\*\* B3 codegen runs inside a full `contrib/accounts` session stack (`browser.Middleware` loads the authenticated user and permissions alongside the `COUNT` + `SELECT` list queries).

Across all 3 apps, `TestCodegenBenchmarkMetrics` verified **13/13 (100.0%)** security and quality invariants (CSRF rejection, unauthenticated write rejection, role/author/owner authorization, cross-tenant isolation, `409 Conflict` optimistic locking, zero N+1 SQL queries on 10-row paginated lists across 5 related parent records, and `apptest.AssertSiteSmokeWithOptions`).
