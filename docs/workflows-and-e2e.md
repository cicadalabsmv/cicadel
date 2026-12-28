# Workflow specs and browser E2E testing

Cicadel connects requirement specifications, auto-generated role documentation,
pure-Go browser E2E testing, and chaptered review videos into one deterministic
loop. Keep specs next to routes and handlers, verify them statically in CI, run
headless browser tests without Node.js, and record per-role MP4 reels for UI
review.

## The four-part flywheel

1. **Enforced requirement specs** live directly in Go doc comments or typed
   `workflows.Spec` metadata on routes, `views.Resource[T]` configs, and
   actions.
2. **Living `{role}.md` catalogs and a static quality gate** (`cicadel workflows`)
   generate deterministic Markdown under `agentdocs/workflows/` and catch
   missing specs, stale docs, unknown E2E links, and pre-E2E RBAC/parity issues.
3. **A built-in pure-Go browser E2E engine** (`pkg/apptest/e2e`) drives
   Cicadel's pinned headless Chrome over CDP with isolated multi-role contexts,
   auto-waiting semantic locators, automatic runtime health monitoring, and
   security assertions.
4. **Per-role merged review videos and a static gallery** (`pkg/apptest/e2e/video`)
   composite intro title cards, lower-third captions, chapter markers, poster
   thumbnails, and a self-contained HTML review gallery from the same E2E tests.

## Quick start

Annotate a route or `views.Resource[T]`, generate the role catalog, write a
browser E2E test, and run the checks:

```sh
# 1. Generate deterministic role catalogs under agentdocs/workflows/
go tool cicadel workflows generate
go tool cicadel workflows check --strict

# 2. Install pinned headless Chrome once (no Node.js required)
go tool cicadel e2e install

# 3. Run fast headless browser E2E tests (video off, zero ffmpeg requirement)
go tool cicadel e2e test --race

# 4. Record chaptered per-role MP4 reels and open the static review gallery
go tool cicadel e2e record
go tool cicadel e2e gallery --serve
```

Inside the framework repository, replace `go tool cicadel` with
`go run ./cmd/cicadel`.

## Requirement specification contract

Every user-facing route, resource, or custom action can declare a workflow spec
using Go doc comments or typed Go metadata. Routes that are not user workflows
opt out explicitly as internal.

### Doc-comment grammar

Place structured directives in the doc comment immediately above a handler
function, route registration, or `views.NewResource` call:

```go
// cicadel:workflow EDITOR-01 role=editor,admin cadence=daily title="Publish Article" route="POST /articles/{id}/publish"
// As an editor, I want to publish a reviewed draft so that readers can view it on the public blog.
// cicadel:deny "members and anonymous visitors receive 403 or login redirect"
// cicadel:handoff from=editor to=public PUBLIC-01 "Published article appears in the public feed"
func PublishArticle(w http.ResponseWriter, r *http.Request) {
    // ...
}
```

Supported doc-comment directives:

| Directive | Syntax and meaning |
| --- | --- |
| `// cicadel:workflow` | Declares a user-facing workflow. Accepts positional or `id=` workflow ID plus `role=`/`roles=` (comma-separated lowercase slugs), optional `cadence=`, `title=`, `story=`, `route="METHOD /path"`, `module=`, and `auth=`. If `story=` is omitted, the lines immediately following the directive form the user story. |
| `// cicadel:deny` | Documents one or more negative authorization or tenant-isolation boundaries enforced by the workflow. |
| `// cicadel:handoff` | Records a cross-role lifecycle transition to another workflow ID (`from=`, `to=`, positional or `id=`/`target=`/`workflow=`, and description or `desc=`/`description=`). |
| `// cicadel:workflow-internal` | Marks a route or handler as intentionally internal (for example health checks, metrics, or webhook callbacks). Accepts an optional `reason="..."` or positional reason text. |
| `// cicadel:e2e` | Placed on a `*_test.go` test function to link one or more comma-separated workflow IDs (`// cicadel:e2e EDITOR-01,PUBLIC-01`). |

Contract rules enforced by `workflows.ValidateSpec`:

