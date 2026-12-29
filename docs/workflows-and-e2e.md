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
// cicadel:ears WHEN an editor submits a valid publish request, THE system SHALL publish the article and display a confirmation notice.
// cicadel:ears IF an unauthenticated or non-editor user requests `/articles/{id}/publish`, THEN THE system SHALL deny access with HTTP 403 or redirect to login.
// cicadel:deny "members and anonymous visitors receive 403 or login redirect"
// cicadel:handoff from=editor to=public PUBLIC-01 "Published article appears in the public feed"
func PublishArticle(w http.ResponseWriter, r *http.Request) {
    // ...
}
```

Supported doc-comment directives:

| Directive | Syntax and meaning |
| --- | --- |
| `// cicadel:workflow` | Declares a user-facing workflow. Accepts positional or `id=` workflow ID plus `role=`/`roles=` (comma-separated lowercase slugs), optional `cadence=`, `title=`, `description=`/`desc=`, `story=`, `route="METHOD /path"`, `module=`, and `auth=`. If `story=` is omitted, the lines immediately following the directive form the user story. |
| `// cicadel:ears` / `// cicadel:accept` | Repeatable EARS (Easy Approach to Requirements Syntax) acceptance criterion rendered as numbered items under `### Acceptance Criteria` in `{role}.md`. Every statement must use `SHALL` or `SHALL NOT` in one of the five EARS forms below. |
| `// cicadel:workflow-part` | Links an additional view, handler, or route into an existing multi-view workflow without creating duplicate workflow IDs. Accepts positional or `id=`/`workflow=` parent ID plus optional `step="..."`, `route="METHOD /path"`, and `module=`. |
| `// cicadel:deny` | Documents one or more negative authorization or tenant-isolation boundaries enforced by the workflow (rendered as EARS `IF ... THEN THE system SHALL ...` items under `### Acceptance Criteria`). |
| `// cicadel:handoff` | Records a cross-role lifecycle transition to another workflow ID (`from=`, `to=`, positional or `id=`/`target=`/`workflow=`, and description or `desc=`/`description=`; rendered as an EARS `WHEN <ID> completes, THE system SHALL hand off ...` item). |
| `// cicadel:workflow-internal` | Marks a route or handler as intentionally internal (for example health checks, metrics, or webhook callbacks). Accepts an optional `reason="..."` or positional reason text. |
| `// cicadel:e2e` | Placed on a `*_test.go` test function to link one or more comma-separated workflow IDs (`// cicadel:e2e EDITOR-01,PUBLIC-01`). |

### EARS acceptance criteria (`// cicadel:ears` and `Spec.AcceptanceCriteria`)

Cicadel enforces strict **EARS (Easy Approach to Requirements Syntax)** — the
same structured requirements notation popularized by Kiro — on every
`// cicadel:ears` / `// cicadel:accept` directive and every item in
`Spec.AcceptanceCriteria`. Keywords are case-insensitive, all clauses must be
non-empty, and `SHALL` (or `SHALL NOT`) is required:

| Pattern | Grammar | Example |
| --- | --- | --- |
| **Event-driven** | `WHEN <trigger>, [THEN] THE <system> SHALL [NOT] <response>` | `WHEN an admin submits a valid guide form, THE system SHALL save the guide and display a confirmation notice.` |
| **State-driven** | `WHILE <state>, THE <system> SHALL [NOT] <response>` | `WHILE a workspace is suspended, THE system SHALL NOT accept new write mutations.` |
| **Unwanted / Conditional** | `IF <condition>, THEN THE <system> SHALL [NOT] <response>` | `IF a non-admin requests /admin/help, THEN THE system SHALL deny access with HTTP 403 or redirect to login.` |
| **Optional feature** | `WHERE <feature>, THE <system> SHALL [NOT] <response>` | `WHERE SSO is enabled, THE system SHALL route sign-in through the identity provider.` |
| **Ubiquitous** | `THE <system> SHALL [NOT] <response>` | `THE system SHALL set Cache-Control: no-store on all authenticated HTML responses.` |

Any `AcceptanceCriteria` item that violates EARS syntax fails `workflows check`
immediately with `workflow:invalid_ears` (even outside `--strict`).

### Multi-view & capability-level workflows (`cicadel:workflow-part` and `urls.WithWorkflowPart`)

