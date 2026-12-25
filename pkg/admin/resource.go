package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	webviews "github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// ResourceBridge customizes or extends an admin.Config[T] derived from a
// views.Resource[T] via FromResource or RegisterResource.
type ResourceBridge[T any] struct {
	// Slug overrides the admin URL slug. Defaults to the lower-cased
	// Namespace (or Prefix) of the views.Resource[T].
	Slug string
	// Title overrides the admin display title. Defaults to ResourceConfig.Title.
	Title string
	// PermissionModel enables app_model.add/change/delete/view permissions on a
	// Site in addition to <slug>.create/update/delete/view admin grants.
	PermissionModel string
	// Authorize optionally narrows the bridged views.Policy[T] (cannot widen).
	Authorize func(*http.Request, Action, *T) bool
	// Scope optionally narrows the bridged views.Scope (cannot widen).
	Scope func(*http.Request, *gorm.DB) *gorm.DB
	// AdminScope optionally replaces the bridged views.Scope for admin queries
	// (for example, allowing superusers to view all rows while restricting
	// non-superuser staff). When nil, admin inherits views.Resource.Scope.
	// Returning nil fails closed.
	AdminScope func(*http.Request, *gorm.DB) *gorm.DB
	// DB overrides ResourceConfig.DB when non-nil.
	DB *gorm.DB
	// CSRFToken overrides ResourceConfig.CSRFToken when non-nil.
	CSRFToken func(context.Context) string
	// Search overrides the derived Search field list (for example, to add
	// related-model paths such as "Category.Name").
	Search []string
	// DefaultOrder overrides the derived DefaultOrder (must name the primary
	// key or an Ordering field, optionally prefixed with "-").
	DefaultOrder string
	// PerPage overrides ResourceConfig.PerPage when positive.
	PerPage int
	// Label overrides Config.Label (defaults to ResourceConfig.ItemLabel).
	Label func(*T) string
	// Actions configures admin bulk actions (for example, admin.DeleteSelected[T]()).
	Actions []BulkAction[T]
	// Inlines configures inline child formsets on edit/create pages.
	Inlines []Inline[T]
	// Record configures an atomic change-log callback.
	Record func(r *http.Request, tx *gorm.DB, change Change) error
	// History configures standalone admin change history when not using Site.
	History *Log
	// Autocomplete overrides automatic Related-field conversion for named fields
	// (for example, passing site.Autocomplete("categories")).
	Autocomplete map[string]*Autocomplete
	// ExtraFilters appends additional admin filters beyond Filterable fields.
	ExtraFilters []Filter
}

