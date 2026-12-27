# Browser authentication and the accounts starter

The accounts app signs users in with server-side sessions and CSRF checks.
Every generated project includes it.

## How it fits together

Cicadel has one core accounts service and two HTTP adapters:

- **Browser adapter.** Server-rendered HTML, server-side SCS sessions and CSRF checks.
- **JSON bearer adapter.** For API clients that send `Authorization: Bearer …`.

Both adapters read the same PostgreSQL users, account sessions, recovery tokens,
groups and permissions. Disabling an account, resetting its password or revoking
its sessions affects both. A browser never receives the account bearer token in
HTML or JSON.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/topics/authentication/index.md.
Add browser sign-in to my application using the accounts starter or adapter.
Use PostgreSQL sessions, CSRF protection and verified recovery addresses.
Show the registration and route protection code. Test sign-in, sign-out,
and rejection of revoked sessions; keep secrets outside source code.
```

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

`startproject` always includes accounts, formsets, the admin site at `/admin/` and
the standard migration workflow. Runtime commands need PostgreSQL. Create the
first administrator with
`CICADEL_USER_PASSWORD=... go run manage.go createsuperuser admin@example.com`; see
[the admin guide](extensions.md#admin).

The accounts module ships with the framework at the same version. Keep all core
modules on one version, and commit your resolved Go dependencies.

### Who can have an account

- The stored username is the account's verified recovery address. Create accounts
  only for email addresses whose ownership you have verified.
- Requests cannot supply a separate delivery address.
- Public registration is disabled by default. See
  [Public registration](#public-registration) for how it works and what to
  configure.
- Google and other OpenID Connect sign-ins create accounts only when you enable
  `SocialSignup` (see [Google and OpenID Connect sign-in](#google-and-openid-connect-sign-in)).
- Use the service's `Create` API for your own provisioning and invitation workflows.

### Public registration

Registration is off unless you turn it on. When it is on:

1. A visitor submits an email address and a password at `/accounts/register`
   (or `POST {prefix}/register` in the JSON adapter). The account is created
   inactive, with no usable password.
2. The service emails a signed, single-use link that expires after
   `VerificationLifetime` (24 hours by default).
3. The link opens `/accounts/verify`, which asks for the **password chosen when
   registering**. `service.VerifyEmail(ctx, token, password)` activates the
   account only when the link and that password match. The JSON `verify` action
   takes `{"token": ..., "password": ...}`.

Each registration of an address keeps its own password beside its own link. If
someone registers your address before you do, their link cannot activate the
account with your password, and your link cannot activate theirs: whoever
reads the mailbox must also have chosen the password. Once one link is
verified, the other pending registrations of that address are discarded.
`/accounts/resend-verification` replaces the newest pending link, which still
needs that registration's password.

Registering an address that already has an account (active, verified or
disabled) changes nothing. Instead, the service calls `NotifyExistingAccount`
to tell the account holder. Every registration therefore sends exactly one
email, so response time does not reveal which addresses have accounts; the
response text is the same in both cases.

Unverified registrations expire `VerificationLifetime` after the first
registration of the address; registering again or resending never extends that,
and registering after it expired starts a new registration. `accounts:cleanup`
deletes expired ones, which releases the address. A pending registration never
blocks the address owner: a sign-in with a provider-verified email
(`LinkVerifiedEmail` or `SocialSignup`) or a confirmed email change to that
address deletes the pending registration in the same transaction. An administrator who disables a pending registration
blocks it for good: its links stop working, resend sends nothing, and cleanup
keeps the disabled account.

**Turn it on in a generated project** by setting all of these:

| Setting | Purpose |
| --- | --- |
| `CICADEL_ACCOUNTS_REGISTRATION_ENABLED=true` | Mounts the registration, verification and resend routes |
| `CICADEL_SECRET_KEY` | Signs verification links (the service refuses to start without it when registration is on) |
| `CICADEL_PUBLIC_URL` | HTTPS origin used to build the emailed links |
| `CICADEL_MAIL_FROM`, `CICADEL_SMTP_ADDRESS`, `CICADEL_SMTP_USERNAME`, `CICADEL_SMTP_PASSWORD` | Deliver the verification email and the existing-account notice |

The generated `project/accounts.go` already wires `DeliverVerification` and
`NotifyExistingAccount`; edit `VerificationEmail` and `ExistingAccountNotice`
there to change the wording.

**Turn it on in Go** with all of these `accounts.Options`; `accounts.New`
returns an error if one is missing:

```go
accounts.Options{
    RegistrationEnabled:   true,
    VerificationSigner:    signer, // a *signing.Signer from your keyring
    DeliverVerification:   deliverVerificationLink,
    NotifyExistingAccount: notifyAccountHolder,
}
```

Rate-limit the public actions with `AttemptLimits.Registration`; the generated
project configures it.

## Screens and actions

The default prefix is `/accounts`. Change it with `accounts.Pages.Prefix`.

| Route | GET | POST |
| --- | --- | --- |
| `/accounts` | Signed-in account and session actions | — |
| `/accounts/login` | Login form | Rotate session and sign in |
| `/accounts/recover` | Recovery form | Deliver a reset link to the verified destination |
| `/accounts/reset` | Reset form with token | Consume the token once and replace the password |
| `/accounts/change-password` | Current/new password form | Replace password and revoke other sessions |
| `/accounts/logout` | — | Revoke current account session and destroy its cookie session |
| `/accounts/revoke` | — | Revoke all account sessions and sign out |
| `/accounts/revoke-session` | — | Revoke one selected account session |
| `/accounts/register` | Registration form when enabled | Create an inactive account and send verification |
| `/accounts/verify` | Confirmation form when enabled | Consume the verification link with the registration's password |
| `/accounts/resend-verification` | Resend form when enabled | Replace an outstanding link |
| `/accounts/change-email` | New-address form when delivery is configured | Send confirmation and notify old address |
| `/accounts/confirm-email` | Confirmation form when delivery is configured | Move the verified email address |
| `/accounts/oidc/<provider>` | — | Start external sign-in (or connect, with `intent=link`) |
| `/accounts/oidc/<provider>/go` | Same-origin one-time handoff page to the provider's authorization URL | — |
| `/accounts/oidc/<provider>/callback` | Provider callback: verify, then sign in or connect | — |
| `/accounts/oidc/<provider>/unlink` | — | Disconnect an identity from the signed-in user |
| `/accounts/impersonate/stop` | — | End an impersonation and return to the superuser's own session |
| `/static/accounts/app.<hash>.css` | Embedded compiled stylesheet, published through `App.Static` | — |

To customize the screens, compose your own pages with `contrib/accounts/accountui`
or pass a typed `Pages.Page` definition with `accountui.Props` and `accountui.Slots`.
All forms carry CSRF tokens. The starter's email content is editable through
`VerificationEmail`, `EmailChangeEmail` and `OldEmailNotice` in `project/accounts.go`.

## Integrate an existing application

Create the service and the browser adapter in your project setup. Then register
the returned app:

```go
service, err := accounts.New(accounts.Options{
    DB: db,
    DeliverRecovery: DeliverRecovery,
})
if err != nil {
    return err
}
browser, err := service.Browser(security.NewSessions(store, true))
if err != nil {
    return err
}
authApp, err := browser.HTMLApp(accounts.Pages{
    Brand: "My application",
    Logger: logger,
})
if err != nil {
    return err
}
installed = append(installed, authApp)
```

This fragment uses your PostgreSQL `db`, shared session `store`, logger, recovery
callback and existing `[]cicadel.App`. Pass `installed` to the project's
`cicadel.New` call.

1. Register the adapter once.
2. Run `migrate` before serving.

The generated starter has the full setup in `project/application.go`.

## Authentication by default (`LoginRequiredMiddleware`)

Generated projects install `browser.LoginRequiredMiddleware("/accounts/login")`
globally in `project/application.go` (after `flash.Messages.Middleware`),
following Django's `LoginRequiredMiddleware` + `@login_not_required` model:

- **Every matched route requires an authenticated user by default.** Anonymous
  browser requests are redirected with `303 See Other` to `/accounts/login`
  using the same safe local `next` rules and htmx `HX-Redirect` behavior as
  `browser.LoginRequired`.
- **Mark public routes explicitly.** Wrap intentionally anonymous routes (such
  as a marketing landing page, public blog post, or health endpoint) with
  `urls.LoginNotRequired(...)` or `urls.LoginNotRequiredRoutes(...)`.
  `urls.Include(...)` preserves the flag on wrapped routes:

  ```go
  routes := []urls.Route{
      urls.LoginNotRequired(urls.Path("GET", "/", "home", homeHandler)),
      urls.LoginNotRequired(urls.Path("GET", "/health/live", "health:live", cicadel.Health(nil))),
  }
  publicBlog := urls.Include("/blog", "blog", urls.LoginNotRequiredRoutes(
      urls.Path("GET", "/", "index", listPosts),
      urls.Path("GET", "/{slug:slug}", "detail", showPost),
  )...)
  ```

- **Audit public endpoints.** `go run manage.go routes --json` and
  `go run manage.go describe --json` report `"login_not_required": true` on
  every opted-out route (`urls.RouteInfo.LoginNotRequired`).
- **Built-in account routes.** `Browser.HTMLApp` automatically marks its
  anonymous routes (`login`, `recover`, `reset`, `register`, `verify`,
  `resend-verification`, `confirm-email`, and OIDC start/handoff/callback) with
  `urls.LoginNotRequired`, while keeping `/accounts`, `change-password`,
  `logout`, `revoke`, `revoke-session`, `change-email`, `api-tokens`,
  `impersonate/stop`, and `oidc/.../unlink` protected. `Service.HTTPApp` marks
  its corresponding anonymous JSON endpoints the same way.
- **Static assets, 404/405 fallbacks, and `/api/v1/`.**
  - `/static/...` assets are served ahead of global middleware so login page
    stylesheets load anonymously.
  - Unmatched paths (404), converter mismatches (404), wrong methods (405), and
    clean-path redirects fall through to the router's fallbacks and
    `errorpages.Middleware` / `api.ErrorRoutes` rather than redirecting to login.
  - `api.Registry.AppRoutes()` marks its routes `LoginNotRequired` because
    `pkg/api` enforces its own fail-closed authentication (`api.Route.Public`
    defaults to `false`, answering JSON `401`/`403` with `WWW-Authenticate`) and
    bearer-token requests must never receive HTML `303` redirects or browser
    CSRF rejections. Starter `/api/v1/openapi.json` and `/api/v1/docs/` in
    `project/urls.go` remain behind authentication by default unless wrapped
    with `urls.LoginNotRequired(...)`.
- **Idempotent user/session resolution and CSRF.** `LoginRequiredMiddleware`
  loads the browser session (idempotently with `flash.Messages.Middleware`) and
  resolves `accounts.UserFromContext` / `accounts.CurrentUser` on every route
  (including `LoginNotRequired` routes when a visitor is signed in), without
  enforcing browser CSRF globally. App-scoped `browser.Middleware` (in
  `HTMLApp`, `admin.NewSite`, or your CRUD apps) composes idempotently—querying
  the session once and adding CSRF protection only to those browser apps.
- **Redirect-loop safety.** `LoginRequiredMiddleware` validates that `loginURL`
  is a local path (panicking otherwise) and never redirects requests whose path
  matches `loginURL`.
- **Disable global enforcement cleanly.** To switch a project to
  public-by-default routing, remove
  `browser.LoginRequiredMiddleware("/accounts/login")` from the global
  middleware slice in `project/application.go`. `/accounts`, `/admin/`, `flash`,
  and `/api/v1/` retain their own middleware and authentication checks.

## Protect a view

`accounts.CurrentUser(r.Context())` always returns an `accounts.User`. Its zero
value is anonymous (`IsAuthenticated()` is false), so typed component props need
no nil check. `UserFromContext` retains its `(User, bool)` form. Browser and
bearer middleware resolve the user from PostgreSQL on each request.
`UserPassesTest(loginURL, predicate)` uses the same safe local `next` rules as
`LoginRequired` for a simple staff gate; authorize objects in the handler.

In application tests, `accountstest.Login(t, client, server.URL, username,
password)` signs in through the real account page and CSRF flow. Give the HTTP
client a cookie jar; subsequent requests carry the browser session.

Send anonymous visitors to the sign-in page, like Django's `login_required`.
Install `browser.Middleware` and `browser.LoginRequired` on the app that owns the
views:

```go
notes := cicadel.App{
    Name: "notes",
    Middleware: []cicadel.Middleware{
        browser.Middleware,
        browser.LoginRequired("/accounts/login"),
    },
    Routes: []urls.Route{
        urls.Path("GET", "/notes/{id}", "notes:detail", detail),
    },
}
```

An anonymous `GET /notes/42` is redirected to
`/accounts/login?next=%2Fnotes%2F42`. The sign-in page carries `next` in its form
and returns there after a successful sign-in.

- Unsafe requests (POST, DELETE …) are redirected without `next`, so signing in
  never repeats an action.
- htmx requests get `HX-Redirect`, so the whole page navigates. `next` is the
  page the request came from (`HX-Current-URL`) when it is on the same host.
- `next` is only ever a local path. The sign-in page ignores `//evil.test`,
  `https://…`, backslashes and control characters, and returns to the account
  page instead.