Model **high-level capability workflows** rather than splitting CRUD or
multi-step journeys into separate micro-workflows per HTTP handler. For example,
a full resource lifecycle belongs in a single workflow such as `ADMIN-01`
(`"Manage Projects"`) covering **Create -> View -> Edit -> Delete** across all
of its views—attached via `views.ResourceConfig[T].Workflow` or one primary
`// cicadel:workflow` with `// cicadel:workflow-part` on sibling handlers—and
verified by one cohesive E2E test producing one clear video chapter.

When several custom HTTP views or routes implement one user goal (such as CRUD
handlers, a multi-step checkout, or an onboarding wizard), declare one primary
workflow and connect the sibling handlers to it instead of inventing a separate
workflow ID per handler:

```go
// cicadel:workflow CHECKOUT-01 role=customer cadence=on-demand title="Complete Checkout"
// As a customer, I want to enter shipping details and confirm my order so that my items ship promptly.
func ShowCheckout(w http.ResponseWriter, r *http.Request) { /* ... */ }

// cicadel:workflow-part CHECKOUT-01 step="shipping"
func SaveShipping(w http.ResponseWriter, r *http.Request) { /* ... */ }

// cicadel:workflow-part CHECKOUT-01 step="confirm"
func ConfirmOrder(w http.ResponseWriter, r *http.Request) { /* ... */ }
```

You can also link sibling routes directly in route registration with
`urls.WithWorkflowPart` (or `workflows.PartSpec`):

```go
routes := []urls.Route{
    urls.Path(http.MethodGet, "/checkout", "checkout:start", ShowCheckout),
    urls.WithWorkflowPart(
        urls.Path(http.MethodPost, "/checkout/shipping", "checkout:shipping", SaveShipping),
        "CHECKOUT-01",
        "shipping",
    ),
    urls.WithWorkflowPart(
        urls.Path(http.MethodPost, "/checkout/confirm", "checkout:confirm", ConfirmOrder),
        "CHECKOUT-01",
        "confirm",
    ),
}
```

- Connected parts are attached as `` - `views`: ... `` entries under
  `### Traceability` in the parent workflow's generated `{role}.md` catalog and
  checked with the parent workflow's role parity rules (such as
  `Cache-Control: no-store` on authenticated HTML views).
- Referencing an undeclared workflow ID from `cicadel:workflow-part` or
  `urls.WithWorkflowPart` fails `workflows check` with
  `workflow:unknown_part_target` even in standard (non-strict) mode.

Contract rules enforced by `workflows.ValidateSpec`:

- **Workflow ID:** must match `^[A-Z][A-Z0-9_]*-[0-9]{2,}$` (for example
  `ADMIN-01`, `EDITOR-02`, `PUBLIC-01`). IDs must be unique across the project.
- **Roles:** at least one lowercase slug matching `^[a-z][a-z0-9_-]*$` (for
  example `admin`, `manager`, `member`, `customer`, `public`).
- **User story:** must follow `"As a(n) <role>, I want to <action> so that <outcome>"`
  with non-empty persona, action, and outcome clauses.
- **Acceptance criteria (optional):** every item in `Spec.AcceptanceCriteria`
  (`// cicadel:ears` / `// cicadel:accept`) must satisfy strict EARS syntax
  (`ValidEARSStatement`).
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
- `urls.WithWorkflow`, `urls.WithWorkflowPart`, `urls.InternalRoute`,
  `urls.Include`, and `Router.Match` defensively clone `Workflow` pointers so
  callers cannot mutate route metadata after registration.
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

