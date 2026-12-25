// Package views provides reusable generic CRUD HTTP handlers that compose
// Cicadel's explicit contracts: GORM scoping, object-level authorization,
// pagination, model forms with optimistic locking, PostgreSQL transactions,
// flash messages, and safe local redirects.
package views

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Scope restricts a GORM query to rows the current request is permitted to
// access (for example, by tenant or owner). Returning nil is treated as an
// internal server error.
type Scope func(*http.Request, *gorm.DB) *gorm.DB

// FormState carries the state needed to render a create or update form on GET,
// validation failure (422), or optimistic-locking conflict (409).
type FormState[T any] struct {
	Object   *T
	Values   url.Values
	Errors   model.Errors
	Conflict bool
	Version  string
	fields   []form.FieldProps
}

// Fields returns ready-to-render ui/form.FieldProps populated from the form's
// field descriptors, current Values, and Errors.
func (s FormState[T]) Fields() []form.FieldProps {
	if len(s.fields) == 0 {
		return nil
	}
	out := make([]form.FieldProps, len(s.fields))
	for i, f := range s.fields {
		if len(f.Values) > 0 {
			f.Values = append([]string(nil), f.Values...)
		}
		if len(f.Choices) > 0 {
			f.Choices = append([]forms.Choice(nil), f.Choices...)
		}
		out[i] = f
	}
	return out
}

var errDenied = errors.New("views: authorization denied")

// ListConfig configures a paginated list view handler.
type ListConfig[T any] struct {
	DB         *gorm.DB
	Scope      Scope
	Authorize  func(*http.Request) bool
	OrderBy    string
	Pagination paginate.Options
	Render     func(http.ResponseWriter, *http.Request, paginate.Page[T]) error
}

// List returns an HTTP handler that serves paginated GET/HEAD list requests.
// Malformed pagination parameters answer 400, out-of-range pages answer 404,
// unauthorized requests answer 403, and non-GET/HEAD requests answer 405.
func List[T any](cfg ListConfig[T]) (http.HandlerFunc, error) {
	s, pk, err := parseModel[T](cfg.DB)
	if err != nil {
		return nil, err
	}
	if cfg.Scope == nil || cfg.Authorize == nil || cfg.Render == nil {
		return nil, fmt.Errorf("views.List: DB, Scope, Authorize and Render are required")
	}
	probe, _ := http.NewRequest(http.MethodGet, "/", nil)
	if _, err := paginate.Parse(probe, cfg.Pagination); err != nil {
		return nil, fmt.Errorf("views.List: %w", err)
	}
	_ = s
	defaultOrder := clause.OrderByColumn{
		Column: clause.Column{Table: clause.CurrentTable, Name: pk.DBName},
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		if !cfg.Authorize(r) {
			response.Error(w, http.StatusForbidden)
			return
		}
		pageReq, err := paginate.Parse(r, cfg.Pagination)
		if err != nil {
			if errors.Is(err, paginate.ErrInvalidPage) {
				response.Error(w, http.StatusBadRequest)
				return
			}
			response.Error(w, http.StatusInternalServerError)
			return
		}
		q := cfg.Scope(r, gormquery.New(r.Context(), cfg.DB).Model(new(T)))
		if q == nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		if cfg.OrderBy != "" {
			q = q.Order(cfg.OrderBy)
		} else if q.Statement == nil || q.Statement.Clauses["ORDER BY"].Name == "" {
			q = q.Clauses(clause.OrderBy{Columns: []clause.OrderByColumn{defaultOrder}})
		}
		page, err := paginate.Query[T](r.Context(), q, pageReq)
		if err != nil {
			switch {
			case errors.Is(err, paginate.ErrInvalidPage):
				response.Error(w, http.StatusBadRequest)
			case errors.Is(err, paginate.ErrPageNotFound):
				response.Error(w, http.StatusNotFound)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}
		renderSafe(w, func(rw http.ResponseWriter) error {
			return cfg.Render(rw, r, page)
		})
	}, nil
}

// DetailConfig configures a single-object detail view handler.
type DetailConfig[T any] struct {
	DB        *gorm.DB
	Scope     Scope
	Authorize func(*http.Request, *T) bool
	Param     string
	Render    func(http.ResponseWriter, *http.Request, *T) error
}

// Detail returns an HTTP handler that loads one scoped record by path parameter
// (default "id"), checks object-level Authorize, and renders it on GET/HEAD.
func Detail[T any](cfg DetailConfig[T]) (http.HandlerFunc, error) {
	_, pk, err := parseModel[T](cfg.DB)
	if err != nil {
		return nil, err
	}
	if cfg.Scope == nil || cfg.Authorize == nil || cfg.Render == nil {
		return nil, fmt.Errorf("views.Detail: DB, Scope, Authorize and Render are required")
	}
	param := cfg.Param
	if param == "" {
		param = "id"
	}
	parsePK := compilePrimaryKeyParser(pk)

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		id, ok := parsePK(r.PathValue(param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}
		q := cfg.Scope(r, gormquery.New(r.Context(), cfg.DB).Model(new(T)))
		if q == nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		var obj T
		if err := q.Where(pkEq(pk, id)).First(&obj).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(w, http.StatusNotFound)
			} else {
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}
		if !cfg.Authorize(r, &obj) {
			response.Error(w, http.StatusForbidden)
			return
		}
		renderSafe(w, func(rw http.ResponseWriter) error {
			return cfg.Render(rw, r, &obj)
		})
	}, nil
}