- **Workflow ID:** must match `^[A-Z][A-Z0-9_]*-[0-9]{2,}$` (for example
  `ADMIN-01`, `EDITOR-02`, `PUBLIC-01`). IDs must be unique across the project.
- **Roles:** at least one lowercase slug matching `^[a-z][a-z0-9_-]*$` (for
  example `admin`, `manager`, `member`, `customer`, `public`).
- **User story:** must follow `"As a(n) <role>, I want to <action> so that <outcome>"`
  with non-empty persona, action, and outcome clauses.
- **Cadence (optional):** one of `daily`, `weekly`, `monthly`, `setup`,
  `self-service`, or `on-demand`.

### Typed Go metadata

Attach `workflows.Spec` directly in Go when registering routes or declarative
CRUD resources:

```go
routes := []urls.Route{
    urls.InternalRoute(
        urls.Path(http.MethodGet, "/healthz", "healthz", HealthHandler),
        "container liveness probe",
    ),
    urls.LoginNotRequired(urls.WithWorkflow(
        urls.Path(http.MethodGet, "/articles/", "articles:public_list", PublicList),
        workflows.Spec{
            ID:      "PUBLIC-01",
            Roles:   []string{"public"},
            Title:   "Browse Published Articles",
            Story:   "As a visitor, I want to browse published articles so that I can read new posts.",
            Cadence: "on-demand",
        },
    )),
}
```

On `views.ResourceConfig[T]` and `views.Action[T]`, set `Workflow` directly:

```go
res := views.NewResource(views.ResourceConfig[Article]{
    Prefix:    "/admin/articles",
    Namespace: "articles",
    DB:        db,
    Scope:     tenantScope,
    Policy:    policy,
    CSRFToken: sessions.CSRFToken,
    Workflow: &workflows.Spec{
        ID:      "ADMIN-01",
        Roles:   []string{"admin"},
        Title:   "Manage Articles",
        Story:   "As an admin, I want to create and edit articles so that the publication stays current.",
        Cadence: "daily",
    },
    Actions: []views.Action[Article]{
        {
            Name:   "publish",
            Label:  "Publish",
            Handle: publishArticle,
            Workflow: &workflows.Spec{
                ID:    "ADMIN-02",
                Roles: []string{"admin"},
                Title: "Publish Article",
                Story: "As an admin, I want to publish a draft article so that visitors can read it.",
            },
        },
    },
})
```

- `views.Resource[T]` propagates `ResourceConfig[T].Workflow` onto every
  generated CRUD route and uses `Action[T].Workflow` (falling back to the
  resource spec) for custom action routes.
- `urls.WithWorkflow`, `urls.InternalRoute`, `urls.Include`, and `Router.Match`
  defensively clone `Workflow` pointers so callers cannot mutate route metadata
  after registration.
- `manage.go routes --json` and `manage.go describe --json` surface the
  attached `workflow` object on every registered route automatically.

### Test traceability and coverage levels

The static scanner (`workflows.ScanDir`) links specs to tests in `*_test.go`:

| Link mechanism | Coverage level |
| --- | --- |
| Browser E2E test calling `suite.Workflow(e2e.WorkflowMeta{ID: "ADMIN-01", ...})` or a test annotated with `// cicadel:e2e ADMIN-01` | `Full` |
| Non-browser unit/HTTP test calling `workflows.Link("ADMIN-01")` | `Partial` |
| No test references the workflow ID | `None` |

Traceability is bidirectional: referencing an unknown workflow ID from any
test fails `workflows check` with `workflow:unknown_e2e_id` even outside strict
mode.

## Auto-generated role catalogs and quality gate

Cicadel generates deterministic Markdown catalogs directly from scanned Go
source so product specs never drift from the implementation.

### Commands

```sh
# Generate agentdocs/workflows/README.md and one {role}.md per discovered role
go tool cicadel workflows generate [--dir DIR] [--out DIR] [--dry-run] [--json]

# Validate specs, coverage, pre-E2E RBAC/parity anomalies, and doc freshness
go tool cicadel workflows check [--dir DIR] [--out DIR] [--strict] [--json]
```

