package scaffold

const testingGuide = `# Testing

Run go test ./... for ordinary development. Tests are standard Go *_test.go files;
use subtests, t.Parallel(), fuzz tests, and explicit dependency injection.

Install the matching framework CLI with go install github.com/cicadalabsmv/cicadel/cmd/cicadel.
Run cicadel test --report test-results.json -- -race -coverprofile=coverage.out ./...
For CI use --strict --require-integration before --report to fail on skips or no tests.
Native machine-readable events: cicadel test -- -json ./...
List tests: go test -list . ./...
Replay one failure: go test -count=1 -run '^TestName$/^case$' ./path/to/package

Use apptest.New with apptest.Settings and fresh app factories. apptest.NewClient
runs the real middleware, keeps cookies per user, and leaves redirects observable.
Never disable CSRF/auth middleware to make a happy-path test pass; obtain tokens
through the application's public flow and test rejection cases too.

An application answers 503 "Application is not running" until Start has run.
apptest.New starts it. For whole-project tests against project.Build call
apptest.StartProject(t, project.Build) (which provisions an isolated database,
sets safe test env vars via t.Setenv, runs migrations, starts the app, and
syncs permissions) and seed users with accountstest.NewService(t, h.DB).
Because StartProject calls t.Setenv, do NOT call t.Parallel() in a test (or
parent test) that calls StartProject; use apptest.New + postgres.New /
apptest.MigratedDB for parallel tests. For custom builds, call
apptest.FromManager(t, manager, closeProject).

apptest.NewDatabase(t), MigratedDB and StartProject use a temporary SQLite
file by default. CRUD and fullstack apps ship an initial recorded migration.
Set CICADEL_TEST_DATABASE_URL to run the same tests on PostgreSQL.
For PostgreSQL-only features use apptest/postgres.New(t). Set CICADEL_TEST_DATABASE_URL to a
DEDICATED TEST SERVER with CREATEDB privileges. The fixture creates a random
empty database and drops only that database at cleanup. Apply real migrations
with apptest.Migrate(t, fixture.DB, apps...), or get a migrated *gorm.DB in one
call with apptest.MigratedDB(t, apps...) for store and repository tests. Then
inject fixture.DB into your app; use fixture.URL for other pools.
Construct the database before the application so cleanup runs in reverse order.
postgres.Capture records query counts on the injected GORM session for budgets.

AI workflow: discover existing tests; write a regression that fails before the fix;
run the narrow test; implement; run package tests; run race/full integration checks;
inspect the report's failures AND skips. Never claim skipped coverage passed.
Assert externally visible behavior, persisted data, permissions, and side effects.
Use typed fixture functions in _test.go; avoid global state, sleeps, production
credentials, snapshots that are blindly updated, and tests that repeat implementation.
Do not place secrets or personal data in test payloads or output artifacts.

For component changes in a generated project, run go tool cicadel ui css install
once, then go tool cicadel ui build and go tool cicadel ui check --json. Tailwind is
the default; its compiler is standalone, pinned, and not needed at server runtime.
Commit generated Go/CSS with their sources. Use go tool cicadel dev for automatic
rebuild/restart, or restart runserver after rebuilding manually.
Component authoring: https://github.com/cicadalabsmv/cicadel/blob/main/docs/component-authoring.md

Full APIs and recipes: https://github.com/cicadalabsmv/cicadel/blob/main/docs/testing.md
`
