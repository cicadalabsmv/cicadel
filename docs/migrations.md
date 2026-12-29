# Recorded model migrations

For composite primary and foreign keys, shared-key one-to-one models, embedded fields, proxy table ownership and polymorphic relation limits, see [model patterns](model-patterns.md).

Migrations record every schema change as reviewable SQL. Use them whenever you add
or change a model: run `makemigrations`, review the SQL, then run `migrate`.

GORM runs your queries at runtime. It never replaces recorded history with
`AutoMigrate`.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/topics/migrations/index.md.
Add [model or schema change] through the application's registered Models and
recorded PostgreSQL history. Generate and review SQL, test against a disposable
database, and report the plan before touching an existing production database.
Do not use AutoMigrate or rewrite applied migration files.
```

## How it works

![Models flow through makemigrations into a reviewable SQL file, then migrate applies it to PostgreSQL and records the history](diagrams/migrations-flow.svg)

1. You register models in your app's `Models()`.
2. `makemigrations` compares them with the recorded history and writes a new SQL file.
3. You review the SQL, commit it and rebuild the application.
4. `migrate` applies pending changes to the configured database and records the checksums.

The first-party `contrib/migrations` module does the work: generation, historical
state, version dependencies, execution, verification and recovery. The standard
management commands use it.

## SQLite provider contract

In v0.7, set `DATABASE_URL=sqlite://app.db`, `file:app.db` or `:memory:`.
Use a file when separate processes need the same schema. `database.Open`
uses one writer connection per pool, enables foreign keys and a five-second
busy timeout on every connection, and selects WAL for files. Transactions
begin with an immediate writer reservation. Use the transaction handle for
all work inside a callback.

Generate and review one PostgreSQL history. `migrations.Renderer("sqlite")`
version 1 renders the validated snapshots for new tables, primary and foreign
keys, checks, unique and ordinary indexes, and additive columns. The runner
compares SQLite's stored definitions with the recorded state and commits DDL
and checksums together. Tables use `STRICT` with storage-class checks.
Tables with timestamps use checked columns so the Go driver can scan
`TIMESTAMP` into `time.Time`. Integer ranges, boolean values and bounded
strings have explicit checks. SQLite serializes writers and has different
Unicode case folding and SQL semantics. Verify application-specific SQL
against PostgreSQL.

PostgreSQL is required for authored data SQL, arbitrary imported Goose SQL,
replacement bundles, concurrent indexes, exclusion constraints, custom
operator classes, adding constraints to existing tables, adding the first
timestamp to an existing strict table, and alterations requiring a rebuild.
The bundled accounts schema has reviewed, fingerprinted legacy snapshots.
Run PostgreSQL-only workflows against PostgreSQL, including adoption,
baseline and interrupted concurrent migration recovery.

## PostgreSQL provider contract

The schema editor's nontransactional DDL forms are `CREATE INDEX CONCURRENTLY`
and `DROP INDEX CONCURRENTLY`. Both use a durable dirty marker and explicit
`migrate recover` after interruption, including manual cleanup of a failed
build's invalid index. `REINDEX CONCURRENTLY` is a maintenance operation with
no recorded schema transition and is not offered by the editor.

Before executing pending migrations, the runner checks every generated operation
against the connected server version. All current operation kinds require
PostgreSQL 14 or later. `Index.NullsNotDistinct` on a unique index or constraint
requires PostgreSQL 15. An unsupported feature reports the migration,
operation, feature and required version before any migration step executes.

The PostgreSQL migration runner accepts
PostgreSQL 14 or later, with no upper bound, and checks the connected version
before running pending DDL; a run with nothing pending checks no version.
PostgreSQL 18 is the version exercised by CI; the provider tests run against a
real PostgreSQL 18 server. Set
`DATABASE_URL` to a PostgreSQL URL or keyword DSN accepted by the GORM PostgreSQL
driver. Connection pool limits come from `settings.Settings`; `database.Open`
checks connectivity before returning. Use a separate disposable database for
integration tests. Versions 14 through 17 are accepted but are not exercised by
the CI conformance test.

The versioned `migrations.Renderer("postgres")` renders historical model state
offline. The supported built-in mappings include integer, boolean, text/VARCHAR,
bytea, double precision and timestamptz. Typed fields support UUID, JSONB,
numeric and arrays, among the explicit [storage types](../contrib/migrations/README.md).
Recorded indexes include btree, hash, GIN, GiST, SP-GiST and BRIN, partial
predicates, operator classes and deferrable unique constraints. PostgreSQL
enforces recorded checks and foreign keys. Schema object names are checked
against pinned cross-app tables, indexes and sequences before SQL is generated.
New artifacts record renderer version 2; artifacts without a renderer version use
the original version 1 SQL grammar. `RenderOptions.Version` selects either
version for offline rendering. Foreign-key state can set `Deferrable` and
`InitiallyDeferred` (the latter requires `Deferrable`).

