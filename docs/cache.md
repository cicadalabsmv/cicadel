# Cache application data

The `cache` package stores expensive results as bytes for a limited time. Like
Django's `CACHES`, you name each cache and pick a backend for it.

`cache.Backend` is the context-aware interface that backends implement. You can
replace the backend without changing the code that uses it.

## Cache a value

```go
registry, err := cache.NewRegistry(map[string]cache.Alias{
    "articles": {Backend: app.Cache(), Namespace: "production:blog", Version: "v1"},
})
if err != nil { return err }
articles, err := registry.Lookup("articles")
if err != nil { return err }
err = articles.Set(ctx, "public:42", []byte("cached payload"), time.Minute)
```

Build the registry at startup. Then inject the clients into your apps.
`app.Cache()` is the backend chosen by `CICADEL_CACHE_URL`; see
[Choose the backend](#choose-the-backend).

## Choose the backend

`Application.Cache()` returns the backend named by `Settings.CacheURL`, which
`settings.Load` reads from `CICADEL_CACHE_URL`:

| `CICADEL_CACHE_URL` | Backend |
| --- | --- |
| empty (default) | `*cache.MemoryBackend`, 10 000 entries of up to 1 MiB, local to the process |
| `redis://` or `rediss://` URL | `*redis.Backend` from `cache/redis`, shared by every process |

```sh
export CICADEL_CACHE_URL='rediss://default:PASSWORD@cache.internal:6380/0?prefix=shop:'
```

Treat the URL as a secret: settings diagnostics print it as `[REDACTED]`, and
invalid URLs fail validation without echoing it. Any other scheme fails startup.
Use Redis whenever you run more than one process and need shared entries or
global [rate limits](request-limits.md#rate-limit-requests).

The application builds the backend in `cicadel.New` without contacting the
server and closes its connection pool in `Close`, which `Serve` calls on
shutdown. To fail readiness while Redis is down, check it in your health
handler:

```go
if b, ok := app.Cache().(*redis.Backend); ok {
    return b.Ping(ctx)
}
```

## Misses and errors

| Result | Meaning |
| --- | --- |
| `(nil, false, nil)` | A miss. |
| An error | An outage. Check it with `errors.Is`. |

On an error, you choose whether to fall back to the authoritative data source.
Cicadel never decides that for you.

> [!WARNING]
> Never use cache contents for session revocation, authorization decisions or
> distributed locking.

## The memory backend

`NewMemoryBackend(capacity, maxValueBytes)` is a bounded, concurrent backend that
lives in one process.

- It copies values in and out.
- Entries expire at the TTL boundary.
- When full, it evicts the oldest written entry.
- The existing `Memory` and `Store` APIs remain compatible.

Each instance is local to one application process. It does not coordinate with
other processes. Use the Redis backend when several instances must share entries.

## The Redis backend

Package `cache/redis` stores entries in Redis with
[go-redis](https://github.com/redis/go-redis). It implements `cache.Backend`
and `cache.Counter`.

- `redis.Open(url)` accepts `redis://` and `rediss://` (TLS) URLs, including
  the database number, credentials and go-redis query options such as
  `dial_timeout=2s` or `pool_size=20`. The extra `prefix` option, as in
  `?prefix=shop:`, is prepended to every key. Give each application sharing a
  Redis database its own prefix.
- `redis.New(client, prefix)` wraps a `*goredis.Client` you configured yourself.
  Closing the backend closes that client.
- Entries expire at the TTL boundary, like the memory backend. Redis stores
  expiry in milliseconds, so a sub-millisecond TTL rounds up to one millisecond.
- Misses return `(nil, false, nil)`; connection failures return errors.
- `Increment` runs `INCRBY` and sets the expiry only on a new key in one Lua
  script, so concurrent increments from any number of processes are atomic and
  an existing counter keeps its first expiry.
- There is no size bound per value or entry count. Configure `maxmemory` and an
  eviction policy such as `allkeys-lru` on a cache-only Redis.

```go
import "github.com/cicadalabsmv/cicadel/pkg/cache/redis"

backend, err := redis.Open(os.Getenv("CICADEL_CACHE_URL"))
if err != nil { return err }
defer backend.Close()
```

### Sessions in Redis

`(*redis.Backend).SessionStore()` returns an
[scs](https://github.com/alexedwards/scs) store on the same connection pool,
with keys under the backend prefix followed by `session:`. Pass it to
`security.NewSessions` instead of the PostgreSQL store:

```go
backend := app.Cache().(*redis.Backend)
sessions := security.NewSessions(backend.SessionStore(), true)
```

Session tokens are hashed before they reach Redis. Redis must keep sessions
until they expire, so use a server or database whose `maxmemory-policy` is
`noeviction` (or one that evicts only cache keys); an evicted session logs the
user out. The PostgreSQL store stays the default because it needs no extra service.

## Keys

The registry copies the alias map. Each alias hashes its name, namespace and
version together with your key into a length-framed SHA-256 key.

- Raw keys never reach the backend.
- Keys must be 1–1024 bytes.
- TTLs must be positive.
- Hashing does not encrypt values.

Put every variation into the logical key: tenant, locale, permission and
representation, where they apply.

## Invalidate entries

- `Delete` removes one logical key. Deleting a missing key succeeds.
- Changing `Version` selects a fresh key space. Old entries expire on their own.
  Every process must adopt the new version to agree on the active generation.
- There is deliberately no global flush.

Readers and writers in flight can race with a delete. Invalidation is not
transactional.

## Write a backend

A backend must:

- be safe for concurrent use;
- preserve byte ownership;
- implement positive TTLs;
- report operational errors.

Cancellation can race with a completed write. An error does not prove the change
was rolled back. The built-in backend checks cancellation before its short
in-memory operation. Network backends should pass the context to their transport.

## Atomic counters

`Client.Increment(ctx, key, delta, ttl)` adds to an integer counter in one
atomic step and returns the new value. A missing or expired key starts from
zero with the given TTL; an existing key keeps its expiry. Backends opt in by
implementing `cache.Counter`; `MemoryBackend` and the Redis backend do. Other backends return
`cache.ErrCounterUnsupported`. [Rate limiting](request-limits.md#rate-limit-requests)
uses these counters.

The memory backend keeps counters as signed 64-bit integers. `Get` and
`GetMany` return independent copies of the decimal ASCII value. An increment
that would overflow or exceed the value byte limit (including a minus sign)
fails and leaves the entry unchanged. A shard at capacity evicts its oldest
write. Incrementing a live entry preserves its place in that queue.

For indexed counters, choose a distinct application prefix and reuse the
series across requests. The identity and index are framed separately and
hashed with the prefix and alias. A long identity can exceed the ordinary
key length limit because the backend receives only the fixed-size digest.

For example, create `visits := client.CounterSeries("visits:")` at startup.
Call `visits.Increment(ctx, visitorID, dayIndex, 1, 48*time.Hour)` to count
a visit and `visits.Get(ctx, visitorID, dayIndex)` to read the count.
Use an `int64` day index and a stable string visitor ID.

## Consistency and batch operations

`Client` provides atomic and batch helpers alongside `Get`, `Set` and `Delete`:

| Method | Optional backend interface | Behavior |
| :--- | :--- | :--- |
| `Client.Add(ctx, key, value, ttl)` | `cache.Adder` | Atomically stores `value` only when `key` is absent or expired, returning `true` if stored and `false` otherwise. Returns `cache.ErrAddUnsupported` when the backend does not implement `Adder`. |
| `Client.Touch(ctx, key, ttl)` | `cache.Toucher` | Refreshes the TTL of an existing unexpired entry, returning `true` if found. Returns `cache.ErrTouchUnsupported` when the backend does not implement `Toucher`. |
| `Client.GetMany(ctx, keys)` | `cache.Batcher` | Fetches multiple keys in one round trip (`MGET` on Redis), returning only hits with copied slices. Falls back sequentially on backends without `Batcher`. |
| `Client.SetMany(ctx, items, ttl)` | `cache.Batcher` | Stores multiple entries with `ttl` (pipelined on Redis). Falls back sequentially on backends without `Batcher`. |
| `Client.DeleteMany(ctx, keys)` | `cache.Batcher` | Deletes multiple keys. Redis sends one `DEL` per group of up to 1,000 keys. Missing keys succeed. Falls back sequentially on backends without `Batcher`. |

Both `cache.MemoryBackend` and `cache/redis.Backend` implement `Backend`,
`Counter`, `Adder`, `Toucher` and `Batcher`. Verify custom backends with the
shared conformance suite in `cache/cachetest`:

```go
cachetest.Run(t, func(t *testing.T) (cache.Backend, func(time.Duration)) {
	return myBackend(t), advanceClock
})
```

## HTTP response and fragment caching

Package `cache/httpcache` provides safe per-view / site HTTP caching middleware
and server-rendered UI fragment caching backed by a `*cache.Client`.

```go
mw, err := httpcache.Middleware(publicCache, httpcache.Config{
	TTL:         5 * time.Minute,
	Vary:        []string{"Accept-Encoding"},
	IncludeHost: true,
})
```

To prevent private responses from leaking across callers, `httpcache.Middleware`
enforces these defaults:

- Caches `GET` and `HEAD` responses only.
- Bypasses requests carrying `Authorization`, `Cache-Control: no-store`, or
  `Cookie` (unless `AllowCookies: true` **and** a custom `Key` function is set).
- Never stores responses containing `Set-Cookie`, `Cache-Control: private` or
  `no-store`, `Vary: *`, status codes outside `StatusCodes` (default `200`), or
  bodies larger than `MaxBodyBytes` (default `DefaultMaxBodyBytes`, 1 MiB —
  oversized responses stream straight through).
- Builds length-framed cache keys (`httpcache.CacheKey`) and fails open on cache
  backend errors (calling `OnError` if set). Remove one entry explicitly with
  `httpcache.Invalidate(ctx, client, key)`.

To cache an expensive rendered `.templ` fragment:

```go
nav, err := httpcache.Fragment(r.Context(), publicCache, "nav:v1", 5*time.Minute, func(ctx context.Context) (ui.Content, error) {
	return ui.Fragment(navigationBar(items)), nil
})
```

## Ask your agent

```text
Read https://cicadel.dev/en/dev/topics/cache/index.md.
Cache [expensive read] in this application. Include tenant and permission
variation in the key, set a TTL, define invalidation after writes, and keep
the database authoritative. Test hits, misses and backend failures.
```

## Coalescing expensive loads

Create one `cache.NewLoader(client)` and reuse it. Then call
`loader.Get(ctx, key, ttl, load)`. The `load` function takes a context and returns
`([]byte, error)`.

- Hits skip the function.
- Concurrent misses for the same key share the first caller's function and TTL.
  Different keys load independently.
- An uncontended miss needs one cache read. If another load finishes between
  starting that read and claiming the key, the loader reads again to pick up
  any value written in the meantime.
- Successful loads fill the cache. Load and backend failures propagate, and callers can retry.
- Every caller gets its own copy of the result.

### Cancellation

Cancelling a caller stops only that caller's wait. The load keeps the first
caller's context values. It ends when every waiter cancels or the work finishes.

### Rules for load functions

- Honor cancellation.
- Never call back into the same loader and key.
- Use keys that include every authorization and tenant variation.
- Keep one load policy per loader.

Coordination is local to one loader instance, not across processes. Deletes and
concurrent writes keep the best-effort consistency described above.

## Bounded load execution

For request-serving apps, cap concurrent loads and give each one a deadline:

```go
loader := cache.NewBoundedLoader(client, 32, 5*time.Second)
```

Both limits must be positive.

- Hits still work at capacity.
- Callers that join an existing load share its slot.
- New misses at capacity get `cache.ErrLoaderBusy` immediately. Check it with
  `errors.Is` and choose your own retry or fallback.

The deadline covers any backend recheck, the load and the write. Functions and
backends must cooperate with cancellation.

An abandoned load keeps its slot until it actually returns. This stops repeated
cancelled requests from starting unlimited replacement goroutines.

> [!WARNING]
> A load function that ignores cancellation can use up every slot. Go cannot force
> it to stop.

`NewLoader` stays compatible and unbounded. Neither constructor provides
distributed admission control or transactional invalidation.

Race-tested evidence:

- `TestBoundedLoaderAdmissionAndAbandonedExecution` checks capacity rejection,
  abandoned-write prevention and slot reuse.
- `TestBoundedLoaderDeadline` checks deadline propagation and limit validation.