// CreateConfig configures a model-creating view handler.
type CreateConfig[T any] struct {
	DB           *gorm.DB
	Form         model.Config[T]
	Authorize    func(*http.Request, *T) bool
	Seed         func(*http.Request) T
	SuccessURL   func(*http.Request, *T) string
	FlashSuccess string
	Render       func(http.ResponseWriter, *http.Request, int, FormState[T]) error
}

// Create returns an HTTP handler that renders a creation form on GET/HEAD and
// binds, validates, authorizes, and persists a new model on POST via forms/model.
// Authorize is checked both before rendering/binding (on the seed) and inside
// BeforeSave (on the final proposed model before insert).
func Create[T any](cfg CreateConfig[T]) (http.HandlerFunc, error) {
	s, _, err := parseModel[T](cfg.DB)
	if err != nil {
		return nil, err
	}
	if cfg.Authorize == nil || cfg.SuccessURL == nil || cfg.Render == nil {
		return nil, fmt.Errorf("views.Create: DB, Authorize, SuccessURL and Render are required")
	}
	if err := validateFlashText(cfg.FlashSuccess); err != nil {
		return nil, fmt.Errorf("views.Create: %w", err)
	}
	baseForm, err := model.New[T](cfg.DB, cfg.Form)
	if err != nil {
		return nil, fmt.Errorf("views.Create: %w", err)
	}
	baseFields := append([]model.Field(nil), cfg.Form.Fields...)
	formFields := fieldsFromModelConfig(s, baseFields)

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")

		var seed T
		if cfg.Seed != nil {
			seed = cfg.Seed(r)
		}
		if !cfg.Authorize(r, &seed) {
			response.Error(w, http.StatusForbidden)
			return
		}

		if r.Method != http.MethodPost {
			vals := objectValues(r.Context(), s, baseFields, &seed, true)
			state := FormState[T]{
				Object:  &seed,
				Values:  vals,
				Version: baseForm.Version(r.Context(), &seed),
				fields:  BuildFieldProps(formFields, vals, nil),
			}
			renderSafe(w, func(rw http.ResponseWriter) error {
				return cfg.Render(rw, r, http.StatusOK, state)
			})
			return
		}

		parsed, err := forms.Parse(r)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		created, err := baseForm.Bind(parsed.Values).CreateWithOptions(r.Context(), seed, model.SaveOptions[T]{
			BeforeSave: func(_ context.Context, _ *gorm.DB, proposed *T) error {
				if !cfg.Authorize(r, proposed) {
					return errDenied
				}
				return nil
			},
		})
		if err != nil {
			if errors.Is(err, errDenied) {
				response.Error(w, http.StatusForbidden)
				return
			}
			var validation model.Errors
			if errors.As(err, &validation) {
				vals := cloneValues(parsed.Values)
				state := FormState[T]{
					Object:  &seed,
					Values:  vals,
					Errors:  validation,
					Version: parsed.Values.Get("_version"),
					fields:  BuildFieldProps(formFields, vals, validation),
				}
				renderSafe(w, func(rw http.ResponseWriter) error {
					return cfg.Render(rw, r, http.StatusUnprocessableEntity, state)
				})
				return
			}
			response.Error(w, http.StatusInternalServerError)
			return
		}

		target := cfg.SuccessURL(r, created)
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(r.Context(), cfg.FlashSuccess)
		if err := response.Redirect(w, r, target); err != nil {
			response.Error(w, http.StatusInternalServerError)
		}
	}, nil
}

