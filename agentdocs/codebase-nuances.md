# Cicadel Codebase Nuances & Contributor Invariants

Internal engineering nuances for agents and contributors working on Cicadel itself. Keep public, user-facing framework explanations in `docs/`; record internal codebase mechanics, test constraints, and repo invariants here.

## Repository Hygiene (`internal/repocheck`)

Run `go test ./internal/repocheck` first after any structural or doc change. It enforces four strict invariants:

1. **Root layout (`TestRootLayoutHygiene`):** Exactly ten root directories (`.github`, `agentdocs`, `benchmarks`, `cmd`, `contrib`, `docs`, `examples`, `internal`, `pkg`, `website`) and the explicit `rootFiles` allowlist. Black-box tests of root `package cicadel` belong in `internal/cicadeltest/`, not new `*_test.go` files at the root.
2. **Markdown placement (`TestMarkdownPlacement`):** Markdown files may live only in the five root files (`AGENTS.md`, `CHANGELOG.md`, `CLAUDE.md`, `README.md`, `SECURITY.md`), `README.md` inside subdirectories, `agentdocs/`, or `docs/`.
3. **No leaked local paths (`TestNoLeakedLocalPaths`):** Rejects machine-specific paths, home-directory paths (except explicit placeholders such as `/home/you`), Homebrew install paths, and non-generic local usernames across all tracked and untracked non-ignored files.
4. **Middleware imports (`TestMiddlewareLayout`):** Rejects legacy root middleware shims (`bodylimit`, `canonical`, `compress`, `cors`, `errorpages`, `ratelimit`, `timeouts`); always import from `pkg/middleware/<name>`.

## Scaffolding & Generated Agent Docs Sync

- `internal/scaffold/auth/AGENTS.md.txt` is rendered into every generated project's `AGENTS.md` alongside `CLAUDE.md` (`@AGENTS.md`), `DESIGN.md`, `TESTING.md`, and `agentdocs/README.md`.
- `internal/scaffold/agent_docs_test.go` enforces:
  - Generated `AGENTS.md` stays concise (**75–145 lines**).
  - Every field on `project.Deps` (`project/deps.go`), entrypoint signatures in `project/apps.go`/`project/urls.go`/`project/api.go`, and Tailwind v4 `@theme` tokens in `project/styles/input.css` stay synchronized with `AGENTS.md.txt`.
  - Generated `DESIGN.md` stays proactive/timeless (avoid words checked by the test such as `"deslop"`).
- `internal/scaffold/scaffold.go` embeds `auth/*.txt` (`//go:embed auth/*.txt`) and runs `go/format.Source` on generated `.go` files (excluding `*_templ.go`, which `uic.Compile` formats) before atomic output.

## Testing & Runtime Nuances

- **`apptest.StartProject` vs. `t.Parallel()`:** `StartProject` configures process env vars via `t.Setenv`, so Go's `testing` package panics if combined with `t.Parallel()` in the same test or ancestor test. Use `apptest.New` with `postgres.New` or `apptest.MigratedDB` for parallel tests.
- **Database parity:** Core operations must pass on both PostgreSQL (`CICADEL_TEST_DATABASE_URL`) and pure-Go SQLite (`CGO_ENABLED=0`, `modernc.org/sqlite`). Unsupported SQLite capabilities (`pgsearch`, River jobs) must fail explicitly rather than silently degrade.
- **Offline introspection & nil-DB resources:** Commands like `manage.go routes`, `describe`, `openapi`, `makemigrations`, and `check --skip-db` run with `DB`, `Accounts`, `Browser`, `Sessions`, and `Admin` set to `nil`. `views.NewResource[T]` must still build routes/schemas offline and fail closed with HTTP `503` if actually served with a nil DB.
- **Optimistic locking in custom actions:** Custom `views.Action.Run` callbacks must increment `Version++` explicitly when `VersionField` locking is enabled and save with `tx.Omit(clause.Associations).Save(...)`.
- **Nested `contrib/` modules & `go.work`:** The six `contrib/` modules (`accounts`, `docgen`, `formsets`, `migrations`, `querygen`, `s3`) and `examples/component-library` are independent Go modules wired into `go.work`. When testing standalone module compatibility (as `migration-installables.yml` does), run with `GOWORK=off` inside the nested module directory.

## Documentation & Website Boundary

- `docs/` feeds both `docs/embed.go` (`//go:embed *.md reference/*.md`, consumed by `cicadel docs`) and `website/data/navigation.json` (published to `cicadel.dev`).
- Do not move or rename files referenced by `website/data/navigation.json` or `internal/cicadeltest/codegen_cookbook_test.go` without updating those references and running the website verification checks.
- Fenced code blocks after `<!-- example: PATH -->` or `<!-- file: PATH -->` in `docs/` are verified by `python3 website/scripts/test-examples.py`.

## CLI, Codegen, MCP & CI Nuances

- **`cmd/cicadel/generate.go` <-> `pkg/codegen`:** Keep CLI flags synchronized with `pkg/codegen` option structs, preserve non-overwrite defaults (`--dry-run` / `--force`), emit `GenerateReport` for `--json`, and always generate fail-closed `Scope` + `Authorize`/policy stubs.
- **`internal/mcp` safety default:** `cicadel mcp` is read-only by default (`cicadel_verify` forces `check_only=true`, `cicadel_generate` forces `dry_run=true`). File writes, dev restarts, and browser interactions require `--allow-mutate`.
- **CI path filters (`.github/workflows/`):** `ci.yml`, `accounts.yml`, `formsets.yml`, and `migration-installables.yml` filter `push` and `pull_request` to code/module paths (excluding `**/*.md` and `.github/**`) while keeping `workflow_call` (for `release.yml`) and `workflow_dispatch` unconditional.
