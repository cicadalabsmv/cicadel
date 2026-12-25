# Multiple PostgreSQL databases

Cicadel projects can name PostgreSQL database aliases in typed settings. The
existing `DATABASE_URL` and pool limits are the `default` alias. With no extra
alias configured, `database.Open` and generated projects behave as before.

```go
func Defaults() settings.Settings {
    s := settings.Defaults()
    s.Databases = map[string]settings.DatabaseAlias{
        "archive": {
            URL: os.Getenv("ARCHIVE_DATABASE_URL"),
            MaxOpenConns: 5,
            MaxIdleConns: 2,
            ConnMaxLifetime: 30 * time.Minute,
            ConnMaxIdleTime: s.ConnMaxIdleTime,
            SkipDefaultTransaction: s.SkipDefaultTransaction,
        },
    }
    return s
}
```

Environment overrides for pool limits and transactions apply to the `default`
alias. The example copies two defaults at construction time. Named aliases
keep their own values, including `ConnMaxIdleTime: 0` for no idle expiry and
`SkipDefaultTransaction: false` for implicit write transactions.

Supply each URL from this project's own deployment secrets. Every alias is
PostgreSQL. An alias must be declared before use and must have its own URL and
pool limits. The generated project calls `database.OpenAliases` and closes
every pool when its manager closes. Use `aliases.For("archive")` to get the
ordinary `*gorm.DB`; it returns an error for an undeclared alias. Call
`aliases.Health(ctx)` to ping and inspect each pool separately.

## Query routing and transactions

Application code may select a database explicitly with `aliases.For(name)`.
An optional `database.Router` chooses aliases for reads and writes by app and
model. Install it with `aliases.WithRouter(router)` and call
`aliases.Read(app, model, tx)` or `aliases.Write(app, model, tx)`. An empty
router result means `default`. When `tx` is non-nil, both accessors return that
transaction handle, even when a read router normally chooses a replica.
Routers return aliases; they do not silently change GORM's connection.

`database.Atomic`, `AtomicRetry` and `OnCommit` work on the selected GORM
handle. Nested calls using the same transaction use savepoints. Nested calls
using handles from different aliases are independent transactions. There is
**no distributed transaction**: committing one alias does not guarantee that
another commits. Keep post-commit work within the intended database's hook.

For per-alias query metrics, generated projects install
`observability.NewAliasQueryLogger` on each GORM handle. Attach
`observability.NewAliasQueryStats()` to a context with
`WithAliasQueryStats`; `Snapshot()` returns redacted query summaries keyed by
alias. `apptest/postgres.NewAliases(t, settings)` creates and tears down a
separate disposable PostgreSQL database for every configured alias. It uses
only `CICADEL_TEST_DATABASE_URL` and requires that role to have `CREATEDB`.

## Migrations and commands

Set `cicadel.App.DatabaseAlias` on each app or package whose model tables live
outside `default`. The migration generator records this placement in new
artifacts. Existing historical artifacts without a placement field remain
portable, including first-party package histories. Application construction
rejects undeclared aliases, duplicate table ownership across aliases, and
foreign-key or many-to-many model relations crossing aliases. A cross-database
relation is unsupported; store an identifier and resolve it in application
code if necessary.

Use `--database=archive` with `makemigrations APP`, `migrate`,
`showmigrations`, `sqlmigrate`, `squashmigrations`, `dbshell` and `inspectdb`.
`migrate plan`, `verify` and retirement also use that flag. Commands only load
the selected alias's app histories and connect to that alias. Each PostgreSQL
database has its own migration history table. A package constructor must use
the selected GORM handle for its runtime queries as well as declaring its
`DatabaseAlias`.

The generated project keeps account and browser-session tables together on
`default`. Set `s.AccountsDatabaseAlias = "archive"` (or
`CICADEL_ACCOUNTS_DATABASE_ALIAS=archive`) to place both on another configured
alias. Apply the account migrations there before serving requests. The
generated project injects that handle into account services and the browser
session store. Jobs and admin remain on their existing `default` database.
Cache uses its configured memory or Redis backend and has no PostgreSQL
tables to place. Jobs and admin have no separate first-party placement setting
yet.
