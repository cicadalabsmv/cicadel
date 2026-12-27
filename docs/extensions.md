# Framework integrations

Each integration has a small, deliberate contract. Pass dependencies explicitly in
app constructors. Imports never register models, routes, jobs or templates.

## Ask your agent

```text
Read https://cicadel.dev/en/dev/topics/extensions/index.md.
Integrate [admin, storage or background-job feature] into this application.
Read the relevant integration API before writing code. Pass explicit dependencies,
keep authorization in the application, and test the real success and failure paths.
```

## Admin

The admin is an installable app. An `admin.Site` holds the registered models,
serves an index at `/admin/`, keeps a change log at `/admin/log/` and gives every
object a history page. Staff access and permissions come from a `Staff` policy.

`startproject` generates this wiring in `project/admin.go` with accounts Users
and Groups already registered: register your own models in its `RegisterAdmin`
function, and create the first administrator with `manage.go createsuperuser`.

```go
site, err := admin.NewSite(admin.SiteConfig{
	DB:         db,
	Staff:      accounts.AdminStaff(service), // who may use the admin, and what they may do
	CSRFToken:  sessions.CSRFToken, // the session's CSRF token
	Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")},
})
if err != nil {
	return err
}
if err := accounts.RegisterAdmin(site, service); err != nil {
	return err
}
// Each app registers its own models.
if err := admin.Register(site, admin.Config[Product]{
	Slug:   "products",
	Title:  "Products",
	Fields: []admin.Field{{Name: "Name", Required: true, MaxLength: 200}, {Name: "PriceCents", Required: true}},
	Scope:  func(r *http.Request, db *gorm.DB) *gorm.DB { return db },
	Search: []string{"Name"},
}); err != nil {
	return err
}
apps = append(apps, site.App()) // install after registering every model
```

`site.App()` is the `admin` app: its routes behind `SiteConfig.Middleware`, the
migration that creates `admin_log`, and system checks. Run `migrate` after
installing it; builds that only migrate or run offline commands can install
`admin.Descriptor()` instead. Register every model first: `Register` fails once the site is
installed. Slugs are unique and `log` is reserved.

For each registered model the site:

- uses `SiteConfig.DB` and `CSRFToken` unless the `Config` sets its own;
- checks the staff policy on every request, then the `Config.Authorize` you set,
  which can narrow access (for example per object) but never widen it;
- records every change in the site log, then calls your `Config.Record` in the
  same transaction;
- adds a history page and links the pages to the index.

### Staff access and permissions

A `Staff` policy has two methods. `Member` returns the signed-in staff member, or
false; the site answers 403 to everyone else. `HasPermission` answers a
permission string built by `admin.Permission(slug, action)`:

| Admin page or action | Permission |
| :--- | :--- |
| List, history (`List`, `View`) | `<slug>.view` or `<slug>.update` |
| Create | `<slug>.create` |
| Edit form and save (`Update`) | `<slug>.update` |
| Delete, delete selected | `<slug>.delete` |
| Custom bulk action, `Permission: admin.Action("publish")` | `<slug>.publish` |

The index lists only the models the member may list. A permission error denies
the request and is logged. Answers are cached for one request, so a list page asks
once per permission, not once per row.

With [accounts](authentication.md), use `accounts.AdminStaff(service)`. Staff are
signed-in, active users with the `Staff` flag (`SetStaff`); as in Django,
superusers need the flag too. Permissions are group grants, and active superusers
hold all of them. During an impersonation the member is the impersonated user and
the log also names the superuser. Install `browser.Middleware` in
`SiteConfig.Middleware` so the signed-in user is resolved.

Grant permissions to a group in code with
`service.Grant(ctx, editors, admin.Permission("products", admin.Update))`, or
through the built-in Users and Groups admin.

### Users and groups

`accounts.RegisterAdmin(site, service)` registers accounts `User` (`/admin/users/`)
and `Group` (`/admin/groups/`) on the site; `startproject` wires it automatically.

- **Users** list and filter by `Username`, `Active`, `Staff` and `Superuser`,
  never expose password hashes, edit group memberships inline, and offer
  delete, deactivate and activate bulk actions.
- **Passwords** are required on create (12–72 bytes plus `Options.Policy`,
  emitting `accounts.UserCreated`) and optional on edit (setting a new password
  revokes every session and recovery token and emits `accounts.PasswordChanged`).
  Submitted passwords are never echoed back on validation errors.
- **Flag and delete side effects** match `accounts.Service`: disabling a user
  (single edit or bulk deactivate) revokes their sessions and recovery tokens
  and ends open impersonations in the same transaction; removing `Superuser`
  ends their impersonations; removing `Staff` ends admin access immediately;
  deleting a user ends open impersonations while keeping the impersonation
  audit trail.
- **Privilege boundaries:** only an active superuser may create, edit, delete
  or grant the `Superuser` flag (including during impersonation, where the
  effective user is the non-superuser target). Staff cannot delete themselves
  or bulk-deactivate themselves.
- **Groups** manage named permission sets with checkboxes for every model
  registered on the site plus a field for custom permission strings. Changes
  take effect immediately, and deleting a group cascades its memberships and
  permissions.

### Change log and history

Every change made through the site is stored in `admin_log`, in the transaction
that makes it. An entry keeps the actor, the impersonating superuser if any, the
model, the object's key and label, the action and the changed fields. Labels come
from `Config.Label`, or the first field's value, so entries stay readable after the
object or the user is deleted. A change without a staff member is refused and
rolls back.

- `/admin/<slug>/<id>/history` lists one object's entries to staff who may view it.
- `/admin/log/` lists the entries of every model the member may list.
- The index shows the member's ten most recent actions.

Pages show 50 entries, newest first; "Older entries" continues with
`?before=<id>`. Read entries in code with
`site.Log().Entries(ctx, db, admin.LogQuery{Slugs: []string{"products"}, Key: id})`.

### System checks

`manage.go check` notes `admin:site:no_models` when nothing is registered and
`admin:site:no_middleware` when the site has no middleware of its own to resolve
the signed-in user (both informational), and fails with `admin:site:autocomplete`
(error severity, blocking `Application.Start`) when a `Site.Autocomplete` field
references an unregistered slug or a registered model without `Search` fields.
Invalid model configurations fail `Register` with an error.

### Read-only fields, related search and autocomplete

- **Read-only fields (`Field.ReadOnly`):** display a field in the list table and
  as an `<output>` on the edit page without accepting submitted values. Read-only
  fields may name primary keys, generated timestamps (`autoCreateTime` /
  `autoUpdateTime`) and non-editable columns (`gorm:"->"`). They are omitted
  from create forms, excluded from `Change.Fields`, and skipped when matching
  `Config.Model.Fields`. Submitted values for them are ignored and never echoed
  on validation errors. At least one field in `Config.Fields` must remain
  editable.
- **Related-model search:** `Config.Search` (and `AutocompleteConfig.Search`)
  accepts dot-separated GORM relation paths up to `MaxSearchDepth` (3) hops
  (for example `"Category.Name"`, `"Category.Department.Name"`, `"Comments.Body"`
  or `"Tags.Name"`), traversing `BelongsTo`, `HasOne`, `HasMany`, `Many2Many`
  and self-referential relations to a string column. Matching uses correlated
  `EXISTS` subqueries, so pagination counts stay exact, rows with `NULL` foreign
  keys are never dropped, soft-deleted related rows (`gorm.DeletedAt`) are
  excluded, and caller `Scope` predicates never hit ambiguous column names.
  Polymorphic relations are rejected at registration.
