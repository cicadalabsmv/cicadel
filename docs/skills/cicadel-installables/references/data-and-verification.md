# Models, migrations, upgrades and verification

## GORM and source layout

Applications can define normal GORM structs in `models.go`, multiple `.go` files in one package, or an imported `models/` package. Go compiles the package as a unit. Use `ModelOf` declarations in the app's `Models` registry; do not claim that unregistered structs are automatically discovered from filenames.

Use the host's `*gorm.DB`, pass request contexts with `WithContext`, and wrap related writes in explicit transactions. Defining a struct does not itself create a table. Distinguish GORM's query/model capabilities from the narrower subset supported by an experimental migration generator.

## Schema changes

Inspect the migration package/version before choosing commands. Record the supported providers and operations. Management commands use the first-party `contrib/migrations` module for recorded model state, declared alterations, version dependencies, checksum-aware execution and recovery. Never widen a provider claim just because GORM has a driver.

For recorded automatic migrations, compare model declarations with immutable recorded state, generate reviewable artifacts, and apply separately. Re-running unchanged models should produce no new migration. A generator should fail explicitly for unsupported renames, destructive changes, unknown types/default expressions, history mismatches and ambiguous data backfills instead of guessing.

Do not convert an existing handwritten SQL history into a model snapshot by inventing historical state. Require a documented baseline/adoption procedure and preserve all original SQL bytes. Installed packages own their migrations; a host must not write generated changes into a dependency cache during ordinary builds. Generate package migrations in the package's source checkout, review and version them, then consume the released artifacts.

New migration output is not automatically permission to execute it on a live or production database. Use disposable test databases for verification within the task's authorization. A generation command never mutates a database; a separate apply command has the normal deployment/data-change scope.

## Upgrade and removal

Pin the package revision in the consumer. Verify installation and recorded schema changes with representative data, constraints and failures. Released Cicadel versions follow the stability guarantee; do not invent compatibility obligations for unreleased designs. Apply append-only migration history; retain old artifacts after changing today's model types. Data migration operations must not depend on future runtime model definitions.

Removing registration/imports plus `go mod tidy` disables a package; it must not silently drop tables, reverse migrations or delete stored data. First-party promotion preserves app labels, command/resource namespaces and history identity. Change unreleased module paths directly; released paths follow the stability guarantee. First-party capabilities are core defaults composed through these contracts.

## Test selection and evidence

- Run package tests and applicable race checks in every module changed. Parent `go test ./...` excludes nested modules.
- Build a separate consumer and install the package through Go module/version selection. A temporary file-backed Go proxy is suitable for isolated install/upgrade tests; distinguish it from a real public release. Local replacements are useful but prove a different path.
- Exercise routes over real HTTP or `httptest`, commands, resource lookup and actual feature outcomes.
- For persistence, run clean install, no-op repeat, upgrade, rollback/failure and removal/data-retention tests on each claimed provider. Clearly report skipped tests when no test database is configured.
- For a generator, also check deterministic output, recorded history verification, no database access during generation, no-op/check/dry-run behavior, and refusal of unsupported changes without writing artifacts.
- Run appropriate vet/build/vulnerability checks after implementation; do not repeatedly broaden testing once relevant checks pass without a new reason.

Link source, tests and commands in the package's documentation. Mark only verified acceptance items complete. First-party batteries are core defaults through the same public contracts; don't declare the whole framework or multi-provider migration system complete from one package's passing tests.

## Recorded migration installable

Standard projects use `manage.go makemigrations APP`, `generatequeries`, `migrate`,
`migrate verify` and `showmigrations`; see `docs/migrations.md`. Standalone tools
remain lower-level access to the same engine for import and history maintenance. Package-owned embedded histories use `Definition.Source`
with an `fs.FS`; include hidden import manifests using `//go:embed all:migrations`.
Generation writes only to an explicit source checkout. Custom fields require
versioned built-in storage mappings. Existing handwritten histories require
reviewed per-version snapshots before import and verified adoption. Keep original
files when creating replacement bundles. No published installable release has
been verified; local replacement tests establish source compatibility only.
