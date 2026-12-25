# Limit request bodies

Every request body is capped at `settings.MaxBodyBytes` (1 MiB by default,
`CICADEL_MAX_BODY_BYTES`). Raise the cap for one route, such as an upload, and
keep the small default everywhere else.

Import `bodylimit`, `ratelimit` and `timeouts` from
`github.com/cicadalabsmv/cicadel/pkg/middleware/<name>`. For example, use
`import "github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"`
for the per-route limit below.

## Upload routes raise their own limit

`forms/upload` uses the upload's `Config.MaxBytes` as the request's limit. No
other change is needed:

```go
upload.Middleware(func(*http.Request) (upload.Config, error) {
    return upload.Config{
        MaxBytes: 12 << 20, // a 10 MB file plus the form around it
        Fields:   []upload.Field{{Name: "slip", MaxBytes: 10 << 20}},
    }, nil
})
```

Each field keeps its own `Field.MaxBytes`.

## Other routes: `bodylimit.Limit`

Wrap a route handler, or add the middleware to `App.Middleware` for every route
of an app:

```go
urls.Route{
    Method:  "POST",
    Path:    "/imports",
    Name:    "imports:create",
    Handler: bodylimit.Limit(50 << 20)(http.HandlerFunc(createImport)),
}
```

`Limit` can raise or lower the default. Inside a handler, call
`bodylimit.Set(w, r, n)` instead.

## Rules

- A limit can change only before the body is first read. After that, `Set`
  returns `bodylimit.ErrBodyRead` and `Limit` answers 500, because the route's
  limit could not be applied.
- Reading past the limit fails with `*http.MaxBytesError`, and the server closes
  the connection after the response. Answer with 413 or a form error.
- CSRF middleware parses URL-encoded forms, so its reads count against the
  route's limit. Multipart bodies are only peeked; see below.
- `contrib/accounts` no longer caps every route under `Browser.Middleware` at
  8 KiB. The account pages keep their own 8 KiB bound.
- Handlers served outside a `cicadel.Application` have no adjustable limit.
  `Set` then wraps the body with `http.MaxBytesReader`, which can only lower an
  existing limit. Call `bodylimit.Apply` to install one.

## Multipart forms and CSRF

A plain HTML upload form needs nothing beyond the hidden token. Put it first:

```html
<form method="post" action="/documents" enctype="multipart/form-data">
  <input type="hidden" name="csrf_token" value="{ token }">
  <input name="title">
  <input type="file" name="doc">
  <button>Upload</button>
</form>
```

`security.Sessions.CSRF` (and so `contrib/accounts` `Browser.Middleware`) runs
before routing. For a `multipart/form-data` body without an `X-CSRF-Token`
header it calls `bodylimit.PeekReader` to inspect the start of the body. It reads at
most `security.MultipartCSRFWindow` (64 KiB), and never more than the current
limit. It then looks for the `csrf_token` field there. The peeked bytes are put
back, so:

- the route can still raise its limit with `upload.Middleware` or
  `bodylimit.Limit`;
- the handler parses the complete form with `upload.FromRequest`,
  `r.ParseMultipartForm` or `r.MultipartReader`.

The check fails closed with 403 when the token is missing, wrong, after a file
field or outside the window. Browsers send fields in document order, so a
hidden token at the top of the form always comes first. `ui/form.CSRF` renders
that hidden field. htmx requests keep sending the header.

Middleware can use `bodylimit.PeekReader(r, n)` to inspect the buffered prefix
through an independent reader. Use `bodylimit.Peek(r, n)` for a writable copy.
Both leave the prefix available to the handler and count it once against the
limit. Peek before reading the body. On a body installed by `Apply`, a peek
during an active read returns `bodylimit.ErrBodyRead`. For a wrapped or
unlimited body, peeking replaces `r.Body` and requires exclusive access.

Keep `MaxBodyBytes` small. Every form and JSON endpoint accepts that much
without asking.

## Rate-limit requests

