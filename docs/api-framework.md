# JSON API framework

The `api` package provides Cicadel's JSON API layer. The [catalog example](../examples/catalog/apps/catalog/api.go) and its [PostgreSQL test](../examples/catalog/project/api_test.go) are a complete resource; `cicadel startapp notes --api` generates the same pattern in a project.

## Build a product API

Start with a standard project and a model. In a new project, `go tool cicadel startapp notes --api` creates an app with a `Record` model, API input and output types, projection, declared permissions, `/api/v1/` routes, filters, ordering and a PostgreSQL test. It adds the app to `project/apps.go` and its schema to `project/api.go`. Run `go run manage.go makemigrations notes --name initial`, review the recorded migration, then run `go run manage.go migrate`. The generated app test sends authenticated JSON and checks its real response against OpenAPI.

The catalog example uses its existing `Product` model. Define distinct input and output types so only the declared fields cross the API boundary:

```go
type ProductInput struct {
    Name string `json:"name" api:"required,min=2,max=200"`
    PriceCents int64 `json:"price_cents" api:"min=0"`
    CategoryID int64 `json:"category_id" api:"required,min=1"`
}
type ProductOutput struct {
    ID int64 `json:"id"`
    Name string `json:"name"`
    PriceCents int64 `json:"price_cents"`
    CategoryID int64 `json:"category_id"`
}
```

Create one `api.Registry`, install `service.APIBearer()` and register the model as an `api.Resource`. The [catalog registration](../examples/catalog/apps/catalog/api.go) maps the model to `ProductOutput`, applies `ProductInput` to writes, and declares `catalog_product.view`, `.add`, `.change` and `.delete` permissions. Its `accounts.APIObjectPolicy` limits object access to products priced at most 1,000,000 cents; `ObjectScope` applies the same limit before list counts and pagination. The account service checks each user's grant, and scoped API tokens must also carry the action's scope. A bearer session works with the same route permissions. Add `browser.APICookie()` as a second authenticator when browser clients need cookie sessions; use `Sessions.LoadAndSave` outside the API router and let that authenticator enforce CSRF on unsafe methods.

The example's `ListOptions` allow-lists `category_id` filtering, `name` and `price` ordering, page sizes and signed cursor pagination. Set `CICADEL_CATALOG_CURSOR_KEY` to a dedicated random value of at least 32 bytes before building the example. Request `GET /api/v1/products/?category_id=1&page=1` for page-number lists or `GET /api/v1/products/?category_id=1&cursor=&size=20` for cursors; follow `next_cursor` until empty. The resource is mounted beneath `/api/v1/`; register a separate resource under `/api/v2/` when changing the versioned contract.

`api.NewThrottle` in the example counts by verified API token ID at 60 requests per minute. The response carries `RateLimit-*` headers and returns JSON 429 with `Retry-After` on rejection. Use a shared cache backend when running several instances; the example's bounded memory backend is process local.

The registry's `AppRoutes()` are included in the catalog app, and its `OpenAPIHandler` serves `/api/v1/openapi.json`. The same registry drives the management command. From the repository root, set the example's database, password hash and cursor key, then run:

```sh
go run ./examples/catalog/manage.go openapi examples/catalog/docs/openapi.json
go run ./examples/catalog/manage.go openapi examples/catalog/docs/openapi.json --check
```

Commit the generated document with changes to types or routes. The [example test](../examples/catalog/project/api_test.go) creates a disposable PostgreSQL database, migrates it, creates an account and scoped token, tests permissions and object denial, walks the cursor list, writes and deletes a product, checks the throttle, and verifies the committed document. A representative assertion is:

```go
created := apptest.JSONRequest[catalog.ProductOutput](t, client, "POST", "/api/v1/products/", catalog.ProductInput{Name: "First", PriceCents: 100, CategoryID: 1}, token)
created.Status(t, 201).OpenAPISchema(t, doc, "POST", "/api/v1/products/")
```