- `LoginRequired` panics at startup when its login URL is not a local path.

For JSON routes, use `browser.RequireLogin` instead. It answers 401.

- Apply `browser.Middleware` first. It loads the session, checks CSRF and resolves
  the user.
- Read the user with `accounts.UserFromContext` inside handlers.
- Both guards check a freshly resolved account, not only a stored SCS user ID.

> [!WARNING]
> Login is not authorization. Object permissions still need explicit application
> policy and scoped database queries. Check them inside the handler.

`HTMLApp` already applies LoadAndSave → CSRF → account resolution to its own routes.
Do not wrap those routes with CSRF again. A project-wide `LoadAndSave` (or
`flash.Messages.Middleware`) of the same `security.Sessions` is safe around them:
nested `LoadAndSave` saves the session and writes its cookie once.

### Which routes CSRF covers

CSRF protection is route middleware, not a project-wide setting. A route is
protected only when a CSRF middleware wraps it. In a generated project:

| Routes | CSRF on unsafe methods | Why |
| --- | --- | --- |
| Account pages under `/accounts/` | Yes | `HTMLApp` wraps them in `browser.Middleware`. |
| Admin site under `/admin/` | Yes | `project/admin.go` passes `browser.Middleware` to the site. |
| Your own apps and the `project` routes | **No**, until you add it | No app middleware is installed for you. |
| `/api/v1/` with a bearer token | No | A bearer token is not sent by the browser on its own, so there is nothing to forge. |
| `/api/v1/` with `browser.APICookie()` | Yes | The cookie authenticator runs the same CSRF check. |