# Inspect unconnected views, uncovered workflows, and deterministic next steps (read-only)
go tool cicadel workflows backfill [--dir DIR] [--out DIR] [--module MOD] [--limit N] [--json]
```

- `workflows generate` writes `<dir>/agentdocs/workflows/README.md` plus one
  `{role}.md` file per non-internal role, updates changed files atomically, and
  removes orphaned `.md` files in the output directory. Pass `--dry-run` to
  preview planned actions (`would_create`, `would_update`, `would_remove`,
  `unchanged`).
- `workflows check` validates every `.md` file under `agentdocs/workflows/`
  against the strict YAML frontmatter + EARS Markdown schema
  (`workflow:invalid_doc_schema`), compares freshly rendered Markdown against
  disk (`workflow:docs_stale`), and checks spec contracts, EARS syntax,
  duplicate IDs, unknown part targets, unknown E2E references, unannotated
  routes or resources, coverage gaps, and pre-E2E RBAC/parity anomalies. When
  backfill work remains, it also prints a concise `backfill:` summary pointing
  to `cicadel workflows backfill`.

### Strict YAML frontmatter + EARS Markdown schema

Generated files under `agentdocs/workflows/` follow a strict, zero-fluff,
machine-validatable layout so humans and agents see workflows immediately
without introductory essays or duplicate summary tables:

- **`agentdocs/workflows/{role}.md` (`schema: cicadel.workflows.v1`):**
  1. Line 1 starts with YAML frontmatter (`---` ... `---`) holding `schema`,
     `role`, `description`, `generated_by`, `counts`, and the `workflows` index.
  2. Workflows start immediately after closing `---` with
     `## <WORKFLOW-ID>: <Title>`, followed immediately by
     `**User Story:** As a(n) ...`, optional `### Acceptance Criteria`
     (numbered EARS statements validated by `ValidEARSStatement`), and
     `### Traceability` (flat `` - `route|views|e2e`: ... `` bullets).
  3. Zero introductory prose paragraphs, zero Markdown tables (`| ... |`), zero
     HTML comments, and zero extra headings are permitted.
- **`agentdocs/workflows/README.md` (`schema: cicadel.workflows.index.v1`):**
  1. Line 1 starts with YAML frontmatter holding `schema`, `description`,
     `generated_by`, `counts`, `roles`, and `modules`.
  2. Followed immediately by `## Roles` (plus optional `## Lifecycle Chains`
     and `## Audit`) as flat bullet lists with zero prose or tables.

> [!IMPORTANT]
> **Rule for coding agents:** Never hand-author freeform prose paragraphs or
> arbitrary Markdown tables in `agentdocs/workflows/*.md`. Declare workflow
> specs and `// cicadel:ears` acceptance criteria in Go source and run
> `go tool cicadel workflows generate`. Any hand-edited drift or schema
> violation fails `cicadel workflows check` with `workflow:invalid_doc_schema`
> and `workflow:docs_stale`.
- `workflows backfill` is a read-only, deterministic roadmap command that
  groups remaining unconnected views by module (showing both route registration
  and view handler `file:line` locations plus existing workflow IDs in that
  module) and computes the exact next phase (`connect_views` -> `generate_docs`
  -> `add_e2e_tests` -> `fix_anomalies` -> `complete`).
- In standard mode, contract violations, duplicate IDs, unknown part targets,
  unknown E2E IDs, and stale generated docs are errors; missing specs,
  uncovered workflows, missing initial docs, and RBAC/parity anomalies are
  warnings. Pass `--strict` (or set `CICADEL_WORKFLOW_STRICT=1`) to fail on
  warnings too.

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
| `workflow:invalid_ears` | Error | An acceptance criterion (`// cicadel:ears` / `// cicadel:accept` / `Spec.AcceptanceCriteria`) does not follow strict EARS syntax (`WHEN`/`WHILE`/`IF...THEN`/`WHERE`/`THE <system> SHALL [NOT] <response>`). |
| `workflow:invalid_doc_schema` | Error | A Markdown file in `agentdocs/workflows/` violates the strict YAML frontmatter (`cicadel.workflows.v1` / `cicadel.workflows.index.v1`) or zero-prose/EARS body schema (for example missing frontmatter, prose before `## <ID>:`, Markdown tables, extra headings, or non-EARS acceptance criteria). |
| `workflow:unknown_e2e_id` | Error | A test references a workflow ID that is not declared in application source. |
| `workflow:unknown_part_target` | Error | A `cicadel:workflow-part` / `urls.WithWorkflowPart` route or handler references a workflow ID not declared in application source. |
| `workflow:docs_stale` | Error | Generated files in `agentdocs/workflows/` are missing, modified, or orphaned; run `cicadel workflows generate`. |
| `workflow:missing_spec` | Warning (`--strict`: Error) | A route or `views.Resource` has neither a workflow spec nor an internal opt-out. |
| `workflow:uncovered_e2e` | Warning (`--strict`: Error) | A workflow has `None` or `Partial` E2E coverage instead of `Full`. |
| `workflow:docs_missing` | Warning (`--strict`: Error) | Workflows exist in code, but `agentdocs/workflows/` has not been generated yet. |
| `workflow:missing_scope` | Warning (`--strict`: Error) | Pre-E2E RBAC anomaly: `views.ResourceConfig` is missing `Scope`. |
| `workflow:missing_auth` | Warning (`--strict`: Error) | Pre-E2E RBAC anomaly: `views.ResourceConfig` is missing both `Policy` and `Authorize`. |
| `workflow:missing_csrf` | Warning (`--strict`: Error) | Pre-E2E RBAC anomaly: `views.ResourceConfig` is missing `CSRFToken`. |
| `workflow:missing_no_store` | Warning (`--strict`: Error) | Pre-E2E parity anomaly: authenticated non-API HTML handler does not set `Cache-Control: no-store`. |
| `workflow:public_role_mismatch` | Warning (`--strict`: Error) | Pre-E2E parity anomaly: `role=public` is declared on a login-required route, or `urls.LoginNotRequired` is set without `role=public`. |