`apptest.JSONRequest` decodes successful responses into the requested type and errors into `APIError`, including `Fields`. `accountstest.SessionBearer`, `ScopedToken` and `CookieLogin` provide real account credentials; use `apptest.JSONWithCSRF` for unsafe cookie requests. `WalkPages` and `WalkCursors` collect lists; `CheckOpenAPIResponse` also returns an error for negative assertions. The schema check verifies declared status, required fields, JSON types and formats, and rejects extra fields when `additionalProperties` is false.

## OpenAPI 3.1

`Registry.OpenAPI(api.OpenAPIOptions{Title: "Example API", Version: "v1", Servers: []string{"https://example.test"}})` generates deterministic, indented OpenAPI 3.1 JSON from registered routes. The standard project keeps the registry in `project.APIRegistry()` and deployment metadata in `project.APIOptions()`. The version and server URLs describe the deployed API; set them there. The standard project serves `/api/v1/openapi.json` and a plain HTML operation list at `/api/v1/docs/` behind the project's default `LoginRequiredMiddleware` (wrap those routes with `urls.LoginNotRequired(...)` in `project/urls.go` to expose them publicly). The HTML contains no third-party script or stylesheet, and both routes pass through the normal security middleware and CSP. Set `EnableUI` false to omit the HTML page, `DisableDocument` true to turn both routes off, or `RequireAuthentication` true to require a configured API authenticator. The JSON response has a stable ETag and private five-minute cache policy. API routes returned by `Registry.AppRoutes()` opt out of browser `LoginRequiredMiddleware` so `pkg/api` enforces its own fail-closed JSON `401`/`403` authentication and bearer tokens never trigger HTML redirects or browser CSRF checks.

Run `go run manage.go openapi docs/openapi.json` to write a committed document. Run `go run manage.go openapi docs/openapi.json --check` in CI; a stale file exits non-zero with the first differing line and byte counts. The command runs offline, before PostgreSQL is opened. Register resources and actions in the same `APIRegistry()` function used for HTTP routes so the command and served document describe identical operations.

For a custom action, set `Route.Request`, `Route.Response`, `Route.PathType`, `Route.QueryType`, `Route.Parameters`, `Route.ParameterSchemas`, `Route.Errors`, `Route.Summary`, `Route.Description`, `Route.Tags`, `Route.RequestExample`, and `Route.ResponseExample` as applicable. `Route.Hidden` omits an internal route. `PathType` and `QueryType` are struct types with `path` or `query` tags and `api` validation rules. `RegisterResource` supplies standard list parameters, resource tags and success types automatically. `Route.ParameterSchemas` overrides one inferred parameter schema, for example an enum of accepted filter values. A custom response without a DTO type has no response body schema.

The generator reflects JSON field names, optional `omitempty` fields, nullable pointers, embedded and recursive structs, arrays, maps, timestamps, UUIDs, decimals, and `fields.JSON[T]`. It maps `api` rules (`required`, `email`, `url`, `min`, `max`, `pattern`, `oneof`) to JSON Schema 2020-12 keywords. Separate request and response DTOs describe write and read projections; `readonly:"true"` and `writeonly:"true"` add explicit field annotations. Reused types live under `components.schemas` and use `$ref`. The document includes path/query parameters, shared error responses, security alternatives, permission and scope extensions, response ETags, pagination links, and throttle headers.