The project's global middleware (logging, error pages and flash messages) loads
the session. It does not check CSRF.

**Opt an app in.** Add `browser.Middleware` to the app that owns the routes. It
loads the session, checks CSRF on every method except GET, HEAD and OPTIONS, and
resolves the user:

```go
notes := cicadel.App{
    Name:       "notes",
    Middleware: []cicadel.Middleware{browser.Middleware},
    Routes:     routes,
}
```

Forms then need the token: render `sessions.CSRFToken(r.Context())` in a hidden
`csrf_token` field, or send it in the `X-CSRF-Token` header. A missing or wrong
token gets `403 CSRF validation failed`.

**Leave a route out.** Keep routes that must not check CSRF, such as a webhook
with its own signature check, in an app without `browser.Middleware`. Middleware
applies to a whole app, so split the app when only some routes need it. Such a
route must not act on the session cookie.

**JSON APIs.** Do not put `browser.Middleware` around bearer API routes: it
would reject every unsafe request without a token. Use the API authenticators
instead. See [API authentication](api-framework.md#authentication-and-authorization).

In tests, `client.SubmitForm` and `apptest.JSONWithCSRF` fetch and send the token.
See [CSRF tokens](testing.md#csrf-tokens).

## Sessions

- `security.Sessions` embeds the SCS manager. Inside `LoadAndSave` (or
  `browser.Middleware`), application handlers use `Put(ctx, "cart", value)`,
  `Get(ctx, "cart")`, `Remove(ctx, "cart")` and `Pop(ctx, "cart")` for small
  server-side values. Use distinct application key names and serializable
  values. `browser.Middleware` also resolves the current account user on every
  request; `UserFromContext` is the account identity API.
- The starter uses the PostgreSQL `accounts_browser_sessions` store by default.
  `CICADEL_BROWSER_SESSION_STORE=memory` selects a process-local store for
  single-process development; it loses sessions on restart and does not share
  them across replicas. Both stores remove expired entries automatically every
  five minutes. A custom SCS store can be passed to `security.NewSessions`.
- Migration 002 adds that table without rewriting existing accounts history.
- Browser cookies are HttpOnly, SameSite=Lax and secure by default.
  `CICADEL_SECURE_COOKIES=false` is for local HTTP only. The generated project
  reads `CICADEL_BROWSER_SESSION_LIFETIME` (default `12h`) and
  `CICADEL_BROWSER_SESSION_IDLE_TIMEOUT` (default `30m`); both accept Go
  durations of at least one minute, and idle must be shorter than lifetime.
  Applications can call `security.NewSessionsWithOptions` to set these values,
  cookie name and SameSite policy directly.
- Login rotates the cookie and CSRF token; logout destroys them. When the
  current user's privilege changes in an application handler, call
  `browser.Rotate(ctx)` after committing that change. This rotates both the
  browser cookie and account token without extending the account token's
  absolute expiry. `Service.Rotate(ctx, token)` does the same for bearer API
  clients. Other active browser requests resolve current permissions from the
  database; disabling an account or revoking its sessions signs it out.
- Account expiry and revocation are checked on every browser request. The account
  page lists active sessions with individual sign-out buttons. A password change
  keeps the current session and revokes the others; reset revokes all sessions.
- Login, recovery, registration and verification resend use account- and
  address-keyed rate limits in the generated project. Its bounded memory cache
  is process local; multi-instance deployments should supply a shared counter
  backend through `Options.AttemptLimits`.
- With `CICADEL_SECRET_KEY`, the generated project signs recovery and verification
  links for separate purposes; account data stores only token digests. Existing
  applications without a recovery signer retain their released opaque-token flow.
- SCS expiry can end a session before its account token expires.
  `accounts:cleanup` removes absolute and idle-expired account tokens and
  expired recovery tokens. Schedule it for the application.
- Every unsafe method requires CSRF.
- Bodies under `browser.Middleware` keep the application's limit,
  `settings.MaxBodyBytes`, or a route's own limit (see
  [Limit request bodies](request-limits.md)). The account pages bound their own
  forms to 8 KiB.
- htmx requests send the CSRF token as a header when the page sets
  `layout.Props.CSRFToken` (see [htmx](htmx.md#csrf-for-htmx-requests)).

## API clients

For API-only clients, use `service.HTTPApp(prefix)` and `service.Middleware` with
an explicit `Authorization: Bearer …` header.

Register either adapter once, under the `accounts` app name. If a host needs both,
combine their routes into that one app. Scope the cookie middleware to the HTML
routes.

> [!WARNING]
> Never apply cookie CSRF middleware to a bearer-only API by accident.

## Google and OpenID Connect sign-in

The account pages offer "Continue with Google" when the accounts settings
`GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` are set. In the starter, set:

| Variable | Purpose |
| --- | --- |
| `CICADEL_ACCOUNTS_GOOGLE_CLIENT_ID` | OAuth client ID (type "Web application") |
| `CICADEL_ACCOUNTS_GOOGLE_CLIENT_SECRET` | Client secret; `manage.go apps` redacts it |
| `CICADEL_PUBLIC_URL` | Site origin; the redirect URI is `<origin>/accounts/oidc/google/callback` |
| `CICADEL_ACCOUNTS_LINK_VERIFIED_EMAIL` | Sign in to the existing account whose username is the verified email (`true` in the starter) |
| `CICADEL_ACCOUNTS_SOCIAL_SIGNUP` | Let unknown identities create accounts (`false` by default) |

Register the redirect URI in the Google Cloud console exactly as shown.
`Pages.PublicURL` must be an HTTPS origin; `http://localhost` is accepted for
development. Any other OpenID Connect provider works the same way:

```go
authApp, err := browser.HTMLApp(accounts.Pages{
    PublicURL: os.Getenv("CICADEL_PUBLIC_URL"),
    Providers: []accounts.OIDCProvider{{
        Name: "work", Label: "Continue with Work SSO",
        Issuer: "https://sso.example.com",
        ClientID: id, ClientSecret: secret,
    }},
})
```

### How sign-in is secured

- The sign-in button is a POST form protected by CSRF. The flow uses the
  authorization-code grant with PKCE (S256), a random `state` and a `nonce`, kept
  only in the server-side session and consumed by the first callback, valid or
  not. Flows expire after 10 minutes.
- The ID token's signature, issuer, audience, expiry and nonce are verified
  against the provider's discovered signing keys. Discovery runs on first use and
  is cached; a failed discovery is retried on the next attempt.
- A successful callback rotates the cookie session and CSRF token, exactly like a
  password sign-in, and returns to a local `next` path only.
- The pages' CSP `form-action` allows the provider's authorization origin, so the
  redirect to the provider is not blocked.

### Which account an identity signs in to

Identities are stored in `accounts_identities` by provider and subject (the
provider's stable user ID), never by email alone. On each sign-in:

1. An identity already linked to a user signs in to that user, and its email and
   claims are refreshed.
2. Otherwise, with `LinkVerifiedEmail`, it is linked to the user whose username
   equals its **verified** email address (case-insensitive). Enable this only when
   usernames are verified email addresses, as in the starter.
3. Otherwise, with `SocialSignup`, a new user is created. `SignupUsername` names
   it; the default is the verified email, lower-cased. Unverified emails never
   name an account, and a taken username is a conflict, not a takeover. The new
   account's email is the provider's email only when the provider marked it
   verified; otherwise it is left empty, even if a custom `SignupUsername`
   accepts the identity.
4. Otherwise sign-in is refused. A signed-in user can connect the identity from
   the account page instead.

Accounts created this way have no usable password (`User.HasUsablePassword`
reports false), so the account page hides "Change password". Password recovery
can set one. The only remaining sign-in method cannot be disconnected
(`ErrLastCredential`). Disabled users cannot sign in through any identity.

The same rules are available in Go: `Service.LoginIdentity`,
`Browser.LoginIdentity`, `Service.LinkIdentity`, `Service.UnlinkIdentity` and
`Service.Identities`.

### Profiles: extending the user

`accounts_users` stores `ID`, `Username`, `Email`, `FirstName`, `LastName`,
`DateJoined`, `LastLogin`, password hash and active/staff/superuser flags.
`CreateUser(ctx, accounts.UserInput{...})` creates the account atomically;
`Superuser: true` also sets `Staff`. `Create(ctx, username, password)` is the
short form. The starter's `createuser` and `createsuperuser` commands use
`CreateUser` and require an operator-verified email address. PostgreSQL
uniquely indexes trimmed, case-folded nonblank emails. Usernames keep the
released semantics unless `CaseInsensitiveUsernames` is set: they are stored as
given and matched exactly. Generated projects set
`CaseInsensitiveUsernames: true` (`CICADEL_ACCOUNTS_CASE_INSENSITIVE_USERNAMES`),
which trims and lowercases new usernames, refuses a username that differs from
an existing one only by case, and matches sign-in and recovery ignoring case.
An exact match always wins, and when two existing accounts differ only by case
a case-folded match is refused rather than guessed. Migration 005 never fails
on existing case variants and renames nothing. Keep application
data such as display names, avatars or a tenant in your own profile table keyed
by the user ID, and fill it from events inside the account transaction:

```go
accounts.IdentityLinked.Handle(func(ctx context.Context, e accounts.IdentityLink) error {
    return e.Tx.Exec(`INSERT INTO profiles(user_id, name, picture) VALUES (?, ?, ?)
        ON CONFLICT (user_id) DO NOTHING`, e.UserID, e.Identity.Name, e.Identity.Picture).Error
})
```

`IdentityLinked` fires when an identity is first linked (`Created` reports a new
user); `UserCreated` fires for every new user, including password accounts (a
public registration fires it when it is verified, not while it is pending). A
handler error rolls the whole sign-in back.

### Testing external sign-in

`contrib/accounts/oidctest` runs a local OpenID Connect provider with discovery,
PKCE and signed ID tokens. Point a provider at it and choose who signs in:

```go
idp := oidctest.New(t)
pages := accounts.Pages{PublicURL: server.URL, Providers: []accounts.OIDCProvider{idp.Provider("google")}}
idp.SignInAs(oidctest.User{Subject: "1", Email: "ada@example.com", EmailVerified: true})
```

`Deny` simulates a user who declines, and `Tamper` alters issued tokens to prove
they are rejected.

## Authentication backends

`Service.AuthenticateCredentials(ctx, accounts.Credentials{Username: name,
Password: password})` uses the password method; pass a previously verified
`Identity` for OIDC. The account pages verify ID tokens before supplying that
identity. The default order is password, then OIDC. `Login` and
`LoginIdentity` use the same method contract and create their account sessions
only after authentication succeeds. OIDC linking and signup stay in the login
transaction.

To add a method, create an `AuthenticationMethod` and place it alongside
`service.PasswordMethod()` and `service.OIDCMethod()` using
`service.WithAuthenticationMethods(...)` at startup. A method receives the
transaction and typed credentials, returns an existing local `User`, or returns
`ErrCredentials` to try the next method. Another error stops authentication.
Writes made by a rejected method roll back before the next method runs.
For example, a project can put its verified employee credential first:

```go
employee := accounts.AuthenticationMethod{
    Name: "employee",
    Authenticate: func(ctx context.Context, tx *gorm.DB, c accounts.Credentials) (accounts.User, error) {
        if c.Identity != nil { return accounts.User{}, accounts.ErrCredentials }
        id, err := verifyEmployee(ctx, c.Username, c.Password)
        return accounts.User{ID: id}, err
    },
}
service, err = service.WithAuthenticationMethods(employee, service.PasswordMethod(), service.OIDCMethod())
```

The service reloads the result and rejects disabled users. The older
`Authenticate(ctx, username, password)`, `Options.Backend` and
`Options.Backends` forms remain supported for password credentials.
Successful login stores the method name (`oidc:<provider>` for OIDC) in
`accounts_sessions` and the `LoggedIn` event, and updates `LastLogin`.

## Staff, superusers and impersonation

Every user has two flags, like Django's `is_staff` and `is_superuser`:

| Flag | Set with | Effect |
| --- | --- | --- |
| `User.Staff` | `service.SetStaff(ctx, id, true)` | None by itself. Use it to show back-office pages. |
| `User.Superuser` | `service.SetSuperuser(ctx, id, true)` | `HasPermission` allows every permission while the user is active. Only superusers may impersonate. |

A superuser can sign in as another user to see what they see ("log in as").
Start it from your own back-office handler, behind a CSRF-protected form:

```go
func impersonate(w http.ResponseWriter, r *http.Request) {
    id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
    err := browser.Impersonate(r.Context(), id, r.FormValue("reason"))
    switch {
    case errors.Is(err, accounts.ErrForbidden):
        http.Error(w, "Forbidden", http.StatusForbidden)
    case err != nil:
        http.Error(w, "Cannot impersonate this user", http.StatusBadRequest)
    default:
        http.Redirect(w, r, "/", http.StatusSeeOther)
    }
}
```

- **Who.** The actor must be an active superuser. The target must be active, must
  not be the actor and must not be a superuser. Impersonating from inside an
  impersonation is refused.
- **Audit trail.** Each impersonation is a row in `accounts_impersonations` with
  the actor, the target, the required reason (1 to 500 characters), and the start
  and end times. Usernames are copied, so the rows survive deleting either user.
  Read them with `service.Impersonations(ctx, userID, limit)`. The
  `accounts.ImpersonationStarted` and `accounts.ImpersonationEnded` events are
  emitted inside the same transactions. The end time is recorded however the
  impersonation session ends: stopping, signing out, signing the target out
  everywhere, revoking the session, a password change or reset, a grant change,
  or expiry (`accounts:cleanup` also closes any impersonation whose session no
  longer exists).
- **Session.** The browser gets a separate account session for the target that
  lasts at most `accounts.ImpersonationLifetime` (one hour). The cookie session
  and CSRF token rotate. The superuser's own session is kept server-side.
- **Ending.** The account page shows "*root* is signed in as *alice*" with a
  **Stop impersonating** button, which restores the superuser's session.
  Signing out ends both sessions. Disabling the superuser or removing the flag
  ends their impersonations at once.
- **Credentials stay the user's.** An impersonation session can read the
  account pages but cannot change the password or email, create or revoke API
  tokens, revoke sessions, or connect, disconnect or sign in with an OIDC
  identity. The account pages answer 403 to every unsafe request except sign
  out and **Stop impersonating**. The JSON account routes and
  `service.RequestEmailChange` and `service.ChangePasswordKeepingSession` refuse
  an impersonation session token with 403 or `accounts.ErrForbidden`.
- **In handlers.** `accounts.UserFromContext` returns the target.
  `accounts.ImpersonatorFromContext` returns the superuser while an
  impersonation is active. Use it to show a banner or to block actions that
  only the real user may take.

Services without a browser use `service.Impersonate(ctx, actorID, targetID,
reason)`, which returns the session token, and `service.EndImpersonation`.

### Managing users and groups in the admin

`accounts.AdminStaff(service)` connects accounts to the [admin site](extensions.md#admin),
and `accounts.RegisterAdmin(site, service)` registers Users (`/admin/users/`)
and Groups (`/admin/groups/`). `startproject` wires both in `project/admin.go`.
Disabling a user, removing `Superuser`, setting a password or deleting a user
in the admin preserves the same session, recovery and impersonation cleanup as
the `Service` methods, in the same transaction. Only active superusers may
manage the `Superuser` flag or edit/delete superusers.

## React to account changes

The accounts service emits typed events such as `accounts.UserCreated`,
`accounts.LoggedIn` and `accounts.PasswordChanged`. See
[accounts events](events.md#accounts-events).

## Recovery delivery

`project.DeliverRecovery` is the application-owned callback that sends reset links.
It:

- sends to the stored verified address;
- builds a local reset route from the configured origin;
- passes the token only to the mail transport.

Recovery reveals nothing about which usernames exist:

- Known and unknown users get the same recovery response.
- Missing delivery configuration is handled without revealing whether a username exists.
- Delivery errors are logged without tokens, addresses or server response text.

## Password validation and storage

Generated projects set `StandardPasswordValidators: true`. In this mode,
passwords have a default 12-character minimum and a 1,024-byte maximum. The
account package checks similarity to username, email and names, a 20,000-entry
common-password list, and all-numeric passwords. `PasswordErrors.Messages()`
returns every failure for display. `Options.MinimumPasswordLength` changes the
minimum (8–128); `PasswordValidators` adds ordered custom validators. Typed
`DisablePasswordSimilarity`, `DisableCommonPasswords` and
`DisableNumericPasswords` remove individual built-ins. The older `Policy`
hook remains supported. These rules run on account creation,
password change and recovery reset, including the generated `createsuperuser`
command and the admin editor. Existing applications keep their 12–72-byte
bcrypt validation until they opt into the standard validators.

New generated projects set `PreferredHasher: "argon2id"`. Its PHC hash stores
Argon2id version, memory, passes, lanes, salt and derived key. Defaults follow
[OWASP's password storage guidance](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html):
19 MiB, two passes and one lane. `CICADEL_ACCOUNTS_ARGON_MEMORY` (KiB,
19,456–65,536), `CICADEL_ACCOUNTS_ARGON_ITERATIONS` (2–6) and
`CICADEL_ACCOUNTS_ARGON_PARALLELISM` (1–4) are typed settings. The package
constructor retains bcrypt as its default for existing applications; set
`PreferredHasher: "argon2id"` to opt in. Existing bcrypt hashes verify and
upgrade after a successful login. Both algorithms also upgrade when their
configured cost rises. The update compares the old hash, so a concurrent
password replacement cannot be overwritten. Bcrypt creation and verification
reject inputs above 72 bytes; Argon2id accepts up to 1,024 bytes.

### Limit concurrent password work

`Options.MaxConcurrentPasswordChecks` sets the number of password hashes or
verification passes that one accounts service can run at once. Zero uses
`GOMAXPROCS` capped at four. Negative values fail validation. Set a positive
limit in Go or through `CICADEL_ACCOUNTS_MAX_CONCURRENT_PASSWORD_CHECKS`
when resolving package settings. Reuse the service across requests. Each
call to `accounts.New` creates an independent limit.

Four simultaneous Argon2id operations use about 76 MiB of working memory at
the default cost, or 256 MiB at the maximum supported memory cost. Leave room
for other allocations and garbage collection. The limit covers login, hash
upgrades, registration, verification, password changes and resets. Keep
attempt limits enabled to control request volume.

Set request context deadlines to bound queue time. Callers waiting for a slot
can check `errors.Is(err, context.Canceled)` or
`errors.Is(err, context.DeadlineExceeded)`. The accounts JSON and browser
handlers respond with HTTP 503 and `Retry-After: 1` when that wait is
canceled or expires. A hash already in progress runs to completion.

### Choose the verification algorithms

With `PreferredHasher: "argon2id"` and no explicit list, every verification
runs both Argon2id and bcrypt, including dummy work for unknown accounts.
For a new application with only Argon2id hashes, opt into a single verifier
by setting `Hashers` on the resolved options before calling `accounts.New`.

```go
argon, err := accounts.Argon2idHasher(opts.ArgonMemory, opts.ArgonIterations, opts.ArgonParallelism)
if err != nil {
    return nil, err
}
opts.PreferredHasher = "argon2id"
opts.Hashers = []accounts.PasswordHasher{argon}
return accounts.New(opts)
```

This still runs dummy Argon2id for unknown users. **Bcrypt passwords can no
longer authenticate or upgrade in this mode.** Keep both verifiers until all
legacy accounts have upgraded through login or password reset and pending
registrations using bcrypt have been completed or expired.

For imports, supply `Options.Hashers` in order, with an
`Argon2idHasher(0, 0, 0)` or `BcryptHasher(cost)` first and a custom
`PasswordHasher` verifier for the old format after it. Include the bcrypt
verifier when importing into an application that already has bcrypt hashes. Hashers
must bound their own stored parameters before work. An imported hash upgrades
on successful password authentication. Unknown and OIDC-only accounts perform
dummy verification with every configured hasher to avoid a fast account-existence signal.
The embedded common-password data comes from
[Django's 20,000-password list](https://github.com/django/django/blob/main/django/contrib/auth/common-passwords.txt.gz).
Explicit password replacements revoke sessions and recovery tokens and emit
`PasswordChanged` inside the account transaction.

## Starter environment variables

| Variable | Purpose |
| --- | --- |
| `CICADEL_PUBLIC_URL` | HTTPS origin used to construct reset links |
| `CICADEL_MAIL_FROM` | Sender mailbox |
| `CICADEL_SMTP_ADDRESS` | SMTP `host:port` with STARTTLS |
| `CICADEL_SMTP_USERNAME`, `CICADEL_SMTP_PASSWORD` | Optional SMTP credentials |
| `CICADEL_LOG_FORMAT`, `CICADEL_LOG_LEVEL` | JSON/text format and log threshold |

## Deploy

1. Use HTTPS and secure cookies.
2. Configure allowed hosts.
3. Rate-limit the login and recovery endpoints with
   [`middleware/ratelimit`](request-limits.md#rate-limit-requests) or at the gateway.
4. Schedule `manage.go accounts:cleanup`.
5. Do not log query strings on reset routes at the proxy.

Reset pages send `Referrer-Policy: same-origin` (blocking cross-origin referrer
leakage while preserving same-origin `Origin` headers on form POSTs), `no-store`
and a restrictive content security policy. See [email](email.md),
[logging](logging.md) and [operations](operations.md) for configuration details.
# Authorization

Accounts stores exact permission strings on groups and users. The generated
project runs permission synchronization after `manage.go migrate`; run
`manage.go syncpermissions` when app model or custom permission declarations
change without a migration. Each registered model gets `add`, `change`,
`delete`, and `view` actions. Names use `app_model.action`, such as
`blog_post.view`. Declare extra actions in the generated project's
`CustomPermissions()` map using `accounts.PermissionSpec`, or on an installed
package's `cicadel.App.Permissions` with `cicadel.Permission`.

Grant from Go with `service.GrantUser(ctx, userID, "blog_post.view")` or through
`CreateGroup`, `AddMember`, and `Grant`. The generated commands are
`group-create`, `group-add-member`, `group-remove-member`, `group-grant`,
`group-deny`, `user-grant`, and `user-deny`. All take numeric IDs except
`group-create`; grant and deny take an exact permission name. Existing admin
Users and Groups editors show the recorded model permissions as checkboxes and
accept additional exact permissions. Existing admin URLs also accept their
registered slug and `admin.Permission(slug, action)` grants; `Config.PermissionModel`
enables the catalog's add/change/delete/view names alongside those legacy grants.

For browser routes, install `browser.Middleware` and
`browser.PermissionRequired("/accounts/login", "blog_post.view")`. Anonymous
visitors get the safe local sign-in redirect; signed-in users without the
permission get 403. In a typed component prop builder, call
`user.HasPerm(r.Context(), service, "blog_post.view")` and hide a link when it
returns false. `HasPerms` checks all names; `HasModulePerms(ctx, service,
"blog")` reports whether the user holds any permission the permission catalog
records for the `blog` app (or a name starting with `blog.`). It never counts
permissions of another app whose name merely starts with `blog_`, such as
`blog_extra`. Middleware loads effective direct and group grants
once per request; an active superuser passes every check, and an inactive
account fails. A grant change revokes affected account sessions, so users sign
in again after their privileges change.

Object access must be checked separately. Implement `accounts.ObjectPolicy[T]`
and call `accounts.AuthorizeObject(ctx, service, user, permission, &object,
policy)` before serving an object. A nil policy denies object access. The
framework does not infer ownership or grant object access to a superuser when
the host policy denies it. Set `admin.Config[T].Authorize` to
`accounts.AdminObjectAuthorize[T](service, "blog_post", policy)` on admin and generic
CRUD routes. Set `admin.Config[T].PermissionModel` to the registered
`app_model` name so its default add/change/delete/view grants also authorize
admin actions. Use `Config.Scope` to limit lists and searches to visible rows;
without `Authorize`, a `PermissionModel` registration denies object access.
The object policy checks individual view/change/delete requests. Existing
admin registrations keep their released behavior until the host opts into the
object adapter.

## API tokens and JSON API authentication

`accounts.Service.APIBearer()` adapts account bearer sessions and named API
tokens to the `api` registry. `Browser.APICookie()` adapts a browser session
with framework CSRF protection on unsafe requests. Install the session loader
outside the router. For protected resources, configure an AUTH-04 permission,
object policy and list query restriction; denied objects return 404. The
[API framework guide](api-framework.md#authentication-and-authorization)
shows the route contract, scope rules, management APIs and token command.
