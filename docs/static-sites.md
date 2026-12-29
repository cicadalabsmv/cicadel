# Static site generation

Build your documentation site, marketing site, blog, or knowledge base as a
normal Cicadel application — backed by GORM models, recorded SQL migrations
(`contrib/migrations`), `urls.Router`, typed `.templ` components, and Tailwind
CSS v4 — then freeze it into a deterministic directory of static files with
`contrib/staticsite`.

> [!NOTE]
> Cicadel's own documentation website (`website/`) runs dynamically in
> development and exports to `cicadel.dev` using `contrib/staticsite`.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/howto/static-sites/index.md.
Install contrib/staticsite, register staticsite.Site.App() on the project,
provide ParamsFromDB providers for parameterized public routes, mark dynamic
routes with urls.NoStatic, and verify the build with cicadel static check --json
and cicadel static build.
```

## Dynamic in development, static on deploy

With `contrib/staticsite`, you do not split your site into a separate static
site generator with a second template language:

1. **Author dynamically.** Model content in SQLite or PostgreSQL using GORM and
   recorded migrations ([The model layer](migrations.md)), declare routes with
   `urls.Router`, and compose UI with `.templ` components and Tailwind CSS v4
   ([Write components](component-authoring.md)). Iterate locally with
   `go run manage.go runserver` or `cicadel dev`.
2. **Freeze deterministically.** Run `cicadel static build` (or
   `go run manage.go staticsite:build`). Cicadel engages a read-only database
   guard, renders every planned route in-process through `app.ServeHTTP`,
   collects static assets, writes redirects and error pages, runs 3-layer
   compatibility audits, and atomically publishes `public/`.
3. **Host anywhere.** Deploy the frozen directory to Cloudflare Workers Static
   Assets, GitHub Pages, or any CDN — no Go server or database needed at
   runtime.

## Install `contrib/staticsite`

Add the static site module to your project:

```sh
go get github.com/cicadalabsmv/cicadel/contrib/staticsite@v0.1.1
```

## Configure `staticsite.Config`

Construct a `*staticsite.Site` with `staticsite.DefaultConfig()` and register
its management app (`site.App()`) alongside your project's apps:

```go
package project