## Upgrading & backfilling an existing Cicadel repository

Existing Cicadel repositories can adopt workflow specs, living role catalogs,
and pure-Go browser E2E testing incrementally without breaking CI on day one:

1. **Start with non-strict warnings:** run `go tool cicadel workflows check` (or
   `go tool cicadel verify --json`). Unannotated routes, missing initial docs,
   and uncovered workflows report as warnings while hard contract errors fail
   immediately.
2. **Backfill module by module:** run `go tool cicadel workflows backfill` (or
   `go tool cicadel workflows backfill --module <app> --json`) to list remaining
   unconnected views with route and handler `file:line` coordinates plus
   existing workflow IDs in each module.
   - Model high-level capability workflows (for example one `ADMIN-01`
     `"Manage Projects"` workflow covering full Create -> View -> Edit -> Delete
     CRUD across all its views) via `ResourceConfig.Workflow` or one primary
     `// cicadel:workflow <ID>` (or `urls.WithWorkflow`) plus
     `// cicadel:workflow-part <ID> step="..."` (or `urls.WithWorkflowPart`) on
     sibling views instead of splitting CRUD into separate micro-workflows.
   - Opt out non-user endpoints (health probes, metrics, webhooks) with
     `// cicadel:workflow-internal reason="..."` or `urls.InternalRoute`.
3. **Generate living catalogs:** once routes are connected, run
   `go tool cicadel workflows generate` to write `agentdocs/workflows/{role}.md`
   and `agentdocs/workflows/README.md`.
4. **Add browser E2E coverage:** re-run `go tool cicadel workflows backfill` to
   list uncovered workflows with their roles, stories, and connected views. Add
   one cohesive `pkg/apptest/e2e` test per capability workflow calling
   `suite.Workflow(e2e.WorkflowMeta{ID: "..."})` (exercising the complete
   Create -> View -> Edit -> Delete journey in one video chapter) and run
   `go tool cicadel e2e test --race`.
5. **Record showcase review reels:** run
   `go tool cicadel e2e record --profile showcase --frame` and inspect with
   `go tool cicadel e2e gallery --serve`.
6. **Enable strict enforcement in CI:** once `workflows backfill` reports
   `phase=complete` and `strict_ready=true`, turn on
   `go tool cicadel workflows check --strict` (or `CICADEL_WORKFLOW_STRICT=1`
   with `go tool cicadel verify --strict`).

### Ready-to-use agent backfill prompt

Paste this prompt into a coding agent working on an existing Cicadel repository:

```text
Backfill Cicadel workflow specs, living role catalogs, and browser E2E tests for this repository:

1. Run `go tool cicadel workflows backfill` to see exact progress and the next module to work on.
2. Work module by module (`go tool cicadel workflows backfill --module <mod>`):
   - Model high-level capability workflows (for example one `ADMIN-01` `"Manage Projects"` workflow covering full Create -> View -> Edit -> Delete CRUD across all its views) via `views.ResourceConfig.Workflow` or one primary `// cicadel:workflow <ID>` (or `urls.WithWorkflow`) plus `// cicadel:workflow-part <ID> step="..."` (or `urls.WithWorkflowPart`) on sibling views. Do NOT split CRUD into separate micro-workflows or create 1-to-1 workflow IDs for every helper route.
   - Mark non-user endpoints (health, metrics, webhooks, static callbacks) with `// cicadel:workflow-internal` or `urls.InternalRoute`.
   - Fix any pre-E2E RBAC/parity anomalies (`Scope`, `Policy`/`Authorize`, `CSRFToken`, `Cache-Control: no-store`, `LoginNotRequired` parity).
