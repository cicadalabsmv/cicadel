# Testing applications and installable apps

Cicadel tests are ordinary Go tests in `*_test.go` files. The `apptest` package
removes setup repetition without bypassing your application's security or lifecycle.

There is no second test language and no hidden registry. Dependencies are explicit.
The same tests work with `go test`, editors, race detection, coverage, fuzzing and
AI coding agents. The PostgreSQL fixture lives in
`github.com/cicadalabsmv/cicadel/pkg/apptest/postgres`.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/topics/testing/index.md.
Add application tests for [feature] using the matching Cicadel apptest API.
Exercise real routes, validation, permissions and CSRF. Use an isolated
fixture for database behavior. Run the tests and report any skips.
```

## Write your first test

```go
func TestIndex(t *testing.T) {
    t.Parallel()
    app := apptest.New(t, apptest.Settings(), []cicadel.App{notes.New()})
    client := apptest.NewClient(app)
    client.Get(t, "/notes/").Status(t, 200).JSON(t, `{"app":"notes"}`)
}
```

- `apptest.Settings()` returns fresh settings that ignore the environment. The
  allowed host is `testserver` and secure cookies are on. Change the returned
  value before you build the app to test other configurations.
- `apptest.New` registers cleanup before startup. It runs the real application
  startup and checks, and uses the test's context for its lifetime. It closes the
  app with a separate, bounded context.
- Build fresh app factories and dependencies in every test.
- `apptest.Check` is the two-instance lifecycle smoke test for installable app authors.

### Start comes before requests

An application serves requests only after `Start`. Before that, `ServeHTTP`
answers every request with `503 Application is not running`. `apptest.New` calls
`Start` for you. An application you built another way needs it too:

- **A project build.** `project.Build` returns a `management.Manager` whose
  application is not started; `runserver` starts it. In a test, call
  `apptest.FromManager`:

  ```go
  func TestHome(t *testing.T) {
      manager, closeProject, err := project.Build(t.Context())
      if err != nil {
          t.Fatal(err)
      }
      app := apptest.FromManager(t, manager, closeProject)
      apptest.NewClient(app).Get(t, "/").Status(t, 200)
  }
  ```

  `FromManager` starts the application and closes it at cleanup, then runs the
  cleanup functions you pass. It fails the test when `Start` fails.
- **Your own `cicadel.New`.** Call `app.Start(ctx)` and check its error before
  the first request, and `app.Close(ctx)` at cleanup.

`project.Build` reads the environment, including `DATABASE_URL`. Point it at a
migrated test database, for example with `t.Setenv` in a test that is not parallel.

## Run, discover and diagnose

Run these from a project directory with the matching `cicadel` CLI installed:

```sh
go test -list . ./...
cicadel test --report test-results.json -- -race -coverprofile=coverage.out ./...
cicadel test --strict --require-integration --report test-results.json -- -race ./...
cicadel test -- -json ./... > test-events.jsonl
go test -count=1 -run '^TestArticle$/^other_author$' ./apps/articles
go tool cover -func=coverage.out
```

Install the project's matching CLI with
`go install github.com/cicadalabsmv/cicadel/cmd/cicadel@VERSION`. Inside the framework
repository, use `go run ./cmd/cicadel test ...` instead.

How `cicadel test` behaves:

- Framework flags go before `--`. Go flags go after it.
- It defaults to `-count=1 -timeout=2m` and `./...`. Your own Go flags can
  override the count and timeout.
- It streams output and exits with a failure status on build or test failures.
- It atomically replaces the JSON report, even when tests fail. The report
  directory must already exist.

### The JSON report

| Field | Contents |
| --- | --- |
| `version` | `1`, the report schema version |
| `tests` | Outcomes of named tests and subtests |
| `packages` | Package outcomes |
| `skipped` | Count of named skips |

Parent tests and subtests each get a record. So the count is not a count of
independent scenarios. Keep the JSON events too when you need detailed failure logs.

> [!WARNING]
> Test output can contain the payloads you supply. Use synthetic data and treat
> reports and logs accordingly.

### Strict mode and integration

- `--strict` fails if any named test skips or if no named tests run. Use it for
  verification, not for `-list` or benchmark-only runs.
- `--require-integration` sets `CICADEL_TEST_REQUIRE_INTEGRATION=1`. Helpers that
  use `apptest.RequireEnv` then fail instead of skipping when a prerequisite is missing.
- Strict mode also catches ordinary `t.Skip` calls in application tests.

A missing database must never count as verified integration coverage.

### Nested modules and fuzzing

Like `go test`, `./...` covers only the current module. Run the command separately
in each nested module, including `contrib/migrations`. Go fuzzing usually targets
one package and one fuzz target. Use the standard Go flags for that.

## HTTP clients

Each `apptest.NewClient` has its own cookie jar. Requests run in process through
your handler at `https://testserver`. There is no listener and no network access.

