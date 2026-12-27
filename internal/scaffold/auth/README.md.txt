# Cicadel project

This project includes compiled HTML account pages, database-backed browser
sessions, CSRF protection, password recovery, an account page and password changes.
The default design uses Tailwind CSS, dark surfaces and green lighting.

Copy `.env.example` to `.env` and edit it: it documents every variable, including
`DATABASE_URL` and `CICADEL_SECRET_KEY` (32 to 1024 bytes, from
`go tool cicadel secretkey`). Run `go run manage.go check --skip-db` to check the
configuration without a database, then `go run manage.go migrate`. For local HTTP use
`CICADEL_DEBUG=true CICADEL_SECURE_COOKIES=false`; production requires secure cookies,
HTTPS and `CICADEL_ALLOWED_HOSTS`. In production, set `sslmode=verify-full` on
`DATABASE_URL` (Cicadel enforces TLS 1.3 by default when TLS is enabled, with
`sslminprotocolversion=TLSv1.2` only if a legacy server requires it; configure
PostgreSQL for `scram-sha-256` and disable `md5` in `pg_hba.conf`), use `rediss://`
for Redis if configured, and terminate inbound HTTPS at a reverse proxy enforcing
TLS 1.3 with hybrid ML-KEM (`X25519MLKEM768` / `SecP256r1MLKEM768`) and
`TLS_AES_256_GCM_SHA384` preferred. Run `go run manage.go check --deploy` before
deploying. In development you may put these `KEY=value` lines
in a `.env` file in this directory: `manage.go` loads it at startup, variables already
in the environment win, and `.gitignore` keeps it out of Git. Production should set
real environment variables instead. Provision an account with
`CICADEL_USER_PASSWORD=... go run manage.go createuser VERIFIED_EMAIL` after confirming
that the account owner controls that email address. Passwords require 12–72 bytes.
Run `go run manage.go runserver` and open `/accounts/login`.

For a model-backed JSON resource, run `go tool cicadel startapp notes --api`, then `go run manage.go makemigrations notes --name initial` and `go run manage.go migrate`. The command adds the app to `project/apps.go` and its `/api/v1/` schema to `project/api.go`. Edit `apps/notes/api.go` for DTOs, permissions, object policy and allowed filters. Run `go run manage.go openapi docs/openapi.json` to write the contract and repeat with `--check` in CI. The generated API test uses real account tokens and `apptest.OpenAPISchema`.

The administration site is at `/admin/`, with accounts Users (`/admin/users/`)
and Groups (`/admin/groups/`) registered by default. Create its first user with
`CICADEL_USER_PASSWORD=... go run manage.go createsuperuser VERIFIED_EMAIL`: a staff
superuser. Other staff need the staff flag and group grants of `admin.Permission`
strings such as `posts.update`, which you can manage in `/admin/` or via
`accounts.Service`. Register your own models in `RegisterAdmin` in
`project/admin.go`. Every admin change is kept in the admin log (`/admin/log/`)
and on each object's history page.

For recovery configure `CICADEL_PUBLIC_URL` (an HTTPS origin), `CICADEL_MAIL_FROM`,
`CICADEL_SMTP_ADDRESS` (`host:port`), `CICADEL_SMTP_USERNAME` and
`CICADEL_SMTP_PASSWORD`. Delivery requires STARTTLS (TLS 1.3 by default) and valid certificates. Configure
The project counts login, recovery and registration attempts by address and
account using a bounded local cache; configure a shared counter backend for
multi-instance deployment. Schedule
`go run manage.go accounts:cleanup` to remove expired account tokens; the session
store performs its own cleanup. Configure logging in `project/logging.go`.

Browser sessions use the accounts database by default. Set
`CICADEL_BROWSER_SESSION_STORE=memory` only for process-local development;
sessions then disappear on restart. Configure
`CICADEL_BROWSER_SESSION_LIFETIME` (default `12h`) and
`CICADEL_BROWSER_SESSION_IDLE_TIMEOUT` (default `30m`) with Go durations.
Inside handlers wrapped by `browser.Middleware`, the shared `sessions` manager
supports `Put`, `Get`, `Remove` and `Pop` for small application session values.
Call `browser.Rotate(ctx)` after changing the current user's privileges.

Account lifetimes and the bcrypt cost are typed package settings set in Go by
`AccountOptions` in `project/accounts.go`. A deployment may override them with
`CICADEL_ACCOUNTS_SESSION_LIFETIME`, `CICADEL_ACCOUNTS_RECOVERY_LIFETIME`,
`CICADEL_ACCOUNTS_IDLE_TIMEOUT` (durations such as `12h`) and
`CICADEL_ACCOUNTS_BCRYPT_COST` (10–16). Generated projects use Argon2id;
`CICADEL_ACCOUNTS_ARGON_MEMORY`, `CICADEL_ACCOUNTS_ARGON_ITERATIONS` and
`CICADEL_ACCOUNTS_ARGON_PARALLELISM` tune its bounded cost. `go run manage.go apps` lists the
resolved values; `go run manage.go check` names an invalid key without printing it.