3. Run `go tool cicadel workflows generate` to generate `agentdocs/workflows/{role}.md` and `README.md`.
4. Re-run `go tool cicadel workflows backfill` to see uncovered workflows, then add one cohesive `pkg/apptest/e2e` browser test per capability workflow linking its workflow ID via `suite.Workflow(e2e.WorkflowMeta{ID: "..."})` (exercising the full end-to-end journey as one video chapter) using synthetic fixtures (`e2e.DefaultTenants()`).
5. Verify with `go tool cicadel workflows check --strict`, `go tool cicadel e2e test --race`, and record demo reels with `go tool cicadel e2e record --profile showcase --frame`.
```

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
- **Actions and assertions:** `Hover()`, `Click()`, `Fill(value)`,
  `SelectOption(value)`, `Submit()`, `Text()`, `Count()`, `ExpectVisible()`,
  `ExpectHidden()`, `ExpectText(sub)`, `ExpectCount(n)`, and `WithTimeout(d)`.
- **`page.Kit()` (`*UIKit`) helpers:** tailored to `pkg/ui/kit` primitives:
  `ExpectHeading`, `NavClick` (automatically expands the mobile `<details>`
  navigation drawer on narrow viewports), `ConfirmAction`, `ExpectDialog`,
  `ClickTab`, `ExpectTableRow`, `ExpectEmptyState`, `FillForm`, `SubmitForm`,
  `ExpectFlash`, and `ExpectAlert`.
- **Standard viewports:** `ViewportDesktop` (`1280x800`), `ViewportTablet`
  (`768x1024`), `ViewportMobile` (`390x844`), `ViewportIPhone` (`393x852`),
  `ViewportPixel` (`412x915`), or custom `WxH` via `e2e.ParseViewport`,
  `e2e.ParseViewportList`, or `CICADEL_E2E_VIEWPORT`.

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
`ffmpeg` is not needed, cursor choreography and progressive typing are bypassed,
and pacing calls (`suite.Beat(d)` / `page.Beat(d)`) are 0ms no-ops.

## Per-role merged review videos and gallery (`pkg/apptest/e2e/video`)

Turn the same E2E tests into chaptered MP4 review reels and showcase demos
grouped by role and viewport:

```sh
# Record all workflows with human-readable review pacing and animated cursor into ./videos/
go tool cicadel e2e record [--dir DIR] [--role ROLE] [--viewport desktop|tablet|mobile|iphone|pixel|all|WxH[,...]] \
  [--profile fast|review|showcase] [--overlay review|minimal|clean] [--cursor=true|false] \
  [--slow-mo DUR] [--fps N] [--frame] [--frame-style auto|macos|minimal|browser|iphone|pixel] \
  [--theme slate|light|midnight|sunset|emerald] [--theme-file PATH] [--accent HEX] \
  [--bg HEX[,HEX]] [--brand TEXT] [--brand-url TEXT] [--font PATH] [--cursor-scale FLOAT] \
  [--intro DUR] [--no-intro] [--out DIR] [--keep-clips] [--pkg PKG] [--run PATTERN] [--timeout DUR] \
  [--json] [-- GO_TEST_ARGS]

# Record iPhone, Google Pixel, and desktop reels in one command with automatic hardware frames
go tool cicadel e2e record --viewport iphone,pixel,desktop --profile showcase --frame --brand "Launchpad" --brand-url "app.launchpad.dev"

# Record all standard viewports (desktop, tablet, iphone, pixel) into one unified gallery
go tool cicadel e2e record --viewport all --profile showcase --frame

# Record a single phone reel with an explicit iPhone or Pixel hardware frame
go tool cicadel e2e record --viewport iphone --profile showcase --frame-style iphone
go tool cicadel e2e record --viewport pixel --profile showcase --frame-style pixel

# Record a light minimal-frame marketing demo with custom sky-blue accent
go tool cicadel e2e record --profile showcase --theme light --frame-style minimal --accent "#0ea5e9" --brand "Launchpad"

