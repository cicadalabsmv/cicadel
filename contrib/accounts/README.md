# Accounts

First-party PostgreSQL accounts using installable app API 1. This module is part
of the standard generated project. Its recorded migrations belong to this module.

In a generated application's `project.InstalledApps(db)`, construct
`accounts.New(accounts.Options{DB: db, DeliverRecovery: deliver})`, handle its
error, and append `service.HTTPApp("/accounts")`. Run `manage.go migrate` before
serving. The migration is recorded SQL, never AutoMigrate. Removing registration
preserves data. The host owns its database pool.

The HTTP endpoints accept POST JSON with `Content-Type: application/json`:

| Path | Fields | Authentication |
| --- | --- | --- |
| login | Username, Password | Credentials; returns token |
| logout | empty object | Bearer token |
| change-password | OldPassword, Password | Bearer token |
| request-recovery | Username | Public; invokes delivery callback |
| reset-password | Token, Password | Recovery token |
| revoke | empty object | Bearer token; revokes every session |

Clients send `Authorization: Bearer <token>`. These routes use no ambient cookies.
Install `service.Middleware` explicitly on host routes requiring current-user
context; use `CurrentUser(ctx)` for an anonymous-safe typed `User`, or
`UserFromContext(ctx)` when the `(User, bool)` form is useful. The
middleware does not itself require authentication. For browser applications, construct `service.Browser(sessions)` and wrap routes
with `browser.Middleware`. This composes SCS LoadAndSave, CSRF validation and
account resolution in order. Use `browser.Login`, `browser.Logout`,
`browser.CSRFToken` and `browser.LoginRequired(loginURL)` in HTML handlers
(`browser.RequireLogin` answers 401 for JSON routes). The account token
is held only in the server-side session; disablement and revocation are checked
on every request. `Browser.UserPassesTest` applies a typed user predicate with
the same safe redirect behavior as `LoginRequired`. Application tests can call
`accountstest.Login` with a cookie-jar HTTP client to sign in through the real
CSRF-protected page. Do not additionally wrap these routes with SCS/CSRF middleware.
SCS login alone does not create an accounts session. Existing
SCS APIs remain compatible. This package does not change forms, uploads or admin.

Tokens contain cryptographic randomness and only SHA-256 digests are stored.
The legacy `ChangePassword` service method and recovery revoke all sessions and recovery tokens in one
transaction. `ChangePasswordKeepingSession` retains the authenticated token and
revokes the others. Successful login invalidates outstanding recovery links.
Recovery consumption locks the user and rechecks token deletion,
so concurrent redemption succeeds once. Session creation serializes with password
changes. `SetActive(false)` revokes sessions and recovery tokens. Disabled users cannot
log in, resolve current-user context or use permissions.

Generated projects enable a 12-character minimum, a 1,024-byte input bound,
common-password, similarity and numeric validators. Existing apps retain their
12–72-byte bcrypt validation until `StandardPasswordValidators` is enabled.
`MinimumPasswordLength`, `PasswordValidators`
and `Policy` configure validation. Existing applications retain bcrypt (cost
10–16); generated projects select Argon2id (19 MiB, two passes, one lane).
`PreferredHasher` and ordered `Hashers` enable legacy verification and automatic
upgrade without overwriting a concurrent password change. See the
[password guide](../../docs/authentication.md). `AuthenticateCredentials` tries
`AuthenticationMethod` values in order. The defaults are password and verified
OIDC identity; `PasswordMethod` and `OIDCMethod` can be placed beside an
application method with `WithAuthenticationMethods`. The older `Backend` and
`Backends` password options remain supported. Central disabled-user checks
apply to every method. Successful login stores the backend name and last-login
time.

Concurrent OIDC sign-ins share one discovery request per provider. Each
caller can cancel independently. The shared request has a ten-second
timeout, and a later sign-in retries failed discovery. Password login pages
keep `form-action 'self'` and never wait for discovery. The single-use
handoff checks the destination against the validated authorization origin.

`SessionLifetime` defaults to 24 hours and `RecoveryLifetime` to 30 minutes;
both are absolute lifetimes of at least one minute. Optional `IdleTimeout` expires
sessions after inactivity; successful current-user resolution refreshes activity. PostgreSQL is the persistent
store. Schedule `manage.go accounts:cleanup` to remove absolute and idle-expired sessions/recovery
records. No background worker is started. `AttemptLimits` accepts framework
rate limiters for login, recovery and registration; the generated project wires
a local bounded cache. Transport security and recovery delivery belong to the host. Delivery must send the raw token only
to the account's previously verified recovery destination; never to an arbitrary
request-supplied address. Avoid logging tokens or credentials.

`CreateUser` takes `UserInput` with username, optional email and names, and
staff/superuser flags; it creates the row and emits `UserCreated` in one
transaction. Emails are trimmed and lowercased, and PostgreSQL keeps nonblank
emails unique ignoring case. Usernames keep the released behavior by default:
stored as given and matched exactly. `CaseInsensitiveUsernames`
(`CICADEL_ACCOUNTS_CASE_INSENSITIVE_USERNAMES`, on in generated projects) trims
and lowercases new usernames, refuses case variants of an existing username and
matches sign-in and recovery ignoring case; an exact match always wins and an
ambiguous case-folded match is refused. Existing mixed-case rows are kept.
Application data belongs in a profile table keyed by `User.ID`.