- **Autocomplete (`Site.Autocomplete`, `NewAutocomplete`):** turns an integer
  foreign-key field (`int64`, `uint64`, or `*int64` for optional relations) into
  a searchable htmx selector. In lists, values batch-load the target labels in
  one query instead of showing raw IDs. On save, the submitted foreign key is
  validated inside the save transaction with a PostgreSQL `FOR SHARE` lock
  through the target's `Scope` and `Authorize` checks (`List` and `View`),
  rejecting missing, out-of-scope or unauthorized records with status 422.
  - On a `Site`, use `site.Autocomplete("categories")`: targets may be registered
    before or after the referencing model (including self-references) and must
    configure `Search`. Every searchable model serves
    `GET /admin/<slug>/autocomplete` (JSON `AutocompleteResponse` by default, or
    htmx `<option>` fragments when `HX-Request: true`, with
    `Cache-Control: no-store` and `Vary: HX-Request`), and the site serves the
    bundled htmx runtime automatically to staff.
  - With standalone `admin.Routes`, pass `admin.NewAutocomplete[R](AutocompleteConfig[R]{...})`.
    Each field mounts `GET /admin/<slug>/autocomplete/<FieldName>` (gated by
    `Create` or `Update` on the owning model plus `AutocompleteConfig.Authorize`)
    and loads `htmx.ScriptPath` (mount `htmx.Handler()` on the application).

```go
if err := admin.Register(site, admin.Config[Product]{
	Slug:  "products",
	Title: "Products",
	Fields: []admin.Field{
		{Name: "ID", Label: "ID", ReadOnly: true},
		{Name: "Name", Required: true, MaxLength: 200},
		{Name: "CategoryID", Label: "Category", Required: true, Autocomplete: site.Autocomplete("categories")},
		{Name: "CreatedAt", Label: "Created", ReadOnly: true},
	},
	Scope:  func(r *http.Request, db *gorm.DB) *gorm.DB { return db },
	Search: []string{"Name", "Category.Name"},
}); err != nil {
	return err
}
```

### Deriving admin registrations from `views.Resource[T]`

If the model is already declared as a `views.Resource[T]`, mount it in `/admin/`
with `admin.RegisterResource` (or build a customizable `admin.Config[T]` with
`admin.FromResource`) instead of repeating `Fields`, `Search`, `Filters`,
`Ordering`, `DefaultOrder`, `VersionField`, `Scope`, and `Policy`:

```go
if err := admin.RegisterResource(site, taskRes, admin.ResourceBridge[Task]{
	PermissionModel: "tasks_task",
	Actions:         []admin.BulkAction[Task]{admin.DeleteSelected[Task]()},
}); err != nil {
	return err
}
```

`Site.Register` still enforces `Staff` membership and `<slug>.<action>` (or
`PermissionModel.<canonical>`) grants first, and then narrows access through
`res.Policy()`. Any `views.Field` with `Related` is automatically adapted to an
autocomplete selector with `FOR SHARE` transactional validation unless overridden
in `ResourceBridge.Autocomplete`.

### Routes without a site

`admin.Routes[T]` builds the pages of one model on their own, for a custom mount.
You then supply the database, an authorization callback and the CSRF token
yourself, and wrap the routes in session and CSRF middleware. Set
`History: log` and `Record: log.Record` with an `admin.Log` to keep the log. The
rest of this section applies to both.

Unlisted fields cannot be assigned. Permissions are checked both before and after
applying submitted fields.

> [!WARNING]
> Do not expose credential fields.

### List pages: search, filters, ordering, pagination and actions

The list page is paginated, `DefaultPerPage` (100) rows per page unless you set
`PerPage` (1 to `MaxPerPage`, 1000). Every other list feature is off until you
configure it:

```go
routes, err := admin.Routes(admin.Config[Product]{
	// DB, Slug, Fields, Authorize, Scope and CSRFToken as above.
	Search:       []string{"Name", "SKU"},           // string columns, ?q=
	Ordering:     []string{"Name", "PriceCents"},    // sortable columns, ?o=Name or ?o=-Name
	DefaultOrder: "-PriceCents",                     // primary key or an Ordering field
	PerPage:      25,
	Filters: []admin.Filter{
		{Name: "Active"}, // bool: Yes / No
		{Name: "CategoryID", Label: "Category", Choices: func(r *http.Request) ([]forms.Choice, error) {
			return categoryChoices(r.Context(), db) // values the request may select
		}},
	},
	Actions: []admin.BulkAction[Product]{
		admin.DeleteSelected[Product](),
		{Name: "publish", Label: "Publish", Permission: admin.Action("publish"),
			Run: func(r *http.Request, tx *gorm.DB, products []*Product) error {
				ids := make([]int64, len(products))
				for i, p := range products {
					ids[i] = p.ID
				}
				return tx.Model(&Product{}).Where("id IN ?", ids).Update("published", true).Error
			}},
	},
})
```

| Feature | Query | Behavior |
| :--- | :--- | :--- |
| Search | `q` | Trimmed text of at most 200 characters and 10 whitespace-separated terms. Each term must match at least one `Search` column or related-model path (up to 3 hops), case-insensitively by default (`ILIKE`). `%`, `_` and `\` match literally. |
| Filters | the field name, such as `CategoryID` | Equality on a bool, integer, float or string column. The value must be one of the request's `Choices`; bool filters offer Yes and No. `Choices` errors answer 500. |
| Ordering | `o` | One `Ordering` field, `-` for descending. The primary key breaks ties, so pages never repeat or skip rows. Listed display columns get header links with `aria-sort`. |
| Pagination | `page` | By default, count and rows come from one snapshot (see [pagination](pagination-and-messages.md)). Navigation links keep the other parameters. |

Malformed or unlisted values (an unknown ordering, a choice not offered, a repeated
parameter, an invalid page) answer 400; a page past the end answers 404. Search,
filters and ordering run inside your `Scope`, so they never reveal other rows.

**Bulk actions** post the selected primary keys to `/admin/<slug>/actions`:

- The list offers an action only when `Authorize(r, action.Permission, nil)` allows
  it; the endpoint checks that again together with `List`.
- The selected rows load through `Scope` with `FOR UPDATE`, in primary-key order so
  concurrent batches cannot deadlock. A row that is missing or outside `Scope`
  answers 404; a row for which `Authorize(r, Permission, row)` fails answers 403.
  Either rolls back the whole batch.
- `Run` executes in the same transaction. An error with a `FormError() string`
  method re-renders the list with that message and status 422; other errors answer
  500. Both roll back.
- At most `PerPage` rows per request (400 beyond). Duplicate keys count once.
- Success redirects to the list with the same query and, when the application
  installs [flash messages](pagination-and-messages.md), shows
  "Delete selected: 2 records." on it.

### Tuning large admin lists

By default the admin counts all scoped matches and reads the page in a
read-only `REPEATABLE READ` transaction. If staff only need to move between
adjacent pages, set `OmitResultCount` on the model's `admin.Config`.

```go
cfg.Search = []string{"Name", "Category.Name"}
cfg.SearchMode = admin.SearchPrefix
cfg.OmitResultCount = true
```

The list fetches `PerPage + 1` rows in one ordered query. The extra row decides
whether to show Next. The page omits totals and numbered links. Previous and
Next preserve search, ordering and filters. Page 1 can be empty and later
empty pages return 404. Apply visibility restrictions in `Scope`, since the
admin checks row permissions after pagination. Deep pages still use `OFFSET`
and pay for skipped rows. Filter first to reduce that cost.

Choose a search mode for all direct and related fields on the list and its
autocomplete endpoint. Standalone lookups use `AutocompleteConfig.SearchMode`.
Each whitespace-separated term still has to match at least one field. The
admin treats `%`, `_` and `\` literally.

| Mode | Match for a term | Index to consider |
| --- | --- | --- |
| `admin.SearchContains` (default) | Case-insensitive substring, `ILIKE '%term%'` | `pg_trgm` GIN on each searched column |
| `admin.SearchPrefix` | Case-insensitive start of the column, `lower(name) LIKE lower('term%')` | B-tree on `lower(name) text_pattern_ops` |
| `admin.SearchExact` | Whole-column `=` with PostgreSQL's column equality rules, useful for SKUs | Ordinary B-tree |

Add indexes for the modes you use in a recorded migration. For example, a
prefix search on the two names above can use the first two indexes. For
substring matching on product names, use the trigram index.

```sql
CREATE INDEX products_name_prefix ON products (lower(name) text_pattern_ops);
CREATE INDEX categories_name_prefix ON categories (lower(name) text_pattern_ops);

CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE INDEX products_name_trgm ON products USING gin (name gin_trgm_ops);
```

Check `EXPLAIN (ANALYZE, BUFFERS)` with representative terms and page numbers.
Short patterns can yield few usable trigrams. Combining direct matches with
related `EXISTS` branches can still scan the entire base table even when
PostgreSQL uses indexes on the related tables. Index the join keys as well.
The [PostgreSQL benchmark](../pkg/admin/testdata/large_list.sql) reproduces these
query shapes with temporary tables on PostgreSQL 17 or later.

For simple standalone `NewAutocomplete` queries, the admin reads only the
primary key and first direct search column, or just the key for related-only
search. This also applies to individual and batched label lookups. Custom
`Label` or `Authorize` callbacks, `AfterFind` hooks, explicit projections,
joins, preloads, grouping and distinct queries retain the original selection.
Site lookups and the transactional foreign-key check also keep their original
selection.

### Record changes

`Record` runs for every create, update and delete, and once per row of a bulk
action, inside the transaction that makes the change. A site sets it to the site
log; use it for extra work in the same transaction, such as a search-index outbox:

```go
Record: func(r *http.Request, tx *gorm.DB, change admin.Change) error {
	return tx.Create(&Outbox{Model: change.Slug, ObjectID: change.Key, Action: string(change.Action)}).Error
},
```

`Change.Fields` lists every display field on create, only the fields whose values
changed on update (empty when none did), and nil for deletes and bulk actions.
Inline changes are not listed. If `Record` returns an error the change rolls back
and the request answers 500, so no change commits without its record. Failed
saves (validation, conflicts, denials) record nothing. `Change.Label` describes the
object (see `Config.Label`).

`Authorize` receives a nil object for the list and for offering actions, so handle
nil before reading fields. Rows the list hides with `Authorize(r, View, row)` still
count toward page totals; restrict rows in `Scope` instead.

### Run the catalog example

The catalog example shows related products and categories, with different editor
and manager permissions. It accepts Basic authentication over HTTPS using a bcrypt
hash from the environment. It is an integration example, not an
account-management product.

```sh
export CICADEL_CATALOG_PASSWORD_HASH="$(CICADEL_USER_PASSWORD='your local test passphrase' go run ./examples/catalog hashpassword)"
export DATABASE_URL='postgres://USER:PASSWORD@localhost/cicadel_catalog?sslmode=disable'
export CICADEL_DEBUG=true
export CICADEL_SECURE_COOKIES=false
go run ./examples/catalog migrate
go run ./examples/catalog runserver
```

- Sign in as `editor` or `manager` with the supplied password. Both can edit; only
  the manager can delete.
- The two roles share a demonstration password. Real projects should use their
  user directory and independently managed credentials.
- Send credentials from your HTTP client. Denied access returns 403, not a browser
  authentication prompt.
- `/admin/categories/` and `/admin/products/` host the admin. `/` is a paginated
  public product API.

## JSON APIs

| Helper | What it does |
| :--- | :--- |
| `api.Decode` | Requires JSON, rejects unknown fields and trailing values, and relies on the application's request-body limit. Validate required fields after decoding. |
| `api.Pagination` | Bounds limit and offset. |
| `api.Fail` | Returns consistent code, message and field errors. |

Use explicit output structs so model fields are never disclosed by accident.
Schema generation is not included. An optional schema layer can be added without
changing handlers.

## Mail

`mail.Sender` validates envelope and header inputs before calling a `Transport`.

- `mail.Render` uses separate text and escaped HTML engines.
- `mail.Capture` is concurrency-safe development storage.
- Built-in SMTP supports verified STARTTLS and implicit TLS, connection reuse for
  batches, MIME alternatives, attachments, and CC and BCC.
- Console, file, capture and discard backends support development and tests.

Configure the provider and verified destinations explicitly. See [email](email.md).

## File storage

Every `storage.Store` (`Put`, `Open`, `Delete`) takes application-generated keys.
Keys may be nested with `/`, such as `avatars/2026/11/a1b2.png`.
`storage.ValidateKey` rejects:

- empty, absolute (`/a`) and trailing-slash keys, and empty segments;
- segments that start with a dot, which covers `.` and `..`;
- backslashes, control characters and invalid UTF-8;
- `: * ? " < > | # %` and spaces at the start or end of a segment;
- keys over 1024 bytes and segments over 255 bytes.

Derive keys from IDs or random values, never from client file names. Use
`upload.Field.KeyPrefix` to place uploaded files under a prefix.

`storage.Local` stores objects in a directory confined with `os.Root` and creates
subdirectories for nested keys. Writes are bounded. An object is replaced
atomically only after the whole upload succeeds. A missing object returns an
error that matches `fs.ErrNotExist`.

### Object URLs

Stores that can give a browser a URL implement `storage.URLer`. Call
`storage.URL(ctx, store, key, storage.URLOptions{...})`. It returns
`storage.ErrNoURL` when the store has no URL for objects.

- `storage.Local` returns `BaseURL` plus the escaped key when you set `BaseURL`
  (for example `"/media/"`). Serving that directory, and authorizing access to it,
  is your application's job.
- `s3.Store` returns the public URL when `PublicBaseURL` is set. Otherwise it
  returns a presigned GET URL. Setting `Signed`, `Filename` (the download name) or
  `ContentType` always produces a presigned URL. `Expires` sets the lifetime,
  from one second to seven days; the default is 15 minutes.

For private files, check permissions in a handler and redirect to a short-lived
URL:

```go
func invoice(w http.ResponseWriter, r *http.Request) {
	// Load the invoice and authorize the user first.
	target, err := storage.URL(r.Context(), store, inv.FileKey, storage.URLOptions{
		Expires: time.Minute, Filename: inv.FileName, ContentType: inv.MediaType,
	})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
```

A signed URL works as a credential until it expires. Do not log signed URLs or
cache them in shared pages.

### S3-compatible object storage

