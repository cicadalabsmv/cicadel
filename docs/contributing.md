# Contributing

Cicadel is experimental. Start with a focused issue or change and describe the behavior you want to improve.

## Work locally

Use the Go version declared in `go.mod`. Pure-Go SQLite works out of the box
for local development and isolated tests; use PostgreSQL 18 for PostgreSQL
integration tests (`CICADEL_TEST_DATABASE_URL`). Read the repository's
`AGENTS.md` for project layout and contribution requirements.

The [architecture guide](architecture.md) describes package boundaries. The [testing guide](testing.md) explains application fixtures and database-backed tests.

## Documentation

Edit the Markdown guides in `docs/` or the relevant module README. The documentation website imports these files during its Hugo build, so fixes stay shared between GitHub and the published site.

See the [website authoring instructions](../website/README.md) for local builds, navigation and release snapshots.

## Verify changes

Run the checks in all applicable `.github/workflows/` workflows before pushing. Include nested Go modules and real PostgreSQL integration tests. UI changes require the matching Cicadel CLI's `ui build` and `ui check --json`; commit authored and generated files together.

Keep changes focused. Do not stage unrelated work in a shared checkout. Report validation results and known limitations with your change.

## Update the documentation site

Edit source guides in `docs/`; write for developers building applications, with
short explanations, working code and useful agent prompts. Put framework design
and implementation history in the separate framework section.

Follow [the website authoring guide](../website/README.md) for navigation, LLM
exports, version snapshots and local checks. Edit only the source files.
The site build generates `website/public/`. Use the publishing procedure in
the website guide when deploying documentation.