`PostgreSQLRenderer.RenderOperations` renders explicit `Operation` values in
order and returns reverse SQL in reverse order. The operation set covers tables,
columns, many-to-many join tables, ordinary and concurrent indexes, unique,
foreign-key, check and exclusion constraints, identity and primary-key
transitions, drops, renames, alterations and comments. It validates required
fields and rejects contradictory fields before producing SQL. Backfills and
destructive drops return an executable irreversible marker. Concurrent index
operations must be alone and set `SchemaSQL.NonTransactional`.
The [PostgreSQL operation matrix](../contrib/migrations/operation_reversal_test.go)
compares the schema before and after applying each reversible operation and its
reverse SQL, and checks markers for irreversible operations.
Installable packages call `RecordOperations(definition, after, operations,
options)` in their source checkout and embed the resulting immutable SQL files.
The call records typed operations and the resulting `State` snapshot in the
versioned artifact. The same catalog, checksum, plan, SQL preview, version
preflight, apply, verify and rollback paths handle those files. The package
author supplies an accurate resulting snapshot; the runner checks it against
PostgreSQL before committing. An embedded `Definition.Source` is read-only.

For example, in a package migration generation tool:

```go
table := migrations.Table{Name: "shop_products", Columns: []migrations.Column{
    {Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
    {Name: "sku", Type: "text", NotNull: true},
}}
definition := migrations.Definition{Name: "shop", Directory: "assets/migrations"}
_, err := migrations.RecordOperations(definition,
    migrations.State{Tables: []migrations.Table{table}},
    []migrations.Operation{{Kind: "create_table", Table: table.Name, Definition: &table}},
    migrations.Options{Name: "initial"})
```