# Build static videos/index.html and optionally serve on loopback (default 127.0.0.1:4173)
go tool cicadel e2e gallery [--dir DIR] [--in MANIFEST] [--out DIR] [--serve] [--addr HOST:PORT]
```

### Recording profiles and presentation options

Recording pacing and cursor choreography are active **only** when
`RecordVideo` is enabled (`CICADEL_E2E_VIDEO=1`). Choose a profile with
`--profile` (`CICADEL_E2E_PROFILE`) or `e2e.Options.Video`:

| Profile | Default FPS | Default Overlay | CRF | Pacing & behavior |
| --- | --- | --- | --- | --- |
| `fast` | `15` | `review` | `23` | Zero artificial glide, typing, or settle delays; 500ms end hold; cursor/ripples still rendered when `--cursor` is enabled. |
| `review` (default) | `24` | `review` | `21` | Human-readable review pacing: curved pointer glides (220–460ms), real CSS `:hover`, click press & ripple highlights, progressive typing (32ms/char, capped at 900ms/field), smooth scroll settle, 950ms end hold, subtle transitions. |
| `showcase` (alias `demo`) | `30` | `minimal` | `19` | Cinematic demo pacing (~1.35x `review`), 1400ms end hold, crisp 1.8s chapter intro title cards (with `Chapter X of Y` progress on multi-chapter reels), floating bottom-center chapter/step pills, higher H.264 fidelity. Pair with `--frame` for a browser or mobile device frame. |

Overlay modes (`--overlay` / `CICADEL_E2E_OVERLAY`):

- **`review`:** 2.2-second chapter intro title cards (with `Chapter X of Y`
  progress on multi-chapter reels, unless `--no-intro` / `--intro 0s`),
  persistent lower-third context bar, and active step pills.
- **`minimal`:** 1.8-second chapter intro title cards (with `Chapter X of Y`
  progress on multi-chapter reels, unless `--no-intro` / `--intro 0s`), and
  sleek floating bottom-center translucent pills displaying the clean chapter
  title before the first `page.Step(...)` (or throughout the clip when no steps
  are emitted) and swapping smoothly to each active `page.Step(...)` caption.
- **`clean`:** no intro cards, lower-third bars, or step captions (pure raw
  footage).

Additional recording controls:

- `--cursor=false` (`CICADEL_E2E_CURSOR=0`) disables cursor, click ripple, and
  target highlight compositing.
- `--slow-mo DUR` (`CICADEL_E2E_SLOW_MO`) adds an extra dwell delay after each
  interaction (capped at `5s`).
- `--fps N` (`CICADEL_E2E_FPS`) overrides output frame rate (`1..60`).
- `--frame` (`CICADEL_E2E_FRAME=1`) wraps each clip inside a showcase window or
  hardware device frame (defaults to `auto`: `iphone` for `iphone`/`mobile`,
  `pixel` for `pixel`, and `macos` for desktop/tablet).
- `--viewport` accepts comma-separated presets or dimensions (such as
  `iphone,pixel,desktop`) or `all` (`desktop`, `tablet`, `iphone`, `pixel`) to
  capture every viewport and compose a unified `manifest.json` in one run.
- `--intro DUR` sets the chapter intro title card duration (`0s..10s`; `--intro 0s`
  disables intro cards just like `--no-intro`).
- `--no-intro` omits chapter intro title cards in both `review` and `minimal` /
  `showcase` modes.

### Brand, typography, and marketing video theming (`video.Theme`)

All intro cards, lower-third bars, floating minimal step pills, browser window
frames, and native `<select>` dropdown popovers render with real proportional
TrueType/OpenType typography (`golang.org/x/image/font/opentype` with bundled
`gofont` regular/medium/bold weights and native OS `system-ui` font matching
for `<select>` menus at each element's computed CSS `font-size`).

Customize appearance per recording via CLI flags, `CICADEL_E2E_*` environment
variables, `video.Theme` in Go, or a reusable `--theme-file` JSON file:

| Flag | Environment variable | `video.Theme` JSON field | Values & behavior |
| --- | --- | --- | --- |
| `--theme` | `CICADEL_E2E_THEME` | `preset` | `slate` (default dark), `light`, `midnight`, `sunset`, or `emerald`. |
| `--theme-file` | `CICADEL_E2E_THEME_FILE` | — | Path to a JSON `video.Theme` file (CLI flags override file fields). |
| `--accent` | `CICADEL_E2E_ACCENT` | `accent` | `#RRGGBB` hex override for click ripples, target highlights, dropdown hover/checkmarks, pills, and intro accent bar. |
| `--bg` | `CICADEL_E2E_BG` | `backdrop_start`, `backdrop_end` | `HEX` or `HEX1,HEX2` backdrop gradient override (`#RRGGBB`). |
| `--frame-style` | `CICADEL_E2E_FRAME_STYLE` | `frame_style` | `auto` (default when `--frame` is set: `iphone` for `iphone`/`mobile`, `pixel` for `pixel`, `macos` for desktop/tablet), `macos` (36px title bar with traffic lights), `minimal` (rounded window + soft elevation shadow + hairline border with zero top title bar), `browser` (neutral cross-platform browser bar with padlock + URL pill), `iphone` (brushed titanium iPhone chassis with side buttons, Dynamic Island status bar, and non-obscuring home bar), or `pixel` (matte aluminum Google Pixel chassis with right-side power/volume rocker, punch-hole camera status bar, and gesture bar). Explicitly passing `--frame-style` implicitly enables `--frame`. |
| `--brand` | `CICADEL_E2E_BRAND` | `brand_name` | Replaces `"Cicadel Workflow E2E"` in the intro card footer (set `"hide_footer": true` in JSON or `Theme.HideFooter` to omit the footer completely). |
| `--brand-url` | `CICADEL_E2E_BRAND_URL` | `brand_url` | Clean custom domain or title shown in the `macos`/`browser` frame bar instead of internal workflow IDs. |
| `--font` | `CICADEL_E2E_FONT` | `font_path` | Path to a custom `.ttf`, `.otf`, or `.ttc` font file used across overlays and dropdowns. |
| `--cursor-scale` | `CICADEL_E2E_CURSOR_SCALE` | `cursor_scale` | Cursor sprite scale multiplier from `0.5` to `2.0` (default `1.0`). |

