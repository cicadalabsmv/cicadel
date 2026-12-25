package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// ResourceBridge configures how a views.Resource[T] is bridged to a typed
// JSON api.Resource[T, I, O] with distinct input/output DTOs.
type ResourceBridge[T, I, O any] struct {
	// DB overrides ResourceConfig.DB when non-nil.
	DB *gorm.DB
	// Prefix sets the versioned API prefix (defaults to "/api/v1/").
	Prefix string
	// Name sets the resource path segment (defaults to the trimmed Prefix or
	// lower-cased Namespace of res).
	Name string
	// Projection maps model T to output DTO O (required by api.RegisterResource).
	Projection Projection[T, O]
	// Apply applies input DTO I to model T for create, PUT, and PATCH
	// (required by api.RegisterResource).
	Apply func(*T, I, bool) error
	// Seed optionally runs after res.Config().Seed (if set) on POST creates,
	// before Apply.
	Seed func(*http.Request, *T) error
	// BeforeSave optionally runs after res.Config().BeforeSave (if set) inside
	// database.Atomic before Create (isCreate == true) or Save (isCreate == false).
	BeforeSave func(context.Context, *gorm.DB, *http.Request, *T, bool) error
	// Scope optionally narrows the bridged views.Scope (cannot widen).
	Scope views.Scope
	// ObjectScope optionally narrows list queries beyond res.Scope() and
	// ActionList policy gating (cannot widen).
	ObjectScope func(*http.Request, *gorm.DB) *gorm.DB
	// ObjectPolicy optionally narrows res.Policy() (cannot widen).
	ObjectPolicy func(*http.Request, *T, string) (bool, error)
	// List optionally overrides pagination/cursor settings or merges extra
	// Filters, Search, and Ordering entries onto those derived from res.Fields().
	List ListOptions
	// Throttle optionally rate-limits all routes of the bridged resource.
	Throttle *Throttle
	// Public explicitly marks the resource unauthenticated. Mutually exclusive
	// with Permission, Permissions, and PermissionPrefix.
	Public bool
	// Permission sets a single permission required across all routes.
	Permission string
	// Permissions maps route suffixes ("list", "detail", "create", "put",
	// "patch", "delete") to required permission strings.
	Permissions map[string]string
	// PermissionPrefix populates standard model permissions
	// (<prefix>.view for list/detail, <prefix>.add for create,
	// <prefix>.change for put/patch, <prefix>.delete for delete).
	PermissionPrefix string
	// Scopes maps route suffixes to required API token scopes.
	Scopes map[string][]string
}

