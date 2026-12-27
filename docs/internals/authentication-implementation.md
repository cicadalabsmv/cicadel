# Browser authentication and the accounts starter

Cicadel has one core accounts service and two explicit HTTP adapters. Browser
applications use server-rendered HTML, server-side SCS sessions and CSRF checks.
API clients can use the JSON bearer adapter. Both adapters consult the same
PostgreSQL users, account sessions, recovery tokens, groups and permissions.
Disabling an account, resetting its password or revoking its sessions affects
both adapters. A browser never receives the account bearer token in HTML or JSON.

## Create the starter

From the framework checkout:

```sh
go build -o bin/cicadel ./cmd/cicadel
./bin/cicadel startproject /tmp/myapp example.com/myapp
cd /tmp/myapp
go mod edit -replace=github.com/cicadalabsmv/cicadel=/absolute/path/to/Cicadel
go mod edit -replace=github.com/cicadalabsmv/cicadel/contrib/accounts=/absolute/path/to/Cicadel/contrib/accounts
go mod edit -replace=github.com/cicadalabsmv/cicadel/contrib/formsets=/absolute/path/to/Cicadel/contrib/formsets
go mod edit -replace=github.com/cicadalabsmv/cicadel/contrib/migrations=/absolute/path/to/Cicadel/contrib/migrations
go mod edit -replace=github.com/cicadalabsmv/cicadel/contrib/querygen=/absolute/path/to/Cicadel/contrib/querygen
go mod tidy
export DATABASE_URL='postgres://USER:PASSWORD@localhost/myapp?sslmode=disable'
export CICADEL_DEBUG=true
export CICADEL_SECURE_COOKIES=false
go run manage.go migrate
CICADEL_USER_PASSWORD='a local account password' go run manage.go createuser owner@example.com
go run manage.go runserver
```

Use an email address whose ownership you have verified before provisioning the
account. This starter treats the stored username as that verified recovery
address. Requests cannot supply a separate delivery address. There is no public
registration endpoint or administrator panel. The service's `Create` API remains
available for application-owned provisioning and invitation workflows.

The framework and accounts module are private experimental sources without a
published accounts release. Local replacements are needed for checkout development;
pin actual published versions before distributing an application. No runtime
module fetching or automatic registration occurs. `startproject` always includes accounts, formsets and the standard migration workflow; runtime commands require PostgreSQL.

## Screens and actions

The default prefix is `/accounts`; `accounts.Pages.Prefix` can change it.

| Route | GET | POST |
| --- | --- | --- |
| `/accounts` | Signed-in account and session actions | — |
| `/accounts/login` | Login form | Rotate session and sign in |
| `/accounts/recover` | Recovery form | Deliver a reset link to the verified destination |
| `/accounts/reset` | Reset form with token | Consume the token once and replace the password |
| `/accounts/change-password` | Current/new password form | Replace password and revoke all sessions |
| `/accounts/logout` | — | Revoke current account session and destroy its cookie session |
| `/accounts/revoke` | — | Revoke all account sessions and sign out |
| `/static/accounts/app.<hash>.css` | Embedded compiled stylesheet, published through `App.Static` | — |

The default components are in `contrib/accounts/accountui`. Typed props and slots,
CSS, generated Go and the embedded stylesheet are delivered together. Layout uses
dark surfaces, lime controls and a green lighting panel, with a narrow-screen
layout, visible keyboard focus, explicit labels and error/status announcements.
Applications can customize the component source or compose their own handlers
using `accountui.Page`. This package has no JavaScript or CDN dependency.

## Integrate an existing application

Construct `accounts.New(accounts.Options{DB: db, DeliverRecovery: deliver})`, then
`service.Browser(security.NewSessions(store, secureCookies))`. Handle each error.
`browser.HTMLApp(accounts.Pages{Brand: "My application", Logger: logger})` returns
the installable app with its embedded resources, components, recorded migrations
and protected routes. Register it once and run `migrate` before serving.