Example `--theme-file` (`brand-theme.json`):

```json
{
  "preset": "light",
  "accent": "#0ea5e9",
  "backdrop_start": "#f1f5f9",
  "backdrop_end": "#e2e8f0",
  "frame_style": "minimal",
  "brand_name": "Launchpad",
  "brand_url": "app.launchpad.dev",
  "hide_footer": false,
  "font_path": "./assets/fonts/BrandSans-Regular.ttf",
  "cursor_scale": 1.15
}
```

How the recording pipeline works:

1. **Raw clip capture & constant-FPS cursor compositing:** `cicadel e2e record`
   runs `go test` with `CICADEL_E2E_VIDEO=1`, `CICADEL_E2E_OUT_DIR` pointing at
   a temporary clips directory (or `<out>/clips` with `--keep-clips`), and the
   selected profile/overlay/cursor environment variables. During recording,
   interactions glide smoothly along curved Bezier paths dispatching real mouse
   moves (triggering native `:hover` states), type progressively into fields,
   visualize native `<select>` dropdown menus with themed pure-Go popovers and
   live option-hover choreography (avoiding headless Chrome's hidden OS select
   widgets), capture a final settled viewport screenshot before stopping, and
   composite supersampled anti-aliased cursors (`arrow`, `pointer`, `text`),
   expanding click ripples, and target-box highlights at constant FPS directly
   into `ffmpeg`.
2. **Pure-Go overlays, intro cards, and browser frames:** `video.Compose`
   renders anti-aliased intro cards, lower-third bars, floating minimal step
   pills, and optional showcase browser frames in pure Go — avoiding `ffmpeg`
   `drawtext`/fontconfig platform fragility.
3. **Merged chaptered MP4 reels:** clips are concatenated per role and viewport
   into H.264 `yuv420p` MP4 files with `-movflags +faststart`, optional subtle
   fade transitions, and embedded `;FFMETADATA1` MP4 chapter markers.
4. **Thumbnails and manifest:** `video.Compose` extracts `.png` poster
   thumbnails under `<out>/posters/`, writes `<out>/manifest.json` with reel
   durations, chapter timestamps, and step lists, and removes raw clips unless
   `--keep-clips` is set.
5. **Static review gallery:** `cicadel e2e gallery` (`video.GenerateGallery`)
   renders a self-contained `<out>/index.html` with role/viewport switching,
   clickable chapter timelines, step jump links, playback speed controls
   (`0.5x`–`2x`), MP4 download links, keyboard shortcuts (`Space` play/pause,
   `[` / `]` previous/next chapter), and zero external CDN dependencies. When
   `--serve` is passed, the local server binds strictly to loopback hosts
   (`127.0.0.1`, `::1`, or `localhost`).

> [!WARNING]
> Recorded videos, poster thumbnails, and manifests capture rendered UI output.
> Use synthetic personas (`e2e.DefaultTenants()`) and keep `videos/` out of
> production artifacts and public commits unless intended as documentation.