import (
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/staticsite"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

func BuildStaticSite(s settings.Settings, db *gorm.DB, blogApp cicadel.App) (*cicadel.Application, *staticsite.Site, error) {
	cfg := staticsite.DefaultConfig()
	cfg.OutputDir = "public"
	cfg.BaseURL = "https://example.com/"
	cfg.DB = db
	cfg.RequireLoginNotRequired = true
	cfg.CheckFragments = true
	cfg.ErrorPages = []staticsite.ErrorPage{
		{Status: 404, SourcePath: "/404.html", OutputPath: "404.html"},
	}
	cfg.Redirects = []staticsite.Redirect{
		{From: "/old-guide/", To: "/guides/new/", Status: 301},
	}
	cfg.WriteRedirectsFile = true
	cfg.Params = map[string]staticsite.ParamProvider{
		"blog:post": staticsite.ParamsFromDB(
			db,
			func(q *gorm.DB) *gorm.DB { return q.Where("published = ?", true).Order("slug ASC") },
			func(p Post) map[string]string { return map[string]string{"slug": p.Slug} },
		),
	}

	exporter := staticsite.New(nil, cfg)
	app, err := cicadel.New(s, []cicadel.App{blogApp, exporter.App()})
	if err != nil {
		return nil, nil, err
	}
	exporter.SetApp(app)
	return app, exporter, nil
}
```

### Parameterized routes

Static routes with no path parameters (such as `/` or `/about/`) are planned
automatically. Every parameterized route (such as `/posts/{slug}/`) fails
closed unless you supply a `ParamProvider` keyed by route name (or route
pattern) in `Config.Params`:

- **`staticsite.ParamsFromDB[T](db, query, extract)`** enumerates parameter
  combinations from a typed GORM query. Always include a deterministic
  `Order(...)` clause so builds are reproducible.
- **`staticsite.StaticParams(combos...)`** supplies a fixed slice of parameter
  maps (useful for small static sets like locales or categories).
- **Custom `ParamProvider`** is any `func(ctx context.Context) ([]map[string]string, error)`
  that returns parameter maps matching the route's converters.

Each combination is reversed through `app.Router.Reverse` and mapped to an
output file inside `OutputDir`:

| Route URL | Output file |
| :--- | :--- |
| `/` | `index.html` |
| `/guides/intro/` | `guides/intro/index.html` |
| `/about` | `about/index.html` |
| `/404.html` | `404.html` |
| `/index.json` | `index.json` |
| `/sitemap.xml` | `sitemap.xml` |
| `/llms.txt` | `llms.txt` |
| `/guides/intro/index.md` | `guides/intro/index.md` |

### Non-HTML exports, error pages, redirects, and assets

- **Non-HTML routes:** Any `GET` route ending in a file extension (`.json`,
  `.xml`, `.txt`, `.md`) is exported verbatim at that exact file path — ideal
  for search indexes (`/index.json`), sitemaps (`/sitemap.xml`), RSS feeds,
  Markdown copies, and `/llms.txt` bundles.
- **Custom error pages (`Config.ErrorPages`):** Renders a route expecting its
  configured status code (for example `Status: 404` from `SourcePath: "/404.html"`)
  and writes it to `OutputPath: "404.html"`.
- **Redirects (`Config.Redirects`):** Set `WriteRedirectsFile: true` to emit a
  `_redirects` file (for Cloudflare Workers/Pages and Netlify) and/or
  `WriteHTMLRedirects: true` to emit `<meta http-equiv="refresh">` HTML files
  (for hosts like GitHub Pages that do not process `_redirects`).
- **Static assets:** `CollectAppStatic: true` (enabled by `DefaultConfig()`)
  collects local `App.Static` assets into `OutputDir` (see
  [Serve static files](static-files.md)). Use `Config.AssetDirs` to copy
  additional static directories (such as custom root fonts, favicons,
  `_headers`, or `_redirects`) verbatim into `OutputDir`.
- **Subpath deployments (`--base-url` / `Config.BaseURL`):** When `BaseURL`
  contains a subpath such as `https://user.github.io/repo/`, Cicadel
  automatically rewrites root-relative HTML `href`, `src`, `action`, `poster`,
  and `srcset` attributes (plus redirect rules) to include `/repo`.

### Markdown content rendering (`contrib/staticsite/markdown`)

For Markdown-driven content sites, `contrib/staticsite/markdown` provides a
safe-by-default Goldmark renderer with:

- Chroma v2 syntax highlighting using CSS classes (`.chroma`, `.line`, `.cl`)
- GitHub-style heading IDs (including explicit `{#custom-id}` attributes),
  anchor links, and nested H2–H3 TOC extraction
- GitHub Alerts (`[!NOTE]`, `[!TIP]`, `[!IMPORTANT]`, `[!WARNING]`,
  `[!CAUTION]`)
- YAML frontmatter parsing (`markdown.ParseFrontmatter[T]`)
- Plain-text extraction (`markdown.PlainText`) for client-side search indexes
- Override hooks (`RenderHeading`, `RenderBlockquote`, `RenderCodeBlock`,
  `RenderTable`, `RenderImage`, `TransformLink`)

## Exclude dynamic and dev-only routes

A Cicadel application can keep dynamic routes (such as an admin panel, local
preview editor, or API write endpoints) during development while excluding them
from the frozen export:

- **Per-route:** Wrap a route with `urls.NoStatic(...)`:

  ```go
  urls.NoStatic(urls.Path("GET", "/drafts/preview/", "draft_preview", previewHandler))
  ```

- **By config:** Exclude by name, path prefix, or app name in `staticsite.Config`:

  ```go
  cfg.ExcludeRoutes = []string{"healthz"}
  cfg.ExcludePrefixes = []string{"/admin/", "/api/internal/"}
  cfg.ExcludeApps = []string{"accounts"}
  ```

Excluded routes are skipped during planning and recorded so Layer 3 HTML audits
catch any static page that accidentally links to an excluded dynamic route.

## Three-layer static-compatibility detection

`staticsite.Build` and `staticsite.Check` validate your application across
three layers before publishing output. If any error diagnostic is produced,
`OutputDir` is never overwritten.

### Layer 1: Route metadata (`layer: "route"`)

Inspects `app.Router.Routes()` before rendering begins:

| Code | Severity | Meaning |
| :--- | :--- | :--- |
| `route_mutating_method` | warning (error if `FailOnMutatingRoutes: true`) | Non-excluded `POST`/`PUT`/`PATCH`/`DELETE` route cannot run on a static host. |
| `route_auth_required` | error (when `RequireLoginNotRequired: true`) | Non-excluded route is not wrapped in `urls.LoginNotRequired`. |
| `route_missing_params` | error | Parameterized route has no matching `ParamProvider` in `Config.Params`. |
| `route_reverse_error` | error | `ParamProvider` returned values rejected by the route's URL converters. |
| `route_unsafe_path` | error | Output path escapes `OutputDir`, contains disallowed characters, or collides with another route. |

### Layer 2: Runtime traps & read-only DB guard (`layer: "runtime"`)

When `Config.DB` is set, Cicadel engages `database.ReadOnlyGuard(db)` across
both `ParamProvider` execution and concurrent route rendering:

- On **SQLite**, GORM callbacks block mutations and the SQLite connection runs
  with `PRAGMA query_only = ON`.
- On **PostgreSQL**, GORM callbacks block mutations and transactions enforce
  read-only execution (`default_transaction_read_only`).

Every route render is also inspected for runtime behaviors incompatible with
frozen HTML:

| Code | Meaning |
| :--- | :--- |
| `runtime_db_write` | Handler attempted an `INSERT`, `UPDATE`, `DELETE`, or raw write during static rendering. |
| `runtime_set_cookie` | Response emitted a `Set-Cookie` header (session or CSRF cookie). |
| `runtime_dynamic_vary` | Response returned `Vary` containing `Cookie`, `Authorization`, or `HX-Request`. |
| `runtime_no_store` | Response returned `Cache-Control: no-store` (suppressible via `AllowNoStore: true`). |
| `runtime_query_inspect` | Redirect `Location` or `ExtraPaths` depends on a query string. |
| `runtime_unexpected_status` | Route did not return `200 OK` (or the configured `ErrorPage.Status`). |
| `runtime_panic` | Handler panicked during rendering. |

### Layer 3: Post-render HTML & link audit (`layer: "html"`)

Parses every rendered `.html` file in the staging directory before atomic
publication:

| Code | Meaning |
| :--- | :--- |
| `html_post_form` | Internal `<form method="post">` (or `put`/`patch`/`delete`) requires a server endpoint. External `https://` actions are allowed when `AllowExternalForms: true` (default); client-handled forms can opt out with `data-static-allow`. |
| `html_csrf_token` | Rendered HTML contains a hidden session-bound CSRF token input (`csrf_token`, `_csrf`, `csrfmiddlewaretoken`, `authenticity_token`). |
| `html_htmx_mutation` | Element uses `hx-post`, `hx-put`, `hx-patch`, or `hx-delete`. |
| `html_htmx_dynamic` | Element uses `hx-get` with a query string or an unexported route target. |
| `html_broken_link` | Internal `href` or `src` points to a file missing from the exported site (and not covered by `_redirects`). |
| `html_broken_fragment` | Internal `#fragment` anchor does not match any `id` in the target HTML file (enabled via `CheckFragments: true`). |
| `html_dev_route_link` | Static page links to a route excluded via `urls.NoStatic`, `ExcludeRoutes`, `ExcludePrefixes`, or `ExcludeApps`. |

## CLI and management commands

Registering `site.App()` exposes three management commands on `manage.go`, and
the `cicadel` CLI wraps them with automatic UI compilation:

```sh
# Compile .templ/Tailwind UI assets and export the static site
cicadel static build [--dir DIR] [--out DIR] [--base-url URL] [--skip-ui] [--json]

# Run all 3 compatibility layers without modifying OutputDir
cicadel static check [--dir DIR] [--out DIR] [--base-url URL] [--json]

# Serve a built static site locally (honors _redirects and 404.html)
cicadel static serve [--dir public] [--addr 127.0.0.1:4173]
```

You can also invoke the management commands directly:

```sh
go run manage.go staticsite:build --out public --base-url https://example.com/
go run manage.go staticsite:check --json
go run manage.go staticsite:serve --dir public --addr 127.0.0.1:4173
```

## Deploy to GitHub Pages

For project sites hosted under a repository subpath (such as
`https://user.github.io/repo/`), enable `.nojekyll`, HTML meta-refresh
redirects (if you configure redirects), and pass `--base-url`:

```go
cfg := staticsite.DefaultConfig()
cfg.OutputDir = "public"
cfg.BaseURL = "https://user.github.io/repo/"
cfg.NoJekyll = true
cfg.WriteHTMLRedirects = true
cfg.ErrorPages = []staticsite.ErrorPage{
	{Status: 404, SourcePath: "/404.html", OutputPath: "404.html"},
}
```

Build and publish in GitHub Actions:

```yaml
- run: cicadel static build --base-url https://user.github.io/repo/ --out public
- uses: actions/upload-pages-artifact@v3
  with:
    path: public
- uses: actions/deploy-pages@v4
```

For a custom domain on GitHub Pages, set `cfg.CNAME = "docs.example.com"` and
`cfg.BaseURL = "https://docs.example.com/"`.

## Deploy to Cloudflare Workers Static Assets

Cloudflare Workers Static Assets serves `public/`, automatically honors
`404.html` when `not_found_handling` is `"404-page"`, and applies `_redirects`
and `_headers` files placed in `public/`.

1. Configure `wrangler.jsonc`:

   ```json
   {
     "name": "my-docs",
     "compatibility_date": "2026-11-04",
     "assets": {
       "directory": "./public",
       "not_found_handling": "404-page"
     }
   }
   ```

2. Place `_redirects` and `_headers` in your static asset directory (or enable
   `cfg.WriteRedirectsFile = true` for redirects), then build, verify, and
   deploy:

   ```sh
   cicadel static build --out public --base-url https://docs.example.com/
   cicadel static check --json
   npx wrangler deploy --dry-run
   npx wrangler deploy
   ```