// FromResource derives an admin.Config[T] directly from a views.Resource[T],
// reusing its allowlisted Fields, Searchable/Filterable/Sortable metadata,
// VersionField, BeforeSave/AfterSave hooks, Scope, and Policy without
// duplicating field lists or authorization rules.
func FromResource[T any](res *webviews.Resource[T], bridge ...ResourceBridge[T]) (Config[T], error) {
	if res == nil {
		return Config[T]{}, errors.New("admin.FromResource: resource is required")
	}
	var b ResourceBridge[T]
	switch len(bridge) {
	case 0:
	case 1:
		b = bridge[0]
	default:
		return Config[T]{}, errors.New("admin.FromResource: at most one ResourceBridge may be provided")
	}

	rc := res.Config()
	resScope := res.Scope()
	resPolicy := res.Policy()
	if resScope == nil || resPolicy == nil {
		return Config[T]{}, errors.New("admin.FromResource: resource Scope and Policy are required")
	}

	db := b.DB
	if db == nil {
		db = rc.DB
	}
	csrfToken := b.CSRFToken
	if csrfToken == nil {
		csrfToken = rc.CSRFToken
	}

	s, pk, err := parseBridgeSchema[T](db)
	if err != nil {
		return Config[T]{}, fmt.Errorf("admin.FromResource: %w", err)
	}

	slug := b.Slug
	if slug == "" {
		slug = deriveAdminSlug(rc.Namespace, rc.Prefix)
	}
	if !slugPattern.MatchString(slug) {
		return Config[T]{}, fmt.Errorf("admin.FromResource: invalid slug %q", slug)
	}

	title := b.Title
	if title == "" {
		title = rc.Title
	}

	var (
		adminFields  []Field
		modelFields  []model.Field
		searchFields []string
		ordering     []string
		filters      []Filter
	)

	resFields := res.Fields()
	for _, f := range resFields {
		sf := s.FieldsByName[f.Name]
		if sf == nil || sf.DBName == "" {
			return Config[T]{}, fmt.Errorf("admin.FromResource: unknown model field %q", f.Name)
		}
		widgetName := bridgeAdminWidget(f.Widget)
		var ac *Autocomplete
		if !f.ReadOnly {
			if customAC := b.Autocomplete[f.Name]; customAC != nil {
				ac = customAC
			} else if f.Related != nil && (fieldDataType(sf) == schema.Int || fieldDataType(sf) == schema.Uint) {
				ac = &Autocomplete{backend: relatedAutocompleteAdapter{
					rel: f.Related,
					db:  db,
				}}
			}
		}

		adminFields = append(adminFields, Field{
			Name:         f.Name,
			Label:        f.Label,
			Required:     f.Required,
			MaxLength:    f.MaxRunes,
			Widget:       widgetName,
			Step:         f.Step,
			Choices:      slices.Clone(f.Choices),
			ReadOnly:     f.ReadOnly,
			Autocomplete: ac,
		})

		if !f.ReadOnly {
			parseFn := f.Parse
			if parseFn == nil && isTimeBridgeType(sf.FieldType) && (f.Widget == "date" || f.Widget == "datetime-local") {
				parseFn = compileAdminDateTimeParser(sf.FieldType, f.Widget, f.Required)
			}
			modelFields = append(modelFields, model.Field{
				Name:     f.Name,
				Input:    f.Name,
				Required: f.Required,
				MaxRunes: f.MaxRunes,
				Parse:    parseFn,
				Check:    f.Check,
			})
		}

		if f.Searchable {
			searchFields = append(searchFields, f.Name)
		}
		if f.Sortable {
			ordering = append(ordering, f.Name)
		}
		if f.Filterable {
			filters = append(filters, bridgeAdminFilter(f, db))
		}
	}

	if len(b.Search) > 0 {
		searchFields = slices.Clone(b.Search)
	}
	if len(b.ExtraFilters) > 0 {
		filters = append(filters, b.ExtraFilters...)
	}

	defaultOrder := b.DefaultOrder
	if defaultOrder == "" && rc.DefaultOrder != "" {
		rawName, desc := strings.CutPrefix(rc.DefaultOrder, "-")
		sf := s.FieldsByName[rawName]
		if sf == nil {
			sf = s.FieldsByDBName[rawName]
		}
		if sf != nil && (sf == pk || slices.Contains(ordering, sf.Name)) {
			defaultOrder = sf.Name
			if desc {
				defaultOrder = "-" + defaultOrder
			}
		}
	}

	perPage := b.PerPage
	if perPage == 0 {
		perPage = rc.PerPage
	}

	labelFn := b.Label
	if labelFn == nil {
		labelFn = rc.ItemLabel
	}

	combinedScope := func(r *http.Request, q *gorm.DB) *gorm.DB {
		baseScope := resScope
		if b.AdminScope != nil {
			baseScope = b.AdminScope
		}
		next := baseScope(r, q)
		if next == nil {
			return nil
		}
		if b.Scope != nil {
			return b.Scope(r, next)
		}
		return next
	}

	combinedAuth := func(r *http.Request, action Action, obj *T) bool {
		if !resPolicy.Allows(r, adminActionToViewsOp(action), obj) {
			return false
		}
		if b.Authorize != nil {
			return b.Authorize(r, action, obj)
		}
		return true
	}

	return Config[T]{
		DB:              db,
		Slug:            slug,
		PermissionModel: b.PermissionModel,
		Fields:          adminFields,
		Authorize:       combinedAuth,
		Scope:           combinedScope,
		CSRFToken:       csrfToken,
		Model: model.Config[T]{
			VersionField: rc.VersionField,
			Fields:       modelFields,
			BeforeSave:   rc.BeforeSave,
			AfterSave:    rc.AfterSave,
		},
		Seed:         rc.Seed,
		Inlines:      slices.Clone(b.Inlines),
		Search:       searchFields,
		Filters:      filters,
		Ordering:     ordering,
		DefaultOrder: defaultOrder,
		PerPage:      perPage,
		Actions:      slices.Clone(b.Actions),
		Record:       b.Record,
		Title:        title,
		Label:        labelFn,
		History:      b.History,
	}, nil
}

// RegisterResource derives an admin.Config[T] from res via FromResource and
// registers it on s. Site.Register checks Staff and <slug>.<action> (or
// PermissionModel.<canonical>) permissions first, and then enforces res.Policy().
func RegisterResource[T any](s *Site, res *webviews.Resource[T], bridge ...ResourceBridge[T]) error {
	if s == nil {
		return errors.New("admin: nil site")
	}
	cfg, err := FromResource(res, bridge...)
	if err != nil {
		return err
	}
	return Register(s, cfg)
}

func parseBridgeSchema[T any](db *gorm.DB) (*schema.Schema, *schema.Field, error) {
	if reflect.TypeFor[T]().Kind() != reflect.Struct {
		return nil, nil, errors.New("model type must be a struct")
	}
	var s *schema.Schema
	if db != nil {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(new(T)); err != nil {
			return nil, nil, err
		}
		s = stmt.Schema
	} else {
		parsed, err := schema.Parse(new(T), &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			return nil, nil, err
		}
		s = parsed
	}
	if len(s.PrimaryFields) != 1 {
		return nil, nil, errors.New("requires a single primary key")
	}
	return s, s.PrimaryFields[0], nil
}

