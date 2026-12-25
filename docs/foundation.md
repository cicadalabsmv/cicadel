# Application foundation

The application foundation covers project/app scaffolding, settings,
registration and lifecycle, routing, management commands, checks, and local
rebuild/restart. Its public APIs follow the
[stability guarantee](releases.md#stability-guarantee).

## Projects and upgrades

`cicadel startproject DIRECTORY example.com/project` creates an ordinary Go module,
`manage.go`, typed project settings, explicit `project/apps.go`, root routes,
compiled components, embedded CSS and request tests. `startapp NAME [DIRECTORY]`
creates model, view, route, migration and test files. Names and module paths are
validated before writing. Existing destinations are never intentionally replaced.
`startpackage` is the independently distributable-app scaffold.

Keep models in `apps/notes/models.go`, split them into multiple files in that Go
package, or move them to `apps/notes/models/` with `package models` and import that
package explicitly. Do not keep duplicate model declarations in both layouts.
There is no runtime discovery. Register owned models with `ModelOf` in the app's `Models()` list. `makemigrations` and `generatequeries` consume that same registry. Handwritten SQL also belongs to recorded history with reviewed historical metadata.
Neither startup nor reload calls AutoMigrate or applies migrations.

For upgrades, pin the intended framework version with `go get`, run `go mod tidy`,
read release notes, and generate a reference project in a new directory. Compare
it with your project and merge deliberate changes. Generation does not rewrite
existing settings, models, components or migration history. Run the matching
`go tool cicadel ui build`, `ui check --json` and project tests before deployment.
See [the upgrade policy](releases.md) and [model migrations](migrations.md).

## Configuration and registration

Settings precedence is defaults, typed project assignments, then explicit
environment overrides. Every operational field has a documented override in
[operations](operations.md). Invalid values fail without printing their contents.
`settings.LoadWith` accepts an injected lookup for tests; it never changes the
process environment. Loaded and constructed applications own their allowed-host
slices. Settings formatting and structured logging redact DatabaseURL; directly
logging that field or serializing arbitrary application secrets bypasses this
protection.

Package settings are ordinary typed constructor options, passed explicitly from
`project/apps.go`. Validate them in the constructor or a registered check; do not
introduce a shared untyped registry or mutate another app's settings. A new factory
call must allocate fresh lifecycle state for each test or application.

App descriptors are copied at construction. Registration rejects duplicate labels,
missing dependencies, cycles, incompatible manifest versions and contribution
collisions. Dependency ordering is stable. Startup runs checks before acquiring
resources. Successful hooks and a failing hook's returned cleanup run in reverse
order on failure. Successful startup is idempotent; closed applications cannot
restart. Close follows HTTP drain and attempts every cleanup even when one fails.
Hooks must honor context deadlines and must not recursively call Start or Close.

Routes use typed `urls.Route` values and standard HTTP handlers. `urls.Include`
applies namespaces and prefixes; reversal validates parameters. App middleware
wraps only that app's routes, in declaration order. See [the application API](api.md)
and [installable lifecycle contracts](installable-apps.md).

## Management commands

`go run manage.go help` lists built-in, project and namespaced app commands in
sorted order. `help COMMAND` or `COMMAND --help` shows its description without
running checks, startup hooks or the command. Add descriptions through
`App.CommandHelp` or `Manager.CommandHelp`; descriptions must reference registered
commands. Project names are lowercase identifiers with optional hyphens and
underscores; app commands remain `app:command`. Collisions are errors.

### App command names

An app declares commands by local name. The framework registers each one as
`<app>:<command>`, using the app's `Name`. So the `seedqueen` command of an app
named `queen` runs as:

```sh
go run manage.go queen:seedqueen
```

```go
func New() cicadel.App {
    return cicadel.App{
        Name:        "queen",
        Commands:    map[string]cicadel.Command{"seedqueen": seedQueen},
        CommandHelp: map[string]string{"seedqueen": "Create the default queen."},
    }
}
```

- The prefix keeps two apps from claiming the same name. It is not optional.
- Commands in `Manager.Commands` belong to the project and have no prefix.
- `go run manage.go help` lists every command with its full name.

An unknown name fails with a hint. A bare app command name suggests the
namespaced command, and a near miss suggests the closest names:

```text
unknown management command "seedqueen" (did you mean "queen:seedqueen"?)
unknown management command "migrat" (did you mean "migrate"?)
```

`help` runs in the offline build, before a database is opened, so register
project commands there too. The standard project's `Build` passes
`AccountCommands(nil)` and `AccountCommandHelp()` in every branch; `createuser`
and `createsuperuser` report that they need the database when the build has no
accounts service.

Runtime commands execute after checks/startup and receive cleanup on success or
failure. Explicit `App.BuildCommands` run without database validation or runtime
hooks. Constructors and the generated project's Build function still run before
Manager.Run; a project that opens a database during construction needs its
configuration even for help. Offline tools should use a separate construction
path when that distinction matters.

Custom commands receive an unmodified argument slice and context. Use Go's
`flag.NewFlagSet(name, flag.ContinueOnError)`, choose an explicit output writer,
and return `management.UsageError{Err: err}` for invalid flags or arguments.
Handle `flag.ErrHelp` as success. Return ordinary errors for execution failures.
Do not call os.Exit inside commands, because it bypasses lifecycle cleanup.

`management.ExitCode(err)` defines 0 for success/help, 2 for usage errors, 130 for
context cancellation, and 1 for execution/configuration failure. Generated
manage.go and the framework CLI use it. Existing entry points can adopt the same
helper. The exit status of `go run` itself is Go's launcher status; build an
executable to observe the application's exact status directly.

## Structured system and deployment checks

Legacy `App.Checks` continue to return errors. New `App.SystemChecks` register
`SystemCheck{Deployment: bool, Run: func(context.Context) []CheckMessage}`. Each
message has a local ID, severity (`info`, `warning`, `error`), concise Message and
optional Hint. IDs must be lowercase contribution identifiers and unique within
one check invocation. The framework qualifies them as `app:check:id` and rejects
invalid results. Diagnostics are ordered by app dependencies, sorted check names,
and the check's returned message order. Keep messages and hints free of secrets.

Ordinary startup fails on error diagnostics; warnings and information do not
block startup. Deployment-only checks run only on explicit request. Checks must
be read-only, must honor cancellation, and must not start background services.

```
go run manage.go check
go run manage.go check --deploy --fail-level warning
go run manage.go check --deploy --json
```

`check --skip-db` runs every check except the database checks and needs no
database or `DATABASE_URL`. Without it, an unreachable database is reported as a
`database:connection` error beside the other findings. See
[check before deploying](operations.md#check-before-deploying).

`--deploy` additionally checks debug mode, secure cookies and explicit allowed
hosts, and runs package deployment checks. `--json` emits a diagnostic array,
including on check failure. `--fail-level` selects the minimum failing severity;
it defaults to error. Database provider requirements are included in management
checks. These checks cannot certify a reverse proxy, external TLS, backups or
production infrastructure; those remain deployment responsibilities.

## Development rebuild and restart

Install the matching CLI and the pinned CSS compiler once, then run:

```
go tool cicadel ui css install
CICADEL_DEBUG=true CICADEL_SECURE_COOKIES=false go tool cicadel dev
```

In v0.7 development builds, open the URL printed by the CLI. The CLI owns
the loopback listener throughout the session. Each child runs the ordinary
`runserver` command on a private ephemeral port. Requests keep their public
Host, forwarding headers, Origin and htmx context. A TCP readiness probe
precedes the switch to a new child. The old child then receives an interrupt
and has time to finish requests. Interrupt or SIGTERM stops the supervisor.

| Option | Default | Purpose |
| --- | --- | --- |
| `--dir` | `.` | Project containing `go.mod` and `manage.go` |
| `--addr` | Process `CICADEL_ADDRESS`, then `127.0.0.1:8000` | Public loopback host and port. Use `127.0.0.1:0` for an available port. |
| `--interval` | `30ms` | Polling interval. One quiet poll groups related edits. Increase this for large trees. |
| `--hold-timeout` | `15s` | How long an application request waits during startup or rebuilding |
| `--shutdown-timeout` | `10s` | Grace period before a retired child is killed |

The CLI hashes file contents and chooses the work for each batch of edits.

- CSS edits rebuild configured Tailwind CSS and replace same-origin stylesheet
  links after the new CSS loads. Without `ui.css.json`, keep using your own
  CSS build process. The CLI never installs tools during a build.
- Static assets under `project/static/` and `apps/<app>/static/` are served
  locally with `Cache-Control: no-store`. The proxy recognizes authored and
  hashed names under the local static URL. Non-CSS changes reload the page.
  Neither fast path restarts Go. External CDN URLs bypass the proxy.
- Component changes (`.templ` and `.tsx`) regenerate markup and CSS before
  compilation. Go edits refresh CSS for utility classes. Changes to `.env`,
  migrations and other application inputs also rebuild the executable. No
  migrations run automatically. The child's address overrides `.env`.
- Tests ending in `_test.go`, Markdown, `docs/`, hidden paths except the root
  `.env`, `bin`, `dist`, `vendor`, `node_modules` and nested modules are ignored.
  Keep databases, logs and runtime output outside the watched tree. Symlinks
  inside watched sources are rejected. Restart for shell environment changes.

During `starting` or `rebuilding`, requests wait for the new generation.
A timeout returns HTTP 503. A compiler or child startup failure releases
waiters immediately with HTTP 503 and a diagnostic page. Send
`Accept: application/json` for an `error` object with `state` (`build_error`
or `startup_error`), `message` and available file, line, column and excerpt.
Generated Go errors point to the owning component declaration. Fix the
source or configuration and save to retry. A public port conflict still
fails the command immediately.

The CLI reserves `/_cicadel/dev/` for a same-origin script, stylesheet and
event stream. Full HTML pages load the external client. HTMX requests skip injection.
Open tabs show errors and reload after recovery. The default CSP works
unchanged. Diagnostics redact known secrets and dotenv values, but source
and logs may contain sensitive data. Keep the listener private. Production
`go build` and `manage.go runserver` include no development proxy or client.

### Inspect a running dev server

Use another terminal in the project directory. Each command also accepts
`--dir DIRECTORY` and `--json`.

```sh
go tool cicadel dev status --wait --min-gen 2 --settle-ms 350 --json
go tool cicadel dev errors --kind runtime --since-seq 0 --limit 50
go tool cicadel dev logs --stream app --level error --limit 200
go tool cicadel dev requests --status-min 400 --path-prefix /cart --limit 100
```

Read `ready_generation` before an edit, then wait for the next number.
Every published generation counts, including CSS and static updates.
`--wait` waits up to 15 seconds for the requested generation to stay ready
for the settle interval. A build or startup failure returns immediately.
Check `state`, `error` and `timed_out` in the result.

The supervisor keeps the most recent 512 log lines, 512 requests, 64 build
or startup failures, 128 runtime errors and 256 browser events in memory.
List responses contain a `logs`, `requests` or `errors` array. Results are
the newest matching entries in ascending sequence order. Use the last
`seq` with `--since-seq` to exclude entries already seen. Old entries can
expire. Sequences survive a clear or a child restart and reset when the
supervisor exits. Request records omit all headers, query strings and
bodies. Runtime errors cover proxied 5xx responses. Panic frames require
a matching `X-Request-ID` and a JSON or text slog stack on child stdout or
stderr. Generated component frames map to their owning declarations when
the source mapping is available.

The browser reports exceptions, rejected promises, console errors and
warnings, resource failures, failed fetch and XHR requests and htmx errors
to the local supervisor. Each tab can send 50 events per second, up to
16 KiB each. The client ignores development endpoints. Expand the corner
badge on a failed page or htmx request for the runtime inspection command.
Use [debug error pages](error-pages.md#local-debug-pages) for source context.
Avoid logging sensitive data, even locally. Redaction covers known secret
values and common credential fields but cannot identify arbitrary private data.

### Local control API

The CLI reads a mode `0600` JSON file at
`<UserCacheDir>/cicadel/dev/<sha256(absDir)>.json`. The hash uses the
canonical absolute project path. The file contains `pid`, `url`, `token`,
`dir` and `started_at`. The supervisor removes its file on graceful shutdown.
Keep the token private. Use the printed loopback address or localhost on
the bound port. Cross-origin browser requests are rejected, including
requests from other local ports.

All paths below use the prefix `/_cicadel/dev/`. Send
`Authorization: Bearer <token>` on these operations.

| Method and path | Behavior |
| --- | --- |
| `GET status?wait=15s&min_gen=2&settle_ms=350` | Snapshot or wait for readiness. Omit `wait` for immediate status. |
| `GET errors?kind=all&since_seq=0&limit=50` | Filter by `all`, `build` (including startup), `startup`, `runtime` or `browser`. |
| `GET logs?since_seq=0&limit=200` | Optional `level` and `stream` (`app` or `build`). |
| `GET requests?since_seq=0&limit=100` | Optional `status_min` and `path_prefix`. |
| `GET inspect` | Run the ready executable's `describe --json` once per generation on demand. |
| `POST restart` | Queue a full rebuild and child restart. Use `rebuild=false` to reuse a ready binary or `clear_buffers=true` to clear history first. |
| `POST mcp` | Connect a local [Streamable HTTP MCP client](ai.md#streamable-http-mcp). |
| `POST browser/screenshot`, `browser/snapshot`, `browser/check`, `browser/interact` | Run [browser checks](ai.md#browser-checks). Direct interaction can change application data even when MCP is read-only. |
| `POST clear` | Clear diagnostic history while preserving the current build state. |

Only the browser client's `GET client.js`, `GET client.css`, `GET events`
(server-sent events) and `POST telemetry` (JSON) work without a token.
The same loopback, Host and origin checks apply to these requests.

## Acceptance evidence

- `settings`: every operational override, malformed-value secrecy, copied host
  configuration, redacted formatted/structured diagnostics and fuzz boundaries.
- Root application tests: route composition, dependency ordering, descriptor
  isolation, partial-start cleanup, cancellation, readiness, HTTP shutdown and
  structured check validation/deployment selection.
- `management`: command collisions, offline/runtime lifecycle, deterministic help,
  check flags, severity thresholds, usage status and cancellation status.
- `internal/devserver`: request holding across real executable rebuilds, CSS and static
  updates, browser diagnostics, startup recovery, content-hash boundaries and
  forced shutdown/reaping of an unresponsive child.
- `internal/scaffold`: generated project/app tests and an outside-source-tree
  executable exercise help, JSON checks, deployment rejection and exact exit codes;
  existing generated-consumer tests verify component and package integration.

The applicable repository workflows verify generated files, PostgreSQL integration,
race checks, vet, fuzz targets, vulnerability scans and builds, including nested
modules. External security review and beta adoption are not claimed by these tests.

Local verification on 2026-11-02 used Go 1.26.10 and PostgreSQL 18.4. The required
commands from `ci.yml`, `accounts.yml`, `formsets.yml` and
`migration-installables.yml` passed, including strict PostgreSQL/race coverage,
all eight configured fuzz runs, generated-source checks, nested-module vet and
vulnerability scans. Release CLI builds passed for Linux and macOS on amd64 and
arm64. The root suite was rerun after the final watcher fixes. These results cover
local checks; they do not claim an external review or a published release.
