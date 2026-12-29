# Secure headers and HTTPS

Cicadel adds security headers to every response and enforces an HTTPS policy you
control from settings. If you know Django, this is the job of its
`SecurityMiddleware`.

Generated projects start with secure values. `go run manage.go check --deploy`
warns about anything left off.

## Ask your agent

> Configure HSTS, the HTTPS redirect, trusted proxies and the content security
> policy for my Cicadel project, then make `check --deploy` pass without warnings.

## What every response gets

| Header | Value | Controlled by |
| --- | --- | --- |
| `X-Content-Type-Options` | `nosniff` | always |
| `Referrer-Policy` | `same-origin` | always |
| `X-Frame-Options` | `DENY` | always |
| `Content-Security-Policy` | your policy | `ContentSecurityPolicy` |
| `Strict-Transport-Security` | `max-age=N` on HTTPS responses | `HSTSSeconds`, never in debug |

A handler can set its own `Content-Security-Policy`. It replaces the default for
that response. The account pages do this with a stricter policy.

## Settings

Generated projects set these in `project/settings/settings.go`:

```go
s := settings.Defaults()
s.HSTSSeconds = settings.HSTSYear
s.ContentSecurityPolicy = settings.DefaultContentSecurityPolicy
return settings.Load(s)
```

| Field | Environment variable | Default | Purpose |
| --- | --- | --- | --- |
| `HSTSSeconds` | `CICADEL_HSTS_SECONDS` | 0 (generated: one year) | Tell browsers to use HTTPS only. Sent only on HTTPS responses with debug off. |
| `SecureRedirect` | `CICADEL_SECURE_REDIRECT` | false | Redirect plain-HTTP requests to HTTPS with `308`, after the host check, debug off only. |
| `TrustedProxies` | `CICADEL_TRUSTED_PROXIES` | none | Comma-separated IPs or CIDR prefixes of your reverse proxies. |
| `ContentSecurityPolicy` | `CICADEL_CONTENT_SECURITY_POLICY` | empty (generated: default policy) | Policy for responses that set none. Empty sends no header. |
| `FrameSources` | `CICADEL_FRAME_SOURCES` | none | Comma-separated origins that `ui.Embed` may frame. Added to the policy as `frame-src`. |
| `StyleAttributes` | `CICADEL_STYLE_ATTRIBUTES` | false | Adds `style-src-attr 'unsafe-inline'` so browsers apply `style={ ui.Style(...) }` values. |

> [!WARNING]
> HSTS is hard to undo. Browsers remember it for `max-age` seconds. If you are not
> sure your whole domain serves HTTPS, start with a short value such as 300.
> Cicadel never adds `includeSubDomains` or `preload`.

## Content security policy

`settings.DefaultContentSecurityPolicy` is:

```text
default-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'
```

- It allows scripts, styles, images, fonts and requests from your own origin only.
- That fits the starter pages, Tailwind output and self-hosted htmx.
- Inline `<script>` code and `style="…"` attributes are blocked. Use external
  scripts with `ui.Script` and JSON data islands with `ui.JSONData`; turn on
  `StyleAttributes` for computed `ui.Style` values.

### Embeds and style attributes

Two settings extend the policy instead of replacing it. `Settings.Policy()` returns
the header that is sent:

```go
s.ContentSecurityPolicy = settings.DefaultContentSecurityPolicy
s.FrameSources = []string{"https://www.youtube-nocookie.com"} // ui.Embed origins
s.StyleAttributes = true                                     // ui.Style values
// default-src 'self'; …; frame-src https://www.youtube-nocookie.com; style-src-attr 'unsafe-inline'
```

- `FrameSources` entries are lowercase `https://host[:port]` origins, with no path,
  wildcard or keyword. `http://` is accepted only with `Debug`. The same list is
  the allow-list `ui.Embed` checks at render time, so a page cannot emit a frame
  the policy would block.
- `StyleAttributes` relaxes only `style` attributes. `<style>` elements and
  stylesheets stay same-origin. Components emit style attributes only from
  validated `ui.Style` values or templ-sanitized strings.
- Validation fails if `ContentSecurityPolicy` already sets `frame-src` or
  `style-src-attr` while the matching setting is on. Pick one place.
- With an empty `ContentSecurityPolicy`, no header is sent and the settings add
  nothing.

