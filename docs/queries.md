# Querying PostgreSQL with GORM

Cicadel returns `*gorm.DB` from `database.Open`. Generated projects pass that same
handle to installed apps and application code. Use GORM's native query API; there
is no second query builder. First register models and apply recorded PostgreSQL
migrations with `makemigrations` and `migrate`. Runtime queries never call
`AutoMigrate`.

```go
// db is the *gorm.DB supplied by the application; ctx may be r.Context().
var books []Book
err := db.WithContext(ctx).
    Where("author_id = ? AND price >= ?", authorID, minimum).
    Order("id ASC").Limit(25).Preload("Author").Find(&books).Error
```

## Supported query patterns

- Filter with placeholders (`Where`), select fields (`Select`), sort with an
  explicit stable order (`Order`), and page with `Limit`/`Offset`. For user-supplied
  sort keys, map input to a fixed allowlist of column names; placeholders bind
  **values**, not identifiers or SQL fragments. Use `database.QuoteIdent` for a
  validated dynamic PostgreSQL identifier in raw SQL.
- `Preload("Author")` loads relations in separate batched queries. `Joins("Author")`
  can fetch a belongs-to relation in one query. Both respect the model's GORM
  relationship tags. Preload explicitly before rendering a list to avoid a query
  per row. A joined collection can duplicate parent rows; use `Preload` for
  collections and measure actual query counts with `observability.QueryStats`.
- `Count`, `Group` and `Scan` cover counts and grouped aggregates. `Select` and
  `gorm.Expr` supply SQL expressions and atomic updates. Parameterize every value.
  The PostgreSQL `pgsearch` package provides checked search and JSONB expressions.
- `CreateInBatches`, `FindInBatches`, conditional `Updates`/`Update`, and
  conditional `Delete` use native GORM. Inspect `Error` and `RowsAffected` on
  writes: zero affected rows is not an error. Bulk updates and deletes do not
  provide per-record application validation or per-row hooks; authorize the
  entire predicate and
  use `database.Atomic` when related writes must commit together. GORM's
  `clause.OnConflict` handles PostgreSQL upserts.

`First` reports `gorm.ErrRecordNotFound` for a missing row; `Find` returns an empty
slice with no error. Use `errors.Is` for the former. `database.Classify` turns
PostgreSQL constraint, cancellation, timeout and concurrency failures into
redacted kinds; see [transactions and errors](transactions.md). Always pass
`WithContext(ctx)` from a request or job to propagate cancellation and deadlines
through ordinary, preload, aggregate and bulk queries. Reuse the application
handle with its configured pool; close it at application shutdown, not per query.

## Performance and safety

An offset page becomes slower as the offset grows and needs a stable tie breaker;
use [paginate](pagination-and-messages.md) for normal page navigation and a
keyset predicate for deep feeds. Never run `Find` without a limit on an unbounded
user-facing list. Select only needed columns for large reports. `FindInBatches`
limits application memory but still issues multiple queries. Add indexes through
recorded migrations for predicates and sort keys, then inspect PostgreSQL plans
for real workloads. Use request query diagnostics from [logging](logging.md#per-request-query-diagnostics)
to spot repeated relation queries and slow requests. `Preload` trades an extra
batched query for avoiding an N+1 pattern; choose based on measured workload.

## Custom fields and typed query helpers

Keep application fields in a normal Go package. The [worked SKU field](../contrib/migrations/testdata/fieldsapp/models/sku.go) implements `sql.Scanner`, `driver.Valuer`, `GormDataType`, JSON marshal/unmarshal, and a validation parser. Its model field is typed as `SKU`, so GORM and `querygen` preserve the type in reads and filters. Use `forms.Typed` for standalone inputs or `forms/model.Field.Parse` for model forms, calling the same parser. The admin's read-only display uses `fmt.Sprint`, so implement `String()` for a clear value; editable admin fields use a model-form parser. Fixtures use JSON serialization; custom values must round-trip through `encoding/json`. See [migration metadata](migrations.md#custom-field-migration-metadata).

Use a typed repository with a `Query() *gorm.DB` method for application default predicates. Keep filters as reusable GORM scopes:

```go
func published() func(*gorm.DB) *gorm.DB {
    return func(tx *gorm.DB) *gorm.DB { return tx.Where("published = ?", true) }
}
func (s BookStore) Query() *gorm.DB {
    return s.db.Model(&Book{}).Scopes(byAuthor(s.authorID), published())
}
```

Compose `Query()` with `Preload`, a stable `Order`, `Limit`, and `Offset`, or pass it to pagination. Start from `db.Model(&Book{})` when a privileged operation must omit the repository defaults. GORM's `gorm.DeletedAt` applies a soft-delete filter; `Unscoped()` opts out. Authorize both opt-out paths separately. The [PostgreSQL test](../pkg/database/manager_contract_test.go) covers composition, pagination, eager loading, and both opt-outs.

## Raw SQL

Use `db.WithContext(ctx).Raw(sql, args...).Scan(&dest)` for rows and `db.WithContext(ctx).Exec(sql, args...)` for writes. Bind values through `?` or `sql.Named("name", value)` with `@name`; never interpolate values. `Scan` accepts a struct or `map[string]any`. Placeholders cannot bind identifiers: validate each dynamic schema, table, or column part with `database.QuoteIdent` or `database.QuoteQualified`, then join those fragments to trusted SQL. Do not accept arbitrary SQL fragments from requests.

Inside `database.Atomic`, execute through the provided `tx`; use `database.OnCommit(tx, fn)` after commit. Put schema and data SQL in recorded migrations with explicit reverse SQL; runtime `Exec` does not record history. Pass a context to every raw statement for cancellation and deadlines. `database.Classify` recognizes PostgreSQL errors on raw statements. `observability.QueryStats` counts `Raw` and `Exec` when a `QueryLogger` is installed. The [PostgreSQL contract](../pkg/database/raw_contract_test.go) binds a hostile value and checks identifier rejection, transactions, cancellation, and diagnostics.