func deriveAdminSlug(namespace, prefix string) string {
	ns := strings.ToLower(strings.TrimSpace(namespace))
	if slugPattern.MatchString(ns) {
		return ns
	}
	p := strings.ToLower(strings.ReplaceAll(strings.Trim(prefix, "/"), "/", "_"))
	if slugPattern.MatchString(p) {
		return p
	}
	return ""
}

func bridgeAdminWidget(widget string) string {
	switch widget {
	case "date", "datetime-local", "hidden":
		return ""
	default:
		return widget
	}
}

func adminActionToViewsOp(action Action) webviews.Operation {
	switch action {
	case List:
		return webviews.ActionList
	case View:
		return webviews.ActionView
	case Create:
		return webviews.ActionCreate
	case Update:
		return webviews.ActionUpdate
	case Delete:
		return webviews.ActionDelete
	default:
		return webviews.Operation(action)
	}
}

func bridgeAdminFilter(f webviews.Field, db *gorm.DB) Filter {
	if f.Related != nil {
		rel := f.Related
		return Filter{
			Name:  f.Name,
			Label: f.Label,
			Choices: func(r *http.Request) ([]forms.Choice, error) {
				choices, _, err := rel.Choices(r, db)
				return choices, err
			},
		}
	}
	if len(f.Choices) > 0 {
		choices := slices.Clone(f.Choices)
		return Filter{
			Name:  f.Name,
			Label: f.Label,
			Choices: func(*http.Request) ([]forms.Choice, error) {
				return slices.Clone(choices), nil
			},
		}
	}
	return Filter{
		Name:  f.Name,
		Label: f.Label,
	}
}

var bridgeTimeType = reflect.TypeFor[time.Time]()

func isTimeBridgeType(ft reflect.Type) bool {
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	return ft == bridgeTimeType
}

func compileAdminDateTimeParser(ft reflect.Type, widget string, required bool) func(string) (any, error) {
	isPtr := ft.Kind() == reflect.Pointer
	return func(raw string) (any, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			if required {
				return nil, fmt.Errorf("required")
			}
			if isPtr {
				return (*time.Time)(nil), nil
			}
			return time.Time{}, nil
		}
		layouts := []string{time.RFC3339Nano, "2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02"}
		if widget == "date" {
			layouts = []string{"2006-01-02", time.RFC3339Nano, "2006-01-02T15:04"}
		}
		var parsed time.Time
		var err error
		for _, layout := range layouts {
			parsed, err = time.Parse(layout, raw)
			if err == nil {
				break
			}
		}
		if err != nil {
			return nil, err
		}
		utc := parsed.UTC()
		if isPtr {
			return &utc, nil
		}
		return utc, nil
	}
}

type relatedAutocompleteAdapter struct {
	rel *webviews.Related
	db  *gorm.DB
}

func (a relatedAutocompleteAdapter) conn(fallback *gorm.DB) *gorm.DB {
	if fallback != nil {
		return fallback
	}
	return a.db
}

func (a relatedAutocompleteAdapter) search(r *http.Request, fallback *gorm.DB, rawQuery string, page int) (AutocompleteResponse, error) {
	choices, _, err := a.rel.Choices(r, a.conn(fallback))
	if err != nil {
		return AutocompleteResponse{}, err
	}
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(rawQuery)))
	var matched []AutocompleteResult
	for _, ch := range choices {
		id, err := strconv.ParseInt(ch.Value, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if len(terms) > 0 {
			lbl := strings.ToLower(ch.Label)
			ok := true
			for _, term := range terms {
				if !strings.Contains(lbl, term) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		matched = append(matched, AutocompleteResult{ID: id, Label: ch.Label})
	}
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * DefaultAutocompleteLimit
	if offset >= len(matched) {
		return AutocompleteResponse{Results: []AutocompleteResult{}}, nil
	}
	end := min(offset+DefaultAutocompleteLimit, len(matched))
	return AutocompleteResponse{
		Results: matched[offset:end],
		HasMore: end < len(matched),
	}, nil
}

func (a relatedAutocompleteAdapter) label(r *http.Request, fallback *gorm.DB, id int64) (string, bool, error) {
	if id <= 0 {
		return "", false, nil
	}
	return a.rel.Label(r, a.conn(fallback), strconv.FormatInt(id, 10))
}

func (a relatedAutocompleteAdapter) labels(r *http.Request, fallback *gorm.DB, ids []int64) (map[int64]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rawKeys := make([]string, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			rawKeys = append(rawKeys, strconv.FormatInt(id, 10))
		}
	}
	rawMap, err := a.rel.Labels(r, a.conn(fallback), rawKeys)
	if err != nil {
		return nil, err
	}
	if len(rawMap) == 0 {
		return nil, nil
	}
	out := make(map[int64]string, len(rawMap))
	for k, v := range rawMap {
		if id, err := strconv.ParseInt(k, 10, 64); err == nil && id > 0 {
			out[id] = v
		}
	}
	return out, nil
}

func (a relatedAutocompleteAdapter) check(r *http.Request, tx *gorm.DB, fieldName string, id int64) error {
	return a.rel.Check(r, tx, fieldName, id)
}