See [SVG, styles, scripts and embeds](component-ui.md#svg-styles-scripts-and-embeds).

### Static files on a CDN

If your static files come from a CDN (`CICADEL_STATIC_URL=https://cdn.example.net/…`),
add its origin, for example `default-src 'self' https://cdn.example.net; …`.
`check --deploy` warns when it is missing.

### Cross-origin POST form redirects (OAuth, Stripe, SAML/SSO)

`settings.DefaultContentSecurityPolicy` sets `form-action 'self'`. In modern
browsers enforcing CSP Level 3, `form-action` also applies to `302`/`303`
redirect targets returned by a `POST` form handler. Without expanding
`form-action` on that specific route, flows such as:

- **OAuth 2.0 / OIDC consent** (`POST /oauth/authorize` → `302 https://client.example/callback?code=…`),
- **Stripe or payment gateway checkouts** (`POST /billing/checkout` → `303 https://checkout.stripe.com/c/pay/…`), and
- **SAML / enterprise SSO handoffs** (`POST /sso/start` → `302 https://idp.example.com/…`)

are silently blocked by the browser.

Use the explicit, fail-closed helpers in `pkg/security` so **only** the
`form-action` directive is expanded on that route while every other CSP
directive (`default-src`, `object-src`, `base-uri`, `frame-ancestors`,
`frame-src`, `style-src-attr`) stays untouched:

- **Dynamic redirect URLs (OAuth consent, per-session Stripe Checkout URLs, SSO):**
  call `security.AllowFormRedirect(w, targetURL)` before `http.Redirect`. It
  validates `https://` or `http://`, rejects control characters, semicolons,
  credentials, and protocol-relative URLs (`//evil.example`), and extracts only
  the canonical `scheme://host[:port]` origin so authorization codes, state
  tokens, or checkout paths never leak into `Content-Security-Policy`:

  ```go
  func ApproveConsent(w http.ResponseWriter, r *http.Request) {
      redirectURL := buildVerifiedOAuthCallback(r) // already validated against registered client redirect_uri
      if err := security.AllowFormRedirect(w, redirectURL); err != nil {
          http.Error(w, "Invalid redirect target", http.StatusBadRequest)
          return
      }
      http.Redirect(w, r, redirectURL, http.StatusFound)
  }
  ```

- **Known static payment/IdP origins:** wrap the route handler with
  `security.WithFormActionFunc` (for `urls.Path`), `security.WithFormAction`
  (for `http.Handler`), or `security.AllowCrossOriginFormAction` (middleware),
  or call `security.SetFormAction(w, origins...)` inside the handler:

  ```go
  urls.Path(
      http.MethodPost,
      "/billing/checkout",
      "billing:checkout",
      security.WithFormActionFunc(StartStripeCheckout, "https://checkout.stripe.com"),
  )
  ```

> [!WARNING]
> `security.AllowFormRedirect` validates syntax and CSP safety, not business
> authorization. Always validate dynamic OAuth `redirect_uri` or SSO destinations
> against an application allow-list before redirecting.

`cicadel workflows check` automatically flags `POST` handlers that call
`http.Redirect` with a non-local or external URL without calling one of these
helpers (`workflow:cross_origin_form_redirect`).

## Behind a reverse proxy

Most deployments terminate TLS at a proxy or load balancer. Cicadel learns that a
request used HTTPS, and the real client address, only from proxies listed in
`TrustedProxies`:

```sh
CICADEL_TRUSTED_PROXIES=10.0.0.0/8
```

For a request whose direct peer is trusted:

- `X-Forwarded-Proto: https` (last value) marks it as HTTPS. HSTS is sent and
  `SecureRedirect` does not redirect it.
- `r.RemoteAddr` becomes the rightmost `X-Forwarded-For` entry that is not itself
  a trusted proxy. Clients cannot spoof it by prepending values.

Requests from any other peer keep their real address, and their forwarded headers
are ignored.

> [!NOTE]
> `Forwarded` and `X-Forwarded-Host` are never used. The host check always applies
> to the request's own `Host`.

Check the scheme in handlers with `security.IsHTTPS(r)`.

## Existing projects

Existing projects without trusted proxy settings keep their current behavior. To
enable them:

1. Add the two settings lines above to `project/settings/settings.go`.
2. Set `CICADEL_TRUSTED_PROXIES`.
3. In production, set `CICADEL_SECURE_REDIRECT=true`, unless your proxy already
   redirects HTTP.
4. Run `go run manage.go check --deploy`.