```go
alice, bob := apptest.NewClient(app), apptest.NewClient(app)
alice.SubmitForm(t, "/login", "/login", url.Values{
    "username": {"alice"}, "password": {"test password"},
}).Redirect(t, http.StatusSeeOther, "/")
bob.Get(t, "/private/").Status(t, http.StatusUnauthorized)
alice.JSON(t, "POST", "/api/notes", map[string]string{"title":"hello"}).Status(t, 201)
```

- Nothing is disabled. Authentication, CSRF, request limits, host checks and
  middleware all run.
- Redirects stay responses, so you can assert the status and location.
- Cookies respect path, domain, expiry and the secure flag.
- You can set an explicit request host to test host validation. Other URL
  origins are rejected.

### Requests and assertions

| API | What it does |
| --- | --- |
| `Request(t, method, path, body, headers)` | Any method, headers or multipart form (canonicalizing header keys). Buffers at most 4 MiB and closes the body. |
| `Get`, `Post`, `Put`, `Patch`, `Delete`, `PostForm`, `JSON` | Focused request helpers sharing the client's cookie jar. |
| `PostMultipart(t, path, fields, files...)` / `SubmitMultipart(t, page, action, fields, files...)` | Builds a `multipart/form-data` request writing `csrf_token` before file parts so `security.CSRF` peeks it without consuming uploads. |
| `Client.Cookies()`, `Client.Cookie(name)` | Inspect cookies currently stored in the client's jar. |
| `Response.HTTP` | The headers and status. |
| `Response.Body` | The body as reusable bytes. |
| `Status`, `Header`, `HeaderContains`, `NoHeader`, `Contains`, `NotContains`, `Redirect`, `JSON`, `Cookie` | Assertions that report failures at the caller. |
| `DecodeJSON` | Decodes into a typed value and rejects trailing values. |

JSON assertions ignore whitespace and object key order. Array order and number
spelling still matter: `1` differs from `1.0`. Numbers lose no float64 precision.

### CSRF tokens

CSRF stays on in tests. Get a token the way a browser does: from a page the
client loads in its own session.

| API | What it does |
| --- | --- |
| `CSRFToken(t, page)` | GETs `page` and returns the token it rendered, from the hidden `csrf_token` field (`form.CSRF`) or the `X-CSRF-Token` value in `hx-headers` (`layout.Page` with `Props.CSRFToken`). Fails the test on a non-2xx page or a page without a token. |
| `SubmitForm(t, page, action, values)` | Loads `page`, adds its token as `csrf_token` to a copy of `values` and posts the form to `action`. |

```go
token := alice.CSRFToken(t, "/notes/new")
alice.Request(t, "DELETE", "/notes/7", nil, http.Header{"X-CSRF-Token": {token}}).Status(t, 204)
bob.PostForm(t, "/notes", url.Values{"csrf_token": {token}}).Status(t, 403) // another session
```

A token belongs to one client's session. Logging out destroys the session, so
fetch a new token afterwards. Use `PostForm` without a token to test rejection.

### Live servers and lower-level requests

`Client.Do` takes a standard `*http.Request`. Use it for cancellation, an explicit
host or large bodies. You must close the response body.

When testing real wire-level HTTP or TLS behavior—such as `response.Stream`,
`HEAD` body suppression, `security.IsHTTPS`, or socket-level cookie jars—use
`apptest.StartServer(t, app)` or `apptest.StartTLSServer(t, app)` with
`apptest.LiveSettings()`:

```go
app := apptest.New(t, apptest.LiveSettings(), []cicadel.App{notes.New()})
srv := apptest.StartTLSServer(t, app)
srv.Get(t, "/notes/").Status(t, 200)
```