// UpdateConfig configures a model-updating view handler.
type UpdateConfig[T any] struct {
	DB           *gorm.DB
	Scope        Scope
	Form         model.Config[T]
	Authorize    func(*http.Request, *T) bool
	Param        string
	SuccessURL   func(*http.Request, *T) string
	FlashSuccess string
	Render       func(http.ResponseWriter, *http.Request, int, FormState[T]) error
}

// Update returns an HTTP handler that loads a scoped model by path parameter
// (default "id"), checks Authorize on the loaded record, renders the edit form
// on GET/HEAD, and on POST locks the row FOR UPDATE inside database.Atomic,
// re-checks Authorize on the locked row and again on the proposed row inside
// BeforeSave, enforces optimistic locking (409 Conflict) when VersionField is
// set, flashes, and redirects with 303 See Other.
func Update[T any](cfg UpdateConfig[T]) (http.HandlerFunc, error) {
	s, pk, err := parseModel[T](cfg.DB)
	if err != nil {
		return nil, err
	}
	if cfg.Scope == nil || cfg.Authorize == nil || cfg.SuccessURL == nil || cfg.Render == nil {
		return nil, fmt.Errorf("views.Update: DB, Scope, Authorize, SuccessURL and Render are required")
	}
	if err := validateFlashText(cfg.FlashSuccess); err != nil {
		return nil, fmt.Errorf("views.Update: %w", err)
	}
	baseForm, err := model.New[T](cfg.DB, cfg.Form)
	if err != nil {
		return nil, fmt.Errorf("views.Update: %w", err)
	}
	param := cfg.Param
	if param == "" {
		param = "id"
	}
	baseFields := append([]model.Field(nil), cfg.Form.Fields...)
	formFields := fieldsFromModelConfig(s, baseFields)
	parsePK := compilePrimaryKeyParser(pk)

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")

		id, ok := parsePK(r.PathValue(param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}

		if r.Method != http.MethodPost {
			q := cfg.Scope(r, gormquery.New(r.Context(), cfg.DB).Model(new(T)))
			if q == nil {
				response.Error(w, http.StatusInternalServerError)
				return
			}
			var obj T
			if err := q.Where(pkEq(pk, id)).First(&obj).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					response.Error(w, http.StatusNotFound)
				} else {
					response.Error(w, http.StatusInternalServerError)
				}
				return
			}
			if !cfg.Authorize(r, &obj) {
				response.Error(w, http.StatusForbidden)
				return
			}
			vals := objectValues(r.Context(), s, baseFields, &obj, false)
			state := FormState[T]{
				Object:  &obj,
				Values:  vals,
				Version: baseForm.Version(r.Context(), &obj),
				fields:  BuildFieldProps(formFields, vals, nil),
			}
			renderSafe(w, func(rw http.ResponseWriter) error {
				return cfg.Render(rw, r, http.StatusOK, state)
			})
			return
		}

		parsed, err := forms.Parse(r)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		var obj T
		var updated *T
		saveErr := database.Atomic(r.Context(), cfg.DB, func(tx *gorm.DB) error {
			var locked T
			tq := cfg.Scope(r, tx.Model(new(T)))
			if tq == nil {
				return fmt.Errorf("views.Update: scope returned nil")
			}
			if err := tq.Clauses(clause.Locking{Strength: "UPDATE"}).Where(pkEq(pk, id)).First(&locked).Error; err != nil {
				return err
			}
			obj = locked
			if !cfg.Authorize(r, &locked) {
				return errDenied
			}

			saved, err := baseForm.Bind(parsed.Values).UpdateWithOptions(r.Context(), id, nil, model.SaveOptions[T]{
				Tx:     tx,
				Locked: &locked,
				BeforeSave: func(_ context.Context, _ *gorm.DB, proposed *T) error {
					if !cfg.Authorize(r, proposed) {
						return errDenied
					}
					return nil
				},
			})
			if err != nil {
				return err
			}
			updated = saved
			return nil
		})

		if saveErr != nil {
			if errors.Is(saveErr, errDenied) {
				response.Error(w, http.StatusForbidden)
				return
			}
			if errors.Is(saveErr, gorm.ErrRecordNotFound) {
				response.Error(w, http.StatusNotFound)
				return
			}
			if errors.Is(saveErr, model.ErrConflict) {
				vals := cloneValues(parsed.Values)
				state := FormState[T]{
					Object:   &obj,
					Values:   vals,
					Conflict: true,
					Version:  parsed.Values.Get("_version"),
					fields:   BuildFieldProps(formFields, vals, nil),
				}
				renderSafe(w, func(rw http.ResponseWriter) error {
					return cfg.Render(rw, r, http.StatusConflict, state)
				})
				return
			}
			var validation model.Errors
			if errors.As(saveErr, &validation) {
				vals := cloneValues(parsed.Values)
				state := FormState[T]{
					Object:  &obj,
					Values:  vals,
					Errors:  validation,
					Version: parsed.Values.Get("_version"),
					fields:  BuildFieldProps(formFields, vals, validation),
				}
				renderSafe(w, func(rw http.ResponseWriter) error {
					return cfg.Render(rw, r, http.StatusUnprocessableEntity, state)
				})
				return
			}
			response.Error(w, http.StatusInternalServerError)
			return
		}

		target := cfg.SuccessURL(r, updated)
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(r.Context(), cfg.FlashSuccess)
		if err := response.Redirect(w, r, target); err != nil {
			response.Error(w, http.StatusInternalServerError)
		}
	}, nil
}