OpenAPI describes the declared route contract, not arbitrary behavior inside handler functions, database constraints that have not been declared as validation rules, or object policy decisions. Keep route metadata in step with custom handlers. The field names and shapes follow the [OpenAPI 3.1 specification](https://spec.openapis.org/oas/v3.1.1.html) and [JSON Schema 2020-12 validation vocabulary](https://json-schema.org/draft/2020-12/json-schema-validation).

## Typed requests and errors

Use `api.DecodeRequest[T](r, maxBytes)` to decode one JSON object into a typed
struct. It rejects other media types (415), oversized bodies (413), unknown
fields, malformed JSON and multiple values (400). A zero or negative limit is
a programming error. Existing `api.Decode` retains its signature and now limits
bodies to `api.MaxBodyBytes` (1 MiB).

```go
type CreateArticle struct {
    Title string `json:"title" api:"required,min=2,max=120"`
    Email string `json:"email" api:"email"`
    Rank  int    `json:"rank" api:"min=0,max=10"`
}
input, err := api.DecodeRequest[CreateArticle](r, api.MaxBodyBytes)
if err != nil { _ = api.WriteError(w, err); return }
_ = input
```

`required` rejects zero values. Use pointers when zero is a meaningful supplied
value; both omitted and explicit `null` decode as nil. `email` and `url` share
the forms validators. `min` and `max` bound string rune counts or numeric values.
`api.BindPath[T]` and `api.BindQuery[T]` bind only fields tagged `path` or
`query`, respectively, and apply the same rules. Query duplicates are errors.
Supported scalar types are strings, booleans, integers, floats and RFC3339
timestamps (normalized to UTC).

Wrap the API router in `api.Boundary`. It converts router and middleware errors,
including 404, 405 and 429, plus panics into `{ "code", "message", "fields" }`.
Codes are stable snake_case strings. `fields` maps input names to safe messages
when validation fails. `Retry-After`, `Allow` and `WWW-Authenticate` are retained.
The boundary buffers up to 2 MiB to suppress partial responses after a panic;
do not use it for streaming endpoints.

### JSON 404 and 405 for the API prefix

`api.Boundary` sees only requests that reach a matched API route. An unknown path
under the prefix never matches, so the router would answer it in plain text. Add
`api.ErrorRoutes` to cover the whole prefix:

```go
routes = append(routes, api.ErrorRoutes("/api/v1/", "api")...)
```

| Request | Response |
| --- | --- |
| Unknown path under `/api/v1/` | 404 `{"code":"not_found","message":"Not found"}` |
| A path parameter its converter rejects, such as `/api/v1/tasks/abc` for `{id:int}` | The same 404 |
| Known path, wrong method | 405 `{"code":"method_not_allowed","message":"Method not allowed"}` with `Allow` |
| Any path outside `/api/v1/` | Unchanged |

- Generated projects add these routes in `RootURLs` in `project/urls.go`. In an
  older project, add the line above there.
- `api.NotFound` and `api.MethodNotAllowed` are the handlers. Call them from your
  own handlers for the same response.
- For another format, declare `urls.NotFound` and `urls.MethodNotAllowed` with
  your handlers. See
  [fallback routes](extensions.md#custom-404-and-405-responses-for-a-prefix).

## Response projection

Use `api.Projection[Model, Output]` with an explicit `Map` function to select
response fields. Model and output types must differ. Separate request and
response types keep write-only data (such as passwords) out of output and
read-only data (such as generated IDs) out of accepted input. Build nested
response types for related objects; use pointers for JSON nulls. Apply
`api.UTC` to output timestamps for consistent UTC RFC3339Nano values.
For timestamp-heavy lists, declare output fields as `api.UTCTime` and set
them with `api.UTCTime(article.CreatedAt)`. This output type uses Go's
RFC3339 text encoder and preserves the JSON and OpenAPI format of a
`time.Time` field set with `api.UTC`, including subsecond precision.

```go
type ArticleOutput struct {
    ID int64 `json:"id"`
    Title string `json:"title"`
}
projection := api.Projection[Article, ArticleOutput]{Map: func(a Article) ArticleOutput {
    return ArticleOutput{ID: a.ID, Title: a.Title}
}}
if err := projection.One(w, r, http.StatusOK, article); err != nil {
    _ = api.WriteError(w, err)
}
```

`One` and `Many` write JSON with a strong ETag derived from the projected
representation, excluding the final newline. They honor `If-None-Match`
and `If-Match` through `response.CheckPreconditions`. Put the resource
under `api.Boundary` to normalize a failed precondition to the API error
envelope. Resource POST, PUT and PATCH responses also emit a tag by default.

For endpoints where clients rarely use validators, pass
`api.WriteOptions{OmitETag: true}` as the last argument to
`projection.OneWithOptions`, `projection.ManyWithOptions` or
`api.RegisterResourceWithOptions`. This skips hashing and emitting the
response tag for ordinary reads and successful resource writes. The resource
option covers both list pagination modes and removes the advertised ETag
from OpenAPI success responses. Reads with `If-Match` or `If-None-Match`
still compute the tag and follow normal conditional response rules. Resource
PUT, PATCH and DELETE still check `If-Match` against the stored object
before mutation. Separately installed `response.Conditional` middleware
can generate its own ETag when the API omits one.

## Resources and route registry

`api.RegisterResource` registers list, detail, create, PUT, PATCH and delete
routes under an explicit version prefix such as `/api/v1/`. A second version
can be registered beside it with `/api/v2/`. Each named route is also recorded
in `api.Registry.Routes()` with its method, path, typed request and response,
error statuses, permissions, security schemes, scopes, list parameters and throttle policy.
Build the `urls.Router` with `registry.Router()` and wrap it with
`api.Boundary` to normalize router errors. The router's named URLs can be
reversed with `urls.Reverse`.

Provide a PostgreSQL GORM handle, `views.Scope`, explicit
`Projection[Model,Output]` and `Apply` function. `Apply` receives the current
model on PUT/PATCH and a fresh model on POST. Its boolean argument is true for
PATCH, letting an input DTO with pointer fields distinguish omitted fields.
PATCH validates supplied fields while allowing omitted fields marked required
for create and PUT.
Writes use `database.Atomic`; conflicts and constraint failures map through
the JSON error envelope. POST returns 201 and a `Location` header, DELETE
returns 204. An `If-Match` header on a write compares with the current
projected representation under a row lock, returning 412 if stale. Use
`registry.Action` for custom collection or member actions and give their
request/response types and permission explicitly.

## Lists

`ListOptions` declares public filter names mapped to GORM model columns,
searchable columns, ordering names, page sizes and a cursor signing key.
Only declared columns may reach SQL. Values are bound as parameters. Unknown
or repeated parameters return 400. Page-number lists use `paginate` and
return `results`, `page` (the established `api.Page` shape) and `total`.
Ordering always adds the primary key as a tiebreak.

Request `?cursor=&size=20` for the first cursor page and pass `next_cursor`
for subsequent pages. The cursor is opaque and HMAC authenticated; configure a
dedicated random key of at least 32 bytes. Cursor mode orders by primary key
and does not accept `page` or `order`. It prevents repeats and skips from
inserts with later primary keys. It does not freeze a database snapshot across
requests; concurrent updates, deletes or custom primary keys may change the
visible sequence.

## Throttling and HTTP conventions

`api.NewThrottle` adapts `middleware/ratelimit` to per-user, per-token or per-client
keys. Implement `api.IdentityAccessor` using verified identity IDs from your
authentication layer; raw bearer token values must not be used as keys.
Client keys use `ratelimit.ByIP`, which reads the framework-normalized remote
address after trusted-proxy handling. Set a throttle on a resource, or wrap a
custom action with it. A rejected call returns JSON 429 plus `Retry-After`
and `RateLimit-*` headers; route metadata records the policy.

API routes negotiate JSON through `response.Accepts`: an unacceptable
`Accept` receives 406. Typed writes require `Content-Type: application/json`
and return 415 otherwise. Versioned URL prefixes are the default. For browser
clients, construct a `cors.Policy` with `middleware/cors` and pass
it to `api.PrefixCORS("/api/v1/", policy, handler)`. Include the methods and
headers your client needs in that policy; CORS applies only beneath the prefix.

## Authentication and authorization

Configure ordered `api.Authenticator` values with `Registry.SetAuthenticators`.
Each authenticator returns a verified `*api.Identity`, `(nil, nil)` when the
credential is not its kind, or an error for a presented but invalid credential.
The first valid identity wins. `Route.Public` must be true for open actions;
other actions require `Route.Permission` and an authenticator. Anonymous and
invalid credentials receive JSON 401 with `WWW-Authenticate: Bearer realm="api"`.
A verified identity missing permission or scope receives JSON 403.
`api.ContextIdentity` supplies verified user and token IDs to throttles.

Accounts supplies `Service.APIBearer()` for existing bearer sessions and
long-lived API tokens. The session path uses the same expiry, idle timeout,
revocation and active-user checks as accounts login. Token secrets have 256
random bits, are returned once, and are stored as SHA-256 hashes. An indexed
identifier selects one row before constant-time hash comparison. Tokens have a
name, scopes, optional expiry, revocation, and hourly-coalesced last-used time.
A token must have the user's grant **and** a matching scope for each action.
When `Route.Scopes` is empty and `Route.Permission` is set, the required scope
defaults to `[]string{Route.Permission}` (typically
`<app>_<model>.view`, `.add`, `.change`, or `.delete`). Use `Route.Scopes` to
require additional or different scope names. `Service.CreateAPIToken` requires a
non-empty `scopes` slice; passing `nil` or an empty slice returns
`"invalid API token specification"`. Browser sessions and ordinary bearer
sessions are not scope-limited.

On `403` responses, the HTTP body remains opaque
(`{"code":"forbidden","message":"Access denied"}`). At `slog.LevelDebug`,
`api` logs `"api authorization denied"` with `"reason"` set to
`"missing_permission"` or `"missing_scope"`, along with the required permission,
`required_scopes`, and `granted_scopes` to aid debugging. In tests,
`accountstest.TokenFor` grants permissions to a user and mints a matching scoped
Bearer token in one call.

For cookie clients, configure `Browser.APICookie()` after bearer authentication
and install `Sessions.LoadAndSave` outside the API router. Cookie requests use
`security.Sessions.CSRF` on unsafe methods, including Origin and Fetch Metadata
checks. Bearer requests skip cookie CSRF. Keep `api.Boundary` around the router
so CSRF errors use the JSON error envelope. Never use the browser's combined
`Browser.Middleware` around bearer API routes, because that middleware applies
CSRF to every unsafe request.

Protected resources require an object decision and a list query restriction:
`Resource.ObjectPolicy` checks retrieved, updated and deleted objects; use
`accounts.APIObjectPolicy` to adapt an accounts object policy. The
`ObjectScope` function filters list queries before counting or cursor paging.
The policy receives the route's permission. A denied object returns 404 across
retrieve, update and delete to avoid revealing its existence. A protected
custom member action must declare `Route.ObjectAuthorize`, which returns the
same 404 for denial. `Route.Authenticators`, `Permission`, `Scopes` and `Public`
are copied into `Registry.Routes()` for OpenAPI generation.

Create, list and revoke API tokens through `Service.CreateAPIToken`,
`ListAPITokens` and `RevokeAPIToken`. The `accounts:api-token` command supports
`create USER_ID NAME SCOPE[,SCOPE...] [EXPIRY_RFC3339]`, `list USER_ID` and
`revoke ACTOR_ID TOKEN_ID`; the actor must own the token or be a superuser. `Service.HTTPApp` exposes `GET`/`POST
/api-tokens` and `DELETE /api-tokens/{id}` beneath its prefix. Management
HTTP requests require an account bearer session. Creation returns the secret
once; list responses never contain it. `accounts:cleanup` removes expired
API tokens. Disabling an account (`SetActive(false)` or the admin action) and
a password reset revoke all of the user's tokens for good; re-enabling the
account does not revive them. Changing the password while signed in keeps
them. The standard account page links to an API token page with CSRF-protected
create and revoke forms; the secret appears on the creation response only.