Each live server binds an ephemeral `127.0.0.1` port, owns a cookie-aware
`*http.Client` that trusts its test TLS certificate and does not auto-follow
redirects, and shuts down gracefully on `t.Cleanup`.

## Choosing a test database in v0.7

`go test ./...`, `cicadel test` and the test stage of `cicadel verify` use
the same Go fixtures. `apptest.NewDatabase(t)` creates an empty SQLite file
in the test's temporary directory. `apptest.MigratedDB` and `StartProject`
apply recorded history. Each test gets a separate database, and multiple
pools opened with its URL see the same data. The driver works with CGO disabled.

Run the suite twice to check parity. In the second command, supply a PostgreSQL
administrator URL through the environment.

```sh
env -u CICADEL_TEST_DATABASE_URL -u CICADEL_TEST_REQUIRE_INTEGRATION go test ./...
CICADEL_TEST_DATABASE_URL="$TEST_POSTGRES_URL" go tool cicadel test --strict --require-integration
```

A new CRUD or fullstack app includes a reviewable initial migration. Run
`go mod tidy` after creating the project. With no local configuration,
development verification uses in-memory SQLite for system checks. Deployment
verification always uses the configured settings.

Use PostgreSQL for River, advisory locks, full-text search, grouped queries,
row-lock contention and [unsupported migration operations](migrations.md#sqlite-provider-contract).
Explicit `postgres.New(t)` calls still skip without a test URL and fail
when integration is required. The fixtures never borrow `DATABASE_URL`.

## PostgreSQL isolation and query budgets

Set `CICADEL_TEST_DATABASE_URL` to a **dedicated test PostgreSQL server**. Its role
needs `CREATEDB`.

> [!WARNING]
> This is an administrator connection, not an application database for the fixture
> to truncate. The fixture creates a random database from `template0` and drops
> only that database at cleanup.

The fixture needs PostgreSQL 13+ for forced cleanup. It never falls back to
`DATABASE_URL`. `postgres.New` returns an empty database; it never syncs a schema.

### A migrated database in one call

`apptest.MigratedDB` creates the isolated database and applies the apps' recorded
migrations, exactly as `manage.go migrate` does. Use it for store and repository
tests that need tables and no HTTP stack:

```go
func TestNoteStore(t *testing.T) {
    t.Parallel()
    db := apptest.MigratedDB(t, notes.New())
    store := notes.NewStore(db)
    if err := store.Create(t.Context(), "first"); err != nil {
        t.Fatal(err)
    }
}
```

- It returns a `*gorm.DB`. The database is dropped when the test ends.
- Pass every app whose migrations the schema needs, such as
  `accounts.Descriptor()` for a foreign key to users. Apps without migrations are
  ignored.
- It applies River's job tables when an app declares jobs.
- Any migration error fails the test. So does a call with no migrations.
- Without `CICADEL_TEST_DATABASE_URL` the fixture uses SQLite. With
  `--require-integration`, a missing URL fails the test.

When the test also needs the fixture's URL or query capture, create the fixture
and call `apptest.Migrate(t, fixture.DB, apps...)`:

```go
func TestCreateArticle(t *testing.T) {
    t.Parallel()
    fixture := postgres.New(t)
    apptest.Migrate(t, fixture.DB, articles.New(fixture.DB))
    // Seed typed fixtures after migration, checking every returned error.
    db, queries := postgres.Capture(fixture.DB)
    s := apptest.Settings()
    s.DatabaseURL = fixture.URL
    app := apptest.New(t, s, []cicadel.App{articles.New(db)})
    client := apptest.NewClient(app)
    queries.Reset() // exclude startup/setup from the request budget
    client.Get(t, "/articles/").Status(t, 200)
    queries.AssertMax(t, 3)
}
```

### Order and cleanup

1. Create the database fixture first.
2. Then create the app, client and server resources.
3. Give every extra connection `fixture.URL`: session stores, workers and migrations.

Go runs cleanup in reverse registration order. So workers and application pools
close before the fixture drops the database.

- Do not share database fixtures between parallel tests.
- Cleanup failures fail the test.
- Killing the process can prevent cleanup. Disposable CI servers are still a good fit.

### Transactions

`postgres.Transaction(t, db)` starts a transaction and rolls it back at cleanup.
Inject that transaction into every code path under test. Do not commit it.

Connections opened elsewhere cannot see uncommitted fixtures. Use a fresh database
for tests that involve commits, concurrent connections, constraints or workers.

### Query budgets

`postgres.Capture(db)` returns a private GORM session and a concurrency-safe query
recorder. It does not change the original session's logger. Inject the returned session.

- `Snapshot`, `Reset`, `AssertCount`, `AssertMax`, `AssertNoFailures`,
  `TotalDuration` and `SlowQueries(threshold)` support exact counts, error
  checks and latency budgets.
- Failed statements count.
- SQL text and arguments are not kept.
- Wait for background work before you assert or reset.

The recorder is a GORM query budget, not a global SQL audit. It does not see raw
`database/sql` calls, other sessions or transaction control statements.

## Project harness, CRUD and site smoke checks

For whole-project tests against `project.Build`, `apptest.StartProject` (or its
alias `apptest.Project`) replaces manual database, environment, migration, and
startup boilerplate in one call:

```go
func TestTasksResource(t *testing.T) {
    // Do not call t.Parallel(): StartProject configures DATABASE_URL via t.Setenv.
    h := apptest.StartProject(t, project.Build)
    service := accountstest.NewService(t, h.DB)
    anon := h.NewClient()
    limited := h.NewClient()
    accountstest.CreateAndLogin(t, limited, service, "viewer@example.com", "strong-password-1")

    admin := h.NewClient()
    accountstest.LoginStaff(t, admin, service, "editor@example.com", "strong-password-2",
        "tasks_task.view", "tasks_task.add", "tasks_task.change", "tasks_task.delete")

    apptest.AssertCRUD(t, apptest.CRUDSpec{
        BasePath:            "/tasks/",
        AnonClient:          anon,
        UnauthorizedClient:  limited,
        Client:              admin,
        CreateForm:          url.Values{"title": {"Ship release"}},
        UpdateForm:          url.Values{"title": {"Ship release v2"}},
        InvalidForm:         url.Values{"title": {""}},
        ExpectCreatedText:   "Ship release",
        ExpectUpdatedText:   "Ship release v2",
        CheckOptimisticLock: true,
        MaxQueries:          4,
    })

    apptest.AssertSiteSmoke(t, admin, "/", "/tasks/")
}
```

- `StartProject(t, buildFn, opts...)` creates a disposable `apptest.NewDatabase(t)`
  database, sets `DATABASE_URL`, `CICADEL_DEBUG=true`,
  `CICADEL_SECURE_COOKIES=false`, `CICADEL_ALLOWED_HOSTS=testserver`, and
  `CICADEL_SECRET_KEY` (if unset) plus `ProjectOptions.Env` overrides, builds
  the project, runs `migrate` (unless `SkipMigrate` is true), starts the app via
  `FromManager`, and runs `syncpermissions` if registered. Because it calls
  `t.Setenv`, do not call `t.Parallel()` in the same test.
- `h.Client()` shares one default client; `h.NewClient()` creates an isolated
  client per user. Both attach `observability.QueryStats` to every request so
  `h.QueryStats()`, `h.AssertMaxQueries(t, max, fn)`, and
  `ProjectOptions.MaxQueriesPerRequest` enforce per-request query budgets.
- `AssertCRUD` (or `h.AssertCRUD`) exercises anonymous rejection, 403
  unauthorized checks, CSRF rejection without a token, empty list 200, create
  GET 200 and POST 303 redirect, optional invalid-form 422, detail 200, edit GET
  200 and POST 303, optional stale `_version` 409 conflict, delete POST 303,
  optional query budget checks, and 404 on deleted/missing IDs.
- `AssertSiteSmoke` and `AssertSiteSmokeWithOptions` crawl same-origin
  `<a href="...">` links up to `SmokeOptions.MaxDepth` / `MaxPages`, asserting
  every visited internal page returns 200 (or redirects internally to 200),
  renders a non-empty `<title>` (`RequireTitle`), and includes a `csrf_token`
  input in every `<form method="post">` (`RequireFormCSRF`).
- `accountstest.CreateAndLogin`, `accountstest.LoginStaff`, and
  `accountstest.LoginSuperuser` create users through `accounts.Service`,
  optionally grant permissions with cleanup revocation, and sign the
  `*apptest.Client` in through `/accounts/login`.

## Browser E2E testing and workflow specs

For real-browser verification without Node.js, use `pkg/apptest/e2e`. It drives
Cicadel's pinned headless Chrome over pure-Go CDP against an isolated ephemeral
loopback server, providing multi-role contexts (`LoginAs`, `WithRoleContext`),
auto-waiting strict semantic locators (`ByRole`, `ByLabel`, `ByText`,
`ByTestID`, `page.Kit()`), automatic runtime and DOM health monitoring, and
browser-level security assertions (`AssertPrivateNoStore`,
`AssertAnonymousRedirects`, `AssertTenantIsolated`, `AssertRoleDeniedRoute`).

```sh
go tool cicadel e2e install
go tool cicadel e2e test --race
go tool cicadel e2e record
go tool cicadel e2e gallery --serve
```

`cicadel e2e test` runs with `CICADEL_E2E_VIDEO=0` (0ms `Beat`, zero `ffmpeg`
requirement). `cicadel e2e record` turns the same tests into chaptered per-role
H.264 MP4 review reels and a static HTML gallery. See
[workflow specs and browser E2E testing](workflows-and-e2e.md) for the full
requirement spec contract, role catalog generator (`cicadel workflows`), and
E2E API reference.

## Fixtures and side effects

Keep domain fixture functions in `_test.go` files. Give them typed inputs and
explicit defaults, and return the objects they create. Use fresh dependencies per
test and `t.Cleanup`. Avoid global settings, global registries and environment
changes in parallel tests.

Framework components already expose side effects you can assert:

| Side effect | How to test it |
| --- | --- |
| Email | Create `box, sender := apptest.NewMail()` (wrapping `mail.Capture`) and assert `AssertCount`, `AssertLast`, `AssertSentTo` or `Messages()`. |
| File storage | Inject `storage.NewLocal(t.TempDir(), limit)` and register its `Close` with cleanup. |
| Cache | Call `apptest.NewCache(t)` for a fresh isolated `*cache.Client` per test. |
| Management commands | Give `management.Manager.Output` a `bytes.Buffer`, run `Manager.Run(t.Context(), args)`, then assert errors, output and saved state. |
| Background jobs | Assert queued jobs with `apptest.EnqueuedJobs[T]` (or `apptest.Enqueued[T]` inside a test transaction). Run one kind with its worker via `apptest.RunJobs`, or every installed app's workers via `apptest.RunWorkers`. See [Background jobs](#background-jobs) and [test jobs](extensions.md#test-jobs). |

There is no implicit privileged login and no automatic CSRF bypass. Test
unauthorized, forbidden, invalid-input and cross-user cases next to the successful
ones. Check what was actually saved and sent, not only the HTTP status.

### Background jobs

Jobs are River jobs in PostgreSQL, so tests use the same backend as production:
a fresh `postgres.New` fixture with `jobs.Migrate` applied. Nothing is faked.
Enqueue through the application, then assert and run what it committed.

```go
fixture := postgres.New(t)
if err := jobs.Migrate(t.Context(), fixture.SQL); err != nil {
    t.Fatal(err)
}
// Build the app with fixture.DB and a jobs.NewProducer(fixture.SQL) producer.
client.SubmitForm(t, "/signup", "/signup", url.Values{"email": {"ada@example.com"}}).Status(t, 201)

waiting := apptest.EnqueuedJobs[WelcomeArgs](t, fixture.SQL)
// waiting[0].Args.Email == "ada@example.com"
done := apptest.RunJobs(t, fixture.SQL, &WelcomeWorker{Mail: capture})
// done[0].State == rivertype.JobStateCompleted; assert capture.Messages()
```

| API | What it does |
| --- | --- |
| `EnqueuedJobs[T](t, db)` | Jobs of `T`'s kind that are available, scheduled or retryable, oldest first, with decoded `Args`. Jobs from a rolled-back transaction are absent. |
| `RunJobs(t, db, worker)` | Works each waiting job of that kind once, synchronously, through River's executor, and commits each result. Scheduled jobs run now. Returns the updated rows. A worker error fails the test with `t.Errorf` and leaves the job waiting for a retry. |

Jobs that a worker enqueues wait for the next `RunJobs` call. Do not start a
real `jobs.NewWorker` on the same database in the same test. To test one
worker's failure, snooze or cancel paths in isolation, use River's
`rivertest.NewWorker` directly.

### Factories

`apptest.Factory[T]` builds models from typed defaults. `Defaults` receives a
sequence number starting at 1, so unique columns stay unique. Overrides run after
the defaults, in order.

```go
var users = apptest.Factory[accounts.User]{Defaults: func(n int) accounts.User {
    return accounts.User{Username: fmt.Sprintf("user%d@example.com", n), PasswordHash: "!", Active: true}
}}

func TestStaffPage(t *testing.T) {
    db := postgres.New(t).DB // apply the real migrations first
    staff := users.Create(t, db, func(u *accounts.User) { u.Staff = true })
    others := users.CreateN(t, db, 3)
    unsaved := users.Build()
    // ...
}
```

- `Create` inserts with GORM through the session you pass (a fixture database or
  `postgres.Transaction`) and fails the test on error. It returns the saved model.
- `Build` returns an unsaved value. `Next` returns a sequence number on its own.
- A factory is safe for concurrent use. Sequence numbers are shared by every test
  that uses the same factory value.
- GORM inserts a column's default for a zero value when the field has a `default`
  tag. Update such a field after `Create` when a test needs the zero value.

For larger seed sets, load JSON fixtures with
`fixtures.Load(ctx, db, app.Models(), ...)`. See
[fixtures and seed data](migrations.md#fixtures-and-seed-data).

## Workflow for AI agents

Generated projects, apps and installable packages include starter tests that run.
For generated projects and packages, an agent should:

1. Find existing tests and public APIs. Identify the behavior and the failure mode.
2. Add a minimal regression test. Run it against the broken behavior to prove it fails.
3. Make the change. Rerun the targeted test, then the package tests.
4. Run the full suite with race detection, real integration prerequisites and strict
   reporting. Inspect failed **and skipped** outcomes. Run each nested module separately.
5. Check coverage for missed behavior. Add boundary, authorization, rollback and
   failure-path cases. A coverage percentage alone does not prove correctness.
6. Report the exact commands and limits. Never weaken assertions, disable security,
   auto-accept snapshots or use mocks in place of a claimed database integration check.

Use deterministic values and synchronization instead of sleeps. Fuzz parsers,
normalizers, routing and validation with standard Go fuzz targets. Keep failing
inputs in Go's corpus.

These tools help agents write reliable tests. They do not guarantee that generated
tests are complete or correct.

## Components

With the default CSS workflow, install the pinned Tailwind CLI once with
`go tool cicadel ui css install`. Then, in generated projects:

```sh
go tool cicadel ui build
go tool cicadel ui check --json
```

- The source check runs offline. It compiles tests without running them.
- `manage.go check` separately validates the registered libraries and assets.
- Test component behavior with `apptest` HTTP assertions and ordinary Go tests.
- For focused checks, render with `(ui.Renderer{}).Render(t.Context(), content)`.

You need no separate component test language or snapshot tool. See
[the component authoring loop](component-ui.md#exact-authoring-and-verification-loop).

### In the framework repository

- Run the independent `examples/component-library` module separately. Its
  generated-consumer test installs real versioned modules outside the checkout and
  checks explicit overrides and compiled operation.
- The Tailwind and scaffold documentation tests need the installed Tailwind tool.
  Run `go run ./cmd/cicadel ui css install` before the root suite. Tests never
  download it for you.
- `TestComponentAuthoringGuide` extracts the guide's file-marked code blocks into a
  fresh starter. It generates markup and CSS, type-checks, and runs the HTTP,
  escaping and contract tests under the race detector.
- `TestStarterTailwind` checks that the shipped stylesheet is real, up-to-date
  compiler output.

## Accounts, mail and logging

Run `contrib/accounts` as its own module:

1. `ui build` and `ui check --json`.
2. `go test -race ./...` with `CICADEL_TEST_DATABASE_URL` set to the disposable
   PostgreSQL server.
3. `sh verify-host.sh`.
4. Vet, build and vulnerability scanning.

The exact commands are in `.github/workflows/accounts.yml`.

The root scaffold suite tests `startproject` in a separate module. It needs the
same integration prerequisites.

No test delivers external email. SMTP tests use isolated loopback servers and test
certificates. Logging alerts use an in-memory outbox.
