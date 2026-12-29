# Build with an AI agent

Give your coding agent a task and the documentation index for your application's
version. Use this page to pick the right index and copy a starting prompt.

## Choose the documentation version

Pick a version with **Documentation version** on this page. The links and prompts
below change to match it.

| Version | Content |
| --- | --- |
| `dev` | Follows ongoing development |
| Released versions | Frozen; match that release exactly |

- [Application documentation index](https://cicadel.dev/en/dev/llms.txt)
  links to focused Markdown guides.
- [Complete application documentation](https://cicadel.dev/en/dev/llms-full.txt)
  bundles every guide, for when the agent needs broader context.

> [!TIP]
> The root `/llms.txt` currently points to `dev`. Put the version-specific URL in
> saved project instructions.

## Start an application

```text
Use https://cicadel.dev/en/dev/llms.txt as your Cicadel documentation index.
Create a new application in ./myapp with module example.com/myapp.
The application should: [describe the users, screens, data and permissions].
Read the relevant guides before choosing APIs. Show concrete Go and .templ code.
Configure PostgreSQL for the standard accounts and recorded-migration workflow.
Register apps explicitly, rebuild generated UI, and run checks and tests.
Verify the resulting HTTP behavior and report the local URL and any remaining setup.
```

## Add a feature to an existing application

```text
Read https://cicadel.dev/en/dev/llms.txt.
First inspect this project's go.mod, registered apps, routes and existing UI.
Add [feature] using the project's conventions and matching Cicadel version.
Implement its handlers, components, validation and permissions.
If the schema changes, generate and review a recorded PostgreSQL migration.
Run the affected tests and the project's normal checks. Summarize the result.
```

## Fix a bug

```text
Use https://cicadel.dev/en/dev/llms.txt and the relevant API guide.
Reproduce this problem: [steps, expected result, actual result].
Find the failing request or data flow, add a regression test, and fix it.
Preserve existing authorization, CSRF checks and migration history.
Run the test against the real affected behavior and report what passed.
```

## Give the agent useful context

Tell the agent:

- the application module path;
- the screen or route to change;
- the expected behavior;
- who may access the data.

> [!WARNING]
> Supply secrets through your agent's secure mechanism. Never paste them into a prompt.

For specialized work, point the agent at a skill. Skills are optional instructions
for building applications and reusable packages.

- [End-to-end application delivery skill (workflow)](skills/cicadel-workflow/SKILL.md)
- [Component-authoring skill](skills/cicadel-components/SKILL.md)
- [Installable-app skill](skills/cicadel-installables/SKILL.md)

## Use the local deterministic codegen workflow

From the application directory, open the [codegen cookbook](codegen-cookbook.md)
for the pinned version and inspect the project.

```sh
go tool cicadel docs codegen
go run manage.go describe --json
```

Use `startapp NAME --crud MODEL` for a new web resource or `--fullstack MODEL`
to include a JSON API. For an existing model, preview the generated files with
`go tool cicadel generate crud APP:MODEL --dry-run --json`. Review permissions, migrations and
`ui/kit` templates, attach workflow requirement specs, generate role catalogs
with `go tool cicadel workflows generate`, add `apptest` and `pkg/apptest/e2e`
coverage, and run `go tool cicadel verify --json`.

### Workflow specs and browser E2E verification

Keep user-facing requirements traceable from source to tests and UI review:

```sh
go tool cicadel workflows generate
go tool cicadel workflows check --strict --json
go tool cicadel e2e install --check --json
go tool cicadel e2e test --race
go tool cicadel verify --strict --e2e --json
go tool cicadel e2e record --json
go tool cicadel e2e gallery --serve
```

- `cicadel workflows generate` scans Go doc comments (`// cicadel:workflow`)
  and typed `workflows.Spec` route/resource metadata to render deterministic
  `agentdocs/workflows/{role}.md` catalogs and `README.md`.
- `cicadel workflows check` validates spec phrasing, unique IDs, bidirectional
  E2E links, pre-E2E RBAC/parity anomalies, and catalog freshness.
- `cicadel verify` includes `workflow_specs` by default (strict mode via
  `--strict` or `CICADEL_WORKFLOW_STRICT=1`) and runs headless browser tests in
  an `e2e_tests` stage (`CICADEL_E2E_VIDEO=0`) when `--e2e` is passed.
- See [workflow specs and browser E2E testing](workflows-and-e2e.md) for the
  complete spec grammar, `pkg/apptest/e2e` harness, and video gallery pipeline.

Import HTTP middleware from `github.com/cicadalabsmv/cicadel/pkg/middleware/<name>`,
such as `github.com/cicadalabsmv/cicadel/pkg/middleware/cors`.

## Local MCP server (optional)

Projects pinning Cicadel in `go.mod` can expose read-only project introspection,
offline versioned docs, and verification tools over stdio JSON-RPC 2.0 using
`go tool cicadel mcp`:

```json
{
  "mcpServers": {
    "cicadel": {
      "command": "go",
      "args": ["tool", "cicadel", "mcp"]
    }
  }
}
```

The server exposes `cicadel_describe`, `cicadel_routes`, `cicadel_models`,
`cicadel_check`, `cicadel_ui_list`, `cicadel_docs`, `cicadel_verify`,
`cicadel_generate`, and `cicadel_workflows`, and scrubs environment and `.env`
secrets from diagnostic text. `cicadel_workflows` is read-only and returns
discovered workflows, role coverage, pre-E2E RBAC/parity anomalies, catalog
freshness findings, and an optional summary of recorded E2E reels from
`videos/manifest.json` (or a custom project-relative `video_dir`). The server
runs read-only by default (`cicadel_verify` enforces `check_only: true` and
`cicadel_generate` enforces `dry_run: true`); pass `--dir DIRECTORY` to target
another project directory or `--allow-mutate` to allow mutating UI rebuilds
during `cicadel_verify` and file generation during `cicadel_generate`.

### Live development loop

In v0.7 development builds, run [`go tool cicadel dev`](foundation.md#development-rebuild-and-restart)
in an existing `manage.go` project. Open the printed loopback URL. The proxy
holds requests during rebuilds, swaps CSS in place and reloads tabs after
other changes. A same-origin script and an external stylesheet in the
overlay's shadow root show build and startup errors under the default CSP.
Inspect [runtime errors and browser telemetry](foundation.md#inspect-a-running-dev-server)
after exercising a route. Enable [local debug pages](error-pages.md#local-debug-pages)
only in trusted development environments.

The stdio server discovers the dev server on each live call using the
canonical path of `--dir`. You can start either
process first. If discovery is missing, stale or unreachable, status and log reads
return `{"running":false,"hint":"Run: go tool cicadel dev"}`. The nine
project tools above work independently of the dev server.

1. Call `cicadel_dev_status` before editing. Record `ready_generation`.
   The response also includes the current target `generation`, `state`,
   `child_pid` and retained `error_counts`.
2. Save the edit and call `cicadel_dev_wait_ready`. For example, after
   generation 4, send `{"min_gen":5,"timeout_sec":30,"settle_ms":350}`.
   This avoids accepting the old child before the watcher sees the save.
   The server waits up to 15 seconds by default, with no settle delay.
   Build and startup failures return immediately with `error`. Check
   `timed_out` and `state` before exercising the changed route.
3. Call `cicadel_dev_errors` after the rebuild and after exercising the
   route. Filter by `kind` (`all`, `build`, `startup`, `runtime`, `browser`).
   The build history includes startup failures with `type: "startup_error"`.
   Correlate panics with `cicadel_dev_requests` by request ID. Use
   `status_min` and `path_prefix` for requests, or `level` and `stream`
   (`app` or `build`) with `cicadel_dev_logs`. All three lists accept
   `limit` and an exclusive `since_seq`. Keep a cursor for each list.
4. Run [browser checks](#browser-checks) on the changed route, fix failures
   and run `cicadel_verify` before delivery.

`cicadel_dev_restart` requires an explicit `--allow-mutate` on the serving
command (`cicadel mcp` for stdio or `cicadel dev` for HTTP). It queues a
full rebuild by default. Set `rebuild: false` to restart the ready binary
or `clear_buffers: true` to discard history before restarting. Wait for
the next generation to confirm the result. Both transports default to
read-only MCP tools. Enabling mutation also permits generation and UI builds.

### Browser checks

Start `go tool cicadel dev` in a trusted local project. In another terminal,
run these commands from that project or add `--dir DIRECTORY`.

```sh
go tool cicadel dev screenshot / --viewport mobile --color-scheme dark --out mobile.png --json
go tool cicadel dev snapshot / --selector main
go tool cicadel dev check-page / /accounts/login --viewport desktop,mobile --json
go tool cicadel dev interact / --steps '[{"action":"click","selector":"#more"},{"action":"wait_selector","selector":"#details"}]' --out details.png --json
```

Browser discovery checks `dev --chrome PATH`, `CICADEL_CHROME_PATH`, the pinned
cache, then installed Chrome, Chromium, Brave and Edge. If needed, explicitly run
`go tool cicadel dev browser install`. It verifies the platform archive against
a pinned SHA-256 digest before extracting Chrome Headless Shell under
`<UserCacheDir>/cicadel/chrome/<version>/`. No capture downloads a browser.
The CLI drives Chrome through pipes on macOS and Linux, or a loopback
WebSocket on Windows. The browser runs only in development tooling.

The server waits up to 15 seconds for readiness and reuses one browser for
five minutes of inactivity. Run captures sequentially. Each path and viewport
gets a fresh incognito context, discarded even on failure. The tool waits for
page load, network idle (excluding the dev event stream), fonts and two
animation frames. Use `--wait-selector CSS` for asynchronous content. An
individual capture has 30 seconds, with a 90-second budget for the batch.

- Choose `desktop` (1280×800), `tablet` (768×1024), `mobile` (390×844) or
  `WxH`. Set `--dpr` from 0.5 to 3 and `--color-scheme light|dark`.
  Screenshots default to `screenshot.png`. Use `--full-page` or `--selector CSS`
  for a different region. The limit is 32 megapixels.
- `--json` prints status, request ID, viewport and document dimensions,
  overflow, stylesheet count, broken images, console errors, exceptions,
  network failures, matching server errors and an accessibility summary.
  Snapshots include the pruned accessibility tree, optionally scoped by
  `--selector`. Hidden elements may have no accessibility node.
- `check-page` accepts up to 32 path and viewport combinations and exits
  nonzero for HTTP errors, console errors, exceptions, failed requests,
  broken images, horizontal overflow or POST forms without a recognized
  CSRF field. This heuristic recognizes nonempty `csrf_token`,
  `csrfmiddlewaretoken` and `_csrf` fields. It cannot verify server enforcement
  or detect tokens supplied only through JavaScript headers.

| MCP tool | Example arguments |
| --- | --- |
| `cicadel_dev_screenshot` | `{"path":"/","viewport":"mobile","full_page":true}` |
| `cicadel_dev_dom_snapshot` | `{"path":"/","selector":"main"}` |
| `cicadel_dev_browser_check` | `{"paths":["/","/accounts/login"],"viewport":"desktop,mobile"}` |
| `cicadel_dev_interact` | `{"path":"/","steps":[{"action":"fill","selector":"#q","value":"tea"},{"action":"submit","selector":"form"}],"screenshot":true}` |

MCP screenshots return an inline PNG image block and a JSON text block.
Interaction runs 1–20 steps and can **change application data**. Enable
`--allow-mutate` on the serving MCP command for this tool. The CLI and
authenticated control API allow explicit interaction directly. Use `navigate`
with a local `path`, `click`, `submit` or `wait_selector` with a CSS `selector`,
`fill` or `select` with a `selector` and `value`, or `wait_idle`. The runner
stops at the first failed step. Inspect `steps` and the final report. Request
a final image with `screenshot: true` or CLI `--out FILE`. The corresponding
authenticated POST endpoints are `/_cicadel/dev/browser/` followed by
`screenshot`, `snapshot`, `check` or `interact`.

Navigation stays on the application origin. Public external resources such
as CDNs require `--allow-external` (MCP `allow_external`). Other loopback
origins, private and link-local networks, local files and browser-internal
pages remain blocked. For standalone CLI use, pass a full loopback URL
or `--url http://127.0.0.1:8000` with local paths. A per-capture `--chrome`
also selects standalone mode. This mode has no warm pool across commands,
dev readiness, server history or `--as`. Only inspect trusted applications.
Even loading a page runs its JavaScript. Images and page content can contain
private data. Keep captures out of source control and public prompts.

#### Authenticated captures

For local test users, set `CICADEL_DEV_AUTH=1` before starting the dev server
and use `--as user@example.com` or MCP `"as":"user@example.com"`. This invokes
`go run manage.go dev-session --user user@example.com` through the built
management binary. It requires Debug, SecureRedirect off, a literal loopback
bind IP, an active account and a shared session store. It creates an HttpOnly
session for 15 minutes by default (`--ttl` up to one hour, capped by project
lifetimes). Its JSON output is a **bearer credential**. Never log or paste it.
There is no HTTP login bypass. Generated projects with a compatible accounts
module register the command. Existing projects can register
`commands["dev-session"] = browser.DevSessionCommand(app.Settings, os.Stdout)`
in the project management command map.

Alternatively use `--login-email user@example.com --login-password-env TEST_PASSWORD`.
The CLI reads the named variable. The browser loads `/accounts/login`
(override with `--login-path`) and submits a same-origin POST with the rendered
hidden fields and cookies. The form must have a username or email input and
a password input. Successful login must redirect with 302 or 303 and set an
HttpOnly session cookie. The dev server caches this cookie in memory for
up to 15 minutes or its earlier expiry. Restart the dev server to clear it.
Use disposable local credentials. Never put passwords in interaction steps.

### Streamable HTTP MCP

A trusted local client can read the [mode 0600 discovery file](foundation.md#local-control-api)
at `<UserCacheDir>/cicadel/dev/<sha256(absDir)>.json` and POST to
`<url>/_cicadel/dev/mcp` with `Authorization: Bearer <token>`. Use the
record's loopback host and port. If present, `Origin` must match that
origin and `Sec-Fetch-Site` must be `same-origin`. Refresh the record on
each dev server launch. Keep the token out of prompts, logs and source
control. It also authorizes the underlying dev control API, including restart.

Send one JSON-RPC message per POST (up to 1 MiB) with
`Content-Type: application/json` and `Accept: application/json, text/event-stream`.
Initialize with protocol `2025-06-18` or `2025-03-26` and send the negotiated
`Mcp-Protocol-Version` on subsequent requests. The endpoint is stateless.
Requests get JSON replies and notifications get an empty HTTP 202. There is
no GET event stream. Only connect to projects you trust because inspection
and verification can run project code.

## Framework design is separate

Application work does not need the framework roadmap or implementation history.
Those documents have a [separate framework index](https://cicadel.dev/en/dev/framework/llms.txt).
Read [the philosophy](philosophy.md) only for the reasoning behind Cicadel's design.
