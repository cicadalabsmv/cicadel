package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Route describes one registered API operation. Types are reflect.Type values
// suitable for schema generators; a nil request type means no JSON body.
type Route struct {
	Name, Method, Path string
	Request, Response  reflect.Type
	// Documentation is part of the route contract used by OpenAPI.
	Summary, Description string
	Tags                 []string
	RequestExample       any
	ResponseExample      any
	Hidden               bool
	PathType, QueryType  reflect.Type
	// ParameterSchemas overrides inferred schemas for named query/path parameters.
	ParameterSchemas map[string]map[string]any
	Errors           []int
	Permission       string
	Public           bool
	Scopes           []string
	Authenticators   []Authenticator
	ObjectAuthorize  func(*http.Request) (bool, error)
	Parameters       []string
	Throttle         *ThrottleSpec
}

type registeredRoute struct {
	Route
	writeOptions WriteOptions
}

// Registry owns API routes and their single source of metadata. Register
// resources before calling Router; Routes returns an independent snapshot.
type Registry struct {
	routes         []urls.Route
	metadata       []registeredRoute
	authenticators []Authenticator
}

func NewRegistry() *Registry { return &Registry{} }
func (g *Registry) SetAuthenticators(auth ...Authenticator) error {
	for _, a := range auth {
		if a.Scheme == "" || a.Authenticate == nil {
			return fmt.Errorf("api: invalid authenticator")
		}
	}
	g.authenticators = append([]Authenticator(nil), auth...)
	return nil
}
func (g *Registry) Routes() []Route {
	out := make([]Route, len(g.metadata))
	for i := range out {
		out[i] = g.metadata[i].Route
		out[i].Errors = append([]int(nil), out[i].Errors...)
		out[i].Parameters = append([]string(nil), out[i].Parameters...)
		out[i].Scopes = append([]string(nil), out[i].Scopes...)
		out[i].Authenticators = append([]Authenticator(nil), out[i].Authenticators...)
		out[i].Tags = append([]string(nil), out[i].Tags...)
		if out[i].ParameterSchemas != nil {
			out[i].ParameterSchemas = make(map[string]map[string]any, len(out[i].ParameterSchemas))
			for name, schema := range g.metadata[i].ParameterSchemas {
				copySchema := make(map[string]any, len(schema))
				for k, v := range schema {
					copySchema[k] = v
				}
				out[i].ParameterSchemas[name] = copySchema
			}
		}
		if out[i].Throttle != nil {
			v := *out[i].Throttle
			out[i].Throttle = &v
		}
	}
	return out
}
func (g *Registry) Router() (*urls.Router, error) { return urls.New(g.routes...) }

// AppRoutes returns the registered HTTP routes for inclusion in a Cicadel app.
//
// Each returned route is marked urls.LoginNotRequired because pkg/api enforces
// its own fail-closed authentication and authorization (api.Route.Public
// defaults to false, answering JSON 401/403 with WWW-Authenticate) so global
// browser LoginRequiredMiddleware does not redirect API clients to an HTML
// sign-in page.
func (g *Registry) AppRoutes() []urls.Route {
	out := append([]urls.Route(nil), g.routes...)
	for i := range out {
		out[i].Handler = Boundary(out[i].Handler)
		out[i].LoginNotRequired = true
	}
	return out
}

// Include adds routes from another registry, preserving their handlers and metadata.
func (g *Registry) Include(other *Registry) error {
	if g == nil || other == nil {
		return fmt.Errorf("api: registry required")
	}
	for _, incoming := range other.metadata {
		for _, existing := range g.metadata {
			if incoming.Name == existing.Name || incoming.Method == existing.Method && incoming.Path == existing.Path {
				return fmt.Errorf("api: duplicate route %s", incoming.Name)
			}
		}
	}
	for i, route := range other.Routes() {
		g.metadata = append(g.metadata, registeredRoute{route, other.metadata[i].writeOptions})
	}
	g.routes = append(g.routes, other.routes...)
	return nil
}
func (g *Registry) add(meta Route, handler http.Handler, opts WriteOptions) error {
	if g == nil || meta.Name == "" || meta.Method == "" || !strings.HasPrefix(meta.Path, "/") || handler == nil {
		return fmt.Errorf("api: invalid route")
	}
	if meta.Public == (meta.Permission != "") {
		return fmt.Errorf("api: route must declare public or permission")
	}
	if !meta.Public && len(g.authenticators) == 0 && len(meta.Authenticators) == 0 {
		return fmt.Errorf("api: protected route requires authenticators")
	}
	for _, old := range g.metadata {
		if old.Name == meta.Name || old.Method == meta.Method && old.Path == meta.Path {
			return fmt.Errorf("api: duplicate route %s", meta.Name)
		}
	}
	if meta.Authenticators == nil {
		meta.Authenticators = append([]Authenticator(nil), g.authenticators...)
	}
	g.metadata = append(g.metadata, registeredRoute{meta, opts})
	g.routes = append(g.routes, urls.Route{Method: meta.Method, Path: meta.Path, Name: meta.Name, Handler: authorized(handler, meta, g.authenticators), LoginNotRequired: true})
	return nil
}