- `workflows generate` writes `<dir>/agentdocs/workflows/README.md` plus one
  `{role}.md` file per non-internal role, updates changed files atomically, and
  removes orphaned `.md` files in the output directory. Pass `--dry-run` to
  preview planned actions (`would_create`, `would_update`, `would_remove`,
  `unchanged`).
- `workflows check` compares freshly rendered Markdown against disk and checks
  spec contracts, duplicate IDs, unknown E2E references, unannotated routes or
  resources, coverage gaps, and pre-E2E RBAC/parity anomalies.
- In standard mode, contract violations, duplicate IDs, unknown E2E IDs, and
  stale generated docs are errors; missing specs, uncovered workflows, missing
  initial docs, and RBAC/parity anomalies are warnings. Pass `--strict` (or set
  `CICADEL_WORKFLOW_STRICT=1`) to fail on warnings too.

### Verification pipeline and MCP integration

- **`cicadel verify`:** runs `workflow_specs` as a built-in static stage
  (including under `--fast` and `--check-only`). Strict workflow enforcement
  turns on with `--strict` or `CICADEL_WORKFLOW_STRICT=1`. Add `--e2e` to run
  the optional `e2e_tests` stage with `CICADEL_E2E_VIDEO=0`:

  ```sh
  go tool cicadel verify --json
  go tool cicadel verify --strict --e2e --json
  ```

- **MCP (`cicadel_workflows`):** `go tool cicadel mcp` exposes the read-only
  `cicadel_workflows` tool (`{"strict": true, "video_dir": "videos"}`). It
  returns the workflow check summary, structured findings, scanned catalog, and
  (when `<video_dir>/manifest.json` exists) a summary of recorded role reels
  and chapters.

### Diagnostic codes

| Code | Default severity | Meaning |
| --- | --- | --- |
| `workflow:invalid_id` | Error | Workflow ID does not match `^[A-Z][A-Z0-9_]*-[0-9]{2,}$`. |
| `workflow:duplicate_id` | Error | Two workflows declare the same ID. |
| `workflow:invalid_story` | Error | Story does not match `"As a(n) <role>, I want to <action> so that <outcome>"`. |
| `workflow:invalid_role` | Error | Missing role or role is not a lowercase slug (`^[a-z][a-z0-9_-]*$`). |
| `workflow:invalid_cadence` | Error | Cadence is not one of `daily`, `weekly`, `monthly`, `setup`, `self-service`, `on-demand`. |
| `workflow:unknown_e2e_id` | Error | A test references a workflow ID that is not declared in application source. |
| `workflow:docs_stale` | Error | Generated files in `agentdocs/workflows/` are missing, modified, or orphaned; run `cicadel workflows generate`. |
| `workflow:missing_spec` | Warning (`--strict`: Error) | A route or `views.Resource` has neither a workflow spec nor an internal opt-out. |
| `workflow:uncovered_e2e` | Warning (`--strict`: Error) | A workflow has `None` or `Partial` E2E coverage instead of `Full`. |
| `workflow:docs_missing` | Warning (`--strict`: Error) | Workflows exist in code, but `agentdocs/workflows/` has not been generated yet. |
| `workflow:missing_scope` | Warning (`--strict`: Error) | Pre-E2E RBAC anomaly: `views.ResourceConfig` is missing `Scope`. |
| `workflow:missing_auth` | Warning (`--strict`: Error) | Pre-E2E RBAC anomaly: `views.ResourceConfig` is missing both `Policy` and `Authorize`. |
| `workflow:missing_csrf` | Warning (`--strict`: Error) | Pre-E2E RBAC anomaly: `views.ResourceConfig` is missing `CSRFToken`. |
| `workflow:missing_no_store` | Warning (`--strict`: Error) | Pre-E2E parity anomaly: authenticated non-API HTML handler does not set `Cache-Control: no-store`. |
| `workflow:public_role_mismatch` | Warning (`--strict`: Error) | Pre-E2E parity anomaly: `role=public` is declared on a login-required route, or `urls.LoginNotRequired` is set without `role=public`. |

## Built-in browser E2E engine (`pkg/apptest/e2e`)