`HTMLApp` owns LoadAndSave → CSRF → account-resolution middleware for its routes
and marks its intentionally anonymous routes (`login`, `recover`, `reset`,
registration/verification, email confirmation, and OIDC start/handoff/callback)
with `urls.LoginNotRequired`. Generated projects install
`browser.LoginRequiredMiddleware("/accounts/login")` globally after
`flash.Messages.Middleware`, using `urls.Router.Match` to enforce authentication
on all matched routes unless opted out with `urls.LoginNotRequired(...)` while
letting unmatched 404/405 requests fall through to router fallbacks.
`Browser.Middleware` and `LoginRequiredMiddleware` share idempotent per-request
session/user resolution so composing them across `HTMLApp`, `admin.NewSite`, and
application CRUD routes loads the session and queries `accounts_sessions` once
without applying browser CSRF globally to bearer-token `/api/v1/` routes. For
apps with browser form mutations, install `browser.Middleware` on `App.Middleware`
for CSRF enforcement; when global `LoginRequiredMiddleware` is disabled, apply
`browser.Middleware` then `browser.LoginRequired` (HTML) or `browser.RequireLogin`
(JSON), and use `accounts.UserFromContext` inside handlers. `RequireLogin` checks
a freshly resolved account, rather than only a stored SCS user ID. Object
permissions still require explicit application policy and scoped database queries.

The starter uses PostgreSQL `accounts_browser_sessions` through SCS's configurable
table name. Migration 002 adds the table without rewriting the existing accounts
history. A custom store may also be supplied. Sessions are HttpOnly, SameSite=Lax,
secure by default, rotated on login and cleared at logout. Account expiry and
revocation are checked on every browser request. SCS expiry can end a session
before the associated account token expires; `accounts:cleanup` removes expired
tokens. Account page forms are bounded to 8 KiB; other routes keep the application body limit. All unsafe methods require CSRF.

For API-only clients use `service.HTTPApp(prefix)` and `service.Middleware` with
explicit `Authorization: Bearer …`. Register either adapter once under the
`accounts` app name. If a host needs both, combine their routes into that one app
and scope cookie middleware to the HTML routes; never apply cookie CSRF middleware
to a bearer-only API by accident.

## Recovery delivery and deployment

Configure these starter environment variables:

| Variable | Purpose |
| --- | --- |
| `CICADEL_PUBLIC_URL` | HTTPS origin used to construct reset links |
| `CICADEL_MAIL_FROM` | Sender mailbox |
| `CICADEL_SMTP_ADDRESS` | SMTP `host:port` with STARTTLS |
| `CICADEL_SMTP_USERNAME`, `CICADEL_SMTP_PASSWORD` | Optional SMTP credentials |
| `CICADEL_LOG_FORMAT`, `CICADEL_LOG_LEVEL` | JSON/text format and log threshold |

`project.DeliverRecovery` is the application-owned callback. It sends to the
stored verified address, constructs a local reset route using the configured
origin and passes the token only to the mail transport. Known and unknown users
receive the same recovery response. Delivery errors are logged without tokens,
addresses or server response text. Missing delivery configuration is handled
without revealing whether a username exists. Passwords must contain 12–72 bytes;
applications may add their own password policy.

Use HTTPS and secure cookies, configure allowed hosts, apply gateway rate limits
to login/recovery endpoints and schedule `manage.go accounts:cleanup`. Never log
query strings on reset routes at the proxy. Reset pages send `same-origin`
referrer policy, `no-store` and a restrictive content security policy. See
[email](../email.md), [logging](../logging.md) and [operations](../operations.md)
for configuration details.

## Verification

`contrib/accounts/pages_test.go` exercises the compiled pages and real PostgreSQL
account store with a cookie-aware HTTP client. It covers CSRF rejection, session
rotation, login/logout, recovery uniformity, single-use reset tokens, disabled
users, escaping and embedded assets. `TestGeneratedAccountsStarter` creates a
separate module, applies migrations, provisions an account, exercises login and
password changes, builds/checks generated markup/CSS and builds the executable.
The existing accounts service tests cover permission and concurrency behavior.