Google sign-in is built in. Create an OAuth client of type "Web application",
register `CICADEL_PUBLIC_URL` + `/accounts/oidc/google/callback` as its redirect URI,
and set `CICADEL_ACCOUNTS_GOOGLE_CLIENT_ID` and `CICADEL_ACCOUNTS_GOOGLE_CLIENT_SECRET`.
A Google account whose verified email matches an existing username signs in to that
account; signed-in users can also connect or disconnect Google on `/accounts`.
Google sign-in creates new accounts only with `CICADEL_ACCOUNTS_SOCIAL_SIGNUP=true`.

Public registration is available at `/accounts/register` when
`CICADEL_ACCOUNTS_REGISTRATION_ENABLED=true`, `CICADEL_SECRET_KEY` is set, and
the mail settings above are configured. New users remain inactive until they
open the emailed link and enter the password they registered with. Registering
an address that already has an account emails its holder a notice instead.
Email content is editable in `project/accounts.go`.
The project owns object permissions. `project/application.go` installs
`browser.LoginRequiredMiddleware("/accounts/login")` globally by default, so
every matched route requires an authenticated user unless explicitly marked
with `urls.LoginNotRequired(...)` (or `urls.LoginNotRequiredRoutes(...)`).
Built-in anonymous account routes (`/accounts/login`, `/accounts/recover`,
`/accounts/reset`, registration/verification, email confirmation, and OIDC
sign-in/callback), `/static/...` assets, and `/api/v1/` routes (which enforce
their own fail-closed JSON 401/403 authentication) work out of the box, while
unmatched 404/405 requests fall through to the router's error handlers. Run
`go run manage.go routes --json` to audit every route's `login_not_required`
flag. To disable global login enforcement, remove
`browser.LoginRequiredMiddleware("/accounts/login")` from `project/application.go`;
`/accounts`, `/admin/`, `flash`, and `/api/v1/` retain their own protections.

Other apps can use `browser.Middleware` (idempotent alongside
`LoginRequiredMiddleware`) and `browser.RequireLogin`; HTMLApp already owns
these protections for the account routes. CSRF is checked only on routes
wrapped by `browser.Middleware`: the account and admin pages by default. Add
`browser.Middleware` to the `Middleware` of each app whose routes change data
for a signed-in browser user, and put the token from `sessions.CSRFToken` in a
hidden `csrf_token` field. Bearer-token `/api/v1/` routes need no CSRF token.

Install the pinned CSS compiler once with `go tool cicadel ui css install`. After
editing components or styles run `go tool cicadel ui build` and
`go tool cicadel ui check --json`. Commit authored and generated files together.
Use `go test -race ./...`, `go run manage.go check`, and `go build -o bin/server .`.
Read DESIGN.md before building pages or components, and read TESTING.md before
adding database integration tests.

Accounts and formsets are core defaults composed through separately versioned modules,
released together with the framework at one version. go.mod pins all five modules;
upgrade them together (see the framework's releases and stability page). For framework
checkout development only, add replacements for `github.com/cicadalabsmv/cicadel` and its
`contrib/accounts`, `contrib/formsets`, `contrib/migrations` and `contrib/querygen`
modules (plus `contrib/docgen` and `contrib/s3` if the project uses them); never ship
machine-specific replacement paths.

Register local apps in project/apps.go, retaining formsets.App(). Register each app's models with ModelOf in Models(), then run `go run manage.go makemigrations APP --name initial`. Generation, `go run manage.go generatequeries` and `go run manage.go sqlmigrate APP MIGRATION` run offline. Review and commit generated files. Use `go run manage.go migrate plan`, `migrate`, `migrate APP TARGET`, `migrate verify` and `showmigrations [APP]` for the same registered history. `TARGET` is a version, descriptive name or `zero`; rollback needs `--allow-data-loss`. Configure historical references in project/migrations.go. Existing Goose-only databases require `migrate adopt` after reviewed import metadata is present; never rewrite applied SQL.

To consolidate local history, run `go run manage.go squashmigrations APP THROUGH --name NAME`, review and commit the bundle alongside originals, then deploy it. Once every known database has crossed the replacement, run `go run manage.go squashmigrations APP THROUGH --retire` against a fully migrated database. Commit the generated `.retire.json` manifest and deleted originals together. A partially applied older database must check out the pre-retirement release, finish migration, then use retired history. Rollback below the retained boundary requires the original files and a database backup. See the framework migration guide for rollout and recovery.

For a data migration, author Up and Down SQL against the recorded historical
schema, then run `go run manage.go makemigrations APP --name NAME --data-up-file
PATH --data-down-file PATH`. Use `--irreversible` instead of a Down file only
when the data cannot be restored. `--empty` records a no-op ordering migration.
See the framework's historical state and data migration guide for batch and
recovery rules.
