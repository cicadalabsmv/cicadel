# Measure application performance

Measure a real route or query before you change it. Include authentication,
database access and rendering when they are part of the path.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/howto/performance/index.md.
Investigate [slow route or operation] in this application.
Create a representative benchmark, record latency and allocations, and profile it.
Fix the measured bottleneck while preserving behavior and permissions.
Compare repeated runs and report the workload and any remaining uncertainty.
```

## Benchmark a handler

Add a benchmark next to the handler you want to measure. This template uses a
generated notes app. Replace it with your real handler and its dependencies.

<!-- example: quickstart/apps/notes/benchmark_test.go -->
```go
package notes

import (
    "net/http/httptest"
    "testing"
)

func BenchmarkIndex(b *testing.B) {
    request := httptest.NewRequest("GET", "/notes/", nil)
    b.ReportAllocs()
    for b.Loop() {
        recorder := httptest.NewRecorder()
        Index(recorder, request)
        if recorder.Code != 200 {
            b.Fatalf("status = %d", recorder.Code)
        }
    }
}
```

Run it five times:

```sh
go test ./apps/notes -run '^$' -bench BenchmarkIndex -benchmem -count=5
```

This measures the handler directly. It leaves out network, middleware and database
costs unless your setup includes them.

## Profile the operation

```sh
go test ./apps/notes -run '^$' -bench BenchmarkIndex -benchtime=5s \
  -cpuprofile=cpu.out -memprofile=mem.out
