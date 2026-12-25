# Performance baseline

Reproduce the baseline benchmarks with:

```sh
CICADEL_TEST_DATABASE_URL='postgres://USER:PASSWORD@localhost/cicadel_test?sslmode=disable' go run ./benchmarks -n 2000 -c 16
go test ./pkg/urls ./pkg/templates -run '^$' -bench . -benchmem
CICADEL_TEST_DATABASE_URL='postgres://USER:PASSWORD@localhost/cicadel_test?sslmode=disable' go test ./benchmarks -run '^$' -bench BenchmarkORM -benchmem
```

The test ran on an Apple M4, macOS arm64, 10 logical CPUs, Go 1.26.10, and local PostgreSQL 18.4. The recorded PostgreSQL build string and runtime metadata are in the JSON. Each HTTP workload used 2,000 requests, 16 concurrent clients, keepalive, a loopback HTTP server, and no TLS. Client, server and database shared the machine. Database pooling used 10 open / 5 idle connections. The read workload selected 20 rows from 100 seeded records and rendered escaped HTML. The write workload performed one insert transaction per request. Its GET-based mutation handler is benchmark-only and must never be deployed as an application endpoint.

Each run reports throughput, p50/p95/p99 latency and errors. The recorded runs had zero errors. The direct-dispatch microbenchmark measured roughly 124 ns/op for named routing versus 120 ns/op for the standard mux, both with 224 B/op and 5 allocations/op, including the test recorder. A simple escaped template rendered at about 323 ns/op, 352 B/op and 9 allocations/op. These are single-run observations, not regression thresholds.

The HTTP baseline ordering is noisy: additional middleware appeared faster in this short run due to startup/warm-cache/scheduling effects. Do not infer that middleware improves performance. Use longer repeated runs, randomized workload order, separate load generators, stable database datasets, and statistical comparison before making capacity or speedup claims. Sessions, authenticated writes, TLS, tracing exporters, network delay, and a Django comparison are not part of this baseline. A Django comparison is deferred until equivalent application and deployment configurations can be maintained fairly.

The measurements support keeping the standard mux and a thin naming layer. The database and template path deserves application-specific profiling before optimizing routing. No universal acceptable overhead target is set from this development-machine sample.

## Compiled component measurements

The component implementation benchmarks compare minimal rendered HTML against
the existing template benchmark and measure source-to-Go compilation separately
from runtime template parsing. Request-owned buffers and diagnostic frames add
measured cost; no speedup or production throughput claim is made.
