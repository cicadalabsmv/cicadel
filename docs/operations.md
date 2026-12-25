# Deploy your application

Build one executable, configure it with environment variables, run migrations as
a separate step and start the server. This page covers settings, migration safety
and the security work your application owns.

> [!NOTE]
> Released APIs follow the [stability guarantee](releases.md#stability-guarantee).
> Security behavior is covered by automated tests; your application still owns
> the deployment checks on this page.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/howto/operations/index.md.
Prepare this application for [deployment target]. Build its executable and
embedded assets, validate production configuration, and plan migrations and backups.
Keep secrets out of source. Run checks and verify readiness before reporting success.
```

## Build and run

From your application directory:

```sh
export CICADEL_DEBUG=false
export CICADEL_SECURE_COOKIES=true
export CICADEL_ALLOWED_HOSTS=app.example.com
go tool cicadel ui build
go build -trimpath -o bin/server .
bin/server check --deploy --json
# When this application has database migrations or jobs:
bin/server migrate
bin/server runserver
# In a separate process, when apps declare jobs:
bin/server worker
```

- Templates, migrations and static files are embedded in the executable.
- Run migrations as a separate deployment step. `migrate` also applies River's
  job queue schema when an app declares jobs.
- `worker` runs background jobs; see [jobs](extensions.md#jobs). Run it as its
  own process, from the same executable.
- `check --deploy --json` prints structured deployment diagnostics, like Django's
  `check --deploy`.
- The example Dockerfile builds a non-root executable image.

See [the foundation guide](foundation.md) for custom checks, command flags and
statuses, and the development rebuild/restart workflow.

## Settings

Settings apply in this order, later ones winning:

1. Typed defaults.
2. Project assignments.
3. Environment overrides.

Production requires debug off, allowed hosts and secure cookies. Debug mode does
not show exception details to clients.

Invalid values fail validation without printing their contents.
`settings.LoadWith` supports isolated test overrides and copies the allowed-host slice.

### Environment variables

| Variable | Value |
| --- | --- |
| `DATABASE_URL` | PostgreSQL connection URL. Supply it as a secret. |
| `CICADEL_SECRET_KEY` | Signing key. Generate it with `cicadel secretkey` and supply it as a secret. |
| `CICADEL_SECRET_KEY_FALLBACKS` | Old keys during rotation. See [signed tokens](signing.md). |
| `CICADEL_ADDRESS` | Listen address. |
| `CICADEL_DEBUG` | Debug mode. |
| `CICADEL_ALLOWED_HOSTS` | Comma-separated exact hosts, without ports. |
| `CICADEL_SECURE_COOKIES` | Secure cookie flag. |
| `CICADEL_STATIC_URL` | A local path such as `/static/` or an `https` CDN prefix. See [static files](static-files.md). |
| `CICADEL_TRUSTED_PROXIES` | Addresses of your reverse proxy. See [behind a proxy](#behind-a-proxy). |
| `CICADEL_HSTS_SECONDS`, `CICADEL_SECURE_REDIRECT`, `CICADEL_CONTENT_SECURITY_POLICY` | HTTPS policy. See [security headers](security-headers.md). |
| `CICADEL_CACHE_URL` | Empty for a per-process memory cache, or a `redis://` / `rediss://` URL. Supply it as a secret. See [cache backends](cache.md#choose-the-backend). |
| `CICADEL_MAX_BODY_BYTES` | Request body limit, as a decimal integer. |
| `CICADEL_MAX_OPEN_CONNS`, `CICADEL_MAX_IDLE_CONNS` | Open and idle connection limits per pool. Both default to 25. |
| `CICADEL_CONN_MAX_IDLE_TIME` | Idle connection timeout. Defaults to `5m`. Set `0` to disable idle expiry. |
| `CICADEL_SKIP_DEFAULT_TRANSACTION` | Defaults to `true`. Set `false` to restore GORM's implicit write transactions. See [database tuning](performance.md#postgresql-connection-pool-and-gorm-settings). |
| `CICADEL_JOBS_QUEUES` | Worker queue sizes, such as `default=20,mail=5`. Names must be queues apps declare. See [jobs](extensions.md#jobs). |
| `CICADEL_READ_TIMEOUT`, `CICADEL_WRITE_TIMEOUT`, `CICADEL_IDLE_TIMEOUT`, `CICADEL_SHUTDOWN_TIMEOUT`, `CICADEL_CONN_MAX_LIFETIME` | Go durations such as `15s` or `30m`. |

### Development `.env` file

Generated projects call `settings.LoadDotenv(".env")` at the start of `manage.go`,
so a `.env` file in the directory you run `manage.go` from (the project root) supplies
development variables.

`startproject` writes a commented `.env.example` beside `manage.go`. It sets
`DATABASE_URL`, `CICADEL_SECRET_KEY`, `CICADEL_DEBUG`, `CICADEL_SECURE_COOKIES` and
`CICADEL_ALLOWED_HOSTS`, and lists the optional variables as comments. Copy it and
edit the copy:

```sh
cp .env.example .env
go tool cicadel secretkey   # paste the output after CICADEL_SECRET_KEY=
go run manage.go check --skip-db
```

- `CICADEL_SECRET_KEY` must be 32 to 1024 bytes long. `check` reports any other length.
- Commit `.env.example`. The generated `.gitignore` excludes `.env` and `.env.*`
  and keeps `.env.example`.
- When you add a setting to the project, add it to `.env.example` too.

A `.env` file looks like this:

```sh
# .env — never commit it; the generated .gitignore excludes it.
DATABASE_URL='postgres://USER:PASSWORD@localhost/myapp?sslmode=disable'
export CICADEL_DEBUG=true
CICADEL_SECURE_COOKIES=false
CICADEL_SMTP_PASSWORD="quoted \"value\" with\ttab" # comment
```

- **Real environment wins.** A variable already set in the environment, even to an
  empty value, is never overridden by the file.
- **Missing file is fine.** Without `.env`, startup uses the environment alone.
- **Format.** One `KEY=value` per line, with an optional `export ` prefix, blank lines
  and `#` comments. Unquoted values are trimmed and end at ` #`. Single-quoted values
  are literal. Double-quoted values support `\n`, `\r`, `\t`, `\"`, `\\` and `\$`.
  Values stay on one line.
- **Nothing is expanded or run.** `$VAR`, `${VAR}`, `$(command)` and backticks stay
  literal text.
- **Errors.** An invalid line stops startup with its line number; the value is never
  printed, and no variable from that file is set.

Production should supply real environment variables or secrets from the platform and
not ship a `.env` file. Keep `.env` out of container images, for example in
`.dockerignore`. `settings.ParseDotenv` parses the same format without touching the
environment.

### Default limits

| Limit | Default |
| --- | --- |
| Request body | 1 MiB |
| Header/read timeout | 15 seconds |
| Write timeout | 30 seconds |
| Idle timeout | 60 seconds |
| Shutdown deadline | 10 seconds |
| Open database connections | 10 |
| Idle database connections | 5 |
| Connection lifetime | 30 minutes |

Tune these for your workload and database capacity.
Give a long-running route, such as an LLM chat or a document export, its own
write deadline with `timeouts.Write`; see
[Long-running routes](request-limits.md#long-running-routes).

Handlers must honor request cancellation. The shutdown deadline closes any
remaining HTTP connections. Close the application’s database connection pool
after the server stops.

## Static files

The executable serves static files at content-hashed `/static/<app>/` URLs.

To use a CDN instead:

1. Run `go run manage.go collectstatic DIR`.
2. Upload the output.
3. Set `CICADEL_STATIC_URL=https://…/` and switch traffic.

See [static files](static-files.md).

## Behind a proxy

Terminate TLS at a reverse proxy. Set `CICADEL_TRUSTED_PROXIES` to the proxy's
addresses.

- Cicadel then honors `X-Forwarded-For` and `X-Forwarded-Proto` from those peers.
- It ignores them from any other peer.
- It never trusts `Forwarded` or `X-Forwarded-Host`.

Keep the original allowed `Host`. HSTS, the HTTPS redirect and the content security
policy are covered in [security headers](security-headers.md).

### Transport security and post-quantum TLS 1.3

Configure production transport layers for TLS 1.3 with hybrid post-quantum key exchange to protect traffic against Harvest-Now-Decrypt-Later (HNDL) recording:

- **Reverse-proxy TLS termination:** Enforce TLS 1.3, enable hybrid ML-KEM key exchange (`X25519MLKEM768` / `SecP256r1MLKEM768`), and prefer `TLS_AES_256_GCM_SHA384`.
- **PostgreSQL:** Set `sslmode=verify-full` on `DATABASE_URL` and any database aliases. Cicadel enforces TLS 1.3 by default when TLS is enabled (with `sslminprotocolversion=TLSv1.2` as an explicit escape hatch for legacy servers). Configure PostgreSQL with `password_encryption = 'scram-sha-256'` and disable legacy `md5` authentication in `pg_hba.conf`.
- **Redis:** Use `rediss://` in `CICADEL_CACHE_URL`. Cicadel enforces TLS 1.3 by default on `rediss://` connections.
- **S3 object storage:** Use an `https://` endpoint. `contrib/s3` enforces TLS 1.3 by default on HTTPS endpoints (offering Go 1.26's hybrid ML-KEM key exchange first), avoids legacy `Content-MD5`, and uses SHA-256 checksums for multipart uploads.
- **SMTP and OIDC:** `mail.SMTP` and `contrib/accounts` OIDC back-channel requests enforce TLS 1.3 by default.

`bin/server check --deploy` warns when `DATABASE_URL` (or a database alias) omits `sslmode=verify-full` or sets `sslmode=disable`, or when `CICADEL_CACHE_URL` uses plaintext `redis://`.

## Sessions

| Starter | Session table |
| --- | --- |
| Articles example | `sessions` |
| Accounts starter | `accounts_browser_sessions`, owned by the package, from migration 002 |

Sessions:

- are shared across instances;
- rotate at login;
- expire after 12 hours, or after 30 minutes idle;
- are invalidated at logout.

The accounts browser bridge checks revocation and account availability on every
request. Custom user stores must implement their own revocation policy. A session
ID alone is not an object permission policy.

## Migration safety

Each app keeps its version history table. Checksums live in the shared migration
ledger. Recorded version dependencies decide the order. The canonical runner takes
a shared PostgreSQL advisory lock.

> [!WARNING]
> Run migration commands over a direct or session-pooled database connection. Do
> not use transaction-mode PgBouncer.

What happens on failure:

- A failed transactional migration rolls back its schema and data changes. It is
  not marked as applied.
- A nontransactional migration can leave partial changes. Inspect them and write
  an explicit repair. Never blindly rerun destructive statements.

### Before destructive changes

1. Take a database backup and test it.
2. Prefer expand, backfill, contract changes that work with both the old and new
   app versions.
3. Remember that Goose down migrations may be destructive.

Management commands use the checksum-aware runner. They roll back to an explicit
target only with reviewed history and a data-loss acknowledgement. When needed,
restore a tested backup or apply a reviewed forward repair.

Migration history is not a backup. The shared lock serializes migrations, but
separate migrations do not make a whole deployment atomic.

## Your security responsibilities

### Queries and responses

- Pass user values as GORM parameters. SQL fragments, ordering, table names and raw
  queries are not safe when you pass arbitrary user strings into them.
- Select columns explicitly for JSON responses. Never serialize password hashes or
  whole user models.

### Sessions and CSRF

Apply middleware in this order:

1. Session `LoadAndSave`.
2. CSRF.
3. Application authorization.

- Unsafe session-based requests need a `csrf_token` form field or an
  `X-CSRF-Token` header. This includes JSON writes.
- CSRF is checked only on routes that a CSRF middleware wraps. Generated projects
  cover the account and admin pages. Add `browser.Middleware` to each app of yours
  that changes data for a signed-in user. See
  [which routes CSRF covers](authentication.md#which-routes-csrf-covers).
- Session pages are sent with `Cache-Control: no-store`.
- Authentication rotates the session and the CSRF token.
- Secure cookies require HTTPS, except in explicit local development.
- Add gateway or application rate limits to login and other expensive endpoints
  before you expose them publicly.

### Permissions

Every object change needs a current permission check. The articles example
restricts changes by author ID, both before rendering and in the SQL `UPDATE`
condition.

- `security.RequireLogin` is low level. It only checks that a session exists.
- Accounts-backed routes use `browser.RequireLogin` with `browser.Middleware`.
  It resolves current account availability and revocation.
- The accounts package supplies password reset, password change and revocation.
  Verified recovery destinations, invitation policy and MFA integration stay
  application choices.

### Input and output

- The body limit also applies to forms.
- Multipart handlers must parse bounded input explicitly, remove temporary files,
  validate content and use the storage API instead of user-supplied paths.
- HTML templates escape ordinary strings. Trusted template types skip escaping.
  Use them only around developer-controlled content.
- Redirect helpers accept local absolute paths only.

## Check before deploying

```sh
go tool cicadel ui build
go tool cicadel ui check --json
go test -race ./...
go run manage.go check --deploy --json
go build -trimpath -o bin/server .
```

`check` connects to PostgreSQL by default. Two cases need no database:

- **`check --skip-db`** runs the settings, app and deployment checks and skips the
  database checks. It works with `--deploy` and `--json`, and without
  `DATABASE_URL`. Use it in a build step that has no database. It ends with
  `System checks passed (database checks skipped).`
- **An unreachable database** no longer hides other problems. When `DATABASE_URL`
  is missing or the connection fails, `check` still runs every other check. It
  adds a `database:connection` error with the cause and exits with a failure.

Projects generated before this behaviour get `--skip-db` automatically. To get
the second case, update `Build` in `project/application.go` as the
[changelog](../CHANGELOG.md) describes.

Run database integration tests against a disposable PostgreSQL database. Keep
secrets in your deployment configuration.

## Logging

`observability.NewLogger(observability.Logging{Output: os.Stderr, Format: "json"})`
builds a standard `slog.Logger`.

- Choose `text` for local development.
- Pass a `slog.LevelVar` to change the level at runtime.
- Set `AddSource` for caller locations.
- Use `observability.Logger(ctx, logger)` for request correlation. Pass the same
  logger to the request middleware.

Credential attributes are redacted by key before the optional `ReplaceAttr` hook
runs. Key redaction cannot clean free-form text, so never put credentials in
messages or errors. See [logging](logging.md).

## SMTP delivery

```go
mail.Sender{Transport: mail.SMTP{Address: "smtp.example.com:587"}}
```

This sends email over SMTP with:

- mandatory STARTTLS (TLS 1.3 by default) and certificate verification;
- context cancellation and a default 30-second deadline;
- plain text and HTML bodies encoded as MIME alternatives when both are present.

Supply credentials through secret configuration. Building a sender does not
contact the SMTP server.

Delivery errors go back to the caller. Retries must allow for uncertain delivery
after an SMTP connection failure. The application owns verified recovery destinations.

## Error tracking

Report failures from three places: request panics, failed or panicking jobs, and
error-level logs. Each has a hook, so any tracker fits. These recipes use
[Sentry](https://docs.sentry.io/platforms/go/) and
[OpenTelemetry](https://opentelemetry.io/docs/languages/go/); add the modules
you choose to your project with `go get`. Cicadel does not depend on them.

### Sentry

Initialize the SDK once in `project.Build`, before building the application, and
flush it when the process exits:

```go
import (
	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
	sentryslog "github.com/getsentry/sentry-go/slog"
)

if dsn := os.Getenv("SENTRY_DSN"); dsn != "" {
	if err := sentry.Init(sentry.ClientOptions{
		Dsn:         dsn,
		Environment: os.Getenv("SENTRY_ENVIRONMENT"),
	}); err != nil {
		return management.Manager{}, nil, err
	}
}
// In the close function Build returns:
sentry.Flush(2 * time.Second)
```

The web process. Put `sentryhttp` outermost so every request has its own hub.
Report the panics that `errorpages` recovers, because `sentryhttp` no longer sees
them:

```go
func GlobalMiddleware(s settings.Settings, logs *slog.Logger) []cicadel.Middleware {
	tracker := sentryhttp.New(sentryhttp.Options{})
	return []cicadel.Middleware{
		tracker.Handle,
		observability.Middleware(logs, nil),
		errorpages.Middleware(errorpages.Options{Debug: s.Debug, Page: ErrorPage, Logger: logs,
			Report: func(r *http.Request, recovered any, stack []byte) {
				hub := sentry.GetHubFromContext(r.Context())
				if hub == nil {
					hub = sentry.CurrentHub().Clone()
				}
				hub.RecoverWithContext(r.Context(), recovered)
			},
		}),
	}
}
```

The worker process. `Report` receives every failed attempt; River still retries
the job:

```go
func ReportJobFailure(ctx context.Context, f jobs.Failure) {
	hub := sentry.CurrentHub().Clone()
	hub.ConfigureScope(func(scope *sentry.Scope) {
		scope.SetTag("job.kind", f.Job.Kind)
		scope.SetTag("job.queue", f.Job.Queue)
		scope.SetContext("job", sentry.Context{"id": f.Job.ID, "attempt": f.Job.Attempt})
	})
	if f.Err != nil {
		hub.CaptureException(f.Err)
	} else {
		hub.RecoverWithContext(ctx, f.Panic)
	}
}

// In project.Build:
management.Manager{App: app, DB: db, Jobs: jobs.Options{Report: ReportJobFailure}}
```

Error-level logs. Add the Sentry handler as a named destination in
`project/logging.go`, next to stderr:

```go
level := new(slog.LevelVar)
logs, err := observability.NewLogging(observability.Config{
	Handlers: map[string]observability.HandlerConfig{
		"console": {Output: os.Stderr, Format: "json", Level: level},
		"sentry": {Level: slog.LevelError, Handler: sentryslog.Option{
			LogLevel: []slog.Level{slog.LevelError, sentryslog.LevelFatal},
		}.NewSentryHandler(context.Background())},
	},
	Root: observability.LoggerConfig{Level: level, Handlers: []string{"console", "sentry"}},
})
```

Cicadel redacts credential attributes before any handler sees a record, so the
tracker receives the same redacted fields as your logs. `sentryslog` sends the
records as Sentry Logs. Panic values and stacks can still contain data from
your code: keep secrets out of panic messages and errors.

### OpenTelemetry

Wrap requests in `otelhttp` and jobs in River's `otelriver` middleware, after
installing a tracer provider:

```go
import (
	"github.com/riverqueue/rivercontrib/otelriver"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

exporter, err := otlptracehttp.New(ctx) // reads OTEL_EXPORTER_OTLP_* variables
if err != nil {
	return management.Manager{}, nil, err
}
provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter))
otel.SetTracerProvider(provider)
otel.SetTextMapPropagator(propagation.TraceContext{})
// In the close function Build returns:
_ = provider.Shutdown(context.Background())

// Outermost global middleware:
otelhttp.NewMiddleware("http.server")

// Worker:
jobs.Options{Report: ReportJobFailure, Middleware: []rivertype.Middleware{otelriver.NewMiddleware(nil)}}
```

`otelhttp` and `otelriver` record failed requests and jobs on their spans. Put
`otelhttp` before `observability.Middleware` so the request log runs inside the
span.

## Deploy to Railway

This example deploys a Cicadel application to Railway. Build one image from
the project repository and run it as two services.

| Service | Start command | Pre-deploy |
| :--- | :--- | :--- |
| `web` | `/app/server runserver` | `/app/server migrate` |
| `worker` | `/app/server worker` | none |

Migrations run once per web deploy, before the new web containers take traffic.
A failed migration stops that deploy, and the old version keeps serving. Workers
deploy from the same commit. Make each migration work with the previous release
(expand, backfill, contract), because old and new code overlap during a deploy.

### Dockerfile

Commit generated `_templ.go` files and CSS (`go tool cicadel ui build`) so the
image needs only Go. Add this `Dockerfile` at the project root:

```dockerfile
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/server .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /app/server
ENV CICADEL_ADDRESS=0.0.0.0:8000
EXPOSE 8000
CMD ["/app/server", "runserver"]
```

Templates, migrations and static files are embedded, so the image contains one
executable that runs as a non-root user.

### Health check

Add a route in `project/urls.go` for the platform's health check:

```go
urls.Path("GET", "/healthz", "healthz", cicadel.Health(nil)),
```

It returns 204 once the application has started and 503 before. Railway calls it
when a deployment starts and switches traffic once it succeeds. Pass a check
function, for example one that pings the database, to also fail when a dependency
is down. Keep it fast: each check has a two-second deadline.

### Service configuration

Railway's `railway.json` config-as-code files are deprecated: new services cannot
use them and Railway stops reading them on 2026-12-01. Declare the services with
Railway's infrastructure as code in `.railway/railway.ts` instead (run
`railway config init`, then `npm install railway` for the authoring package):

```ts
import { defineRailway, github, postgres, project, service } from "railway/iac";

export default defineRailway(() => {
  const db = postgres("postgres");
  const env = {
    DATABASE_URL: db.env.DATABASE_URL,
    CICADEL_DEBUG: "false",
    CICADEL_SECURE_COOKIES: "true",
    CICADEL_ALLOWED_HOSTS: "app.example.com,healthcheck.railway.app",
  };
  const web = service("web", {
    source: github("owner/repo", { branch: "main" }),
    preDeploy: "/app/server migrate",
    start: "/app/server runserver",
    env: { ...env, PORT: "8000" },
    domains: ["app.example.com"],
  });
  const worker = service("worker", {
    source: github("owner/repo", { branch: "main" }),
    start: "/app/server worker",
    env,
  });
  return project("myapp", { resources: [db, web, worker] });
});
```

Review it with `railway config plan` and apply it with `railway config apply`.
Set `CICADEL_SECRET_KEY` as a Railway variable on both services, never in this
file. Then set the per-service build and health settings:

| Setting | `web` | `worker` |
| :--- | :--- | :--- |
| `build.builder` | `DOCKERFILE` | `DOCKERFILE` |
| `deploy.healthcheckPath` | `/healthz` | unset: it serves no HTTP |
| `deploy.restartPolicyType` | `ON_FAILURE` | `ON_FAILURE` |

```sh
railway environment edit --service-config web build.builder DOCKERFILE
railway environment edit --service-config web deploy.healthcheckPath /healthz
railway environment edit --service-config worker build.builder DOCKERFILE
```

Railway sends SIGTERM when it replaces a deployment. The web process then drains
HTTP requests and the worker finishes running jobs, each within
`CICADEL_SHUTDOWN_TIMEOUT`. Keep that timeout shorter than the time Railway waits
before it kills the old container.

### Variables

The services need these variables (the example above sets most of them):

| Variable | Value |
| :--- | :--- |
| `DATABASE_URL` | The PostgreSQL service's private-network URL (`db.env.DATABASE_URL`). |
| `CICADEL_SECRET_KEY` | From `go tool cicadel secretkey`, set as a Railway variable. |
| `CICADEL_DEBUG` | `false` |
| `CICADEL_SECURE_COOKIES` | `true` |
| `CICADEL_ALLOWED_HOSTS` | Your domain(s) plus `healthcheck.railway.app`, which Railway's health check uses as its host. |
| `CICADEL_TRUSTED_PROXIES` | The address range Railway's edge proxy connects from, so HTTPS and client addresses are recognized. Confirm it for your project before relying on it. |
| `PORT` | `8000` on the web service, so Railway routes to `CICADEL_ADDRESS`. |
| `CICADEL_JOBS_QUEUES` | Optional, on the worker: queue sizes such as `default=10,mail=5`. |

Size `CICADEL_MAX_OPEN_CONNS` so web replicas, worker replicas (each worker also
opens its own River pool) and the migration step together stay below PostgreSQL's
connection limit.

Before the first deploy, run the [checks](#check-before-deploying) locally,
including `check --deploy`.

## Related guides

- [Logging](logging.md): named handlers, error alerts and generated-starter configuration.
- [Jobs](extensions.md#jobs): workers, periodic jobs, queues and the enqueue pattern.
- [Email](email.md): attachments, envelopes and batch counts.
- [Authentication](authentication.md): accounts, sessions and recovery.