`ratelimit` caps how often one client may call a route. It counts requests in a
[cache](cache.md) alias with atomic increments, so the alias backend must
implement `cache.Counter`. `cache.MemoryBackend` and the shared Redis backend
(`CICADEL_CACHE_URL=redis://...`, see [cache backends](cache.md#choose-the-backend)) do.

```go
limiter, err := ratelimit.New(ratelimit.Config{
    Cache:  limits,      // a *cache.Client from your cache registry
    Name:   "login",     // separates limiters sharing one alias
    Limit:  5,           // requests per window and key
    Window: time.Minute, // at least one second
})
if err != nil { return err }

urls.Route{Method: "POST", Path: "/login", Name: "accounts:login",
    Handler: limiter.Middleware(loginHandler)}
```

Add `limiter.Middleware` to `App.Middleware` to limit every route of an app.

### Keys

By default `ratelimit.ByIP` counts per client address. Behind a reverse proxy,
list the proxy in `settings.TrustedProxies`: the application then replaces the
peer address with the forwarded client before your middleware runs, and
clients cannot spoof it. IPv6 clients are grouped by their `/64` prefix.

Set `Key` to count something else. Return `false` to leave a request unlimited:

```go
Key: func(r *http.Request) (string, bool) {
    user, ok := currentUser(r)
    if !ok {
        return ratelimit.ByIP(r) // anonymous visitors by address
    }
    return "user:" + user.ID, true
},
```

To limit by a value only the handler knows, such as the account name in a
login form, call `limiter.Allow(ctx, key)` and check `Result.Allowed`.

The cache hashes the alias, limiter name, identity and window index together.
If you upgrade from a version that separately hashed oversized identities,
those counters start fresh. During a rolling upgrade, instances using the
two formats count those identities separately until the rollout finishes.
Ordinary IP and user ID keys keep their existing format.

### Responses

Every counted response carries `RateLimit-Limit`, `RateLimit-Remaining`,
`RateLimit-Reset` (seconds) and `RateLimit-Policy` (`5;w=60`). A rejected
request also gets `Retry-After` and a plain `429 Too Many Requests`. Set
`OnLimit` to render your own page; the headers are already set when it runs.

Rejected requests still count, so a client that keeps retrying stays limited.

### Windows

- **Fixed** (default): counts reset at each multiple of `Window`. A client can
  send up to twice the limit around a boundary.
- **Sliding** (`Sliding: true`): the previous window's count is weighted by how
  much of it still overlaps the last `Window`, which smooths that burst. It
  costs one extra cache read per request.

### Cache failures

If the counter fails, the middleware logs the error and answers `503`, so a
broken cache never silently removes the limit. To fail open instead:

```go
OnError: func(w http.ResponseWriter, r *http.Request, next http.Handler, err error) {
    slog.Warn("rate limit skipped", "error", err)
    next.ServeHTTP(w, r)
},
```

> [!NOTE]
> The memory backend counts per process. With several instances, each enforces
> its own limit; set `CICADEL_CACHE_URL` to Redis for a global limit.

## Long-running routes

The server ends any response that is still being written after
`settings.WriteTimeout` (30 seconds by default, `CICADEL_WRITE_TIMEOUT`).
Give one slow route, such as an LLM chat or a document export, its own
deadline with `timeouts.Write` and keep the default everywhere else:

```go
urls.Route{
    Method:  "POST",
    Path:    "/chat",
    Name:    "assistant:chat",
    Handler: timeouts.Write(5 * time.Minute)(http.HandlerFunc(chat)),
}
```

- The deadline counts from the start of the handler. `timeouts.Write(0)`
  removes it; the route then runs until the handler returns or the client
  disconnects. Prefer a bound, and honor `r.Context()` cancellation.
- `timeouts.Read(d)` does the same for `settings.ReadTimeout`, for a route
  that reads a slow request body. Combine it with `bodylimit.Limit` for
  large uploads.
- Inside a handler, call `timeouts.SetWrite(w, d)` or `timeouts.SetRead(w, d)`
  to extend a deadline after deciding the work is long, for example before
  each chunk of a stream.
- The override lasts for the current request only. The next request on the
  same connection gets the server defaults again.
- Deadlines reach the connection through `http.ResponseController`. Cicadel's
  response-writer wrappers implement `Unwrap() http.ResponseWriter`; a custom
  wrapper must do the same, or the override has no effect. Without a
  connection, as with `httptest.ResponseRecorder`, the middleware serves the
  request unchanged and `SetWrite` returns `http.ErrNotSupported`.
