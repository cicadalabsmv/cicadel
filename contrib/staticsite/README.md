# contrib/staticsite

`github.com/cicadalabsmv/cicadel/contrib/staticsite` exports a Cicadel
application to a deterministic static site directory (HTML, JSON, XML, Markdown,
static assets, custom error pages, and redirect rules) with 3-layer
static-compatibility diagnostics and read-only database enforcement.

## Features

- **Route expansion (`Site.Plan`):** Inspects `app.Router.Routes()`, respects
  `urls.NoStatic`, `ExcludeRoutes`, `ExcludePrefixes`, and `ExcludeApps`, and
  expands parameterized routes deterministically via `ParamProvider`,
  `ParamsFromDB[T]`, or `StaticParams`.
- **3-layer static-compatibility detection:**
  1. **Route layer:** Flags mutating HTTP methods, auth-gated routes (when
     `RequireLoginNotRequired` is set), missing parameter providers, and unsafe
     output paths.
  2. **Runtime layer:** Guards `Config.DB` with `database.ReadOnlyGuard`, traps
     database writes, `Set-Cookie`, dynamic `Vary` (`Cookie`, `Authorization`,
     `HX-Request`), `Cache-Control: no-store`, unexpected status codes, and
     handler panics.
  3. **HTML & link audit layer (`AuditDir`):** Parses rendered HTML to flag
     internal mutating `<form>` elements, hidden CSRF inputs, HTMX mutations and
     dynamic `hx-get` targets, broken internal links/assets, broken `#fragment`
     anchors, and links to excluded dev-only routes.
- **Subpath deployment & host support:** Rewrites root-relative internal HTML
  URLs for subpath `BaseURL` values (such as GitHub Pages), collects
  `app.Static()` assets and custom `AssetDirs`, writes `_redirects` and/or HTML
  meta-refresh redirects, `.nojekyll`, and `CNAME`.
- **Management commands (`Site.App()`):** Registers `staticsite:build`,
  `staticsite:check`, and `staticsite:serve`.
- **Markdown content package (`contrib/staticsite/markdown`):** Safe-by-default
  Goldmark + Chroma v2 (CSS classes), GitHub heading IDs and TOC extraction,
  GitHub alerts, YAML frontmatter parsing, plain-text extraction, and
  customizable hooks for headings, blockquotes, code blocks, tables, and images.

## Usage

```go
cfg := staticsite.DefaultConfig()
cfg.OutputDir = "public"
cfg.BaseURL = "https://example.com/"
cfg.DB = db
cfg.Params = map[string]staticsite.ParamProvider{
    "blog:post": staticsite.ParamsFromDB[Post](
        db,
        func(q *gorm.DB) *gorm.DB { return q.Order("slug ASC") },
        func(p Post) map[string]string { return map[string]string{"slug": p.Slug} },
    ),
}

site := staticsite.New(app, cfg)
report, err := site.Build(ctx)
```