// FromResource derives an api.Resource[T, I, O] directly from a
// views.Resource[T], reusing its DB, fail-closed Scope, Policy, Related FK
// validation, and Filterable/Searchable/Sortable field allowlists while keeping
// api's explicit input/output DTO projection and Apply contract.
func FromResource[T, I, O any](res *views.Resource[T], bridge ResourceBridge[T, I, O]) (Resource[T, I, O], error) {
	if res == nil {
		return Resource[T, I, O]{}, errors.New("api.FromResource: resource is required")
	}
	if bridge.Public && (bridge.Permission != "" || len(bridge.Permissions) > 0 || bridge.PermissionPrefix != "") {
		return Resource[T, I, O]{}, errors.New("api.FromResource: Public is mutually exclusive with Permission, Permissions, and PermissionPrefix")
	}

	rc := res.Config()
	resScope := res.Scope()
	resPolicy := res.Policy()
	if resScope == nil || resPolicy == nil {
		return Resource[T, I, O]{}, errors.New("api.FromResource: resource Scope and Policy are required")
	}

	db := bridge.DB
	if db == nil {
		db = rc.DB
	}
	s, err := parseBridgeModelSchema[T](db)
	if err != nil {
		return Resource[T, I, O]{}, fmt.Errorf("api.FromResource: %w", err)
	}

	prefix := bridge.Prefix
	if prefix == "" {
		prefix = "/api/v1/"
	}
	name := bridge.Name
	if name == "" {
		name = deriveAPIName(rc.Prefix, rc.Namespace)
	}

	type bridgeRelatedField struct {
		schemaField *schema.Field
		input       string
		required    bool
		related     *views.Related
	}

	filters := make(map[string]string)
	ordering := make(map[string]string)
	var search []string
	var relatedFields []bridgeRelatedField
	seenSearch := make(map[string]bool)

	for _, f := range res.Fields() {
		sf := s.FieldsByName[f.Name]
		if sf == nil || sf.DBName == "" {
			return Resource[T, I, O]{}, fmt.Errorf("api.FromResource: unknown model field %q", f.Name)
		}
		param := f.Input
		if param == "" {
			param = sf.DBName
		}
		if f.Filterable {
			filters[param] = sf.DBName
		}
		if f.Sortable {
			ordering[param] = sf.DBName
		}
		if f.Searchable && !seenSearch[sf.DBName] {
			seenSearch[sf.DBName] = true
			search = append(search, sf.DBName)
		}
		if f.Related != nil && !f.ReadOnly {
			relatedFields = append(relatedFields, bridgeRelatedField{
				schemaField: sf,
				input:       param,
				required:    f.Required,
				related:     f.Related,
			})
		}
	}

	for k, v := range bridge.List.Filters {
		filters[k] = v
	}
	for k, v := range bridge.List.Ordering {
		ordering[k] = v
	}
	for _, col := range bridge.List.Search {
		if !seenSearch[col] {
			seenSearch[col] = true
			search = append(search, col)
		}
	}

	listOpts := bridge.List
	listOpts.Filters = filters
	listOpts.Ordering = ordering
	listOpts.Search = search
	listOpts.CursorKey = slices.Clone(bridge.List.CursorKey)
	if listOpts.PageSize == 0 {
		listOpts.PageSize = rc.PerPage
	}
	if listOpts.MaxPageSize == 0 {
		listOpts.MaxPageSize = rc.MaxPerPage
	}
	if listOpts.MaxPageSize > 0 && listOpts.PageSize > listOpts.MaxPageSize {
		listOpts.PageSize = listOpts.MaxPageSize
	}

	var permissions map[string]string
	if bridge.PermissionPrefix != "" {
		permissions = map[string]string{
			"list":   bridge.PermissionPrefix + ".view",
			"detail": bridge.PermissionPrefix + ".view",
			"create": bridge.PermissionPrefix + ".add",
			"put":    bridge.PermissionPrefix + ".change",
			"patch":  bridge.PermissionPrefix + ".change",
			"delete": bridge.PermissionPrefix + ".delete",
		}
	}
	if len(bridge.Permissions) > 0 {
		if permissions == nil {
			permissions = make(map[string]string, len(bridge.Permissions))
		}
		maps.Copy(permissions, bridge.Permissions)
	}

	var scopes map[string][]string
	if len(bridge.Scopes) > 0 {
		scopes = make(map[string][]string, len(bridge.Scopes))
		for k, v := range bridge.Scopes {
			scopes[k] = slices.Clone(v)
		}
	}

	combinedScope := func(r *http.Request, q *gorm.DB) *gorm.DB {
		next := resScope(r, q)
		if next == nil {
			return nil
		}
		if bridge.Scope != nil {
			return bridge.Scope(r, next)
		}
		return next
	}

	objectScope := func(r *http.Request, q *gorm.DB) *gorm.DB {
		if q == nil {
			return nil
		}
		if !resPolicy.Allows(r, views.ActionList, nil) {
			return q.Where("1 = 0")
		}
		if bridge.ObjectScope != nil {
			return bridge.ObjectScope(r, q)
		}
		return q
	}

	objectPolicy := func(r *http.Request, obj *T, permission string) (bool, error) {
		op := views.ActionView
		switch r.Method {
		case http.MethodPut, http.MethodPatch:
			op = views.ActionUpdate
		case http.MethodDelete:
			op = views.ActionDelete
		}
		if !resPolicy.Allows(r, op, obj) {
			return false, nil
		}
		if bridge.ObjectPolicy != nil {
			return bridge.ObjectPolicy(r, obj, permission)
		}
		return true, nil
	}

	var seed func(*http.Request, *T) error
	if rc.Seed != nil || bridge.Seed != nil {
		resSeed := rc.Seed
		bridgeSeed := bridge.Seed
		seed = func(r *http.Request, obj *T) error {
			if resSeed != nil {
				*obj = resSeed(r)
			}
			if bridgeSeed != nil {
				return bridgeSeed(r, obj)
			}
			return nil
		}
	}

	var beforeSave func(context.Context, *gorm.DB, *http.Request, *T, bool) error
	if len(relatedFields) > 0 || rc.BeforeSave != nil || bridge.BeforeSave != nil {
		resBeforeSave := rc.BeforeSave
		bridgeBeforeSave := bridge.BeforeSave
		beforeSave = func(ctx context.Context, tx *gorm.DB, r *http.Request, obj *T, isCreate bool) error {
			if len(relatedFields) > 0 {
				var relErrs model.Errors
				rv := reflect.ValueOf(obj)
				for _, rf := range relatedFields {
					val, isZero := rf.schemaField.ValueOf(ctx, rv)
					if isZero {
						if !rf.required {
							continue
						}
						if relErrs == nil {
							relErrs = model.Errors{}
						}
						relErrs[rf.input] = "Select an available related record."
						continue
					}
					if err := rf.related.Check(r, tx, rf.input, val); err != nil {
						var me model.Errors
						if errors.As(err, &me) {
							if relErrs == nil {
								relErrs = model.Errors{}
							}
							maps.Copy(relErrs, me)
							continue
						}
						return mapBridgeBeforeSaveError(err)
					}
				}
				if len(relErrs) > 0 {
					return mapBridgeBeforeSaveError(relErrs)
				}
			}
			if resBeforeSave != nil {
				if err := resBeforeSave(ctx, tx, obj); err != nil {
					return mapBridgeBeforeSaveError(err)
				}
			}
			if bridgeBeforeSave != nil {
				if err := bridgeBeforeSave(ctx, tx, r, obj, isCreate); err != nil {
					return mapBridgeBeforeSaveError(err)
				}
			}
			return nil
		}
	}

	return Resource[T, I, O]{
		DB:           db,
		Scope:        combinedScope,
		Projection:   bridge.Projection,
		Apply:        bridge.Apply,
		Seed:         seed,
		BeforeSave:   beforeSave,
		Prefix:       prefix,
		Name:         name,
		List:         listOpts,
		Throttle:     bridge.Throttle,
		Permission:   bridge.Permission,
		Public:       bridge.Public,
		Permissions:  permissions,
		Scopes:       scopes,
		ObjectPolicy: objectPolicy,
		ObjectScope:  objectScope,
	}, nil
}