Embed `assets/migrations` in the package's `cicadel.App.Migrations` field.
The exported `Operation` and `RecordOperations` APIs are covered by the
[stable surface](releases.md#the-stable-surface); recorded artifact bytes and
history remain usable under the [data guarantee](releases.md#your-data-is-always-protected).
Existing recorded SQL continues to render byte-for-byte identically.
Generated declared changes, including backfills and primary-key transitions,
pass through the version selected by the migration artifact. Squashing renders
an optimizable endpoint with the current renderer. SQL retained from recorded
history is copied verbatim to preserve its original bytes.

Ordinary DDL is transactional: a failed or rolled-back migration leaves its
schema changes unapplied. A migration containing exactly one explicitly selected
concurrent index addition runs outside a transaction, with a dirty marker and
the [recovery workflow](#recovery). Unsupported types, index options,
ambiguous changes and other nontransactional SQL produce diagnostics during
generation; review those and use an explicit supported change or authored data
migration. GORM remains the runtime query layer and does not apply schema changes.

`migrations.ApplyOptions` accepts `LockTimeout` and `StatementTimeout` as Go
durations. Positive values are rounded up to milliseconds and set for the
migration session; the prior settings are restored after the run. Zero retains
the server defaults. These controls apply to transactional and concurrent steps.

## Add a model

`startproject` already includes accounts, formsets, the migration commands and
typed query generation. `startapp blog` creates an app with:

- a `Models()` function,
- a `MigrationDirectory`,
- an embedded migration filesystem.

Register `blog.New()` in `project/apps.go`. Keep the existing first-party
registrations.

Then add and register a model in `apps/blog/models.go`:

<!-- example: migrations/apps/blog/models.go -->
```go
package blog

import "github.com/cicadalabsmv/cicadel"

type Note struct {
    ID int64 `gorm:"primaryKey"`
    Title string `gorm:"not null"`
}

func (Note) TableName() string { return "blog_notes" }

func Models() []cicadel.Model {
    return []cicadel.Model{cicadel.ModelOf[Note]("note", "blog_notes")}
}
```

## Model fields, relations and validation

The recorded migration generator maps GORM boolean, signed/unsigned integer,
float, string (`size:` for `VARCHAR`), byte slice and time fields to PostgreSQL.
Pointer fields are nullable; `not null`, scalar `default:`, primary-key identity,
named checks (`check:`), unique and ordinary indexes are recorded. The `fields`
package below supplies UUID, decimal, JSON and array mappings. Review the
generated SQL before applying it; GORM is the runtime ORM and never calls
`AutoMigrate` on the standard path.

### Explicit column types

A `gorm:"type:..."` tag that spells one of these built-in mappings is accepted
on a field of the matching Go type. No `CustomTypes` entry is needed:

```go
type Setting struct {
    ID     int64
    Config string `gorm:"type:text;not null;default:'{}'"` // TEXT
    Name   string `gorm:"type:varchar(255)"`                // VARCHAR(255)
}
```

| Go field | Accepted `type:` spellings | Column |
| --- | --- | --- |
| `string` | `text`, `varchar`, `character varying` | `TEXT` |
| `string` | `varchar(n)`, `character varying(n)` | `VARCHAR(n)`, same as `size:n` |
| `bool` | `boolean`, `bool` | `BOOLEAN` |
| integers | `smallint`, `integer`, `bigint` (and `int2`, `int`, `int4`, `int8`) | `SMALLINT`, `INTEGER`, `BIGINT` |
| floats | `double precision`, `float8` | `DOUBLE PRECISION` |
| `time.Time` | `timestamptz`, `timestamp with time zone` | `TIMESTAMPTZ` |
| `[]byte` | `bytea` | `BYTEA` |

- Spellings ignore case and extra spaces.
- `varchar(n)` takes a length from 1 to 10485760. A different `size:` on the
  same field is an error.
- A spelling on the wrong Go type, such as `type:text` on an `int64`, is an
  error that names the Go type it needs.
- The storage types in [the next section](#money-json-uuid-and-array-fields),
  such as `jsonb` and `numeric(12,2)`, are accepted too.
- Any other type needs a [`CustomTypes` entry](#custom-field-migration-metadata).
  The error lists the accepted spellings. A `CustomTypes` entry with the same
  key always wins.

For a nullable belongs-to relation, use a pointer foreign key and a pointer
association:

```go
OwnerID *int64
Owner   *Owner `gorm:"foreignKey:OwnerID;constraint:OnDelete:SET NULL"`
```

The migration generator rejects `SET NULL` on a `not null` foreign key and
`SET DEFAULT` on a required foreign key without a recorded default. These rules,
like the schema-name collision checks, apply only when a new migration is
generated: recorded history written by an earlier release, including such a
foreign key, keeps loading, applying and verifying unchanged. Fix the model
before generating the next migration. `CASCADE`,
`RESTRICT` and `NO ACTION` are also supported. Define a relation from one side
when possible; if both sides declare it, ensure their constraint actions agree.

An implicit many-to-many association uses `gorm:"many2many:post_tags"`.
Register both models. The generated migration records the join table's composite
key, foreign keys and reverse-key index. Add `constraint:OnDelete:CASCADE` to
remove join rows when either owner is deleted. Use an explicit registered join
model when the association itself has fields.

Use GORM model hooks for model-wide runtime validation, for example
`func (n *Note) BeforeSave(*gorm.DB) error` returning an error for an invalid
combination of fields. GORM invokes it for `Create` and `Save`; database
`NOT NULL`, `CHECK`, `UNIQUE` and foreign-key constraints remain authoritative for
all writers. Model forms also provide `Field.Check` and `Config.BeforeSave` for
request-specific validation. Check every returned database error.

In a fresh project, run `cicadel startapp blog`, register `blog.New()` in
`project/apps.go`, register the models in `blog.Models()`, then run
`go run manage.go makemigrations blog --name initial` and
`go run manage.go migrate`. Keep the generated SQL and embedded migration
history with the model code.

## Money, JSON, UUID and array fields

The core `fields` package has typed fields for PostgreSQL storage types with no
plain Go equivalent. They work in models, migrations and typed queries without
registering custom types:

```go
import "github.com/cicadalabsmv/cicadel/pkg/fields"

type Invoice struct {
    ID       fields.UUID           `gorm:"primaryKey"`
    Total    fields.Decimal        `gorm:"type:numeric(12,2);not null;default:0"`
    Discount *fields.Decimal       `gorm:"type:numeric(5,2)"`
    Details  fields.JSON[Details]  `gorm:"not null"`
    LineIDs  fields.Int64Array     `gorm:"not null;default:'{}'"`
    Tags     fields.TextArray
    Parent   *fields.UUID
}

invoice := Invoice{
    ID:      fields.NewUUIDv7(),
    Total:   fields.MustParseDecimal("19.99"),
    Details: fields.NewJSON(Details{Customer: "Aminath"}),
    LineIDs: fields.Int64Array{1, 2},
}
```

| Type | Column | Notes |
| --- | --- | --- |
| `fields.Decimal` | `numeric`; give money `type:numeric(p,s)` | Exact. `Add`, `Sub`, `Mul`, `Round`, `Cmp`. JSON is a string such as `"19.99"`. |
| `fields.JSON[T]` | `jsonb` | Holds `Data T`, encoded with `encoding/json`. |
| `fields.UUID` | `uuid` | `NewUUID` (random) or `NewUUIDv7` (time-ordered keys). |
| `fields.Int64Array` | `bigint[]` | One-dimensional; NULL elements are rejected. |
| `fields.TextArray` | `text[]` | One-dimensional; NULL elements are rejected. |

Use a pointer, such as `*fields.Decimal`, for a nullable column. `Decimal` and
`UUID` reject SQL NULL rather than invent a zero value.

Migrations map these storage types directly. Any field whose GORM `type` tag, or
whose type's `GormDataType`, names one of `uuid`, `json`, `jsonb`, `numeric`,
`numeric(p,s)`, `decimal(p,s)`, `date`, `time`, `timestamp`, `interval`, `inet`,
`cidr`, `macaddr`, `bigint[]`, `integer[]`, `text[]` or `uuid[]` is recorded
without a `CustomTypes` entry. A serializer field such as
`map[string]any` with `serializer:json;type:jsonb` works the same way. Explicit
`CustomTypes` entries still take precedence; see
[custom fields](../contrib/migrations/README.md#custom-fields-and-serializers).

### Custom field migration metadata

A custom Go field implements `sql.Scanner`, `driver.Valuer`, and
`GormDataType() string` for runtime GORM access. Register its PostgreSQL
storage type through `CustomTypes` on the app's `migrations.Definition`, keyed
by that GORM data type (or an explicit `gorm:"type:..."` tag). For example,
`"sku": {Name: "sku", Version: 1, SQL: "text"}` records a text-backed field
with stable application identity. Keep `Name` stable and increase `Version`
when the storage contract changes. Supply an explicit `alter_column` change
with `Using` and `ReverseUsing` for storage changes; generation does not guess
conversions. Old migration files and snapshots retain their recorded
type/version and replay without the current Go implementation. Run
`makemigrations --check` to detect drift. The [custom metadata test](../contrib/migrations/custom_types_test.go)
checks alteration and replay; the [generated consumer](../contrib/migrations/fields_consumer_test.go)
checks a real custom field in a separate module. The [standard project test](../internal/scaffold/db11_test.go)
scaffolds a project and app, registers metadata in `project/migrations.go`,
runs `makemigrations --check` and `migrate`, and queries PostgreSQL.
Changing a column's storage type, for example raising `numeric(12,2)` to
`numeric(14,2)`, still needs an explicit `alter_column` declaration.

## Generate and apply

From the project root:

```sh
go run manage.go makemigrations blog --name initial
go run manage.go makemigrations blog --check
go run manage.go generatequeries
DATABASE_URL='postgres://.../app' go run manage.go migrate plan
DATABASE_URL='postgres://.../app' go run manage.go migrate
DATABASE_URL='postgres://.../app' go run manage.go migrate verify
DATABASE_URL='postgres://.../app' go run manage.go showmigrations
go run manage.go sqlmigrate blog initial
go run manage.go sqlmigrate blog initial --down
DATABASE_URL='postgres://.../app' go run manage.go migrate blog published
DATABASE_URL='postgres://.../app' go run manage.go migrate blog zero --allow-data-loss
```

| Command | What it does | Needs PostgreSQL |
| --- | --- | --- |
| `makemigrations APP --name NAME` | Writes the next SQL file into the app's migration directory. | No |
| `makemigrations APP --check` | Fails when model changes need a migration. Writes no files. | No |
| `makemigrations APP --merge` | Joins all compatible heads of one app in a SQL no-op merge migration; refuses conflicting edits and concurrent model changes. | No |
| `squashmigrations APP THROUGH [--name NAME]` | Writes a verified replacement bundle through a version or name into a writable app migration directory. | No |
| `squashmigrations APP THROUGH --retire` | Verifies the connected database crossed the replacement, archives originals in a checksummed retirement manifest, then removes their SQL files. | Yes |
| `generatequeries` | Generates typed query files. | No |
| `migrate plan` | Lists the steps `migrate` would run. | Yes |
| `migrate` | Applies pending migrations. | Yes |
| `migrate verify` | Checks that the database schema matches the applied history. | Yes |
| `showmigrations` | Lists each migration as applied or pending. | Yes |
| `showmigrations APP` | Lists one app's applied and pending migrations. | Yes |
| `sqlmigrate APP MIGRATION [--down]` | Prints the exact recorded Up or Down SQL by version, filename or descriptive name. | No |
| `sqlmigrate APP THROUGH --replacement [--down]` | Prints the bundle SQL and its member count, if one ends at THROUGH. | No |
| `migrate APP [TARGET]` | Applies one app (and required dependencies) through its latest or selected migration; `zero` reverses its history. Other apps stay at their applied versions. | Yes |

`migrate` prints one line for each migration it applies or reverses, then a
total. Lines name the app and the migration file:

```text
Applied accounts 001_accounts.sql
Applied blog 00001_initial.sql
Applied 2 migrations.
```

- With nothing pending it prints `No migrations to apply.`
- A reversal prints `Rolled back blog 00002_published.sql` lines and
  `Rolled back 1 migration.`
- `migrate --quiet` (or `-q`) prints nothing on success. Errors still print.
- If a migration fails, `migrate` prints the error. `showmigrations` shows what was
  applied before it.

## Squashing and replacement rollout

Run `go run manage.go squashmigrations blog VERSION --name baseline` after
reviewing the original migrations. Commit the new `.squash.json` alongside all
its source SQL files and rebuild the application so its embedded history includes
the bundle. This command requires a writable project migration directory; an
installed package's embedded source must be squashed in that package's own
source checkout. The bundle records member hashes and is rejected if edited or
if its original files change.

On a fresh PostgreSQL database, a consecutive pending bundle executes as one
transaction and records each original version plus the bundle checksum. An
environment already at the end has no SQL to run. An environment partway through
the history executes the remaining originals. Cross-app dependencies can force
the originals when they interleave the bundle's members. `migrate plan` shows
when a bundle will run; `showmigrations` labels its members; `sqlmigrate blog
VERSION --replacement` previews its SQL. Ordinary `sqlmigrate` continues to
show a selected original migration. Rollback still follows the original reverse
steps and refuses irreversible operations.

Pure schema changes on a linear chain can be folded from the first and last
recorded snapshots. Authored data SQL, backfills and conversion expressions
retain their original order. The renderer leaves unsupported schema deltas in
their original order. Nontransactional migrations cannot be bundled.

Keep originals while any deployed database may be partway through them. After
each known deployment has applied every member, run `go run manage.go
squashmigrations blog VERSION --retire` against a fully migrated database.
The command refuses an incomplete history or a read-only package source. It
writes a `.retire.json` sidecar that pins the unchanged bundle checksum and
archives each removed SQL file with its checksum. Commit the sidecar and SQL
deletions together, then rebuild the application. Run the command in the
package source checkout when retiring an installed package's migrations.

The loader validates the manifest and reconstructs the original graph for
fresh installs and later squashes. A second replacement may include an earlier
replacement's members; overlapping bundles must have consistent prefix
coverage. A database stopped partway through retired members gets an explicit
error. Recover it by checking out the pre-retirement release (which restores
the original SQL files and removes the retirement sidecar), completing
`migrate`, and deploying the retired history again. The sidecar contains copies
of the original files if that release is unavailable. Restore a backup before
attempting any destructive recovery. Rollback
after retirement is supported down to the retained version; rollback below
that boundary is refused until the original history and a suitable backup are
restored. `migrate plan`, `migrate verify` and `showmigrations` validate the
current history before a rollout.

## Historical state and data migrations

Use recorded SQL when existing rows must change as a schema evolves. The standard
project command creates a migration from reviewed SQL files, without constructing
today's Go model structs or connecting to PostgreSQL:

```sh
go run manage.go makemigrations blog --name reserve_order --empty --depends accounts:3
go run manage.go makemigrations blog --name normalize_titles \
  --data-up-file migration_sql/normalize_titles.up.sql \
  --data-down-file migration_sql/normalize_titles.down.sql
# If there is no correct reverse operation, replace --data-down-file with --irreversible.
```

`--empty` records a validated no-op ordering point; it is not a file to edit
after generation. The authored Up and Down files become immutable SQL inside
the recorded migration. `--depends APP:VERSION` pins another app's schema before
the data step runs. A later schema migration can then rely on the changed rows.
`--dry-run` previews the exact artifact; `sqlmigrate APP NAME` previews a
recorded direction. Missing reverse SQL requires `--irreversible`, which makes
rollback fail explicitly. Ordinary data SQL and its history record commit in one
PostgreSQL transaction. The runner checks the managed schema before and after
each step.

The SQL must target table and column names from the schema at that version.
`migrations.HistoricalState(definition, version)` reconstructs a validated
snapshot, including pinned reference state, without current Go models. It fails
on missing, edited or inconsistent recorded history. `Runner.Verify` compares
the applied snapshot with live PostgreSQL; replaying the full history on a fresh
database is the supported way to check that the final schema matches current
registered models. A data migration that renames a column must be ordered before
or after the schema migration according to which column name it uses.

For large tables, author bounded, idempotent SQL batches with stable primary-key
ranges. For example, record one migration per reviewed range using
`UPDATE records SET normalized = lower(name) WHERE id >= 10000 AND id < 20000`.
Use `--nontransactional-data` only for a reversible step that intentionally
commits outside the runner transaction. The runner records a durable dirty marker
before execution. If interrupted, inspect both the data and migration history,
repair partial effects, then use `migrate recover` to retry or complete the step.
Schema verification alone cannot prove which rows an interrupted data statement
changed; review the rows before recovery. Keep nontransactional statements
idempotent so manual retry is safe. Transactional batches are the normal choice.

The lower-level `RecordData` API accepts Up and Down SQL with the same historical
snapshot behavior; `Options.NonTransactionalData` selects the explicit
nontransactional path. Go callbacks against current GORM structs are not a
recorded migration format. Use SQL that names historical tables and columns.

Generation compares registered models with the recorded historical state. It never
reads a developer's database. It runs offline, even when `DATABASE_URL` points to
an unavailable server. So app factories used by `InstalledApps(nil)` must not do
database work.

`migrate plan APP TARGET` previews the same scoped steps; `migrate plan` previews
all pending steps. `--target APP=TARGET` remains available for multi-app plans
and rollbacks. A target can be a numeric version, the recorded SQL filename or
its descriptive suffix. Ambiguous suffixes fail. Rollback requires
`--allow-data-loss` because Down SQL is not a backup. A generated migration with
an irreversible backfill or destructive conversion cannot be reversed, even
with that flag; restore a backup or write a forward repair. `sqlmigrate` reads
the committed artifact without a database and refuses Down preview for an
irreversible migration.

The runner holds PostgreSQL's migration advisory lock and records each ordinary
schema change and checksum in the same transaction. An edited applied file,
missing history, or schema drift stops the run before further SQL executes.
Concurrent index operations use an explicit dirty marker because PostgreSQL
cannot run them in a transaction; inspect the reported migration and use
`migrate recover --migration APP:VERSION --recovery retry|complete` after the
documented repair. Existing Goose histories require `migrate adopt`, which
compares the schema before recording checksums. `migrate verify` compares the
managed schema against applied historical snapshots.

After generating:

1. Review the generated SQL and query files.
2. Commit them.
3. Build the application again, so its embedded history is current.

## Model registration

Migrations and typed queries share one public `ModelOf` registry. It holds model
names, types and table ownership. Each declared table must match GORM's table name.

Configure these in `project/migrations.go` through
`management.ModelMigrationOptions`:

- pinned cross-app historical references,
- naming strategies,
- custom type mappings.
- named index INCLUDE columns and exclusion constraints (`IndexIncludes`, `Exclusions`).

Renames, removals, conversions and backfills must be declared explicitly. Use
`makemigrations APP --changes changes.json`. See the
[operation contract](../contrib/migrations/README.md).

For a newly required field on a table with existing rows, declare `add_column`
with the full target column and a one-time `backfill` expression. For example,
`{"kind":"add_column","table":"blog_posts","name":"status","column":{"name":"status","type":"text","not_null":true},"backfill":"'draft'"}`.
The generated SQL adds a nullable column, fills old rows, then sets `NOT NULL`;
the model needs no permanent default. Review the SQL and existing data before
applying.

To replace an existing primary key or add an integer identity key, declare
`change_primary_key` in `--changes` with ordered `primary_key` names and, for a
new column, its full target `column`. The generated migration drops local foreign
keys that reference the former key before changing it, then adds relationships
from the current models. Existing rows remain in place. Existing candidate keys
must have unique values; use `backfill` for NULL candidates. Keep a unique index
on the old key if relationships continue to reference it. The generated Down
restores the old key and its foreign keys.

GORM index tags now map `expression`, `collate`, `sort`, `type`, and `where` into
recorded PostgreSQL indexes. `IndexIncludes` adds covering columns to named GORM
indexes. `Exclusions` declares named exclusion constraints with expressions,
operators and an optional predicate. Changing either kind requires an explicit
`drop_index` or `drop_exclusion` declaration before generation adds its replacement.
See the [operation matrix](../contrib/migrations/README.md#advanced-indexes-and-constraints).

### Foreign keys between apps in both directions

The standard `makemigrations` command discovers cross-app foreign keys and
many-to-many targets from registered GORM models and the histories of installed
apps. It pins the target app's recorded version, including embedded first-party
histories such as `accounts`. A target app with no recorded history is deferred:
generate one side, generate the other, then regenerate the first to add its
constraint. A relation to a table with no installed migration owner fails with
the table and relation name. Missing apps or migration versions, including an
app or version renamed after another app recorded a dependency on it, are
rejected when the catalog loads. Restore the original history or make a reviewed
new migration instead of changing recorded dependency identities.

For lower-level generator use, or to pin a specific older version, declare
`ReferenceSource` explicitly. Explicit pins take precedence over inference.
`Source` accepts an embedded `fs.FS` when a package has no writable directory.

When `profiles` depends on `curriculum` but a curriculum table also points at a
profile, mark the back-reference `Deferred` in the dependency's options:

```go
"curriculum": {References: []migrations.ReferenceSource{{
	App: "profiles", Version: 1, Directory: "apps/profiles/migrations", Deferred: true,
}}},
"profiles": {References: []migrations.ReferenceSource{{
	App: "curriculum", Version: 1, Directory: "apps/curriculum/migrations",
}}},
```

Run `makemigrations curriculum` (the profile constraint is reported as deferred),
then `makemigrations profiles`, then `makemigrations curriculum` again. The last
step records only the foreign key in `curriculum:2`, which depends on `profiles:1`.
`migrate` runs `curriculum:1`, `profiles:1`, `curriculum:2` and rolls back in
reverse. A dependency cycle between individual migrations is rejected with the
cycle path. Details are in the
[cross-app relationships contract](../contrib/migrations/README.md#foreign-keys-in-both-directions).

Parallel work can create two heads in one app. Allocate distinct versions for
those branches (`--version`) and use `makemigrations APP --merge` after combining
their files. The command writes a merge migration with both parent hashes and a
SQL no-op if their schema changes are compatible. It refuses duplicate or
conflicting object edits, missing heads and model changes in the merge itself;
record new model changes in a later migration. `migrate plan` and rollback follow
the resulting graph in dependency order. Rolling back a depended-on app while
its dependent migration remains applied is rejected.

## Name length limits

PostgreSQL identifiers are at most 63 bytes. The migration generator treats two
kinds of names differently:

- **Shortened:** names only migrations use, which GORM never has to reproduce at
  runtime: index, unique, check and foreign-key constraint names, primary-key
  constraint names and identity sequence names. A name over 63 bytes becomes a
  stable `<prefix>_<16 hex digits of SHA-256 of the full name>`; names of 63
  bytes or fewer are unchanged.
- **Rejected:** table, column and join-table names, including the columns of an
  implicit many-to-many join table. GORM derives these again in every query and
  does not shorten them, so a shortened schema name would not match the
  application. `makemigrations` fails with the model and the setting to use: a
  shorter `TableName`, `gorm:"column:..."`, `gorm:"many2many:..."` or
  `gorm:"joinForeignKey:...;joinReferences:..."`.

Explicit names in tags and `TableName` methods are never changed.

## Indexes, constraints and defaults

PostgreSQL enforces the recorded constraint and deletion action at write time.
For a required belongs-to relation, use a non-null foreign key column and a
reviewed `REFERENCES ... ON DELETE RESTRICT` migration when parent deletion must
fail while children exist. A GORM `Preload` resolves the relation for reads, but
does not decide the database deletion rule. `database.Classify` reports both a
missing parent (`23503`) and a restricted parent deletion (`23001`) as
`ErrForeignKeyViolation`. Delete or reassign dependent children before retrying
the parent deletion. The [model contract conformance test](../pkg/database/model_contract_test.go)
checks this path along with unique/check constraints and a relation index on
PostgreSQL 18.

Declare these on model fields with GORM tags:

```go
type Account struct {
	ID        int64
	Email     string     `gorm:"not null;uniqueIndex:account_live_email,where:deleted_at IS NULL"`
	Slug      string     `gorm:"not null;uniqueIndex:account_slug,option:DEFERRABLE INITIALLY DEFERRED"`
	Tags      Tags       `gorm:"type:jsonb;index:account_tags,type:gin,expression:tags jsonb_path_ops"`
	Token     string     `gorm:"not null;default:gen_random_uuid()"`
	ExpiresAt time.Time  `gorm:"not null;default:now() + interval '7 days'"`
	DeletedAt *time.Time
}
```

- `where:` makes a partial index. The predicate is recorded as written.
- `type:` chooses the access method: `gin`, `gist`, `spgist`, `brin`, `hash` or
  `btree`. `expression:COLUMN OPCLASS` chooses an operator class.
- `option:DEFERRABLE` on a `uniqueIndex` makes a deferrable `UNIQUE` constraint.
  Add `INITIALLY DEFERRED` to check it at commit.
- Defaults accept scalar literals and a fixed list of expressions. See
  [the supported slice](../contrib/migrations/README.md#supported-slice).

## Many-to-many relations

Declare a many-to-many relation with GORM's `many2many` tag. `makemigrations`
records its join table, like Django's `ManyToManyField`:

```go
type Post struct {
	ID    int64
	Title string
	Tags  []Tag `gorm:"many2many:post_tags;constraint:OnDelete:CASCADE"`
}

type Tag struct {
	ID   int64
	Name string
}
```

The migration creates `post_tags` with:

- one column per key, `post_id` and `tag_id`, together forming the primary key,
  so a pair can be linked only once;
- a foreign key to each table, with the declared `constraint:` actions;
- an index on `tag_id`, so lookups from the tag side do not scan the table.

Register both models in the same app, or the target in a recorded dependency
app. A relation to the same model works too, for example
`Friends []User` with `many2many:user_friends`.

Follow these rules:

- If both models declare the relation, both sides must give the same join
  table, columns and `constraint:`. Otherwise `makemigrations` fails. Ignore one
  side with `gorm:"-:migration"` to declare it once.
- Need extra columns on the link, such as `added_at`? Register an explicit join
  model with the join table's name. It takes precedence, and GORM uses it after
  `db.SetupJoinTable`.
- Removing the relation or renaming its join table loses or moves data. Declare
  `drop_table` or `rename_table` in `--changes`, as for any model.
- `dumpdata` and `loaddata` cover registered models only, not implicit join
  rows. Register an explicit join model to include them in fixtures.

## Core module composition

The migration engine is a core default shipped as an installable Go module.
Standard projects already include its management commands.

- Register models and migration sources through the app contract.
- Generate package-owned migrations in the package's source checkout.
- Application builds load recorded history from the embedded filesystem.

Use the same framework version for the CLI and the application. Recorded
migrations and history from any release keep working with later releases. See the
[data guarantee](releases.md#stability-guarantee).

## Recovery

Management commands load every registered migration source into one dependency
catalog. They use the runner's shared PostgreSQL lock. Register every app whose
applied history you manage.

| Task | Command |
| --- | --- |
| Review a target version | `migrate plan --target APP=VERSION` |
| Roll back deliberately, after review | `migrate apply --target APP=VERSION --allow-data-loss` |
| Verify an eligible pre-existing initial schema | `migrate baseline --reason TEXT` |
| Recover a nontransactional index migration | `migrate recover --migration APP:VERSION --recovery retry\|complete` |

> [!WARNING]
> Migration history is not a data backup.

Unsupported changes fail explicitly. See
[the supported operations](../contrib/migrations/README.md).

## Fixtures and seed data

`dumpdata` and `loaddata` move rows of registered models as JSON, like Django's
commands of the same name. They never change schemas: run `migrate` first.

```sh
DATABASE_URL='postgres://.../app' go run manage.go dumpdata blog --output blog/fixtures/demo.json
DATABASE_URL='postgres://.../app' go run manage.go dumpdata blog.post accounts
DATABASE_URL='postgres://.../app' go run manage.go loaddata demo ./seed/staff.json
```

A fixture is a JSON array with one record per line:

```json
[
{"fields":{"author_id":3,"title":"Hello"},"model":"blog.post","pk":1}
]
```

- `model` is `APP.MODEL` from the `ModelOf` registry. `pk` is the single-column
  primary key. `fields` maps column names to JSON for the model's Go field types.
- `dumpdata [APP[.MODEL]...] [--output FILE]` selects every model when no label
  is given. Output is deterministic: registry order, then primary key. It includes
  soft-deleted rows. `--output` replaces the file only after a complete dump.
- `loaddata [--if-empty] FIXTURE...` accepts file paths or names in an app's
  `Fixtures` filesystem (`demo`, `demo.json` or `blog/demo` when two apps share a
  name). `--if-empty` makes the load safe to repeat; see
  [seed data](#seed-data).
- Every fixture is decoded and checked before any write. Then all records upsert by
  primary key in one transaction. Unknown models or fields, bad JSON and database
  errors roll back everything.
- Records load in registry order, so declare parent models first and make apps
  depend on the apps they reference. Deferrable constraints are deferred.
- Only listed columns are written. An omitted column keeps its PostgreSQL default
  on insert and its current value on update. GORM hooks and automatic timestamps
  do not run.
- Serial and identity sequences of loaded tables are reset to the highest primary
  key, so the next ordinary insert works.

Ship seed data with an app through `cicadel.App.Fixtures`:

```go
//go:embed fixtures/*.json
var fixtureFiles embed.FS

func New() cicadel.App {
    files, err := fs.Sub(fixtureFiles, "fixtures")
    if err != nil {
        panic(err)
    }
    return cicadel.App{Name: "blog", Models: Models(), Fixtures: files /* ... */}
}
```

Tests and programs can use the same code directly:
`fixtures.Load(ctx, db, app.Models(), fixtures.Fixture{Name: "demo", Data: data})`,
`fixtures.Find(app.InstalledApps(), "demo")` and
`fixtures.Dump(ctx, db, app.Models(), w)` from `github.com/cicadalabsmv/cicadel/pkg/fixtures`.

### Seed data

Seed data is the rows an application needs once, such as default roles or a first
record. Keep it in an app fixture and load it after `migrate`:

```sh
go run manage.go migrate
go run manage.go loaddata --if-empty roles
```

`--if-empty` skips a fixture when any table it writes already has a row. So the
command is safe in every deploy and on every developer machine:

```text
Installed 3 object(s) from 1 fixture(s)        # first run
Skipped roles: blog_roles already has rows     # every later run
Installed 0 object(s) from 0 fixture(s)
```

- The check covers a whole fixture and runs before any write. Several fixtures
  for one empty table all load together.
- Later runs never overwrite rows that users have edited.
- Soft-deleted rows count as rows.
- In Go, set `fixtures.LoadOptions{IfEmpty: true}` and call `fixtures.LoadFixtures`.
  It returns the fixtures it loaded and skipped.

> [!WARNING]
> Do not seed from an app's `Start` hook. `Start` runs before `runserver`,
> `worker` and custom commands, and it can run before the first `migrate`. It does
> not run for `migrate`, `loaddata`, `check` or the offline commands. A
> `Start` hook that reads or writes its tables fails on a fresh database with
> `relation does not exist`. Use `Start` for connections and caches only.

For work that must follow every `migrate` and cannot be a fixture, such as
synchronising computed rows, set `Manager.AfterMigrate` in
`project/application.go`. It runs after each successful apply and must be
idempotent:

```go
manager.AfterMigrate = func(ctx context.Context, app *cicadel.Application, db *gorm.DB) error {
    return roles.Sync(ctx, db)
}
```

## Model-to-database schema parity checks

Recorded migrations keep schema history explicit, and `migrations.CheckSchemaParity`
verifies read-only that your compiled GORM model structs (`Models()`) match the
actual live tables and columns on both PostgreSQL and pure-Go SQLite:

```sh
go run manage.go check --schema
go run manage.go check --schema --json
```

`manage.go check --schema` (and `cicadel verify` whenever a database is
configured and `--skip-db` is not set) reports structured diagnostics for:

- `missing_table` — a registered model's table does not exist or disagrees with `TableName()`.
- `missing_column` — a GORM struct field's mapped column (including `gorm:"column:..."`) does not exist on the live table.
- `column_type_mismatch` — a field's Go/GORM logical type conflicts with the live column type.
- `nullable_mismatch` — an explicit `not null` / `primaryKey` field maps to a nullable column, or a nullable pointer / `sql.Null*` field maps to a `NOT NULL` column.
- `primary_key_mismatch` — `primaryKey` tags disagree with the live primary key.
- `invalid_gorm_default` and `default_mismatch` — broken `gorm:"default:..."` tags or defaults that diverge from the live column default (normalizing PostgreSQL type casts like `'draft'::character varying`, SQLite/PostgreSQL boolean spellings, `CURRENT_TIMESTAMP`/`now()`, and ignoring serial/identity `nextval(...)` primary keys).

In Go tests or custom tooling, call `migrations.CheckSchemaParity(ctx, db, models)`
or `migrations.CheckRegisteredSchemaParity(ctx, db, app.Models())` directly.
