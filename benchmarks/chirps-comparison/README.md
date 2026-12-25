# Chirps JSON API Benchmark (7-Framework 1-vCPU Comparison)

A reproducible, read-only JSON API benchmark comparing **Cicadel**, **Rocket**,
**Beego**, **Laravel Rust**, **Rails**, **Django**, and **Laravel PHP**
head-to-head on the exact same hardware, PostgreSQL 18.4 database
(`bench_chirps`), and `k6` load generator (`load.js`). Modeled on Sam Rose's
Laravel Rust "Chirps" benchmark (1 vCPU / 1 worker, 200 chirps, 10 authors,
80% paginated list / 20% single-chirp detail), with Cicadel built using its
idiomatic `api.Registry`, `api.RegisterResource`, `api.Boundary`, `Projection`,
`ListOptions`, and production middleware stack (`CICADEL_DEBUG=false`).

## Head-to-Head 1-vCPU Comparison (Same Machine, PostgreSQL 18.4)

Measured sequentially on **2026-12-02** (strictly one server running at a time,
5-second cooldown between runs, request access logging OFF, `load.js` 80% list /
20% detail with `maxRedirects: 0` zero-redirect path parity verified on every
endpoint against local PostgreSQL 18.4 `bench_chirps` with 10 authors and 200
chirps):

| Framework & Config | Runtime / ORM / DB Layer | Pagination | Author Load (SQL / list) | Peak 10s Zero-Err RPS | Peak Win p50 / p95 / p99 (ms) | Pre-Knee 10s RPS (p50 / p99 ms) | RSS Idle → Peak | HTTP Errors |
| --- | --- | --- | --- | ---: | --- | --- | --- | ---: |
| **Rocket** (1 worker, pool 50, no-slash)¹ | Rust `1.100.1`, `rocket 0.5.4` + `SeaORM 2.0.4` (`test_before_acquire=false`, LTO) | Offset | `find_also_related` `JOIN` (2 autocommit) | **17,411.2** | 10.49 / 63.71 / 79.10 | 15,399.0 (0.24 / 4.79) | 9.0 → 68.1 MB | 0 |
| **Beego** (1 vCPU, pool 50/50, `GOGC=400`, slash) | Go `1.26.11`, `beego/v2 2.3.10` ORM + `lib/pq` | Offset | `RelatedSel` `JOIN` (2 autocommit) | **14,489.7** | 6.35 / 92.59 / 153.56 | 12,378.7 (0.37 / 34.77) | 16.7 → 199.3 MB | 0 |
| **Cicadel — Tuned cursor** (1 vCPU, pool 50/50, `GOGC=400`, slash) | Go `1.26.11`, GORM + `pgx/v5` | Cursor | `Joins` (1 autocommit) | **14,133.7** | 50.82 / 199.29 / 302.94 | 13,593.7 (0.17 / 6.88) | 20.4 → 244.5 MB | 0 |
| **Laravel Rust — Cursor** (1 worker, pool 50, no-slash)² | Rust `1.100.1`, `laravel-rust 0.1.4` (LTO, zero-clone views) | Cursor | `with(author)` `IN` (2 autocommit) | **12,941.6** | 75.30 / 90.03 / 101.10 | 10,615.3 (0.15 / 28.22) | 20.0 → 124.5 MB | 0 |
| **Laravel Rust — Offset** (1 worker, pool 50, no-slash)² | Rust `1.100.1`, `laravel-rust 0.1.4` (LTO, zero-clone views) | Offset | `with(author)` `IN` (3 autocommit) | **11,582.6** | 90.34 / 104.98 / 110.91 | 9,949.4 (0.19 / 10.65) | 20.0 → 131.7 MB | 0 |
| **Cicadel — Tuned offset** (1 vCPU, pool 50/50, `GOGC=400`, slash)³ | Go `1.26.11`, GORM + `pgx/v5` | Offset | `Joins` (4 in `REPEATABLE READ` tx) | **11,217.6** | 62.51 / 254.00 / 391.35 | 10,223.1 (0.69 / 70.77) | 20.1 → 236.4 MB | 0 |
| **Cicadel — Baseline defaults** (1 vCPU, pool 10/5, `GOGC=100`, slash) | Go `1.26.11`, GORM + `pgx/v5` | Offset | `Preload` `IN` (5 in `REPEATABLE READ` tx) | **8,546.9** | 82.71 / 339.83 / 514.29 | 6,751.9 (0.57 / 98.95) | 19.9 → 114.2 MB | 0 |
| **Rails** (1 proc / 5 threads, YJIT, pool 10, slash)⁴ | Ruby `4.0.10 +YJIT`, `Rails 8.1.4.1` ActiveRecord + `pg 1.7.0` + `Puma 8.1.4` | Offset | `eager_load` `LEFT JOIN` (2 autocommit) | **1,971.9** | 252.99 / 268.08 / 271.81 | 1,932.6 (2.04 / 108.65) | 119.9 → 131.8 MB | 0 |
| **Vanilla Django — `gthread`** (1w × 4t, 1 GIL, `CONN_MAX_AGE=600`, slash)⁵ | Python `3.14.4` (GIL), `Django 6.1.3` ORM (no DRF) + `psycopg 3.3.9` + `gunicorn 27.0.1` | Offset | `select_related` `JOIN` (2 autocommit) | **1,395.9** | 24.18 / 139.49 / 182.45 | 1,227.1 (4.31 / 104.04) | 86.3 → 99.1 MB | 0 |
| **Laravel PHP — Octane/FrankenPHP** (`OCTANE_WORKERS=1`, persistent PDO, no-slash)⁶ | PHP `8.6.0` (OPcache + tracing JIT), `Laravel 13.45.0` Eloquent + `Octane 2.26.0` + `FrankenPHP v1.14.0` | Offset | `with('author')` `IN` (3 autocommit) | **692.1** | 569.24 / 634.26 / 662.00 | 421.9 (1.85 / 53.67) | 115.4 → 153.5 MB | 0 |