// Action registers a custom collection or member operation with explicit
// request/response metadata. Path must be beneath a versioned API prefix.
func (g *Registry) Action(meta Route, handler http.Handler) error {
	if !meta.Public && strings.Contains(meta.Path, "{id}") && meta.ObjectAuthorize == nil {
		return fmt.Errorf("api: protected member action requires object authorization")
	}
	return g.add(meta, negotiate(handler), WriteOptions{})
}

// Resource uses one GORM model, distinct input/output DTOs, a views.Scope,
// and explicit input application. Apply receives the loaded model for PUT/PATCH;
// callers decide field replacement and partial-update semantics there.
//
// Persistence omits GORM associations (Omit(clause.Associations)) on both
// Create and Save to match forms/model and avoid unintended empty-struct
// association upserts.
type Resource[M, I, O any] struct {
	DB         *gorm.DB
	Scope      views.Scope
	Projection Projection[M, O]
	Apply      func(*M, I, bool) error
	// Seed optionally initializes server-owned defaults on a new model before
	// Apply runs on POST creates. Returning *RequestError sends that error
	// response; other errors are hidden as 500 internal_error.
	Seed func(*http.Request, *M) error
	// BeforeSave optionally validates or mutates the model inside
	// database.Atomic immediately before Create (isCreate == true) or Save
	// (isCreate == false). Returning an error rolls back the transaction.
	BeforeSave   func(context.Context, *gorm.DB, *http.Request, *M, bool) error
	Prefix, Name string
	List         ListOptions
	Throttle     *Throttle
	Permission   string
	Public       bool
	Permissions  map[string]string
	Scopes       map[string][]string
	ObjectPolicy func(*http.Request, *M, string) (bool, error)
	ObjectScope  func(*http.Request, *gorm.DB) *gorm.DB
}

func RegisterResource[M, I, O any](g *Registry, c Resource[M, I, O]) error {
	return RegisterResourceWithOptions(g, c, WriteOptions{})
}