// DeleteConfig configures a POST-only model deletion handler.
type DeleteConfig[T any] struct {
	DB           *gorm.DB
	Scope        Scope
	Authorize    func(*http.Request, *T) bool
	Param        string
	VersionField string
	BeforeDelete func(context.Context, *gorm.DB, *T) error
	SuccessURL   func(*http.Request, *T) string
	FlashSuccess string
}

// Delete returns a POST-only HTTP handler (405 for other methods) that locks
// the scoped record FOR UPDATE inside database.Atomic, checks Authorize,
// verifies VersionField if configured (409 on conflict, 422 on missing/invalid
// revision), runs optional BeforeDelete, deletes the row, flashes, and
// redirects with 303 See Other.
func Delete[T any](cfg DeleteConfig[T]) (http.HandlerFunc, error) {
	s, pk, err := parseModel[T](cfg.DB)
	if err != nil {
		return nil, err
	}
	if cfg.Scope == nil || cfg.Authorize == nil || cfg.SuccessURL == nil {
		return nil, fmt.Errorf("views.Delete: DB, Scope, Authorize and SuccessURL are required")
	}
	if err := validateFlashText(cfg.FlashSuccess); err != nil {
		return nil, fmt.Errorf("views.Delete: %w", err)
	}
	var versionField *schema.Field
	if cfg.VersionField != "" {
		vf := s.FieldsByName[cfg.VersionField]
		if vf == nil || !isVersionFieldType(vf.FieldType) || vf.PrimaryKey || vf.DBName == "" || vf.AutoCreateTime != 0 || vf.AutoUpdateTime != 0 || !vf.Creatable || !vf.Updatable {
			return nil, fmt.Errorf("views.Delete: version field %q must be an editable int or int64 column", cfg.VersionField)
		}
		versionField = vf
	}
	param := cfg.Param
	if param == "" {
		param = "id"
	}
	parsePK := compilePrimaryKeyParser(pk)

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")

		id, ok := parsePK(r.PathValue(param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}
		parsed, err := forms.Parse(r)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		var deleted T
		delErr := database.Atomic(r.Context(), cfg.DB, func(tx *gorm.DB) error {
			var locked T
			tq := cfg.Scope(r, tx.Model(new(T)))
			if tq == nil {
				return fmt.Errorf("views.Delete: scope returned nil")
			}
			if err := tq.Clauses(clause.Locking{Strength: "UPDATE"}).Where(pkEq(pk, id)).First(&locked).Error; err != nil {
				return err
			}
			if !cfg.Authorize(r, &locked) {
				return errDenied
			}
			if versionField != nil {
				if err := checkVersionField(r.Context(), versionField, &locked, parsed.Values); err != nil {
					return err
				}
			}
			if cfg.BeforeDelete != nil {
				if err := cfg.BeforeDelete(r.Context(), tx, &locked); err != nil {
					return err
				}
			}
			res := tx.Where(pkEq(pk, id)).Delete(new(T))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return gorm.ErrRecordNotFound
			}
			deleted = locked
			return nil
		})

		if delErr != nil {
			var validation model.Errors
			switch {
			case errors.Is(delErr, errDenied):
				response.Error(w, http.StatusForbidden)
			case errors.Is(delErr, gorm.ErrRecordNotFound):
				response.Error(w, http.StatusNotFound)
			case errors.Is(delErr, model.ErrConflict):
				response.Error(w, http.StatusConflict)
			case errors.As(delErr, &validation):
				response.Error(w, http.StatusUnprocessableEntity)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		target := cfg.SuccessURL(r, &deleted)
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(r.Context(), cfg.FlashSuccess)
		if err := response.Redirect(w, r, target); err != nil {
			response.Error(w, http.StatusInternalServerError)
		}
	}, nil
}

func parseModel[T any](db *gorm.DB) (*schema.Schema, *schema.Field, error) {
	if db == nil || db.Config == nil || db.Dialector == nil || (db.Dialector.Name() != "postgres" && db.Dialector.Name() != "sqlite") {
		return nil, nil, fmt.Errorf("views: PostgreSQL or SQLite database is required")
	}
	if reflect.TypeFor[T]().Kind() != reflect.Struct {
		return nil, nil, fmt.Errorf("views: model type must be a struct")
	}
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(new(T)); err != nil {
		return nil, nil, err
	}
	if len(stmt.Schema.PrimaryFields) != 1 {
		return nil, nil, fmt.Errorf("views: model requires exactly one primary key")
	}
	pk := stmt.Schema.PrimaryFields[0]
	switch pk.FieldType.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.String:
	default:
		return nil, nil, fmt.Errorf("views: unsupported primary key type %s", pk.FieldType)
	}
	return stmt.Schema, pk, nil
}