go tool pprof -top cpu.out
go tool pprof -top -alloc_space mem.out
```

For database work, load representative rows into a disposable PostgreSQL database.

- Check query counts with
  [the application testing helpers](testing.md#postgresql-isolation-and-query-budgets).
- Inspect slow SQL with PostgreSQL's query planner.

## Compare a change

1. Keep the same inputs, dataset and concurrency before and after the change.
2. Record errors as well as latency.
3. Repeat the runs. One short run is not enough to claim a speedup.

Do not use a development server's latency as your production capacity estimate.

## Compared with Django

The documentation home page compares the standard Cicadel project with a vanilla
Django 6.1 project on the same machine, both on PostgreSQL with auth, sessions
and CSRF.

| Measure | Cicadel | Django |
| --- | --- | --- |
| Container image | 35 MB | 320 MB |
| Memory at idle | 24 MB | 86 MB (1 gunicorn worker) |
| Requests per second | ~23,000 | ~10,300 (10 gunicorn workers, 581 MB) |
| Median response | 1 ms | 2 ms (10 workers) |

The method, versions, raw results and a harness to reproduce them are in
[the comparison notes](../benchmarks/django-comparison/README.md). Re-run it on
your own hardware before relying on a number.

## 1-vCPU JSON API benchmark

We also benchmark seven frameworks head-to-head on a read-only JSON API
(80% paginated list of 20 chirps with nested authors, 20% single-chirp detail,
offset pagination) sequentially on the same Apple M4 host against local
PostgreSQL 18.4 (10 authors, 200 chirps) using `k6` (`maxRedirects: 0`,
canonical trailing-slash parity per framework), with every server using its
real ORM, pinned to 1 vCPU / 1 worker and access logging disabled. All 10
primary 1-vCPU runs completed with zero HTTP errors across more than 5.14
million requests.

| Framework | Configuration | Peak 10s Zero-Error RPS | Pre-Knee p50 / p99 | Peak RSS |
| --- | --- | ---: | --- | ---: |
| Rocket 0.5 + SeaORM 2.0 (Rust) | `find_also_related` `JOIN`, pool 50 (`test_before_acquire=false`, LTO) | 17,411 | 0.24 / 4.79 ms | 68.1 MB |
| Beego 2.3 (Go) | `RelatedSel` `JOIN`, pool 50, `GOGC=400` | 14,490 | 0.37 / 34.77 ms | 199.3 MB |
| Laravel Rust 0.1.4 (Rust) | `with(author)` eager load, pool 50, LTO, zero-clone views | 11,583 | 0.19 / 10.65 ms | 131.7 MB |
| Cicadel v0.6 (Go) | GORM `Joins`, pool 50, `GOGC=400` | 11,218 | 0.69 / 70.77 ms | 236.4 MB |
| Rails 8.1 (Ruby · YJIT) | `eager_load` `LEFT JOIN`, Puma 1 proc × 5 threads | 1,972 | 2.04 / 108.65 ms | 131.8 MB |
| Vanilla Django 6.1 (Python · `gthread`) | `select_related` `JOIN`, gunicorn 1w × 4t (1 GIL, no DRF) | 1,396 | 4.31 / 104.04 ms | 99.1 MB |
| Laravel PHP 13 + Octane/FrankenPHP | `with('author')` eager load, `OCTANE_WORKERS=1`, persistent PDO, OPcache/JIT | 692 | 1.85 / 53.67 ms | 153.5 MB |

Additional 1-vCPU configurations and fairness notes on the same machine:

- **Cursor pagination:** Cicadel v0.6 reaches **14,134 RPS** (pre-knee
  0.17 / 6.88 ms, peak RSS 244.5 MB) vs Laravel Rust 0.1.4 at **12,942 RPS**
  (0.15 / 28.22 ms, 124.5 MB).
- **Cicadel v0.6 defaults:** **8,547 RPS** (`Preload`, pool 10/5,
  `GOGC=100`; pre-knee 0.57 / 98.95 ms, peak RSS 114.2 MB).
- **Full-ORM and runtime parity:** Rocket uses `SeaORM 2.0.4` instead of raw
  `sqlx` (earlier raw `sqlx` reference: 19,606 RPS), Laravel Rust serves
  canonical no-slash routes with thin LTO and zero-clone response views,
  Django runs vanilla views + ORM on `gthread` (1w × 4t, 1 GIL) for concurrency
  parity with Rails's 1-process Puma setup (earlier `sync` 1w × 1t: 662 RPS
  before listen-backlog resets), and Laravel PHP runs persistent
  Octane/FrankenPHP (`OCTANE_WORKERS=1`, +50.5% over earlier 1-worker `php-fpm`
  at 460 RPS; multi-core `php-fpm` with `PHP_WORKERS=4` across up to 4 macOS
  cores reached 1,933 RPS).
- **SQL query counts and transactions:** Rocket (`SeaORM 2.0`), Beego, Rails
  and Django run 2 autocommit queries per offset list (`COUNT(*)` + `JOIN`);
  Laravel Rust and Laravel PHP run 3 autocommit queries (`COUNT(*)` + chirps +
  `IN` authors); Cicadel's offset pagination wraps `COUNT(*)` + `JOIN` in a
  `REPEATABLE READ READ ONLY` transaction (4 round trips) alongside its full
  middleware stack and `ETag`, while Cicadel cursor mode executes 1 autocommit
  `JOIN`.

Full methodology, SQL round-trip breakdowns, `pprof` profiles and the sweep
harness for all seven frameworks are in
[the Chirps API comparison notes](../benchmarks/chirps-comparison/README.md).
Re-run it on your own hardware before relying on a number.

## Dynamic gzip compression

In v0.7, `compress.Gzip` uses `gzip.BestSpeed` (1) when `Config.Level` is
zero. This reduces CPU work on typical JSON and HTML responses at the cost
of potentially larger transfers. To keep the previous default, import
`compress/gzip` and use `compress.Config{Level: gzip.DefaultCompression}`
(-1). Explicit levels 1 through 9 and `gzip.HuffmanOnly` remain available.
This setting does not affect precompressed static files.

Each call to `compress.Gzip` creates a pool that keeps at most twice
`GOMAXPROCS` idle writers, up to 32. The middleware returns the writer
before sending the final compressed bytes. Active streams, including
blocked writes during the handler or an explicit flush, can still use
one writer each. The limit applies only to idle writers.

The default threshold remains 1,024 bytes. Keep the BREACH protections
enabled for authenticated requests and responses that carry secrets.
The middleware skips requests with cookies or authorization credentials
and responses that set a cookie, including pending session cookies.

Run the compression benchmarks from the framework repository.

```sh
go test -run '^$' -bench . -benchmem ./middleware/compress/...
```

The benchmark serves 2, 4, 8 and 32 KiB JSON and HTML documents. It runs
sequentially and with 100 or 500 workers that simulate a 1 ms delay on
the first send containing payload bytes after the gzip header. Concurrent
`ns/op` measures elapsed time divided by completed requests. It cannot
predict individual request latency. `wire-%` is the compressed size as a
percentage of the original body. `peak-HeapInuse-MiB` samples Go heap
spans in use across the test process every 5 ms and at completion. It can
miss short peaks and differs from process RSS. Compare repeated runs
with the same Go version and worker counts.

## PostgreSQL connection pool and GORM settings

Starting in v0.7, `settings.Defaults()` sets both `MaxOpenConns` and
`MaxIdleConns` to 25 per pool. Retaining connections between bursts avoids
repeating TCP and TLS handshakes and losing pgx's prepared statement cache.
`ConnMaxIdleTime` defaults to 5 minutes so quiet pools release unused PostgreSQL
backends. The maximum connection lifetime remains 30 minutes.

Budget connections across all processes and database aliases. Set
`CICADEL_MAX_OPEN_CONNS` and `CICADEL_MAX_IDLE_CONNS` together when lowering
the open limit below 25. The idle limit must be at most the open limit.
`CICADEL_CONN_MAX_IDLE_TIME` accepts a Go duration such as `5m` or `0` to
disable idle expiry.

`SkipDefaultTransaction` defaults to `true`. A standalone single-statement
write takes one SQL round trip with a warm pgx statement cache. GORM's
implicit `BEGIN` and `COMMIT` would add two. Wrap multi-statement operations,
including association saves and hooks that write, in `database.Atomic` to
ensure they roll back together. Set `CICADEL_SKIP_DEFAULT_TRANSACTION=false`
to restore GORM's implicit transactions.

Keep GORM `PrepareStmt: false`. By default, `pgx/v5` already caches prepared
statements per connection. GORM's additional shared cache introduces lock
contention and extra work to bind statements to transactions. Enabling it
reduced 1-vCPU throughput by 17.5% in the
[Chirps benchmark](../benchmarks/chirps-comparison/README.md).

### Typed reads with pgx

GORM remains the default for application queries. For a measured hot read,
`database.Query` scans rows directly with pgx. It uses the same PostgreSQL
connections as the GORM handle returned by `database.Open`. Pass the request
context and bind data as PostgreSQL parameters. For example, given a trusted
owner ID from the authenticated session, a list handler can load one page
with the following query.

```go
type NoteSummary struct {
    ID    int64
    Title string
}

