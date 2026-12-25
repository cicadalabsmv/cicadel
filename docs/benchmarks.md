# Benchmarks

This page publishes Cicadel's reproducible benchmarks across two dimensions:
1-vCPU JSON API throughput and authored Go boilerplate reduction. Every table
reports the measured workload, configuration, and known caveats so you can
evaluate the numbers honestly.

## Speed benchmark (1-vCPU JSON API) {#speed-benchmark}

On the same 1-vCPU PostgreSQL 18.4 JSON API benchmark, Cicadel delivers
**8.0×** the throughput of vanilla Django 6.1.3 when tuned (**11,218 req/s**
vs **1,396 req/s**) and **6.1×** at out-of-the-box defaults (**8,547 req/s** vs
**1,396 req/s**).

Seven frameworks ran sequentially on the same Apple M4 host against local
PostgreSQL 18.4 (`10` authors, `200` chirps). Grafana `k6` generated an 80%
paginated list / 20% single-chirp detail workload with `maxRedirects: 0`,
access logging disabled, and every server pinned to 1 vCPU / 1 worker. All 10
primary runs completed with **zero HTTP errors** across more than 5.14 million
requests.

| Framework & Configuration | Pagination | Peak 10s Zero-Err RPS | p95 Latency | Pre-Knee p50 / p99 | Peak RSS | Relative to Django |
| --- | --- | ---: | ---: | --- | ---: | --- |
| **Rocket 0.5.4** (Rust · SeaORM 2.0.4) | Offset | 17,411 | 63.71 ms | 0.24 / 4.79 ms | 68.1 MB | — |
| **Beego 2.3.10** (Go · ORM) | Offset | 14,490 | 92.59 ms | 0.37 / 34.77 ms | 199.3 MB | — |
| **Cicadel** (Go · GORM, tuned cursor) | Cursor | 14,134 | 199.29 ms | 0.17 / 6.88 ms | 244.5 MB | — |
| **Laravel Rust 0.1.4** (Rust · ORM, cursor) | Cursor | 12,942 | 90.03 ms | 0.15 / 28.22 ms | 124.5 MB | — |
| **Laravel Rust 0.1.4** (Rust · ORM, offset) | Offset | 11,583 | 104.98 ms | 0.19 / 10.65 ms | 131.7 MB | — |
| **Cicadel** (Go · GORM, tuned offset) | Offset | 11,218 | 254.00 ms | 0.69 / 70.77 ms | 236.4 MB | **8.0× Django** |
| **Cicadel** (Go · GORM, default offset) | Offset | 8,547 | 339.83 ms | 0.57 / 98.95 ms | 114.2 MB | **6.1× Django** |
| **Rails 8.1.4** (Ruby +YJIT · ActiveRecord) | Offset | 1,972 | 268.08 ms | 2.04 / 108.65 ms | 131.8 MB | — |
| **Django 6.1.3** (Python · ORM) | Offset | 1,396 | 139.49 ms | 4.31 / 104.04 ms | 99.1 MB | 1.0× |
| **Laravel PHP 13** (Octane/FrankenPHP · Eloquent) | Offset | 692 | 634.26 ms | 1.85 / 53.67 ms | 153.5 MB | — |

### Methodology

- **1 vCPU / 1 worker pin:** Each server ran single-worker (`GOMAXPROCS=1`,
  `TOKIO_WORKER_THREADS=1`, `ROCKET_WORKERS=1`, Puma `WEB_CONCURRENCY=0` with 5
  threads, Gunicorn `gthread` `1w × 4t` under one Python GIL, and Octane
  `OCTANE_WORKERS=1` with FrankenPHP `num_threads 1`).
- **Zero-redirect path parity:** `k6` enforced `maxRedirects: 0`. No-slash
  frameworks (`rocket`, `laravel-rust`, `laravel-php`) ran without trailing
  slashes, and slash frameworks (`cicadel`, `beego`, `rails`, `django`) ran
  with trailing slashes. Every endpoint returned HTTP `200` with zero
  redirects before timing began.
- **Full-ORM parity:** Every framework queried PostgreSQL through its idiomatic
  ORM (`SeaORM 2.0.4`, `beego/v2` ORM, GORM, `laravel-rust` ORM, ActiveRecord,
  Django ORM without DRF, and Eloquent).
- **Connection pool parity:** Compiled frameworks used a 50-connection pool
  (with `GOGC=400` and `GOMEMLIMIT=3GiB` for Beego and tuned Cicadel, plus
  `test_before_acquire(false)` on SeaORM). Cicadel defaults (`pool 10/5`,
  `GOGC=100`, `Preload`) are included separately for transparency. Rails used
  pool `10`, Django used persistent per-thread connections
  (`CONN_MAX_AGE=600`), and Laravel PHP Octane used persistent PDO.
- **SQL round trips and loopback RTT:** Rocket, Beego, Rails, and Django run 2
  autocommit queries per offset list (`COUNT(*)` + `JOIN`); Laravel Rust and
  Laravel PHP run 3 (`COUNT(*)` + chirps + `IN` authors). Cicadel's offset
  pagination wraps `COUNT(*)` + `JOIN` in a `REPEATABLE READ READ ONLY`
  transaction (4 round trips) alongside its security middleware and `ETag`,
  while Cicadel's cursor mode runs 1 autocommit `JOIN`. Local TCP compresses
  round-trip cost relative to a networked cloud database.

Full raw tables, legacy reference runs, `pprof` profiles, and the sweep harness
are in [benchmarks/chirps-comparison/README.md](https://github.com/cicadalabsmv/cicadel/blob/main/benchmarks/chirps-comparison/README.md).

## Boilerplate reduction benchmark

Package `codegenbench` compares manual `views.*` handlers, `pkg/forms/model`,
and hand-authored `.templ` templates against `views.Resource[T]`, `pkg/ui/kit`,
and `pkg/codegen` across three PostgreSQL-backed applications. Authored LOC
excludes generated `*_templ.go`, `*_test.go`, and SQL migrations.

| Benchmark App | Resources | Manual LOC (per res) | Resource / Codegen LOC (per res) | LOC Reduction | File Touchpoints | Routes (Manual / Resource) | Security Invariants |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **B1 — Editorial / Blog** | 2 | 622 (311/res) | 100 (50/res) | **−83.9%** | 2 → 1 (`0` `.templ`) | 16 / 16 | 6/6 (100%) |
| **B2 — Multi-Tenant SaaS** | 2 | 664 (332/res) | 148 (74/res) | **−77.7%** | 2 → 1 (`0` `.templ`) | 17 / 17 | 6/6 (100%) |
| **B3 — Catalog Portal (`codegen`)** | 1 | 348 (348/res) | 79 (79/res)\* | **−77.3%** | 2 → 2 hand-authored | 9 / 9 | 1/1 (100%) |

\* In B3, hand-authored code is `models.go` and `app.go` wiring (79 lines).
`codegen.GenerateCRUD` deterministically emits 496 lines (470 non-blank) of
editable Go and `.templ` views plus `pages_product_templ.go` and
`product_crud_test.go`.

Across all three applications, `TestCodegenBenchmarkMetrics` verified **13/13
(100.0%)** security and quality invariants on PostgreSQL with `-race`: CSRF
rejection, unauthenticated write rejection, role/author/owner authorization,
cross-tenant isolation, `409 Conflict` optimistic locking, zero N+1 SQL queries,
and `apptest.AssertSiteSmokeWithOptions`.

Source files, SQL query counts, and reproduction commands are in
[benchmarks/codegen/README.md](https://github.com/cicadalabsmv/cicadel/blob/main/benchmarks/codegen/README.md).