func compilePrimaryKeyParser(pk *schema.Field) func(string) (any, bool) {
	ft := pk.FieldType
	switch ft {
	case reflect.TypeFor[int64]():
		return func(raw string) (any, bool) {
			if raw == "" {
				return nil, false
			}
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
				return nil, false
			}
			return n, true
		}
	case reflect.TypeFor[uint64]():
		return func(raw string) (any, bool) {
			if raw == "" {
				return nil, false
			}
			n, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
				return nil, false
			}
			return n, true
		}
	case reflect.TypeFor[int]():
		return func(raw string) (any, bool) {
			if raw == "" {
				return nil, false
			}
			n, err := strconv.ParseInt(raw, 10, strconv.IntSize)
			if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
				return nil, false
			}
			return int(n), true
		}
	case reflect.TypeFor[string]():
		return func(raw string) (any, bool) {
			if raw == "" || !utf8.ValidString(raw) || strings.ContainsRune(raw, '\x00') {
				return nil, false
			}
			return raw, true
		}
	default:
		return func(raw string) (any, bool) {
			return parsePrimaryKey(raw, pk)
		}
	}
}

func parsePrimaryKey(raw string, pk *schema.Field) (any, bool) {
	if raw == "" {
		return nil, false
	}
	switch pk.FieldType.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, pk.FieldType.Bits())
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
			return nil, false
		}
		return reflect.ValueOf(n).Convert(pk.FieldType).Interface(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, pk.FieldType.Bits())
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
			return nil, false
		}
		return reflect.ValueOf(n).Convert(pk.FieldType).Interface(), true
	case reflect.String:
		if !utf8.ValidString(raw) || strings.ContainsRune(raw, '\x00') {
			return nil, false
		}
		return reflect.ValueOf(raw).Convert(pk.FieldType).Interface(), true
	default:
		return nil, false
	}
}