notes, err := database.Query(r.Context(), db, `
    SELECT id, title FROM notes
    WHERE owner_id = $1 AND deleted_at IS NULL
    ORDER BY id DESC LIMIT $2`,
    func(row pgx.CollectableRow) (NoteSummary, error) {
        var note NoteSummary
        err := row.Scan(&note.ID, &note.Title)
        return note, err
    }, ownerID, 20)
```

Import `github.com/jackc/pgx/v5` for the scanner. Keep the result bounded
because the helper collects all rows and closes them before returning.
Native SQL bypasses GORM scopes, soft-delete filters, hooks, logging and
error translation. Include authorization predicates explicitly. Use the
transaction's GORM handle for work inside `database.Atomic`. Native queries
reject transactions, pinned connections, dry runs and unrelated handles
with `database.ErrNoPool`.

For lower-level pgx operations, `pool, ok := database.Pool(db)` returns the
same pool. Release borrowed connections and close rows before shutdown.
Call `database.Close(db)` once when the application stops. Closing the
underlying `*sql.DB` also closes pgxpool.

The SQL adapter holds zero idle connections so native callers can borrow
the full pool. Keep this setting at zero. Configure connection limits and
expiry through Cicadel settings. Use `database.Health` or `pool.Stat()` for
physical connection counts. The adapter's `sql.DB.Stats()` reports SQL
checkouts and the configured open limit.

Compare a standard GORM join, a GORM query with a single statement clone
and a typed scan on the same 20 chirps and authors. Set
`CICADEL_TEST_DATABASE_URL` to a disposable PostgreSQL server with permission
to create databases, then run the benchmark from the framework repository.

```sh
go test -run '^$' -bench BenchmarkChirps -benchmem ./database
```

The adapter adds work to each GORM checkout. Compare both GORM and native
paths for your workload. This query benchmark excludes HTTP, JSON encoding
and concurrency. Measure those separately before estimating server capacity
or peak memory usage.