`contrib/s3` implements `storage.Store` and `storage.URLer` for AWS S3,
Cloudflare R2, MinIO, Railway buckets and other S3-compatible services. It signs
requests with AWS Signature Version 4 and uses
[minio-go](https://github.com/minio/minio-go). `s3.New` makes no network request.

`contrib/s3` is its own Go module, `github.com/cicadalabsmv/cicadel/contrib/s3`,
released with the framework at the same version, so projects without S3 do not
download minio-go. Add it at your framework version:

```sh
go get github.com/cicadalabsmv/cicadel/contrib/s3@v0.1.1
```

```go
store, err := s3.New(s3.Config{
	Endpoint:        os.Getenv("S3_ENDPOINT"), // empty means AWS
	Region:          os.Getenv("S3_REGION"),
	Bucket:          os.Getenv("S3_BUCKET"),
	AccessKeyID:     os.Getenv("S3_ACCESS_KEY_ID"),
	SecretAccessKey: os.Getenv("S3_SECRET_ACCESS_KEY"),
	PublicBaseURL:   os.Getenv("S3_PUBLIC_URL"), // only for public buckets
	MaxBytes:        10 << 20,
	Transport:       &http.Transport{ResponseHeaderTimeout: 30 * time.Second},
})
```

You can also put the whole configuration in one secret with `s3.ParseURL`:

```text
s3://ACCESS_KEY_ID:SECRET_ACCESS_KEY@BUCKET?endpoint=https://host&region=auto&path_style=true&public_url=https://cdn.example.com&max_bytes=10485760&url_expiry=15m
```

Percent-encode the key and secret in this URL. Set `MaxBytes` on the returned
`Config` if the URL does not include `max_bytes`. `Config.String` leaves out the
credentials.

| Provider | Endpoint | Region | Notes |
| --- | --- | --- | --- |
| AWS S3 | empty (or `https://s3.amazonaws.com`) | the bucket's region, such as `eu-west-1` | Uses virtual-hosted URLs. For a public bucket, set `PublicBaseURL` to `https://BUCKET.s3.REGION.amazonaws.com` or to your CloudFront domain. |
| Cloudflare R2 | `https://ACCOUNT_ID.r2.cloudflarestorage.com` | `auto` | Use an R2 API token's S3 key and secret. For public access, set `PublicBaseURL` to the bucket's `r2.dev` URL or custom domain. |
| MinIO | `http://localhost:9000` for development, `https://minio.example.com` in production | `us-east-1` (or the server's region) | Set `PathStyle: true`. |
| Railway buckets | the bucket's `ENDPOINT` variable | the bucket's `REGION` variable | Set the corresponding `s3.Config` fields from `BUCKET`, `ACCESS_KEY_ID` and `SECRET_ACCESS_KEY`. Use presigned URLs for private files. |

Custom endpoints use path-style URLs (`https://endpoint/bucket/key`) by default.
Set `VirtualHosted: true` (`virtual_hosted=true`) for a provider that requires
`https://bucket.endpoint/key`, or `PathStyle: true` to force path style on AWS.

`Put` checks the size limit before anything is written to the bucket. Readers
whose length is known (`*os.File`, `*bytes.Reader`, `*strings.Reader`) stream
directly; other readers are first copied to a temporary file. The stored
`Content-Type` comes from the key's extension, or `application/octet-stream`.
`upload.Batch.Save` uses keys without extensions, so pass
`URLOptions.ContentType` from `upload.Stored.MediaType` when you serve those files.
`Open` and `Stat` return errors that match `fs.ErrNotExist` for missing objects.
`Delete` succeeds even when the object is already gone.

To let browsers upload directly, `PresignPut(ctx, key, expires)` returns a URL
the browser can `PUT` the file to. Browser uploads need a CORS rule on the bucket.
A presigned PUT cannot limit the upload size. When the browser reports that the
upload is done, call `Stat` to check the object and `Delete` it if it is too large
or unexpected.

Only use `http` endpoints for local development. Give the client a timeout
through `Transport` or a context deadline.

### Signed-URL adapter

`storage.HTTP` supports other object stores through a signed-URL function you
provide. Use `contrib/s3` for S3-compatible services.

- It requires HTTPS, refuses redirects and bounds uploads.
- The trusted signer owns credentials, buckets and signature policy.
- Test your provider's signing and required headers before deployment, and
  configure a client timeout.

Serve stored media with the right content types and authorization. Validate
filenames and content at the upload boundary.

## Cache

`cache.Memory` has a fixed entry capacity, a per-value byte limit, a key-length
limit, a TTL, copied values and explicit deletion. It is process-local. When full,
it evicts the oldest inserted entry.

- Use it only for results you can recompute.
- Invalidate keys after committed writes.
- Version key formats when output changes.
- Never treat cache presence as authorization.

Shared, multi-instance invalidation needs a different, application-provided cache
implementation.

## Jobs

Cicadel runs background jobs on [River's PostgreSQL queue](https://riverqueue.com/docs)
and exposes River's own job, worker and option types. Each app declares its
workers, periodic jobs and queues in `App.Jobs`. One `worker` management command
runs every installed app's workers, and `migrate` applies River's queue schema.

### Declare jobs in an app

<!-- example: jobs/apps/mailer/jobs.go -->
```go
package mailer

import (
	"context"
	"errors"
	"log/slog"

	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/riverqueue/river"
)

// WelcomeArgs is the job's JSON payload. Keep it small: IDs, not models.
type WelcomeArgs struct {
	UserID int64 `json:"user_id"`
}

func (WelcomeArgs) Kind() string { return "mailer_welcome" }

// InsertOpts sends every welcome job to the mail queue.
func (WelcomeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: "mail"}
}

type WelcomeWorker struct{ river.WorkerDefaults[WelcomeArgs] }

func (WelcomeWorker) Work(ctx context.Context, job *river.Job[WelcomeArgs]) error {
	slog.InfoContext(ctx, "welcome mail sent", "user_id", job.Args.UserID)
	return nil
}

type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "mailer_cleanup" }

type CleanupWorker struct{ river.WorkerDefaults[CleanupArgs] }

func (CleanupWorker) Work(context.Context, *river.Job[CleanupArgs]) error { return nil }

// Jobs is assigned to cicadel.App.Jobs in the app's constructor.
func Jobs() *jobs.Jobs {
	return &jobs.Jobs{
		Workers: func(w *river.Workers) error {
			return errors.Join(
				river.AddWorkerSafely(w, WelcomeWorker{}),
				river.AddWorkerSafely(w, CleanupWorker{}),
			)
		},
		Queues: map[string]int{"mail": 5},
		Periodic: []jobs.Periodic{{
			ID:       "cleanup",
			Schedule: jobs.MustCron("0 3 * * *"),
			Job: func() (river.JobArgs, *river.InsertOpts) {
				return CleanupArgs{}, nil
			},
		}},
	}
}
```

| Field | Meaning |
| :--- | :--- |
| `Workers` | Registers the app's workers. It runs each time a worker client is built, so it must only register. |
| `Queues` | Queue name to maximum concurrent workers. The `default` queue always exists with `jobs.DefaultMaxWorkers` (10). When apps share a queue, the largest size wins. |
| `Periodic` | Schedules with `jobs.Every(interval)` or `jobs.Cron(expr)`: five-field cron, `@daily`, `@every 15m`, `CRON_TZ=Area/City …`; UTC otherwise. River tracks each as `<app>.<ID>`, so keep IDs stable. Set `RunOnStart` to also insert one when a worker starts. |

`cicadel.New` rejects invalid queue names and sizes (1 to 10,000), malformed or
duplicate periodic IDs and periodic jobs without workers.

**Priorities.** Within a queue, workers take available jobs by
`InsertOpts.Priority`, from 1 (the default, first) to 4 (last). Give bulk work
`Priority: 4` so interactive jobs overtake it. Give latency-sensitive work its own
queue, sized for its workload, so a backlog elsewhere never starves it.

### Enqueue with the transaction

Insert a job in the same transaction as the data it refers to:

```go
err := database.Atomic(r.Context(), db, func(tx *gorm.DB) error {
	if err := tx.Create(&user).Error; err != nil {
		return err
	}
	_, err := jobs.Enqueue(r.Context(), tx, mailer.WelcomeArgs{UserID: user.ID}, nil)
	return err
})
```

- The job commits with the user. If the transaction rolls back, the job is gone,
  so a worker never sees a job for unsaved data.
- Workers are woken when the transaction commits, never before it.
- `jobs.Enqueue` returns an error outside a transaction, so a job is never
  enqueued separately by mistake. It works inside `database.Atomic` and GORM's
  `db.Transaction`.
- This is the transactional outbox for work that must not be lost. Use
  `database.OnCommit` only for best-effort side effects.

`jobs.InsertTx` and `jobs.NewProducer` remain for code that owns its River client.

### Run workers

```sh
go run manage.go worker   # or: bin/server worker
```

The command:

1. builds one River client from every installed app's `Jobs`;
2. runs app `Start` hooks, then works jobs until SIGINT or SIGTERM;
3. stops fetching, lets running jobs finish within `CICADEL_SHUTDOWN_TIMEOUT`,
   then cancels their contexts and waits for them to return.

Jobs run with the application context, like requests: events reach their
subscribers and `signing.For`, `static.URL` and `urls.Reverse` work.

- The elected leader among running workers inserts periodic jobs, retries and
  scheduled jobs. Run as many worker processes as you like.
- River needs `LISTEN`/`NOTIFY` and session-level connections. Point
  `DATABASE_URL` at PostgreSQL directly or through session-mode pooling, not
  transaction-mode PgBouncer.
- `CICADEL_JOBS_QUEUES=default=20,mail=5` resizes declared queues per
  deployment. An unknown queue name fails the worker at start.
- `management.Manager.Jobs` sets `Report` for error tracking (see
  [error tracking](operations.md#error-tracking)), a `Logger` and extra River
  `Middleware`.

River owns persistence, retries (25 attempts with backoff by default), job
timeouts, unique jobs and cancellation. Set them with River's `InsertOpts`,
`Worker.Timeout` and `Worker.NextRetry`.

> [!WARNING]
> Workers must be idempotent. External side effects can happen again if
> completion acknowledgement fails. Transactional enqueueing does not make
> network calls atomic.

### Schema

`migrate` applies River's own schema migrations before app migrations whenever an
installed app declares `Jobs`. River versions those tables itself; they are not
recorded in Cicadel's migration ledger. `jobs.Migrate` is the same step for custom
hosts.

### Test jobs

`apptest` is the test backend. It uses the real queue in a disposable database:

```go
db := postgres.New(t)
if err := jobs.Migrate(t.Context(), db.SQL); err != nil {
	t.Fatal(err)
}
app := apptest.New(t, apptest.Settings(), []cicadel.App{mailer.New(db.DB)})
// … exercise a handler that enqueues …
queued := apptest.Enqueued[mailer.WelcomeArgs](t, db.DB)
if len(queued) != 1 || queued[0].Args.UserID != userID {
	t.Fatal(queued)
}
events := apptest.RunWorkers(t, app, db.URL, jobs.Options{})
if len(events) != 1 || events[0].Kind != river.EventKindJobCompleted {
	t.Fatal(events)
}
```

- `apptest.Enqueued[T]` lists waiting jobs of `T`'s kind with decoded arguments.
  It also sees jobs in an uncommitted `postgres.Transaction`.
- `apptest.RunWorkers` works every job available now with the installed workers and
  returns one River event per job: completed, failed, cancelled or snoozed. It
  needs committed jobs and does not schedule periodic jobs. Jobs those jobs
  enqueue wait for the next call.
- Call a worker's `Work` method directly to unit-test its logic.

### Task status, results, cancel, retry and wait

Inspect and control queued jobs directly through River's PostgreSQL table:

- Inside a worker's `Work` method, call `jobs.RecordResult(ctx, value)` to store
  a typed JSON output (capped at `jobs.MaxResultBytes`, 64 KiB; oversized
  payloads return `jobs.ErrResultTooLarge`).
- `jobs.Get(ctx, db, id)` returns a `*jobs.Summary` (state, attempt counts,
  timestamps, `AttemptError` history and raw output); `jobs.GetResult[T](ctx, db, id)`
  decodes the typed output into `Result[T]`. Both work inside or outside a GORM
  transaction and return `jobs.ErrNotFound` when the job does not exist.
- `jobs.Cancel(ctx, db, id)` cancels a job; `jobs.Retry(ctx, db, id)` makes a
  failed or discarded job immediately available again. Both participate in an
  active GORM transaction when called with `tx`.
- `jobs.List(ctx, db, jobs.ListQuery{States, Queues, Kinds, Limit, AfterID})`
  lists jobs with bounded pagination (`DefaultListLimit` 100, `MaxListLimit` 1000).
- `jobs.Wait[T](ctx, db, id, jobs.WaitOptions{PollInterval})` polls until the
  job reaches a terminal state (`StateCompleted`, `StateDiscarded`,
  `StateCancelled`) or the context is cancelled.

## Sitemaps

Package `sitemap` generates XML sitemaps and sitemap indexes following the
sitemaps.org 0.9 schema:

- Construct a site with `sitemap.New(sitemap.Config{BaseURL, Sections, MaxURLs, CacheControl})`.
  `BaseURL` must be a valid `http`/`https` origin; `MaxURLs` defaults to 50,000.
- Each `sitemap.Section` supplies either `Items(ctx)` (for small sets) or
  `Count(ctx)` + `Page(ctx, offset, limit)` (for chunked database queries).
  Every `Item.Path` must pass `response.LocalPath` (blocking external URL
  injection); `LastMod` formats as RFC3339 UTC; `ChangeFreq` and `Priority`
  (`0..1.0`) are validated.
- Install with `site.App()` or `site.Routes()`. `GET /sitemap.xml` serves
  `<urlset>` directly for a single-section, single-page site and `<sitemapindex>`
  pointing to `/sitemap-<section>.xml?page=N` otherwise, with
  `Content-Type: application/xml; charset=utf-8` and `X-Content-Type-Options: nosniff`.

## Managed redirects

Package `redirects` provides database-backed HTTP redirects and `410 Gone`
responses as an installable PostgreSQL app:

- Install `service.App()` (or `redirects.Descriptor()` for offline/migrate
  builds) and run `migrate` to apply `redirects_redirects`.
- `redirects.New(db, redirects.Options{Cache, CacheTTL, AllowedHosts, PreserveQuery})`
  validates every rule: `OldPath` must be a local path without query/fragment,
  `StatusCode` must be `301`, `302`, `307`, `308` or `410`, `410` requires an
  empty `NewPath`, and `3xx` targets must differ from `OldPath` (no self-loops)
  and satisfy `response.LocalPath` or match an explicit `AllowedHosts` entry.
- `service.Middleware` intercepts `404 Not Found` responses on `GET` and `HEAD`
  requests only (never buffering non-404 responses), resolves the rule (using
  optional `cache.Client` with `database.OnCommit` invalidation on writes), and
  serves the redirect or `410 Gone`.
- Concurrent lookups of the same path share one query. Canceling a caller
  leaves other callers running. With both `Cache` and `CacheTTL` unset, each
  subsequent lookup reads PostgreSQL directly.
- Set a positive `CacheTTL` for process-local caching, or pass `Cache` to
  enable caching with a default TTL of five minutes. One query per refresh
  loads up to 1,024 active rules into a validated local snapshot. Larger
  tables or paths over 4,096 bytes fall back to individual indexed lookups.
  In that case, up to 1,024 misses stay local and only positive results use
  the shared cache. Paths too long for a cache key still resolve from SQL.
- Service and admin writes invalidate local results on commit. Changes from
  other instances or direct SQL may take up to the TTL to appear. A service
  bound to a different database handle with `WithDB` reads directly so a
  transaction can see its own changes without caching them.
- `redirects.RegisterAdmin(site, service)` registers the redirects model on an
  `admin.Site` with read-only metadata, search, filters, bulk delete and
  post-commit cache invalidation.

## Generic CRUD views

Package `views` provides both low-level generic CRUD handlers and declarative,
styled web resources that compose GORM scopes, object-level authorization,
pagination, model forms, optimistic locking, flash messages, htmx partial swaps,
and safe local redirects without class inheritance or magic:

### Declarative web resources (`views.NewResource[T]`)

`views.NewResource[T](views.ResourceConfig[T]{...})` validates your PostgreSQL
model, field allowlist, `Scope`, and `Policy`/`Authorize` fail-closed at
construction time and produces a `*views.Resource[T]` whose `Routes()` return
ordinary `[]urls.Route` entries:

| Route name | Method & Path | Behavior |
| --- | --- | --- |
| `<ns>:list` | `GET {prefix}/` | Scoped, authorized, paginated list with allowlisted search (`ILIKE` or `pgsearch.Vector`), equality filters, ordering, empty state, and `htmx.IsPartial(r)` fragment swaps |
| `<ns>:new` / `<ns>:create` | `GET` / `POST {prefix}/new` | Create form + atomic bind/validate/authorize/save, 422 inline errors, flash + 303 redirect (or `HX-Redirect`) |
| `<ns>:detail` | `GET {prefix}/{id}` | Scoped, object-authorized detail view with batch-loaded related labels and permission-gated Edit/Delete/Action controls |
| `<ns>:edit` / `<ns>:update` | `GET` / `POST {prefix}/{id}/edit` | `FOR UPDATE` lock inside `database.Atomic`, double `Policy.Allows` check (`locked` and `proposed`), `VersionField` optimistic locking (`409 Conflict`), 422 inline errors |
| `<ns>:delete_confirm` / `<ns>:delete` | `GET` / `POST {prefix}/{id}/delete` | Confirmation page + transactional `FOR UPDATE` delete with `VersionField` and `BeforeDelete` hook |
| `<ns>:action:<name>` | `POST {prefix}/{id}/{name}` or `POST {prefix}/actions/{name}` | Declarative `views.Action[T]` member and collection actions with CSRF, `FOR UPDATE`, `database.Atomic`, flash, and redirect |

- **Unified `views.Field` allowlist:** Declare each field once (`Name`, `Input`,
  `Label`, `Help`, `Widget`, `Required`, `MaxRunes`, `Parse`, `Check`, `ReadOnly`,
  `Choices`, `Format`, `Badge`, `InList`, `InDetail`, `Searchable`, `Filterable`,
  `Sortable`, and `Related`). Unmentioned struct columns are never bound or
  rendered. `FormState[T].Fields()` and `views.BuildFieldProps` return ready-to-render
  `[]form.FieldProps` for `ui/form.Field` and `ui/kit.ModelForm`.
- **Scoped foreign keys (`views.NewRelated[R]` / `views.RelatedFor[R]`):**
  Loads tenant-scoped `<select>` choices, validates submitted keys inside the
  save transaction with `FOR SHARE`, and batch-loads display labels on list and
  detail pages in one `IN (...)` query without N+1 queries.
- **Fail-closed policy presets & login redirect:** Compose `views.TenantScope[T]`,
  `views.PolicyAuthenticated[T]`, `views.PolicyOwner[T]`,
  `views.PolicyPublicReadAuthWrite[T]`, or `accounts.WebPolicy[T]` /
  `accounts.WebStaffPolicy[T]`. Set `LoginURL` + `IsAuthenticated` to redirect
  unauthenticated visitors to `LoginURL?next=...` (or `HX-Redirect` for htmx)
  instead of returning `403`.
- **4-tier progressive customization:**
  - **Tier 0:** Omit `Render*` callbacks to render responsive, accessible HTML
    using `ui/kit` (`AppShell`, `PageHeader`, `SearchFilterBar`, `DataTable`,
    `DetailList`, `ModelForm`, `ConfirmAction`, `Pagination`, `Badge`, `Alert`).
  - **Tier 1:** Supply `Card` / `ListItem` (switches list to `kit.CardGrid`),
    `DetailExtra`, or `Actions`.
  - **Tier 2:** Override individual views via `RenderList`, `RenderDetail`,
    `RenderForm`, or `RenderDelete` using typed `ListContext[T]`,
    `DetailContext[T]`, and `FormContext[T]`.
  - **Tier 3:** Mix `res.Routes()` with custom `urls.Route` handlers.

### Cross-surface bridges (Web, Admin, and JSON API)

`*views.Resource[T]` exposes immutable defensive-copy accessors (`Config()`,
`Spec()`, `Fields()`, `Scope()`, `Policy()`, and `DB()`) so a single resource
declaration can drive all three Cicadel HTTP surfaces without duplicating field
allowlists, query scopes, or authorization policies:

- **Admin (`/admin/`):** `admin.FromResource[T](res, admin.ResourceBridge[T]{...})`
  and `admin.RegisterResource[T](site, res, ...)` derive `admin.Config[T]`
  (`Fields`, `Search`, `Filters`, `Ordering`, `DefaultOrder`, `PerPage`,
  `Model.VersionField`/`BeforeSave`/`AfterSave`, `Scope`, and `Authorize`).
- **JSON API (`/api/v1/`):** `api.FromResource[T, I, O](res, api.ResourceBridge[T, I, O]{...})`
  and `api.RegisterWebResource[T, I, O](reg, res, ...)` derive
  `api.Resource[T, I, O]` (`DB`, `Scope`, `ObjectScope`, `ObjectPolicy`,
  `List.Filters`, `List.Search`, `List.Ordering`, `PageSize`/`MaxPageSize`, and
  optional `PermissionPrefix` mapping `<prefix>.view/add/change/delete`) while
  requiring explicit `Projection` (`O`) and `Apply` (`I`) so raw model columns
  never leak across the API boundary.

```go
if err := api.RegisterWebResource(reg, taskRes, api.ResourceBridge[Task, TaskInput, TaskOutput]{
	Prefix:           "/api/v1/",
	Name:             "tasks",
	PermissionPrefix: "tasks_task",
	Projection:       taskProjection,
	Apply:            applyTaskInput,
}); err != nil {
	return err
}
```

### Low-level generic handlers

- `views.List[T]` — `Authorize`, `Scope`, `paginate.Parse` + `paginate.Query[T]`, `Render`.
- `views.Detail[T]` — path parameter parsing, `Scope`, `Authorize`, `Render`.
- `views.Create[T]` — `forms/model`, `Authorize` before and after binding (`BeforeSave`), `Seed`, `SuccessURL`, `FlashSuccess`, `Render` (`FormState[T].Fields()` populated).
- `views.Update[T]` — `Scope`, `Authorize` on loaded, `FOR UPDATE`-locked and proposed rows, `VersionField` optimistic locking (`409 Conflict`), `Render` (`FormState[T].Fields()` populated).
- `views.Delete[T]` — `POST`-only (`405`), `FOR UPDATE` lock inside `database.Atomic`, `Scope`, `Authorize`, optional `VersionField` and `BeforeDelete` hook, `FlashSuccess`, `303` redirect.

## Time zones

Package `timezone` supplies explicit IANA time-zone handling without mutating
process-global `time.Local`:

- `timezone.Load(name)` validates and caches IANA locations (rejecting empty
  names, `"Local"`, whitespace and path traversal).
- `timezone.UTC`, `timezone.In`, `timezone.StartOfDay`, `timezone.ParseLocal`
  and `timezone.DayRange(year, month, day, loc)` (returning a half-open UTC
  `startUTC` to `endUTC` interval for PostgreSQL `timestamptz` queries that handles
  23-hour spring-forward and 25-hour fall-back DST days accurately).
- `timezone.WithLocation`, `timezone.FromContext` (defaults to `time.UTC`),
  `timezone.Now` and `timezone.Middleware` attach a request's time zone safely.

## HTTP caching, compression, canonical redirects and CORS

- **Conditional responses (`response`):** `response.ETag`, `response.WeakETag`,
  `response.MatchETag`, `response.CheckPreconditions` (RFC 9110 §13.2.2
  `If-Match` / `If-Unmodified-Since` / `If-None-Match` / `If-Modified-Since`
  returning `304` or `412`), `response.CacheControl` / `SetCacheControl`,
  `response.AddVary` and `response.Conditional(maxBytes)` middleware.
- **Compression (`middleware/compress`):** `compress.Gzip(compress.Config{...})` negotiates
  `Accept-Encoding: gzip` (honoring `q=0`), always adds `Vary: Accept-Encoding`,
  weakens strong ETags (`W/"..."`), pools `gzip.Writer`, and mitigates BREACH by
  default (skipping responses with `Set-Cookie`/`Cookie` or `Authorization`
  unless explicitly enabled, plus `no-transform`, small bodies `< MinBytes`, and
  uncompressible MIME types).
- **Canonical redirects (`middleware/canonical`):** `canonical.Host` redirects mismatched
  hosts to a validated canonical host; `canonical.Slash` adds or strips trailing
  slashes on `GET`/`HEAD` requests while guarding against protocol-relative
  `//evil.test` open redirects.
- **CORS (`middleware/cors`):** `cors.New(cors.Config{...})` fails closed on unsafe
  configurations (rejecting wildcard `"*"` with `AllowCredentials: true`,
  malformed origins and invalid headers/methods). `Policy.Middleware` always sets
  `Vary: Origin`, answers preflight `OPTIONS` directly (`204` or `403`), and
  never reflects arbitrary origins.

## Database shell and schema inspection

Cicadel provides explicit PostgreSQL shell and schema/model inspection tools
through `database`, `inspectdb` and `manage.go`:

- **Database shell (`manage.go dbshell`, `database.BuildShell` / `RunShell`):**
  parses `DATABASE_URL` with `pgx.ParseConfig`, strips ambient `PG*` shell
  variables to prevent target hijacking, and passes connection credentials to
  `psql` exclusively through child `PG*` environment variables—never in process
  arguments, redacted summaries (`--dry-run`) or error messages. Supports
  `--read-only` (`PGOPTIONS="-c default_transaction_read_only=on"`), `--dry-run`,
  and `--command SQL`. Non-PostgreSQL URLs and missing `psql` binaries fail
  closed with `database.ErrUnsupportedProvider` and `database.ErrShellUnavailable`.
- **Legacy database introspection (`manage.go inspectdb`, `inspectdb.Inspect` /
  `Generate`):** reads `pg_catalog` in read-only mode (tables, partitioned
  tables, views/materialized views with `--include-views`, PostgreSQL types
  mapped to Go and Cicadel `fields` types, identity/serial/generated columns,
  primary/composite keys, foreign keys with `ON DELETE`/`ON UPDATE` and
  self-references, partial/GIN/deferrable/expression indexes, check constraints,
  enums and domains) and emits deterministic, `gofmt`-formatted Go structs with
  explicit `TODO` review comments and structured `Diagnostic` entries (`--json`)
  for every unmapped or ambiguous feature. Supports `--schema`, `--package`,
  `--registry`, `--output` (atomic write), and positional `TABLE...` filters.
- **Registered model inspection (`manage.go models`, `inspectdb.InspectModels`):**
  inspects registered `App.Models` offline by default (primary keys, columns,
  types, indexes), or compares them read-only against PostgreSQL with `--live`
  (reporting missing tables and missing/extra columns) and `--json`.

## URL converters and multi-segment paths

Package `urls` adds typed parameters and multi-segment wildcards to Go's
`http.ServeMux`. `go doc github.com/cicadalabsmv/cicadel/pkg/urls` prints the same grammar.

```go
urls.Include("/blog", "blog",
    urls.Path("GET", "/posts/{id:int}", "post", post),
    urls.Path("GET", "/tags/{tag:slug}", "tag", tag),
    urls.Path("GET", "/files/{name...}", "file", file),
)
```

A parameter is written in braces:

| Form | Matches |
| --- | --- |
| `{name}` | One path segment. |
| `{name:converter}` | One path segment that the converter accepts. |
| `{name...}` or `{name:path}` | The rest of the path: one or more segments. It must be the whole final segment. |

A name is a letter or underscore followed by letters, digits or underscores.
Each name appears once in a path.

| Converter | Accepts | Read it with |
| --- | --- | --- |
| `str` | Any non-empty segment except `.` and `..`. | `urls.Param` |
| `int` | ASCII digits that fit a non-negative `int64`, such as `42`. | `urls.Int` |
| `slug` | ASCII letters, digits, `_` and `-`. | `urls.Param` |
| `uuid` | A canonical 36-character UUID. | `urls.UUID` |
| `path` | Segments separated by `/`, none empty, `.` or `..`. | `urls.Param` |

- Register your own converters with
  `urls.NewWith(urls.Options{Converters: ...}, routes...)`. The name `path` is reserved.
- A value that fails its converter does not match the route. The router answers
  `404 Not Found`, in plain text by default.
- `Reverse` checks parameters with the same converters and escapes multi-segment
  paths one segment at a time.
- `Router.Routes()` lists the registered routes.

### Custom 404 and 405 responses for a prefix

`urls.NotFound` and `urls.MethodNotAllowed` declare fallback routes. A fallback
answers every request at or below its path that the router cannot serve:

```go
urls.Include("/api/v1", "api",
    urls.Path("GET", "/tasks/{id:int}", "task", task),
    urls.NotFound("/", "not-found", jsonNotFound),
    urls.MethodNotAllowed("/", "method-not-allowed", jsonMethodNotAllowed),
)
```

| Request | Handler |
| --- | --- |
| `GET /api/v1/missing` | `jsonNotFound` |
| `GET /api/v1/tasks/abc` (converter mismatch) | `jsonNotFound` |
| `POST /api/v1/tasks/7` | `jsonMethodNotAllowed`, with `Allow` already set |
| `GET /elsewhere` | The default plain-text 404 |

- The most specific fallback wins, so `/api/v1/` can differ from the rest of the site.
  A fallback at `/` covers the whole router.
- A fallback handler writes the status itself.
- Fallbacks replace only the router's own 404 and 405. A status that a matched
  handler writes is never replaced.
- App middleware wraps an app's fallbacks like its other routes.
- Fallbacks are not listed by `Routes()` and cannot be reversed.

For a JSON API use the ready fallbacks in
[`api.ErrorRoutes`](api-framework.md#json-404-and-405-for-the-api-prefix). For
HTML pages use the [error page middleware](error-pages.md).

## Natural-key and secret-safe fixtures

Package `fixtures` and `manage.go dumpdata` / `loaddata` support deterministic
JSON fixtures with automatic secret exclusion and natural keys:

- Fields tagged `fixtures:"-"` or `json:"-"` (such as password hashes and
  recovery tokens) are omitted from `Dump` and `dumpdata` automatically unless
  `DumpOptions.IncludeSecrets` is set explicitly. Additional columns may be
  omitted with `DumpOptions.ExcludeFields` or `dumpdata --exclude APP.MODEL:COLUMN`.
- Models implementing `fixtures.NaturalKeyer` (`NaturalKeyColumns() []string`)
  or configured via `DumpOptions.NaturalKeyFields` / `LoadOptions.NaturalKeyFields`
  can be dumped with `dumpdata --natural` (emitting `"natural_key"` instead of
  `"pk"`) and loaded idempotently via PostgreSQL `ON CONFLICT` upserts in a
  single transaction.

## Deferred component responses and fragment rendering

`ui.Response` separates constructing a component response from rendering it, so
middleware can inspect or modify status codes, headers, `Vary`, wrapper layouts
or pre-render hooks before any HTML is written:

```go
handler := ui.Handle(func(r *http.Request) (*ui.Response, error) {
    return ui.NewResponse(http.StatusOK, fullPage).
        WithFragment(partialFragment).
        WithHeader("Cache-Control", "private, max-age=60"), nil
}, layoutMiddleware)
```

- **Buffered by default:** `Response.WriteTo` buffers rendered HTML through
  `ui.Renderer` before setting headers or writing bytes; pre-commit errors leave
  the response untouched so `errorpages.Middleware` can render an error page.
- **Streamed mode (`WithStream()`):** writes headers immediately with
  `X-Content-Type-Options: nosniff` and `X-Accel-Buffering: no`, flushes each
  chunk under `MaxBytes`/`MaxDepth` bounds, and reports post-header failures via
  `ui.Committed(err)`.
- **htmx fragments (`WithFragment`):** automatically adds `Vary` for
  `HX-Request`, `HX-Request-Type` and `HX-History-Restore-Request` and renders
  the fragment on partial htmx requests.
- **Middleware composition:** `ui.Handle(handler, mw...)` composes
  `ui.ResponseMiddleware` with `Response.Wrap` and `Response.AddHook`.

## CSRF origin and Fetch Metadata protection

`security.Sessions.CSRF` and `security.Sessions.CSRFWithOptions` validate browser
`Origin` and `Sec-Fetch-Site` headers alongside the session CSRF token on every
state-changing request:

- Requests with `Origin: null`, malformed origins, scheme downgrades or
  untrusted cross-origin `Origin` headers fail closed with `403`
  (`security.CSRFFailureMessage`).
- Requests with `Sec-Fetch-Site: cross-site` or unknown values are rejected
  unless `Origin` matches an explicit entry in `CSRFOptions.TrustedOrigins`.
- Configure `settings.Settings.CSRFTrustedOrigins`
  (`CICADEL_CSRF_TRUSTED_ORIGINS`, validated by `security.ValidateTrustedOrigin`,
  supporting exact origins and leftmost subdomain wildcards such as
  `https://*.example.com`) and pass it to
  `sessions.CSRFWithOptions(security.CSRFOptions{TrustedOrigins: s.CSRFTrustedOrigins})`.
- Non-cookie endpoints such as HMAC-verified webhooks may opt out explicitly via
  `CSRFOptions.Exempt`.

## HTTP responses, cookies, negotiation and Server-Sent Events

Package `response` and `cicadel.Chain` complete the HTTP request/response and
streaming lifecycle:

- **Content negotiation:** `response.Negotiate`, `response.NegotiateVary` (which
  adds `Vary: Accept`) and `response.Accepts` implement RFC 9110 `Accept`
  precedence (exact media type > `type/*` > `*/*`, explicit `q=0` exclusion,
  server offer tie-breaking).
- **Safe cookies and signed cookies:** `response.SetCookie` and
  `response.ClearCookie` default to `Path: "/"`, `HttpOnly: true`,
  `Secure: true` and `SameSite: Lax`, and fail closed on `SameSite=None` or
  `Partitioned` without `Secure`. `response.SetSignedCookie` and
  `response.SignedCookie` sign values through `signing.For` bound to both the
  caller's purpose and cookie name, supporting `SecretKeyFallbacks` rotation and
  rejecting cross-cookie-name replays.
- **Shortcuts and host safety:** `response.Text`, `response.NoContent`,
  `response.RedirectStatus`, `response.SafeURL`, `response.SafeRedirect`
  (permitting local paths or allow-listed `https://` hosts including
  `.example.com` subdomain patterns) and `response.ClientIP`.
  `settings.AllowedHosts` also supports `.example.com` subdomain patterns and
  case-insensitive / IPv6 matching through `settings.ValidateAllowedHost` and
  `settings.MatchAllowedHost`.
- **Server-Sent Events (`response.SSE`):** writes `text/event-stream; charset=utf-8`
  with `Cache-Control: no-cache`, `X-Content-Type-Options: nosniff` and
  `X-Accel-Buffering: no`, splits multi-line `Data` into `data:` lines, rejects
  CR/LF/NUL in `ID` and `Event`, flushes every event/comment immediately, and
  reads `response.LastEventID`.
- **Middleware composition and unwrapping:** `cicadel.Chain` composes middleware
  in declaration order. Every Cicadel response wrapper (`observability`,
  `middleware/errorpages`, `middleware/compress`, `response.Conditional`, `cache/httpcache`,
  `redirects`) implements `Unwrap() http.ResponseWriter` and `Flush()` passthrough
  so `timeouts.Write` and streaming SSE responses work transparently across the
  full middleware stack.

## PostgreSQL full-text search and JSONB queries

Package `pgsearch` and `database.QuoteIdent` / `database.QuoteQualified` provide
PostgreSQL-native search and safe raw-SQL identifier quoting for GORM:

- **Identifier safety (`database`):** `database.ValidIdent`,
  `database.QuoteIdent` and `database.QuoteQualified` validate strict 1–63 byte
  PostgreSQL ASCII identifiers for raw SQL escape hatches.
- **Full-text search (`pgsearch`):** build GORM scopes against stored/generated
  `tsvector` columns (`Vector.TSVectorColumn`) or weighted on-the-fly columns
  (`Vector.Columns` with `WeightA`..`WeightD`) using `pgsearch.Match`,
  `pgsearch.RankExpr`, `pgsearch.OrderByRank`, `pgsearch.Search` and
  `pgsearch.HeadlineExpr`. Supports `ModeWebSearch` (`websearch_to_tsquery`),
  `ModePlain` (`plainto_tsquery`), `ModePhrase` (`phraseto_tsquery`) and
  sanitized `ModePrefix` (`pgsearch.PrefixQuery`). Every column and text-search
  configuration identifier is validated; user queries and options are bound as
  parameters.
- **JSONB queries (`pgsearch`):** `JSONContains` (`@>`), `JSONContainedBy`
  (`<@`), `JSONHasKey` (`jsonb_exists`), `JSONHasAnyKey` (`jsonb_exists_any`),
  `JSONHasAllKeys` (`jsonb_exists_all`) and `JSONPathEquals` (`#>>`), avoiding
  `?` placeholder conflicts with GORM.

## Localization

Cicadel has no native internationalization or localization engine. The
experimental `locale` package was removed before release.

- Use third-party Go libraries through explicit middleware and template helpers.
- There is no bundled catalog, translation command, locale negotiation or
  humanization API.
- Browser translation does not remove server-side localization requirements.
- Accessible labels, validation errors and time-zone-correct timestamps remain
  application and framework concerns.

## Observability

`observability.Middleware` generates request IDs. It logs method, status, bytes
and duration, without bodies or query strings. It exposes a synchronous callback
for metrics or tracing adapters.

- Keep callbacks fast, concurrency-safe and non-panicking.
- Full distributed trace propagation is an application integration.
- Health handlers support optional, bounded readiness checks.

## Extension contracts

Public extension points are ordinary Go interfaces and functions:

- HTTP handlers and middleware;
- explicit app constructors and dependencies;
- `template.FuncMap` and filesystem sources;
- native GORM, SCS stores and River workers;
- mail transports, storage stores and observer callbacks.

Extensions share the core's version compatibility policy. There is no dynamic
plugin loading and no stable binary ABI.

### Installable apps

The [installable-app foundation](installable-apps.md) supplies manifests,
compatibility and dependency checks, namespaced commands, checks and resources,
PostgreSQL migrations, and startup and cleanup. Typed component contributions are
implemented.

Accounts, formsets, migrations, query generation, document generation (`docgen`)
and S3 storage (`contrib/s3`) are independent modules released with the framework.
Integrations that settings or the application select at runtime stay in the root
module; see [core module composition](releases.md#core-module-composition).

### Component packages

UI packages export typed `ui.Definition` contracts through `App.Components`, with
explicit children and named slots. See [the component UI design](component-ui.md).

- `template.FuncMap` and legacy template filesystems are compatibility-only.
- The starter and both application examples use compiled components.
- A completed component package must not depend on Django template syntax or
  hidden request context.

## Accounts and logging

The [accounts starter](authentication.md) uses compiled HTML and PostgreSQL cookie
sessions. The JSON bearer adapter remains available for API clients. Both use one
account service, shared revocation and explicit object authorization.
Administration remains a separate, limited integration.

[Logging](logging.md) provides:

- named configuration, propagation and filters;
- JSON and text handlers, and file rotation;
- optional captured or SMTP error alerts;
- credential redaction, request IDs and panic stacks;
- private GORM query timing.

Application configuration owns outputs and closes resources after requests drain.