**Zero HTTP errors across all 10 primary 1-vCPU runs (>5.14 million total requests)** in the fresh fair sweep.

#### Earlier / Legacy Runtime & Multi-Worker Reference Runs (Not Primary Fair 1-vCPU Configurations)

Recorded from earlier runs on the same Apple M4 host and PostgreSQL 18.4 `bench_chirps` database for transparent comparison against the upgraded fair configurations above:

| Framework & Config | Runtime / DB Layer | Pagination | Author Load (SQL / list) | Peak 10s Zero-Err RPS | Peak Win p50 / p95 / p99 (ms) | Pre-Knee 10s RPS (p50 / p99 ms) | RSS Idle → Peak | HTTP Errors |
| --- | --- | --- | --- | ---: | --- | --- | --- | ---: |
| **Rocket — Raw `sqlx`** (pre-SeaORM reference, no ORM, pool 50)¹ | Rust `1.100.1`, `rocket 0.5` + raw `sqlx 0.9` | Offset | Raw `JOIN` (2 autocommit) | **19,606.4** | 54.50 / 60.31 / 71.83 | 18,589.1 (0.40 / 7.51) | 8.7 → 59.8 MB | 0 |
| **Laravel PHP — `php-fpm` 4w** (multi-core, up to 4 host cores, `NGINX_WORKERS=1`)⁶ | PHP `8.6.0` (NTS), `Laravel 13.45.0` + `php-fpm` + `nginx 1.31.10` | Offset | `with('author')` `IN` (3 autocommit) | **1,933.3** | 1.78 / 3.72 / 11.20 | 1,399.8 (1.80 / 11.40) | 103.7 → 215.5 MB | 3,153 |
| **Django — `sync`** (1w × 1t, no DB I/O overlap, `CONN_MAX_AGE=600`)⁵ | Python `3.14.4` (GIL), `Django 6.1.3` + `psycopg 3.3.9` + `gunicorn 27.0.1` | Offset | `select_related` `JOIN` (2 autocommit) | **661.9** | 1.45 / 5.40 / 11.78 | 661.9 (1.45 / 11.78) | 85.8 → 98.3 MB | 43,018 |
| **Laravel PHP — `php-fpm` 1w** (strict 1 vCPU per-request boot, `NGINX_WORKERS=1`)⁶ | PHP `8.6.0` (NTS), `Laravel 13.45.0` + `php-fpm` + `nginx 1.31.10` | Offset | `with('author')` `IN` (3 autocommit) | **459.8** | 2.43 / 147.86 / 152.19 | 410.1 (2.15 / 5.50) | 97.5 → 97.5 MB | 2,248 |