// RegisterWebResource derives an api.Resource[T, I, O] from res via
// FromResource and registers it on g.
func RegisterWebResource[T, I, O any](g *Registry, res *views.Resource[T], bridge ResourceBridge[T, I, O]) error {
	if g == nil {
		return errors.New("api: registry required")
	}
	cfg, err := FromResource(res, bridge)
	if err != nil {
		return err
	}
	return RegisterResource(g, cfg)
}

func parseBridgeModelSchema[T any](db *gorm.DB) (*schema.Schema, error) {
	if reflect.TypeFor[T]().Kind() != reflect.Struct {
		return nil, errors.New("model type must be a struct")
	}
	if db != nil {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(new(T)); err != nil {
			return nil, err
		}
		return stmt.Schema, nil
	}
	return schema.Parse(new(T), &sync.Map{}, schema.NamingStrategy{})
}

func deriveAPIName(prefix, namespace string) string {
	trimmed := strings.ToLower(strings.Trim(prefix, "/"))
	if trimmed != "" && !strings.Contains(trimmed, "/") {
		return trimmed
	}
	ns := strings.ToLower(strings.TrimSpace(namespace))
	if ns != "" && !strings.Contains(ns, "/") {
		return ns
	}
	return ""
}

func mapBridgeBeforeSaveError(err error) error {
	if err == nil {
		return nil
	}
	var reqErr *RequestError
	if errors.As(err, &reqErr) {
		return err
	}
	var modelErrs model.Errors
	if errors.As(err, &modelErrs) {
		return validationErrorsToRequestError(modelErrs)
	}
	var formErrs forms.Errors
	if errors.As(err, &formErrs) {
		return validationErrorsToRequestError(formErrs)
	}
	return err
}

func validationErrorsToRequestError(errs map[string]string) *RequestError {
	msg := "Validation failed"
	if formMsg := strings.TrimSpace(errs[""]); formMsg != "" {
		msg = formMsg
	}
	var fields map[string]string
	for k, v := range errs {
		if k == "" || v == "" {
			continue
		}
		if fields == nil {
			fields = make(map[string]string, len(errs))
		}
		fields[k] = v
	}
	return &RequestError{
		Status:  http.StatusUnprocessableEntity,
		Code:    "validation_error",
		Message: msg,
		Fields:  fields,
	}
}