// RegisterResourceWithOptions applies opts to all projected resource responses,
// including both pagination modes and successful POST, PUT and PATCH responses.
func RegisterResourceWithOptions[M, I, O any](g *Registry, c Resource[M, I, O], opts WriteOptions) error {
	if g == nil || c.DB != nil && (c.DB.Dialector == nil || (c.DB.Dialector.Name() != "postgres" && c.DB.Dialector.Name() != "sqlite")) || c.Scope == nil || c.Apply == nil || c.Projection.Map == nil || reflect.TypeFor[M]() == reflect.TypeFor[O]() {
		return fmt.Errorf("api: resource requires PostgreSQL or SQLite, scope, apply and distinct projection")
	}
	if c.Public == (c.Permission != "" || len(c.Permissions) > 0) {
		return fmt.Errorf("api: resource must declare public or permissions")
	}
	if !c.Public && (c.ObjectPolicy == nil || c.ObjectScope == nil) {
		return fmt.Errorf("api: protected resource requires object policy and list scope")
	}
	if !strings.HasPrefix(c.Prefix, "/api/v") || !strings.HasSuffix(c.Prefix, "/") || c.Name == "" || strings.Contains(c.Name, "/") {
		return fmt.Errorf("api: use a versioned /api/vN/ prefix and resource name")
	}
	var modelSchema *schema.Schema
	if c.DB == nil {
		var err error
		modelSchema, err = schema.Parse(new(M), &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			return err
		}
	} else {
		s := &gorm.Statement{DB: c.DB}
		if err := s.Parse(new(M)); err != nil {
			return err
		}
		modelSchema = s.Schema
	}
	if len(modelSchema.PrimaryFields) != 1 {
		return fmt.Errorf("api: resource needs one primary key")
	}
	pk := modelSchema.PrimaryFields[0]
	if pk.DBName == "" {
		return fmt.Errorf("api: primary key needs a column")
	}
	if err := c.List.validate(modelSchema); err != nil {
		return err
	}
	compiled := compileResource(c, modelSchema, pk)
	compiled.writeOptions = opts
	base := c.Prefix + c.Name + "/"
	member := base + "{id}/"
	common := []int{400, 404, 406, 409, 412, 415, 422, 429, 500, 503}
	register := func(method, path, suffix string, req, resp reflect.Type, h http.Handler) error {
		permission := c.Permission
		if v := c.Permissions[suffix]; v != "" {
			permission = v
		}
		if !c.Public && permission == "" {
			return fmt.Errorf("api: missing %s permission", suffix)
		}
		meta := Route{Name: strings.Trim(c.Prefix, "/") + ":" + c.Name + ":" + suffix, Method: method, Path: path, Request: req, Response: resp, Errors: common, Permission: permission, Public: c.Public, Scopes: append([]string(nil), c.Scopes[suffix]...), Tags: []string{c.Name}}
		if suffix == "list" {
			meta.Parameters = c.List.parameterNames()
			meta.ParameterSchemas = c.List.parameterSchemas()
		} else if strings.Contains(path, "{id}") {
			kind := "string"
			switch pk.FieldType.Kind() {
			case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
				kind = "integer"
			}
			meta.ParameterSchemas = map[string]map[string]any{"id": {"type": kind}}
			if kind == "integer" {
				meta.ParameterSchemas["id"]["minimum"] = 1
			}
		}
		if c.DB == nil {
			h = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = WriteError(w, &RequestError{
					Status:  http.StatusServiceUnavailable,
					Code:    "service_unavailable",
					Message: "Database unavailable",
				})
			})
		}
		if c.Throttle != nil {
			spec := c.Throttle.Spec
			meta.Throttle = &spec
			h = c.Throttle.Wrap(h)
		}
		return g.add(meta, negotiate(h), opts)
	}
	list := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := listResource(w, r, compiled); err != nil {
			_ = WriteError(w, err)
		}
	})
	if err := register("GET", base, "list", nil, reflect.TypeFor[listEnvelope[O]](), list); err != nil {
		return err
	}
	get := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		obj, err := loadResource(r, c, pk, false, nil)
		if err != nil {
			_ = WriteError(w, err)
			return
		}
		if err = c.Projection.OneWithOptions(w, r, 200, obj, opts); err != nil {
			_ = WriteError(w, err)
		}
	})
	if err := register("GET", member, "detail", nil, reflect.TypeFor[O](), get); err != nil {
		return err
	}
	create := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input, err := DecodeRequest[I](r, MaxBodyBytes)
		if err != nil {
			_ = WriteError(w, err)
			return
		}
		var obj M
		if c.Seed != nil {
			err = c.Seed(r, &obj)
		}
		if err == nil {
			err = c.Apply(&obj, input, false)
		}
		if err == nil {
			err = database.Atomic(r.Context(), c.DB, func(tx *gorm.DB) error {
				if c.BeforeSave != nil {
					if e := c.BeforeSave(r.Context(), tx, r, &obj, true); e != nil {
						return e
					}
				}
				return tx.Omit(clause.Associations).Create(&obj).Error
			})
		}
		if err != nil {
			_ = WriteError(w, dbRequestError(err))
			return
		}
		v, _ := pk.ValueOf(r.Context(), reflect.ValueOf(&obj))
		w.Header().Set("Location", base+formatPKValue(v)+"/")
		if err = c.Projection.writeOne(w, r, 201, obj, opts, false); err != nil {
			_ = WriteError(w, err)
		}
	})
	if err := register("POST", base, "create", reflect.TypeFor[I](), reflect.TypeFor[O](), create); err != nil {
		return err
	}
	for _, method := range []string{"PUT", "PATCH"} {
		partial := method == "PATCH"
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input I
			var err error
			if partial {
				input, err = decodePatchRequest[I](r)
			} else {
				input, err = DecodeRequest[I](r, MaxBodyBytes)
			}
			if err != nil {
				_ = WriteError(w, err)
				return
			}
			var obj M
			err = database.Atomic(r.Context(), c.DB, func(tx *gorm.DB) error {
				var e error
				obj, e = loadResource(r, c, pk, true, tx)
				if e != nil {
					return e
				}
				if e = checkMatch(r, c.Projection, obj); e != nil {
					return e
				}
				rv := reflect.ValueOf(&obj)
				originalID, _ := pk.ValueOf(r.Context(), rv)
				if e = c.Apply(&obj, input, partial); e != nil {
					return e
				}
				if c.BeforeSave != nil {
					if e = c.BeforeSave(r.Context(), tx, r, &obj, false); e != nil {
						return e
					}
				}
				changedID, _ := pk.ValueOf(r.Context(), rv)
				if originalID != changedID {
					return fmt.Errorf("api: Apply or BeforeSave changed primary key")
				}
				return tx.Omit(clause.Associations).Save(&obj).Error
			})
			if err != nil {
				_ = WriteError(w, dbRequestError(err))
				return
			}
			if err = c.Projection.writeOne(w, r, 200, obj, opts, false); err != nil {
				_ = WriteError(w, err)
			}
		})
		if err := register(method, member, strings.ToLower(method), reflect.TypeFor[I](), reflect.TypeFor[O](), handler); err != nil {
			return err
		}
	}
	del := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := database.Atomic(r.Context(), c.DB, func(tx *gorm.DB) error {
			obj, e := loadResource(r, c, pk, true, tx)
			if e != nil {
				return e
			}
			if e = checkMatch(r, c.Projection, obj); e != nil {
				return e
			}
			return tx.Delete(&obj).Error
		})
		if err != nil {
			_ = WriteError(w, dbRequestError(err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return register("DELETE", member, "delete", nil, nil, del)
}

func loadResource[M, I, O any](r *http.Request, c Resource[M, I, O], pk *schema.Field, lock bool, tx *gorm.DB) (M, error) {
	var obj M
	raw := r.PathValue("id")
	if raw == "" {
		return obj, &RequestError{Status: 404, Code: "not_found", Message: "Not found"}
	}
	var id any = raw
	switch pk.FieldType.Kind() {
	case reflect.Int, reflect.Int64, reflect.Int32:
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || n < 1 {
			return obj, &RequestError{Status: 404, Code: "not_found", Message: "Not found"}
		}
		id = n
	case reflect.Uint, reflect.Uint64, reflect.Uint32:
		n, e := strconv.ParseUint(raw, 10, 64)
		if e != nil || n < 1 {
			return obj, &RequestError{Status: 404, Code: "not_found", Message: "Not found"}
		}
		id = n
	case reflect.String:
	default:
		return obj, fmt.Errorf("api: unsupported key type")
	}
	db := tx
	if db == nil {
		db = c.DB
	}
	q := c.Scope(r, gormquery.New(r.Context(), db).Model(&obj))
	if q == nil {
		return obj, fmt.Errorf("api: nil scope")
	}
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := q.Where(clause.Eq{Column: clause.Column{Name: pk.DBName, Table: clause.CurrentTable}, Value: id}).First(&obj).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return obj, &RequestError{Status: 404, Code: "not_found", Message: "Not found"}
	}
	if err != nil {
		return obj, err
	}
	if c.ObjectPolicy != nil {
		var key string
		switch r.Method {
		case "PUT":
			key = "put"
		case "PATCH":
			key = "patch"
		case "DELETE":
			key = "delete"
		default:
			key = "detail"
		}
		permission := c.Permission
		if v := c.Permissions[key]; v != "" {
			permission = v
		}
		ok, e := c.ObjectPolicy(r, &obj, permission)
		if e != nil {
			return obj, e
		}
		if !ok {
			return obj, &RequestError{Status: 404, Code: "not_found", Message: "Not found"}
		}
	}
	return obj, nil
}
func checkMatch[M, O any](r *http.Request, p Projection[M, O], obj M) error {
	tag := r.Header.Get("If-Match")
	if tag == "" {
		return nil
	}
	out, e := p.project(obj)
	if e != nil {
		return e
	}
	buf, e := encodeRepresentation(out)
	if e != nil {
		return e
	}
	defer releasePreparedBuf(buf)
	if !response.MatchETag(tag, representationETag(buf), true) {
		return &RequestError{Status: 412, Code: "precondition_failed", Message: "If-Match precondition failed"}
	}
	return nil
}
func dbRequestError(err error) error {
	if err == nil {
		return nil
	}
	var re *RequestError
	if errors.As(err, &re) {
		return err
	}
	if c, ok := database.Classify(err); ok {
		switch {
		case errors.Is(c, database.ErrUniqueViolation), errors.Is(c, database.ErrExclusionViolation), errors.Is(c, database.ErrForeignKeyViolation):
			return &RequestError{Status: 409, Code: "conflict", Message: "Database constraint conflict"}
		case errors.Is(c, database.ErrNotNullViolation), errors.Is(c, database.ErrCheckViolation):
			return &RequestError{Status: 422, Code: "validation_error", Message: "Database constraint rejected input"}
		}
	}
	return err
}
func negotiate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "Accept")
		if !response.Accepts(r, "application/json") {
			_ = Fail(w, 406, "not_acceptable", "Accept must allow application/json", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}