¹ *Rocket SeaORM 2.0 upgrade (`19,606.4` raw `sqlx` → `17,411.2 RPS` SeaORM 2.0.4):* Upgrading Rocket from hand-written `sqlx` SQL to a full ORM (`sea-orm 2.0.4` with `find_also_related(author::Entity)`, `MAX_OPEN_CONNS=50`, `test_before_acquire(false)`, thin LTO, `TRAILING_SLASH=0`) puts all 7 frameworks on real ORMs. SeaORM 2.0 adds modest overhead (~11% total including ~5% ambient host variance) and just `+8.3 MB` peak RSS (`59.8 → 68.1 MB`), while keeping Rocket #1 overall (`17,411.2 RPS` peak, `15,399.0 RPS` pre-knee at `0.24 / 4.79 ms`, `17,023.8 RPS` saturated plateau, 0 errors across 880,097 requests).
² *Laravel Rust fairness upgrades (`TRAILING_SLASH=0`, thin LTO, zero-clone views):* Serving no-slash routes directly avoids `laravel-rust`'s `trim_trailing_slashes` filesystem `stat()` penalty on every request, and enabling thin LTO (`codegen-units = 1`) + zero-clone response serialization raised saturated steady-state offset throughput from `~10.8k RPS` (earlier sweep) to **`11,582.6 RPS`** (`40–50s`, `11,514.8 RPS` in `50–60s`, 0 errors across 704,088 requests) — flipping Laravel Rust Offset slightly ahead of Cicadel Tuned Offset (`11,217.6 RPS`) while cutting peak RSS from `139.6 → 131.7 MB` (offset) and `145.9 → 124.5 MB` (cursor). Cursor mode reached **`12,941.6 RPS`** (`40–50s`, steady `12,812–12,942 RPS` across `30–60s`, 0 errors across 782,218 requests; fine-grained `9,000 → 16,500 / 75s` follow-up confirmed `12,689.7 RPS` peak and `11,459.0 RPS` pre-knee at `0.17 / 49.40 ms`) with the tightest saturated tail latency of all full-stack ORM frameworks (`p99 = 101–111 ms` under 1,000 VUs). *(Earlier pool-size check: `DB_MAX_CONNECTIONS=10` achieved `12,157.5 RPS` peak / `~11,390 RPS` steady-state.)*
³ *Cicadel Tuned Offset main vs. fine-grained ramp:* Fine-grained `8,000 → 15,000 RPS / 75s` ramp (`11,217.6 RPS` peak in `50–60s`, `10,223.1 RPS` pre-knee at `0.69 / 70.77 ms`, `9,399.3 RPS` at `0.32 / 5.46 ms`, RSS `20.1 → 236.4 MB`, 0 errors across 773,677 requests) matched the main `1,000 → 18,000 / 75s` sweep within 0.5% (`11,158.9 RPS` peak & pre-knee in `40–50s` at `0.29 / 4.91 / 16.79 ms`, RSS `20.1 → 236.5 MB`, 0 errors across 596,669 requests).
⁴ *Rails 1-vCPU setup:* Single Puma process (`WEB_CONCURRENCY=0`, `RAILS_MAX_THREADS=5`, `MAX_OPEN_CONNS=10`, `RUBY_YJIT_ENABLE=1`, `LOG_LEVEL=fatal`, `BENCH_AUTHOR_LOAD=eager_load`, `TRAILING_SLASH=1`) on `200 → 4,000 RPS / 75s` (`PREALLOC_VUS=100 MAX_VUS=500`). Ruby's GVL limits Ruby bytecode execution to 1 CPU core while the 5 Puma threads overlap PostgreSQL I/O waits. Zero HTTP errors across all 117,078 requests (`1,466.6 RPS` at `1.19 / 14.56 ms` in `20–30s`, `1,932.6 RPS` at the knee `2.04 / 108.65 ms` in `30–40s`, steady `1,918–1,972 RPS` saturated plateau in `40–70s`).
⁵ *Vanilla Django `gthread` (primary fair 1-vCPU) vs. legacy `sync`:* Standard GIL-enabled CPython 3.14.4 (`sys._is_gil_enabled() == True`) using vanilla Django views + ORM (no DRF). Running `gunicorn --workers 1 --worker-class gthread --threads 4` keeps Django strictly inside 1 Python process / 1 GIL (exact concurrency parity with Rails's 1-process / 5-thread Puma setup) while allowing threads to overlap PostgreSQL I/O and keep connections alive — reaching **`1,395.9 RPS`** (`600 → 2,000 RPS / 75s` clean fine-grained ramp, `1,227.1 RPS` pre-knee at `4.31 / 104.04 ms`, `1,066.4 RPS` at `1.03 / 36.52 ms`, RSS `86.3 → 99.1 MB`, **0 HTTP errors** across 86,571 requests; coarse `100 → 2,500 / 75s` sweep measured `1,328.0 RPS`, 0 errors). That is **+111%** higher than single-threaded `sync` (`661.9 RPS`, 43,018 post-cliff resets).
⁶ *Laravel PHP Octane + FrankenPHP (`OCTANE_WORKERS=1`) vs. legacy `php-fpm`:* Switching from classic per-request `php-fpm` (`459.8 RPS`, 2,248 FastCGI backlog errors) to **Laravel Octane 2.26.0 + FrankenPHP v1.14.0** (`SERVER_MODE=octane`, `OCTANE_WORKERS=1`, `num_threads 1`, `MAX_REQUESTS=1000000`, `DB_PERSISTENT=true`, OPcache + tracing JIT, `TRAILING_SLASH=0`) eliminates per-request framework bootstrapping and boosts strict 1-worker throughput **+50.5%** to **`692.1 RPS`** with **0 HTTP errors** across all 49,262 requests (`100 → 5,000 / 75s`, `100/400` VUs, steady `675–692 RPS` across `10–70s`, RSS `115.4 → 153.5 MB`). A fine-grained `200 → 1,200 RPS / 75s` (`50/300` VUs) follow-up confirmed a clean pre-knee of **`533.3 RPS`** (`1.65 / 4.46 ms` in `20–30s`), knee at `645.4 RPS` (`8.89 / 183.79 ms` in `30–40s`), and peak of **`663.0 RPS`** (`50–60s`, RSS `115.8 → 124.6 MB`, 0 errors across 41,399 requests). For multi-core reference, legacy `php-fpm` with `PHP_WORKERS=4` scaled `4.20×` to `1,933.3 RPS` (using up to 4 Apple M4 cores on macOS without Linux cgroups).

### Head-to-Head Methodology & Fairness Notes

- **Identical hardware, database, and load generator:** All seven frameworks ran sequentially on the same idle Apple M4 host against the exact same PostgreSQL 18.4 `bench_chirps` tables (`10` authors, `200` chirps) with `load.js` (`PREALLOC_VUS=200 MAX_VUS=1000` for compiled frameworks; `100/500` for Rails; `50/300` for Django; `100/400` and `50/300` for Laravel PHP Octane) and request access logging disabled. Every primary row ran pinned to **1 vCPU / 1 worker** (`GOMAXPROCS=1`, `TOKIO_WORKER_THREADS=1`, `ROCKET_WORKERS=1`, Puma `WEB_CONCURRENCY=0` / 1 Ruby GVL, Gunicorn `WORKERS=1` / 1 Python GIL, `OCTANE_WORKERS=1` / FrankenPHP `num_threads 1`).
- **Zero-redirect path parity (`TRAILING_SLASH` + `maxRedirects: 0`):** `load.js` enforces `maxRedirects: 0` / `redirects: 0` on both `setup()` probes and timed load requests so no framework can incur a hidden HTTP 301/308 redirect or trailing-slash filesystem `stat()` check. Frameworks whose canonical routes omit trailing slashes (`rocket`, `laravel-rust`, `laravel-php`) ran with `TRAILING_SLASH=0`; frameworks whose canonical routes include trailing slashes (`cicadel`, `beego`, `rails`, `django`) ran with `TRAILING_SLASH=1`. Every endpoint was verified HTTP `200` with 0 redirects before timing started.
- **Full-ORM parity across all 7 frameworks:** Every framework now uses its idiomatic ORM rather than raw SQL (`SeaORM 2.0.4` for Rocket, `beego/v2` ORM for Beego, GORM for Cicadel, `laravel-rust` Eloquent-style ORM, ActiveRecord for Rails, Django ORM without DRF, Laravel Eloquent for PHP).
- **Connection pool parity (`50`) & Go GC headroom (`GOGC=400`, `GOMEMLIMIT=3GiB`):** Rocket, Beego, Laravel Rust, and Cicadel Tuned all used a **50-connection** PostgreSQL pool (with `test_before_acquire(false)` on SeaORM 2.0 so connections aren't pinged on every checkout). Cicadel Baseline is also shown at its out-of-the-box defaults (`pool 10/5`, `GOGC=100`, `Preload`) so both default and tuned performance are transparent. Rails used `MAX_OPEN_CONNS=10` for its 5 Puma threads, Django used persistent per-thread connections (`CONN_MAX_AGE=600`), and Laravel PHP Octane used `PDO::ATTR_PERSISTENT=true` (1 persistent PostgreSQL connection inside its persistent FrankenPHP worker).
- **Concurrency model parity across dynamic runtimes (Rails vs. Django vs. Laravel PHP):**
  - **Rails** (`WEB_CONCURRENCY=0`, `RAILS_MAX_THREADS=5`, Ruby 4.0 +YJIT) and **Vanilla Django `gthread`** (`WORKERS=1`, `THREADS=4`, CPython 3.14 GIL) both run as a single long-lived process with 1 VM execution lock (GVL / GIL) and a small thread pool to overlap PostgreSQL I/O waits.
  - **Laravel PHP — Octane/FrankenPHP** (`OCTANE_WORKERS=1`, `num_threads 1`) keeps the Laravel application booted in memory across requests (eliminating `php-fpm`'s per-request boot overhead and FastCGI backlog cliff, lifting throughput `+50.5%` from `459.8 → 692.1 RPS` with 0 errors). However, PHP's 1-worker FrankenPHP thread still handles one request at a time without multi-thread DB I/O overlap, runs 3 Eloquent SQL queries per list request, and resets Laravel's per-request sandbox state, keeping it below 1-GIL Django `gthread` (`1,395.9 RPS`, `2.0×`) and 1-GVL Rails YJIT (`1,971.9 RPS`, `2.8×`) — matching the same dynamic-runtime ordering seen in Sam Rose's cloud benchmark.
- **`JOIN` vs. eager `IN` preload (SQL query counts matter):**
  - **Rocket (`SeaORM 2.0`)** (`find_also_related(author::Entity)`), **Beego** (`RelatedSel("Author")`), **Rails** (`Chirp.eager_load(:author)`), and **Django** (`Chirp.objects.select_related("author")`) execute **2 autocommit SQL queries** per list request (`COUNT(*)` + `JOIN`) and **1** per detail request (`JOIN`). None wraps `COUNT(*)` + `SELECT` in a transaction.
  - **Cicadel — Tuned offset** uses `Joins("Author")`, but `paginate.Query` wraps `COUNT(*)` + `SELECT` inside an explicit `BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY` ... `COMMIT` (**4 SQL round trips** per list request) for snapshot-consistent totals, plus Cicadel's full middleware stack (Host validation, body limit, security headers, `api.Boundary`, SHA-256 `ETag`, `Vary: Accept`). Removing that transaction tax in **Cicadel — Tuned cursor** (1 autocommit `JOIN` per list request, HMAC-signed cursor, no `COUNT(*)`) jumps Cicadel to **14,133.7 RPS**, ahead of Laravel Rust cursor (`12,941.6 RPS`) and right behind Beego offset (`14,489.7 RPS`).
  - **Laravel Rust** (`.with(Chirp::author)`) and **Laravel PHP** (`Chirp::query()->with('author')`) use Eloquent-style eager loading, executing **3 autocommit SQL queries** per offset list (`COUNT(*)` + `SELECT chirps` + `SELECT authors WHERE id IN (...)`), **2** per cursor list, and **2** per detail request. Despite extra queries, Laravel Rust's Rust/Tokio runtime keeps memory low (`124.5–131.7 MB`) and saturated p99 remarkably flat (`101–111 ms` under 1,000 VUs).
- **Recursive process-tree RSS:** `sweep.sh` recursively sums RSS across the entire descendant process tree of each server (`ps -axo pid=,ppid=,rss=` BFS), capturing multi-process runtimes (`gunicorn` master + worker, `FrankenPHP` / `php-fpm` + `nginx`) accurately.
- **Local loopback vs. cloud network RTT:** Local TCP (`127.0.0.1`, ~0.05–0.1 ms RTT) compresses the cost of extra SQL round trips compared to a VPC-networked cloud DB (~0.3–1 ms RTT per round trip). Over a networked DB, single-query cursor pagination (`Cicadel — Tuned cursor`) and 2-query `JOIN` paths (`Rocket`, `Beego`, `Rails`, `Django`) widen their advantage over 3–5 round-trip paths (`Laravel Rust` / `Laravel PHP` eager `IN`, `Cicadel` `REPEATABLE READ` offset).

## Environment & Hardware

| Component | Version / Spec |
| --- | --- |
| Machine | Apple M4, 10 CPU cores, 16 GiB RAM |
| OS | macOS 27.2.1 (Build 26B131, `darwin/arm64`) |
| Go | `go1.26.11 darwin/arm64` (Cicadel, Beego `v2.3.10`) |
| Rust | `rustc 1.100.1` (Laravel Rust `0.1.4`, Rocket `0.5.4` + `SeaORM 2.0.4`, thin LTO + `codegen-units = 1`) |
| Ruby | `ruby 4.0.10 +YJIT +PRISM` (Rails `8.1.4.1`, `pg 1.7.0`, `puma 8.1.4`) |
| Python | `Python 3.14.4` (GIL enabled; Vanilla Django `6.1.3` without DRF, `psycopg 3.3.9`, `gunicorn 27.0.1`) |
| PHP / Octane | `PHP 8.6.0` (OPcache + tracing JIT; Laravel `13.45.0`, `Laravel Octane 2.26.0`, `FrankenPHP v1.14.0` / `Caddy v2.11.9`; legacy `php-fpm` + `nginx 1.31.10`) |
| PostgreSQL | PostgreSQL 18.4 (Homebrew, `aarch64-apple-darwin`, `max_connections=100`, local TCP `127.0.0.1:5432`) |
| Load generator | Grafana `k6 v2.0.0` (`ramping-arrival-rate` & `constant-arrival-rate`, `maxRedirects: 0`) |
| Build flags | Go: `GOWORK=off go build -trimpath -ldflags="-s -w"`; Rust: `cargo build --release` (local `target/`, `lto = "thin"`, `codegen-units = 1`) |
| App CPU pinning | 1 vCPU / 1 worker for head-to-head matrix (`GOMAXPROCS=1`, `TOKIO_WORKER_THREADS=1`, `ROCKET_WORKERS=1`, Puma `WEB_CONCURRENCY=0`, `gunicorn -w 1 --worker-class gthread --threads 4`, `OCTANE_WORKERS=1` / `num_threads 1`); default `GOMAXPROCS=10` for Cicadel Config C |

## Workload & Application Setup

- **Dataset (`bench_chirps` in PostgreSQL):** 10 rows in `authors` (`id`, `name`, `username`, `created_at`) and 200 rows in `chirps` (`id`, `author_id` FK + index, `body`, `created_at`, `updated_at`), seeded idempotently with `ANALYZE`.
- **Endpoints (via `api.Registry` + `api.RegisterResource` with `Public: true`):**
  - **80%** `GET /api/v1/chirps/?page=<1..10>&size=20&order=-id` (or `?cursor=<token>&size=20` for cursor mode) — 20 chirps per page with nested `author` (`id`, `name`, `username`), `ETag` (SHA-256), `Vary: Accept`.
  - **20%** `GET /api/v1/chirps/<1..200>/` — single chirp with nested `author`.
- **Production middleware stack (`CICADEL_DEBUG=false`, `CICADEL_ALLOWED_HOSTS=127.0.0.1,localhost`):**
  - Standard `cicadel.New` wrapper: Host validation, `bodylimit.Apply` (1 MiB), security headers (`X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`, `X-Frame-Options: DENY`, `Content-Security-Policy`), panic recovery, and per-request `app.Context`.
  - Standard `registry.AppRoutes()` wrapper: `api.Boundary` (2 MiB response buffer + JSON error normalization) and `Accept: application/json` content negotiation.
  - **Request logging (`BENCH_REQUEST_LOG`):** Off by default for the clean API runs so stdout/stderr I/O doesn't dominate; tested explicitly in **Config A + Request Log** using `startproject`'s default `observability.Middleware` + JSON `slog` logger redirected to `/dev/null`.
  - **Profiling (`BENCH_PPROF=1`):** Opt-in `net/http/pprof` served on a separate `http.ServeMux` at `127.0.0.1:6060`, leaving the Cicadel router untouched.

## Methodological Caveats

1. **Local loopback PostgreSQL vs. networked cloud MySQL:** These runs execute
   against PostgreSQL 18.4 over `127.0.0.1` (~0.05–0.1 ms RTT) on the same
   10-core Apple M4 host. Sam Rose's Laravel Rust benchmark ran on Laravel Cloud
   Pro 4 GiB instances (1 vCPU app container talking over a VPC network to a
   separate 1 vCPU Pro 4 GiB MySQL instance). Network RTT (~0.3–1 ms per SQL
   round trip) dramatically amplifies multi-query overhead (e.g., `BEGIN` +
   `COUNT(*)` + `SELECT` + `Preload` + `COMMIT`).
2. **CPU architecture & host sharing:** An Apple M4 P-core (`GOMAXPROCS=1`) has
   substantially higher single-thread IPC and clock speed than a shared cloud
   vCPU, while PostgreSQL and `k6` run on the remaining 9 cores. In Config C
   (10 cores), Cicadel, PostgreSQL, and `k6` share the same 10-core machine.
3. **Saturated plateau vs. pre-knee latency:** Under `ramping-arrival-rate` with
   `maxVUs=1000`, once the server reaches saturation, VUs queue up and latencies
   rise (Little's Law: `1000 VUs / RPS`) even while 0 errors occur. Both the
   **peak zero-error 10s window** (matching the Laravel benchmark's metric) and
   the **pre-knee sustainable 10s window** (before queueing inflates p50) are
   reported below.

## Results (2026-12-02)

### Cicadel Benchmark Matrix (Local Apple M4, PostgreSQL 18.4)

| Config | vCPU | Pool | GC / Memory | Author Load | Pagination | PrepareStmt | Request Log | Peak 10s Zero-Err RPS | Peak Win p50 / p95 / p99 (ms) | Pre-Knee 10s RPS (p50 / p99 ms) | RSS Idle → Peak | Errors |
| --- | --- | --- | --- | --- | --- | --- | --- | ---: | --- | --- | --- | ---: |
| **A+log** (`startproject` JSON log) | 1 | 10/5 | `GOGC=100` | `Preload` | Offset | `false` | `stderr` (`/dev/null`) | **6,120.9** | 120.0 / 485.4 / 728.6 | 5,277.1 (0.64 / 8.48) | 20.6 → 139.6 MB | 0 |
| **A — Baseline defaults** | 1 | 10/5 | `GOGC=100` | `Preload` | Offset | `false` | `off` | **8,918.5** | 80.2 / 317.9 / 471.9 | 8,709.3 (1.92 / 60.09) | 20.4 → 112.0 MB | 0 |
| **B1 — Tuned offset (`Joins`)** | 1 | 50/50 | `GOGC=400`, `3GiB` | `Joins` | Offset | `false` | `off` | **12,494.4** | 54.7 / 224.9 / 341.8 | 11,858.7 (2.63 / 84.98) | 19.9 → 232.9 MB | 0 |
| **B2 — B1 + `PrepareStmt=true`** | 1 | 50/50 | `GOGC=400`, `3GiB` | `Joins` | Offset | `true` | `off` | **10,306.7** | 58.9 / 255.8 / 394.8 | 10,009.0 (1.82 / 103.98) | 19.9 → 242.1 MB | 0 |
| **B3 — Tuned cursor (`Joins`)** | 1 | 50/50 | `GOGC=400`, `3GiB` | `Joins` | Cursor | `false` | `off` | **15,039.7** | 47.9 / 186.5 / 282.4 | 13,821.7 (5.97 / 184.75) | 19.9 → 246.0 MB | 0 |
| **C1 — Multi-core offset** | 10 | 50/50 | `GOGC=400`, `3GiB` | `Joins` | Offset | `false` | `off` | **16,712.4** | 41.0 / 178.4 / 294.7 | 13,748.7 (0.45 / 17.84) | 21.6 → 219.3 MB | 0 |
| **C2 — Multi-core cursor** | 10 | 50/50 | `GOGC=400`, `3GiB` | `Joins` | Cursor | `false` | `off` | **27,735.4** | 24.5 / 106.9 / 174.0 | 21,643.8 (0.27 / 16.52) | 21.3 → 233.4 MB | 0 |

### Context: Sam Rose's Laravel Rust Benchmark (2026-12-01, Different Hardware & DB)

> **Not an apples-to-apples comparison:** Published figures from Laravel Cloud
> (1 vCPU Pro 4 GiB app instance + separate 1 vCPU Pro 4 GiB MySQL instance over
> network, 20-minute k6 ramp 1→2,000 RPS). Included for workload context only.

| Framework | Peak 10s Zero-Err RPS | p50 (ms) | p95 (ms) | p99 (ms) | RAM |
| --- | ---: | ---: | ---: | ---: | ---: |
| Laravel Rust | 1,774 | 65 | 112 | 137 | 179 MB |
| Rocket (Rust) | 1,623 | 110 | 173 | 213 | 146 MB |
| Beego (Go) | 1,596 | 275 | 685 | 940 | 159 MB |
| Rails (Ruby) | 253 | 121 | 264 | 283 | 252 MB |
| Django (Python) | 183 | 689 | 946 | 987 | 147 MB |
| Laravel PHP (Octane/FrankenPHP) | 97 | 1,995 | 2,634 | 2,707 | 481 MB |

## Key Findings from the Runs

1. **Zero HTTP errors across >5 million total requests** across all 7 configs,
   even well past saturation under 1,000 concurrent VUs.
2. **Tuning pool + GC + `Joins("Author")` delivered +40.1% on 1 vCPU**
   (`8,918.5 → 12,494.4 RPS`). Replacing GORM `Preload("Author")` with
   `Joins("Author")` eliminated an entire SQL round trip plus GORM's
   `GetIdentityFieldValuesMap` preload assembly, cutting per-request allocations
   from **52.1 KB → 39.1 KB (-25%)**. Setting `GOGC=400` + `GOMEMLIMIT=3GiB`
   eliminated `runtime.madvise` CPU samples (2.39% → 0%) while staying under
   246 MB RSS.
3. **Cursor pagination added another +20.4% on 1 vCPU and +66.0% on 10 cores**
   (`12,494.4 → 15,039.7 RPS` on 1 vCPU; `16,712.4 → 27,735.4 RPS` on 10 cores)
   because Cicadel's offset pagination (`paginate.Query`) wraps `COUNT(*)` +
   `SELECT` in a `REPEATABLE READ READ ONLY` transaction (4 SQL round trips per
   list request), whereas `cursorList` executes a single autocommit `SELECT`
   with no transaction and no `COUNT(*)`.
4. **GORM `PrepareStmt: true` hurt throughput by -17.5%**
   (`12,494.4 → 10,306.7 RPS`). `pgx/v5` already maintains a per-connection
   prepared statement cache natively; enabling GORM's `PreparedStmtDB` adds
   global mutex contention and `tx.StmtContext` overhead inside
   `paginate.Query`'s transaction.
5. **`startproject`'s default `observability.Middleware` cost ~31% throughput**
   (`8,918.5 → 6,120.9 RPS`) even with stderr redirected to `/dev/null`, due to
   per-request `crypto/rand.Read`, hex encoding, `redactingHandler` record
   cloning, JSON formatting, and synchronized writes.

## `pprof` Hot Path Analysis (1 vCPU Sustained Load)

Profiles were captured with `BENCH_PPROF=1` over 18 seconds of sustained
1-vCPU load:
- **Config A (Baseline, `Preload`, `GOGC=100`, `pool=10/5`):** 8,500 RPS target (8,491.5 RPS achieved, 0 errors, 237k total requests; **12.06 GB / 131.4M objects** allocated = **~52.1 KB and ~554 objects per request**).
- **Config B1 (Tuned, `Joins`, `GOGC=400`, `pool=50/50`):** 11,500 RPS target (11,492.4 RPS achieved, 0 errors, 321k total requests, 0.31ms p50; **12.25 GB / 154.9M objects** allocated = **~39.1 KB and ~483 objects per request**).

### CPU Hotspots (Cumulative — macOS arm64 leaf is `syscall.rawsyscalln` at ~89–90% flat)

| Call Path | Config A (8.5k RPS) | Config B1 (11.5k RPS) | What It Represents |
| --- | ---: | ---: | --- |
| `syscall.rawsyscalln` (flat) | 89.33% | 89.90% | Socket read/write syscalls (PostgreSQL + HTTP clients) |
| `runtime.kevent` (flat) | 6.20% | 7.48% | Go netpoller event loop |
| `runtime.madvise` (flat) | 2.39% | <0.5% | GC scavenger returning pages (`GOGC=100` vs `GOGC=400`) |
| `paginate.Query` (cum) | 56.26% | 58.89% | Offset pagination DB work (`BEGIN` + `COUNT` + `SELECT` + `COMMIT`) |
| ↳ `database/sql.(*Tx).Commit` (cum) | 9.51% | 27.54% | Committing `REPEATABLE READ` tx on every list request |
| ↳ `database/sql.(*DB).BeginTx` (cum) | 12.27% | 11.87% | Opening `REPEATABLE READ READ ONLY` tx on every list request |
| ↳ `database/sql.(*DB).queryDC` (cum) | 37.91% | 22.23% | Executing SQL queries (drops sharply with `Joins`) |
| `bufio.(*Writer).Flush` (cum) | 15.89% | 21.77% | Flushing HTTP JSON responses to clients |
| `bufio.(*Reader).Peek` (cum) | 6.69% | 5.57% | Reading HTTP requests from keep-alive connections |

> **Key CPU insight:** In Config B1, **39.4% of total CPU time** (`BeginTx`
> 11.87% + `Commit` 27.54%) is spent solely opening and committing the
> `REPEATABLE READ READ ONLY` transaction around `COUNT(*)` + `SELECT`! On a
> networked cloud DB (higher RTT), that 4-round-trip transaction tax would be
> even more pronounced.

### Allocation Hotspots (`alloc_space` & `alloc_objects`)

| Function | Config A `alloc_space` | Config B1 `alloc_space` | Config B1 `alloc_objects` | Source |
| --- | ---: | ---: | ---: | --- |
| `gorm.io/gorm.(*Statement).clone` | 18.74% flat (20.55% cum) | 14.82% flat (16.14% cum) | 4.41% flat (5.10% cum) | GORM cloning statement per query/clause |
| `reflect.unsafe_New` + `unsafe_NewArray` | 15.62% flat | 13.73% flat | **22.89% flat** (`unsafe_New`) | `gorm.Scan` reflection row scanning (26.95% cum space, 57.29% cum objs) |
| `encoding/json.Marshal` (+ `time.Time.MarshalJSON`) | 8.67% cum (2.31% time) | 11.55% cum (3.01% time) | 5.32% (`time.Time`) | JSON encoding of projected DTOs |
| `bytes.growSlice` (`api.Boundary` / `apiCapture.Write`) | **6.01% flat** (742 MB) | **8.16% flat** (1.00 GB) | — | Unpooled `bytes.Buffer` growth copying entire JSON response |
| `api.listResource` (flat) | **3.56% flat** (440 MB) | **4.95% flat** (610 MB) | 1.14% flat | Per-request `gorm.Statement.Parse`, `allowed` map, `parameterNames` sort, `fmt.Sscanf`, DTO slice |
| `gorm.io/gorm/schema.GetIdentityFieldValuesMap` | 5.22% flat (8.83% cum) | **0%** (eliminated) | **0%** (eliminated) | `Preload("Author")` relation mapping |
| `gorm.io/gorm/callbacks.BuildQuerySQL` | 3.35% cum | 10.52% cum | 8.97% cum | GORM SQL string construction for `JOIN` |
| `pgx/v5` (`scanPlanString`, `Timestamptz`, `stdlib.Rows`) | ~5.5% flat | ~8.7% flat | ~24.1% flat | `database/sql` driver boxing (`driver.Value`) through `pgx/stdlib` |
| `net/url.parseQuery` + `paginate.Parse` | ~1.4% | ~1.8% | ~1.0% | `r.URL.Query()` parsed twice per list request |
| `net/http` / `cicadel.limits` / `App.Context` | ~3.6% | ~4.6% | ~3.0% | Security headers, 4× `context.WithValue`, `Header.Clone` |

## Concrete Optimization Opportunities in Cicadel

Ranked by expected impact on real-world and cloud-networked API workloads:

1. **Avoid 4-round-trip transactions in offset pagination (`paginate/paginate.go`, `api/list.go`):**
   - `paginate.Query` currently runs `BEGIN REPEATABLE READ READ ONLY` → `COUNT(*)` → `SELECT` → `COMMIT` on every list request (~39% of CPU in Config B1, and even more painful over cloud network RTT).
   - Supporting a single-query `COUNT(*) OVER()` option (or non-transactional mode / making cursor pagination the recommended default for high-traffic feeds) cuts DB round trips from 4 to 1.
2. **Pool or eliminate the `bytes.Buffer` copy in `api.Boundary` (`api/middleware.go` & `api/project.go`):**
   - `api.Boundary` allocates a fresh `apiCapture{header: make(http.Header)}` and grows a `bytes.Buffer` from 0 bytes on every request (**8.16% of all allocated bytes** in Config B1), while `writeRepresentation` already marshals into a `[]byte` before writing!
   - Pooling `apiCapture` / `bytes.Buffer` via `sync.Pool` (or letting `writeRepresentation` write directly once marshaling + ETag succeed) eliminates ~1 GB of allocations per 320k requests and avoids an extra header map allocation + copy.
3. **Precompute immutable metadata once at registration in `api/list.go` & `api/resource.go`:**
   - `listResource` currently calls `stmt := &gorm.Statement{DB: c.DB}; stmt.Parse(new(M))`, rebuilds `allowed := map[string]bool{}` + sorts `opts.parameterNames()`, parses `r.URL.Query()` a second time inside `paginate.Parse`, and uses `fmt.Sscanf`/`fmt.Sprint` instead of `strconv.Atoi` — on **every single request** (~5% of all allocations).
   - Capturing `modelSchema` and the `allowed` map once in `RegisterResource` and reusing the already-parsed `url.Values` in `paginate` removes virtually all of `listResource`'s flat allocations.
4. **Collapse `Application.Context` into one `context.WithValue` (`application.go`):**
   - `app.Context(ctx)` currently chains 3–6 `context.WithValue` calls per request; attaching a single immutable `*Application` (or services struct pointer) reduces per-request context allocations and lookup depth.
5. **Bypass GORM reflection on hot read paths (`contrib/querygen` / direct `pgx`):**
   - GORM (`Statement.clone`, `BuildQuerySQL`, `gorm.Scan` + `reflect.unsafe_New`) plus `pgx/stdlib` boxing accounts for >55% of all allocations and >50% of all allocated objects. Using generated typed scanners over `pgxpool` for read-heavy endpoints removes the single largest remaining allocation source.
6. **Optimize `observability.Middleware` (`observability/observability.go`, `observability/logging.go`):**
   - Default request logging cut 1-vCPU throughput by ~31%. Using a lock-free/per-P PRNG or atomic counter + boot seed instead of `crypto/rand.Read` per request, and avoiding `slog.Record` cloning when no sensitive keys are present in `redactingHandler`, would reclaim most of that overhead.

## Reproduce

### Full 7-Framework Sequential 1-vCPU Sweep

1. Ensure PostgreSQL is running locally and `bench_chirps` is seeded with 10 authors and 200 chirps (see step 1–2 below).
2. Run the sequential sweep script (builds required binaries, verifies ports `18080..18099` and DB row counts, runs all 10 primary 1-vCPU configurations one at a time with 5-second cooldowns and recursive process-tree RSS tracking, and cleans up temporary files on exit):
   ```zsh
   cd benchmarks/chirps-comparison
   ./sweep.sh
   # Optional: run one config, or include Django sync, Laravel PHP fpm 1w/4w, and Laravel Rust pool=10 checks
   ONLY=rocket_seaorm_offset ./sweep.sh
   ONLY=laravel_php_octane_offset ./sweep.sh
   ONLY=django_gthread_offset ./sweep.sh
   INCLUDE_EXTRA=1 ./sweep.sh
   ```

### Cicadel Standalone Matrix & `pprof`

1. Ensure PostgreSQL is running locally and create the disposable database:
   ```zsh
   createdb -h 127.0.0.1 -U "${PGUSER:-postgres}" bench_chirps
   ```
2. Build the production binary and seed the database (10 authors, 200 chirps):
   ```zsh
   cd benchmarks/chirps-comparison
   GOWORK=off go build -trimpath -ldflags="-s -w" -o chirps-bench .
   DATABASE_URL="postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable" \
     CICADEL_DEBUG=false CICADEL_ALLOWED_HOSTS=127.0.0.1,localhost \
     ./chirps-bench -seed
   ```
3. Run the benchmark configurations:
   ```zsh
   # Config A — Baseline defaults (1 vCPU)
   NAME=config_a_baseline GOMAXPROCS=1 GOGC=100 MAX_OPEN_CONNS=10 MAX_IDLE_CONNS=5 \
     AUTHOR_LOAD=preload PREPARE_STMT=false REQUEST_LOG=off PAGINATION=offset \
     START_RATE=1000 MAX_RATE=12000 RAMP_SECONDS=120 ./run.sh

   # Config A + startproject JSON request logging (1 vCPU)
   NAME=config_a_reqlog GOMAXPROCS=1 GOGC=100 MAX_OPEN_CONNS=10 MAX_IDLE_CONNS=5 \
     AUTHOR_LOAD=preload PREPARE_STMT=false REQUEST_LOG=stderr PAGINATION=offset \
     START_RATE=1000 MAX_RATE=12000 RAMP_SECONDS=90 ./run.sh

   # Config B1 — Tuned pool + GC + Joins, offset pagination (1 vCPU)
   NAME=config_b1_tuned_offset GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB MAX_OPEN_CONNS=50 MAX_IDLE_CONNS=50 \
     AUTHOR_LOAD=joins PREPARE_STMT=false REQUEST_LOG=off PAGINATION=offset \
     START_RATE=1000 MAX_RATE=15000 RAMP_SECONDS=120 ./run.sh

   # Config B2 — B1 + GORM PrepareStmt=true (1 vCPU)
   NAME=config_b2_tuned_prepstmt GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB MAX_OPEN_CONNS=50 MAX_IDLE_CONNS=50 \
     AUTHOR_LOAD=joins PREPARE_STMT=true REQUEST_LOG=off PAGINATION=offset \
     START_RATE=1000 MAX_RATE=16000 RAMP_SECONDS=90 ./run.sh

   # Config B3 — Tuned + Joins + cursor pagination (1 vCPU)
   NAME=config_b3_tuned_cursor GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB MAX_OPEN_CONNS=50 MAX_IDLE_CONNS=50 \
     AUTHOR_LOAD=joins PREPARE_STMT=false REQUEST_LOG=off PAGINATION=cursor \
     START_RATE=2000 MAX_RATE=25000 RAMP_SECONDS=120 ./run.sh

   # Config C1 & C2 — Multi-core reference (all host cores)
   NAME=config_c1_multicore_offset GOMAXPROCS=auto GOGC=400 GOMEMLIMIT=3GiB MAX_OPEN_CONNS=50 MAX_IDLE_CONNS=50 \
     AUTHOR_LOAD=joins PAGINATION=offset START_RATE=5000 MAX_RATE=40000 RAMP_SECONDS=60 ./run.sh
   NAME=config_c2_multicore_cursor GOMAXPROCS=auto GOGC=400 GOMEMLIMIT=3GiB MAX_OPEN_CONNS=50 MAX_IDLE_CONNS=50 \
     AUTHOR_LOAD=joins PAGINATION=cursor START_RATE=5000 MAX_RATE=45000 RAMP_SECONDS=60 ./run.sh
   ```
4. Capture `pprof` CPU and allocation profiles under sustained 1-vCPU load:
   ```zsh
   GOMAXPROCS=1 GOGC=400 GOMEMLIMIT=3GiB \
     DATABASE_URL="postgres://${PGUSER:-postgres}@127.0.0.1:5432/bench_chirps?sslmode=disable" \
     CICADEL_DEBUG=false CICADEL_ALLOWED_HOSTS=127.0.0.1,localhost \
     CICADEL_MAX_OPEN_CONNS=50 CICADEL_MAX_IDLE_CONNS=50 \
     BENCH_AUTHOR_LOAD=joins BENCH_PPROF=1 ./chirps-bench &
   k6 run -e MODE=sustained -e SUSTAINED_RATE=11500 -e SUSTAINED_SECONDS=28 ./load.js &
   sleep 4
   curl -sf "http://127.0.0.1:6060/debug/pprof/profile?seconds=18" -o cpu.out
   curl -sf "http://127.0.0.1:6060/debug/pprof/heap" -o heap.out
   go tool pprof -top -nodecount=25 ./chirps-bench cpu.out
   go tool pprof -top -alloc_space -nodecount=25 ./chirps-bench heap.out
   go tool pprof -top -alloc_objects -nodecount=25 ./chirps-bench heap.out
   ```