Groups use `CreateGroup`, `AddMember`, `RemoveMember`, `Grant`, and `Deny`.
`Service.SyncApplicationPermissions` records add/change/delete/view grants for
registered models as `app_model.action`, plus custom `cicadel.App.Permissions`
or host `PermissionSpec` actions.
`GrantUser` and `DenyUser` manage direct grants; `User.HasPerm`, `HasPerms` and
`HasModulePerms` load effective grants once per request. Browser routes can
use `Browser.PermissionRequired`, while typed components can check permissions
before showing links. `ObjectPolicy[T]`, `AuthorizeObject` and
`AdminObjectAuthorize` let a host enforce object rules for handlers and admin
CRUD without allowing a model grant to bypass the object policy. Grant changes
revoke account sessions and record `GrantsChanged` plus an audit row.

`HasPermission` checks exact application-defined model/action strings such as
`posts.change`; active superusers have every model permission. Object access
still requires the explicit host policy.

Google and other OpenID Connect providers sign in through the account pages
(authorization code with PKCE, nonce and session-bound state). Configure
`GoogleClientID`/`GoogleClientSecret` (`CICADEL_ACCOUNTS_GOOGLE_*`) or
`Pages.Providers`, plus `Pages.PublicURL`. Identities live in
`accounts_identities` (migration 003); `SocialSignup` and `LinkVerifiedEmail`
decide whether an unknown identity creates or joins an account, and
`IdentityLinked` lets applications create profiles. `oidctest` is a local
provider for tests. See the
[authentication guide](../../docs/authentication.md#google-and-openid-connect-sign-in).
MFA remains outside scope. The `accountui` package supplies compiled HTML account
screens; `Pages.Page` accepts a typed replacement. `RegistrationEnabled` adds
inactive email signup, signed single-use verification and resend; provide a
`VerificationSigner` and `DeliverVerification`. `RequestEmailChange` and
`ConfirmEmailChange` confirm a new address and notify the old one through the
injected callbacks. Migration 006 records the additive state. Administration
integration remains separate.

Run `CICADEL_TEST_DATABASE_URL=postgres://...?... go test -race ./...` with a
disposable PostgreSQL database and schema creation privileges. Tests isolate and
remove their schema. Parent module tests do not include this nested module.

`sh contrib/accounts/verify-host.sh` generates a separate application, registers
the package via local module replacements, applies its public migration contract,
and verifies login/logout over HTTP. Use a disposable database; the verification
applies accounts migrations and removes its test user afterward.


## Events

The app declares `UserCreated`, `LoggedIn`, `LoginFailed`, `LoggedOut`,
`PasswordChanged` and `IdentityLinked` (`accounts.Events()`). Subscribe from any installed app, for
example `accounts.LoggedIn.Handle(fn)` in its `App.Subscriptions`. Payloads with
`Tx` are emitted inside the account transaction: write through `e.Tx` to commit
with the change, return an error to roll it back, and use
`database.OnCommit(e.Tx, fn)` for effects after commit. `LoginFailed` carries
only the submitted username. Events reach subscribers when the service is called
with an application context (requests, commands, `Application.Context`). See
the [events guide](../../docs/events.md).

## Browser pages

Use `service.Browser(sessions)` and `browser.HTMLApp(Pages{Brand: "My app"})`
for the default compiled HTML screens. Register that app once and migrate before
serving. It owns its cookie/CSRF middleware and embedded CSS; other protected
routes apply `browser.Middleware` followed by `browser.LoginRequired("/accounts/login")`,
which redirects anonymous visitors to sign in and returns them to a safe local
`next` path afterwards.
`UserFromContext` is shared across `Service.Middleware`, `Browser.Middleware`,
`Service.APIBearer`, and `Browser.APICookie`. Both API authenticators populate
`UserFromContext` and `CurrentUser` only after authentication, route permission,
and token scope checks succeed (unauthenticated or rejected requests never
populate user context), so bridged `views.Resource` hooks (`Scope`,
`Policy`/`PolicyOwner`, `Seed`, `BeforeSave`) work identically on browser
session routes and `/api/v1/` routes via `api.RegisterWebResource` without
dual-context boilerplate. The browser stores the account token only in the
server-side SCS store, rotates login cookies and checks revocation/disablement
on every request.

Migration 002 adds the PostgreSQL `accounts_browser_sessions` table used by the
starter. Custom session stores remain supported. Use
`cicadel startproject DIRECTORY MODULE` for a wired project, including
verified account provisioning and SMTP recovery delivery. Read the
[complete authentication guide](../../docs/authentication.md) for the route table,
configuration, middleware ownership and testing. There is no public signup or
administrator panel in this starter.

This module owns `.templ` source and generated Go/CSS. Run `ui build` and
`ui check --json` using the matching framework CLI, in addition to its tests.

## Admin staff, users and groups

`AdminStaff(service)` is the `admin.Staff` policy for the admin site: signed-in,
active users with the `Staff` flag (`SetStaff`) are staff, superusers need the
flag too, permissions are group grants of `admin.Permission` strings, and active
superusers hold every permission. Changes made while impersonating are logged with
the superuser's name.

`RegisterAdmin(site, service)` registers `User` (`/admin/users/`) and `Group`
(`/admin/groups/`) on the admin site: password hashes are never exposed, creating
or changing a password enforces `Options.Policy` and revokes sessions/recovery
tokens, disabling or demoting a user runs the same session and impersonation
cleanup as `SetActive`/`SetSuperuser`, only active superusers may manage
superusers, and groups edit both standard model permissions and custom strings.
Admin grant edits batch the selected rows and revoke affected sessions in
the same transaction as the grant audit entry. Bulk deactivation locks users
in ID order and revokes credentials for the entire selection. Each open
impersonation ends once, even when both participants are selected.
See the [admin guide](../../docs/extensions.md#users-and-groups).