`pkg/apptest/e2e` is a pure-Go Chrome DevTools Protocol (CDP) test engine. It
reuses Cicadel's pinned headless Chrome binary, requires zero Node.js
dependencies, and lives strictly under `pkg/apptest/e2e` so production binaries
never import browser tooling.

### Browser setup and environment check

Install the pinned Chrome Headless Shell once, or check Chrome and
`ffmpeg`/`ffprobe` availability without downloading:

```sh
go tool cicadel e2e install
go tool cicadel e2e install --check --json
```

Chrome discovery checks explicit `Options.ChromePath`, `CICADEL_CHROME_PATH`,
Cicadel's pinned cache, standard OS Chrome/Chromium installations, and cached
headless shells. `ffmpeg` and `ffprobe` are only required for `cicadel e2e record`;
fast headless tests need only Chrome.

### Suite isolation, database parity, and synthetic fixtures

`e2e.NewSuite` boots the target application on an isolated ephemeral loopback
listener (`127.0.0.1:0`) and registers complete teardown on `t.Cleanup`:

```go
func TestAdminPublishesArticleE2E(t *testing.T) {
    primary, mirror := e2e.DefaultTenants()
    clock := e2e.NewBusinessClock(primary.Timezone)
    title := e2e.UniqueRecord(t, "release-notes")

    suite := e2e.NewSuite(t, e2e.Options{
        BuildFunc: project.Build,
        Personas:  primary.Personas,
    }).Workflow(e2e.WorkflowMeta{
        ID:     "ADMIN-01",
        Role:   "admin",
        Title:  "Publish Article",
        Story:  "As an admin, I want to publish a draft article so that visitors can read it.",
        Module: "articles",
    })

    // Seed synthetic users and data using suite.Project().DB and clock.Now()...
    _ = mirror
    _ = clock

    suite.WithRoleContext("admin", func(page *e2e.Page) {
        page.Step("Open articles dashboard")
        page.Goto("/admin/articles/")
        if err := page.Kit().ExpectHeading("Articles"); err != nil {
            t.Fatal(err)
        }
        e2e.AssertPrivateNoStore(t, page)

        page.Step("Create and save a new draft")
        if err := page.ByRole("link", "New Article").Click(); err != nil {
            t.Fatal(err)
        }
        if err := page.Kit().FillForm(map[string]string{"Title": title}); err != nil {
            t.Fatal(err)
        }
        if err := page.Kit().SubmitForm("Create"); err != nil {
            t.Fatal(err)
        }
        page.Beat(400 * time.Millisecond)

        if err := page.Kit().ExpectTableRow(title); err != nil {
            t.Fatal(err)
        }
    })
}
```

Key isolation guarantees of `e2e.NewSuite`:

- **Target wiring:** pass `BuildFunc` (`project.Build`, backed by
  `apptest.StartProject`), `ProjectBuilder` (for a custom `*cicadel.Application`),
  or a plain `http.Handler`.
- **Collision protection:** leaves `ListenAddr` empty to bind `127.0.0.1:0`. If
  you set an explicit `ListenAddr` that is already occupied (for example by
  `cicadel dev`), `NewSuite` fails immediately rather than hitting the wrong
  server.
- **Ambient secret stripping:** when booting via `BuildFunc` or
  `ProjectBuilder`, `NewSuite` clears `CICADEL_SECRET_KEY` and ambient
  provider credentials (`AWS_*`, `STRIPE_*`, `OPENAI_*`, `ANTHROPIC_*`,
  `RESEND_*`, `SENDGRID_*`) from the test environment.
- **SQLite and PostgreSQL parity:** `BuildFunc` inherits `apptest.StartProject`
  database behavior — isolated SQLite files by default, and isolated
  PostgreSQL databases when `CICADEL_TEST_DATABASE_URL` is set.
- **Synthetic fixtures and deterministic helpers:**
  - `e2e.DefaultTenants()` returns two synthetic organizations with RFC 2606
    `.example.test` personas (`admin`, `manager`, `member`, `customer`) and no
    real PII: `Northstar Studio` (primary) and `Harbor Works` (mirror for
    tenant isolation tests).
  - `e2e.NewBusinessClock(tz)` provides `Now`, `DaysAgo`, `DaysFromNow`, and
    `HoursFromNow` anchored to a business timezone.
  - `e2e.UniqueSuffix(t)` and `e2e.UniqueRecord(t, prefix)` generate
    parallel-safe unique identifiers.