func pkEq(pk *schema.Field, id any) clause.Eq {
	return clause.Eq{
		Column: clause.Column{Table: clause.CurrentTable, Name: pk.DBName},
		Value:  id,
	}
}

func isVersionFieldType(t reflect.Type) bool {
	return t == reflect.TypeFor[int64]() || t == reflect.TypeFor[int]()
}

func versionFieldValue(ctx context.Context, vf *schema.Field, item any) (int64, bool) {
	v, _ := vf.ValueOf(ctx, reflect.ValueOf(item))
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}

func checkVersionField(ctx context.Context, vf *schema.Field, item any, values url.Values) error {
	raw := values["_version"]
	if len(raw) != 1 {
		return model.Errors{"_version": "A revision is required. Reload this form."}
	}
	n, err := strconv.ParseInt(raw[0], 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw[0] {
		return model.Errors{"_version": "Invalid revision. Reload this form."}
	}
	current, ok := versionFieldValue(ctx, vf, item)
	if !ok || strconv.FormatInt(current, 10) != raw[0] {
		return model.ErrConflict
	}
	return nil
}

func validateFlashText(text string) error {
	if text == "" {
		return nil
	}
	if len(text) > flash.MaxBytes || !utf8.ValidString(text) {
		return fmt.Errorf("FlashSuccess must be valid UTF-8 of at most %d bytes", flash.MaxBytes)
	}
	return nil
}

func flashSuccess(ctx context.Context, text string) {
	if text == "" {
		return
	}
	if m := flash.From(ctx); m != nil {
		_ = m.Success(ctx, text)
	}
}

func cloneValues(v url.Values) url.Values {
	c := url.Values{}
	for k, vals := range v {
		c[k] = append([]string(nil), vals...)
	}
	return c
}

func objectValues[T any](ctx context.Context, s *schema.Schema, fields []model.Field, obj *T, skipZero bool) url.Values {
	out := url.Values{}
	rv := reflect.ValueOf(obj)
	for _, spec := range fields {
		sf := s.FieldsByName[spec.Name]
		if sf == nil {
			continue
		}
		input := spec.Input
		if input == "" {
			input = sf.DBName
		}
		val, zero := sf.ValueOf(ctx, rv)
		if skipZero && zero {
			continue
		}
		out.Set(input, formatValue(val))
	}
	return out
}

func formatValue(val any) string {
	if val == nil {
		return ""
	}
	rv := reflect.ValueOf(val)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return ""
		}
		rv = rv.Elem()
		val = rv.Interface()
	}
	if t, ok := val.(time.Time); ok {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	switch rv.Kind() {
	case reflect.String:
		return rv.String()
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10)
	case reflect.Float32:
		return strconv.FormatFloat(rv.Float(), 'g', -1, 32)
	case reflect.Float64:
		return strconv.FormatFloat(rv.Float(), 'g', -1, 64)
	}
	if stringer, ok := val.(fmt.Stringer); ok {
		return stringer.String()
	}
	return fmt.Sprint(val)
}

type writtenWriter struct {
	http.ResponseWriter
	written bool
}

func (w *writtenWriter) WriteHeader(code int) {
	w.written = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *writtenWriter) Write(p []byte) (int, error) {
	w.written = true
	return w.ResponseWriter.Write(p)
}

func (w *writtenWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func renderSafe(w http.ResponseWriter, fn func(http.ResponseWriter) error) {
	rw := &writtenWriter{ResponseWriter: w}
	if err := fn(rw); err != nil && !rw.written {
		response.Error(w, http.StatusInternalServerError)
	}
}