### Multi-actor contexts and automatic health monitoring

Run multi-role flows without cookie leakage using two helpers:

- `suite.LoginAs(role)` opens (or reuses per role on the suite) an isolated
  browser context and authenticates via `Options.LoginFunc` or the default form
  login against `Options.LoginPath` (default `/accounts/login`). Roles
  `"public"`, `"anonymous"`, and `"guest"` stay unauthenticated.
- `suite.WithRoleContext(role, fn)` creates a fresh isolated `BrowserContext`
  (separate cookies, `localStorage`, and `sessionStorage`), starts optional
  screencast capture, runs `fn(page)`, and enforces a strict teardown order:
  1. Runs runtime and live DOM health checks while the page is still open.
  2. Stops screencast recording and atomically flushes the clip and
     `.meta.json` sidecar (suppressing blank `about:blank` pages that never
     navigated to an application URL).
  3. Closes the page and isolated browser context.
  4. Fails `t` if any health violation occurred.

Every `Page` owns an automatic `HealthMonitor` checking:

- Uncaught JavaScript exceptions (`page_error`) and `console.error` logs
  (`console_error`). Browser `/favicon.ico` 404 resource/network noise is
  ignored by default; set `HealthOptions{FailOnFaviconError: true}` to report
  it.
- HTTP `>= 500` responses (`http_5xx`), recording **pathname only** so query
  strings and tokens never enter diagnostics.
- Failed network requests (`network_failure`), ignoring intentional
  `net::ERR_ABORTED` navigations.
- Broken images (`img.complete && img.naturalWidth === 0`), horizontal overflow
  (`documentElement.scrollWidth > clientWidth + 1`), same-origin POST forms
  missing a CSRF input (`csrf_token`, `csrfmiddlewaretoken`, or `_csrf`), and
  Cicadel dev error overlays.

For deliberate negative-path tests, relax specific checks with
`Options.Health` or `page.SetHealthOptions(e2e.HealthOptions{...})`, or clear
collected events with `page.Health().Reset()`.

### Auto-waiting strict locators, UIKit helpers, and viewports

Locators poll automatically until `Options.Timeout` (default `5s`) and enforce
strict single-match semantics unless narrowed with `.First()` or `.Nth(i)`:

- **Semantic locators on `*Page` and `*Locator`:** `ByRole(role, name...)`,
  `ByLabel(label)`, `ByText(text)`, `ByPlaceholder(text)`, `ByTestID(id)`,
  `Locator(css)`, plus landmark scopes `Banner()`, `Main()`, `Nav()`, and
  `Dialog()`.
- **Actions and assertions:** `Click()`, `Fill(value)`, `SelectOption(value)`,
  `Submit()`, `Text()`, `Count()`, `ExpectVisible()`, `ExpectHidden()`,
  `ExpectText(sub)`, `ExpectCount(n)`, and `WithTimeout(d)`.
- **`page.Kit()` (`*UIKit`) helpers:** tailored to `pkg/ui/kit` primitives:
  `ExpectHeading`, `NavClick` (automatically expands the mobile `<details>`
  navigation drawer on narrow viewports), `ConfirmAction`, `ExpectDialog`,
  `ClickTab`, `ExpectTableRow`, `ExpectEmptyState`, `FillForm`, `SubmitForm`,
  `ExpectFlash`, and `ExpectAlert`.
- **Standard viewports:** `ViewportDesktop` (`1280x800`), `ViewportTablet`
  (`768x1024`), `ViewportMobile` (`390x844`), or custom `WxH` via
  `e2e.ParseViewport` or `CICADEL_E2E_VIEWPORT`.

### Security assertions

`pkg/apptest/e2e` includes browser-level security assertions that fail closed:

| Helper | What it asserts |
| --- | --- |
| `e2e.AssertPrivateNoStore(t, target)` | `Cache-Control` contains `no-store` (accepts `*e2e.Page`, `*http.Response`, or `http.Header`). |
| `e2e.AssertAnonymousRedirects(t, baseURL, path, loginPrefix)` | An unauthenticated GET to `path` returns a `3xx` redirect whose `Location` starts with `loginPrefix`. |
| `e2e.AssertTenantIsolated(t, tenantBPage, tenantAPath, forbidden...)` | Tenant B navigating to Tenant A's path receives `401`/`403`/`404` or is redirected away, and none of the `forbidden` strings appear anywhere in the rendered HTML. |
| `e2e.AssertRoleDeniedRoute(t, rolePage, path)` | Navigating `rolePage` to `path` is denied (`401`/`403`/`404` or redirected away) without triggering false console-error health failures for the expected denial status. |

### Zero-overhead CI default

Run fast headless E2E tests in CI with `cicadel e2e test`:

```sh
go tool cicadel e2e test [--dir DIR] [--pkg PKG] [--run PATTERN] [--race] [--timeout DUR] [-- GO_TEST_ARGS]
```

`cicadel e2e test` sets `CICADEL_E2E_VIDEO=0`. Screencast capture stays off,
`ffmpeg` is not needed, and pacing calls (`suite.Beat(d)` / `page.Beat(d)`) are
0ms no-ops.

## Per-role merged review videos and gallery (`pkg/apptest/e2e/video`)

Turn the same E2E tests into chaptered MP4 review reels grouped by role and
viewport:

```sh
# Record all workflows into ./videos/
go tool cicadel e2e record [--dir DIR] [--role ROLE] [--viewport desktop|tablet|mobile|WxH] [--out DIR] [--keep-clips] [--pkg PKG] [--run PATTERN] [--timeout DUR] [--json] [-- GO_TEST_ARGS]

# Build static videos/index.html and optionally serve on loopback (default 127.0.0.1:4173)
go tool cicadel e2e gallery [--dir DIR] [--in MANIFEST] [--out DIR] [--serve] [--addr HOST:PORT]
```

How the recording pipeline works:

1. **Raw clip capture:** `cicadel e2e record` runs `go test` with
   `CICADEL_E2E_VIDEO=1`, `CICADEL_E2E_OUT_DIR` pointing at a temporary clips
   directory (or `<out>/clips` with `--keep-clips`), optional
   `CICADEL_E2E_ROLE` (`--role`), and optional `CICADEL_E2E_VIEWPORT`
   (`--viewport`). `page.Beat(d)` pauses up to 5 seconds for visual clarity and
   `page.Step("...")` records timestamped captions into each clip's atomic
   `.meta.json` sidecar.
2. **Pure-Go overlays and intro cards:** `video.Compose` renders a 2.2-second
   dark-slate feature intro card (role badge, workflow ID, feature title, and
   wrapped user story), a persistent lower-third context bar, and dynamic
   `Step(...)` caption pills as RGBA PNG overlays in pure Go — avoiding
   `ffmpeg` `drawtext`/fontconfig platform fragility.
3. **Merged chaptered MP4 reels:** clips are concatenated per role and viewport
   into H.264 `yuv420p` MP4 files with `-movflags +faststart` for instant web
   playback and embedded `;FFMETADATA1` MP4 chapter markers.
4. **Thumbnails and manifest:** `video.Compose` extracts `.png` poster
   thumbnails under `<out>/posters/`, writes `<out>/manifest.json` with reel
   durations, chapter timestamps, and step lists, and removes raw clips unless
   `--keep-clips` is set.
5. **Static review gallery:** `cicadel e2e gallery` (`video.GenerateGallery`)
   renders a self-contained `<out>/index.html` with role/viewport switching,
   clickable chapter timelines, step jump links, and zero external CDN
   dependencies. When `--serve` is passed, the local server binds strictly to
   loopback hosts (`127.0.0.1`, `::1`, or `localhost`).

> [!WARNING]
> Recorded videos, poster thumbnails, and manifests capture rendered UI output.
> Use synthetic personas (`e2e.DefaultTenants()`) and keep `videos/` out of
> production artifacts and public commits unless intended as documentation.
