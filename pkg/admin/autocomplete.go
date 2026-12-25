package admin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

const (
	// DefaultAutocompleteLimit is the default number of autocomplete results
	// per page when AutocompleteConfig.Limit is zero.
	DefaultAutocompleteLimit = 20
	// MaxAutocompleteLimit bounds AutocompleteConfig.Limit.
	MaxAutocompleteLimit = 50
	// MaxAutocompletePage bounds the 1-based page parameter on autocomplete
	// queries so OFFSET stays bounded.
	MaxAutocompletePage = 1000
)

// AutocompleteResult is one item returned by an autocomplete endpoint.
type AutocompleteResult struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

// AutocompleteResponse is the JSON payload of an autocomplete endpoint.
type AutocompleteResponse struct {
	Results []AutocompleteResult `json:"results"`
	HasMore bool                 `json:"has_more"`
}

// AutocompleteConfig configures a standalone autocomplete lookup for a related
// model R (for admin.Routes or models not registered on a Site).
type AutocompleteConfig[R any] struct {
	// DB defaults to the owning model's Config.DB when nil.
	DB *gorm.DB
	// Search names string columns or related paths on R. Required.
	Search []string
	// SearchMode defaults to SearchContains, as on Config.
	SearchMode SearchMode
	// Scope restricts selectable R rows for the request. Required.
	Scope func(*http.Request, *gorm.DB) *gorm.DB
	// Authorize, when set, restricts which requests may search (obj == nil)
	// and which R rows may be seen or selected (obj != nil).
	Authorize func(*http.Request, *R) bool
	// Label formats an R row for display. Default: the first direct Search
	// column, or the primary key. Labels are cut to MaxLabelRunes.
	Label func(*R) string
	// Limit is the number of results per page, from 1 to MaxAutocompleteLimit.
	// Default DefaultAutocompleteLimit.
	Limit int
}

// Autocomplete configures an autocomplete widget and transactional foreign-key
// check for an admin.Field. Create one with Site.Autocomplete or
// NewAutocomplete.
type Autocomplete struct {
	site       *Site
	targetSlug string
	backend    autocompleteBackend
}

type autocompleteBackend interface {
	search(r *http.Request, db *gorm.DB, query string, page int) (AutocompleteResponse, error)
	label(r *http.Request, db *gorm.DB, id int64) (string, bool, error)
	labels(r *http.Request, db *gorm.DB, ids []int64) (map[int64]string, error)
	check(r *http.Request, tx *gorm.DB, fieldName string, id int64) error
}

func resolveAutocomplete(ac *Autocomplete) autocompleteBackend {
	if ac == nil {
		return nil
	}
	if ac.site != nil {
		return ac.site.lookupAutocomplete(ac.targetSlug)
	}
	return ac.backend
}

func autocompleteEndpoint(ac *Autocomplete, ownerBase, fieldName string) string {
	if ac.site != nil {
		return "/admin/" + ac.targetSlug + "/autocomplete"
	}
	return ownerBase + "/autocomplete/" + fieldName
}

// NewAutocomplete validates config and returns a reusable Autocomplete for a
// related model R with an integer primary key.
func NewAutocomplete[R any](config AutocompleteConfig[R]) (*Autocomplete, error) {
	if config.Scope == nil || len(config.Search) == 0 {
		return nil, fmt.Errorf("admin autocomplete requires Scope and Search")
	}
	limit := config.Limit
	if limit == 0 {
		limit = DefaultAutocompleteLimit
	}
	if limit < 1 || limit > MaxAutocompleteLimit {
		return nil, fmt.Errorf("admin autocomplete Limit must be from 1 to %d", MaxAutocompleteLimit)
	}
	typ := reflect.TypeFor[R]()
	if typ.Kind() != reflect.Struct {
		return nil, fmt.Errorf("admin autocomplete model must be a struct")
	}
	var s *schema.Schema
	if config.DB != nil {
		stmt := &gorm.Statement{DB: config.DB}
		if err := stmt.Parse(new(R)); err != nil {
			return nil, err
		}
		s = stmt.Schema
	} else {
		parsed, err := schema.Parse(new(R), &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			return nil, err
		}
		s = parsed
	}
	if len(s.PrimaryFields) != 1 {
		return nil, fmt.Errorf("admin autocomplete requires one primary key")
	}
	pk := s.PrimaryFields[0]
	if fieldDataType(pk) != schema.Int && fieldDataType(pk) != schema.Uint {
		return nil, fmt.Errorf("admin autocomplete requires integer primary key")
	}
	search, err := newSearchConfig(s, config.Search, config.SearchMode)
	if err != nil {
		return nil, err
	}
	var labelColumn *schema.Field
	labelFn := config.Label
	if labelFn == nil {
		var first *schema.Field
		for _, t := range search.targets {
			if len(t.hops) == 0 {
				first = t.column
				break
			}
		}
		if first == nil {
			first = pk
		}
		if config.Authorize == nil && !s.AfterFind {
			labelColumn = first
		}
		labelFn = func(obj *R) string {
			v, _ := first.ValueOf(context.Background(), reflect.ValueOf(obj))
			return displayValue(v)
		}
	}
	describe := func(obj *R) string {
		text := strings.ToValidUTF8(labelFn(obj), "\uFFFD")
		if utf8.RuneCountInString(text) > MaxLabelRunes {
			text = string([]rune(text)[:MaxLabelRunes])
		}
		return text
	}
	authorize := func(r *http.Request, _ Action, obj *R) bool {
		return config.Authorize == nil || config.Authorize(r, obj)
	}
	backend := newModelAutocomplete[R](config.DB, s, search, config.Scope, authorize, describe, limit)
	backend.labelColumn = labelColumn
	return &Autocomplete{backend: backend}, nil
}

type modelAutocomplete[R any] struct {
	db           *gorm.DB
	schema       *schema.Schema
	pk           *schema.Field
	labelColumn  *schema.Field
	searchConfig searchConfig
	scope        func(*http.Request, *gorm.DB) *gorm.DB
	authorize    func(*http.Request, Action, *R) bool
	describe     func(*R) string
	limit        int
}

func newModelAutocomplete[R any](
	db *gorm.DB,
	s *schema.Schema,
	search searchConfig,
	scope func(*http.Request, *gorm.DB) *gorm.DB,
	authorize func(*http.Request, Action, *R) bool,
	describe func(*R) string,
	limit int,
) *modelAutocomplete[R] {
	if limit <= 0 {
		limit = DefaultAutocompleteLimit
	}
	return &modelAutocomplete[R]{
		db:           db,
		schema:       s,
		pk:           s.PrimaryFields[0],
		searchConfig: search,
		scope:        scope,
		authorize:    authorize,
		describe:     describe,
		limit:        limit,
	}
}

func (a *modelAutocomplete[R]) conn(fallback *gorm.DB) *gorm.DB {
	if a.db != nil {
		return a.db
	}
	return fallback
}

// projectLabel runs after the caller's scopes. Preserve explicit projections
// and queries whose joins, grouping or preloads may need other columns.
func (a *modelAutocomplete[R]) projectLabel(q *gorm.DB) *gorm.DB {
	st := q.Statement
	if a.labelColumn == nil || st.Distinct || len(st.Selects) > 0 || len(st.Omits) > 0 ||
		len(st.Joins) > 0 || len(st.Preloads) > 0 {
		return q
	}
	if _, ok := st.Clauses["SELECT"]; ok {
		return q
	}
	if _, ok := st.Clauses["GROUP BY"]; ok {
		return q
	}
	columns := []clause.Column{currentColumn(a.pk)}
	if a.labelColumn != a.pk {
		columns = append(columns, currentColumn(a.labelColumn))
	}
	return q.Clauses(clause.Select{Columns: columns})
}

func (a *modelAutocomplete[R]) keyOf(ctx context.Context, obj *R) (int64, bool) {
	v, _ := a.pk.ValueOf(ctx, reflect.ValueOf(obj))
	return int64Key(v)
}

func int64Key(v any) (int64, bool) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return 0, false
	}
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return 0, false
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := rv.Int()
		return n, n > 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := rv.Uint()
		if u == 0 || u > math.MaxInt64 {
			return 0, false
		}
		return int64(u), true
	default:
		return 0, false
	}
}

func (a *modelAutocomplete[R]) search(r *http.Request, fallback *gorm.DB, rawQuery string, page int) (AutocompleteResponse, error) {
	if !a.authorize(r, List, nil) {
		return AutocompleteResponse{}, errDenied
	}
	db := a.conn(fallback)
	if db == nil {
		return AutocompleteResponse{}, errors.New("admin autocomplete requires a database")
	}
	q := a.scope(r, db.WithContext(r.Context()).Model(new(R)))
	if q == nil {
		return AutocompleteResponse{}, errors.New("admin autocomplete scope returned nil")
	}
	var err error
	q, _, err = applySearch(q, a.searchConfig, rawQuery)
	if err != nil {
		return AutocompleteResponse{}, err
	}
	offset := (page - 1) * a.limit
	var rows []R
	if err := q.Scopes(a.projectLabel).Order(clause.OrderByColumn{Column: currentColumn(a.pk)}).Limit(a.limit + 1).Offset(offset).Find(&rows).Error; err != nil {
		return AutocompleteResponse{}, err
	}
	hasMore := len(rows) > a.limit
	if hasMore {
		rows = rows[:a.limit]
	}
	results := make([]AutocompleteResult, 0, len(rows))
	for i := range rows {
		if !a.authorize(r, View, &rows[i]) {
			continue
		}
		key, ok := a.keyOf(r.Context(), &rows[i])
		if !ok {
			continue
		}
		results = append(results, AutocompleteResult{ID: key, Label: a.describe(&rows[i])})
	}
	return AutocompleteResponse{Results: results, HasMore: hasMore}, nil
}

func (a *modelAutocomplete[R]) label(r *http.Request, fallback *gorm.DB, id int64) (string, bool, error) {
	if id <= 0 || !a.authorize(r, List, nil) {
		return "", false, nil
	}
	db := a.conn(fallback)
	if db == nil {
		return "", false, errors.New("admin autocomplete requires a database")
	}
	q := a.scope(r, db.WithContext(r.Context()).Model(new(R)))
	if q == nil {
		return "", false, errors.New("admin autocomplete scope returned nil")
	}
	var row R
	if err := q.Scopes(a.projectLabel).Where(clause.Eq{Column: currentColumn(a.pk), Value: id}).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	if !a.authorize(r, View, &row) {
		return "", false, nil
	}
	return a.describe(&row), true, nil
}

func (a *modelAutocomplete[R]) labels(r *http.Request, fallback *gorm.DB, ids []int64) (map[int64]string, error) {
	if len(ids) == 0 || !a.authorize(r, List, nil) {
		return nil, nil
	}
	keys := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			keys = append(keys, id)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	db := a.conn(fallback)
	if db == nil {
		return nil, errors.New("admin autocomplete requires a database")
	}
	q := a.scope(r, db.WithContext(r.Context()).Model(new(R)))
	if q == nil {
		return nil, errors.New("admin autocomplete scope returned nil")
	}
	var rows []R
	if err := q.Scopes(a.projectLabel).Where(clause.IN{Column: currentColumn(a.pk), Values: anySlice(keys)}).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(rows))
	for i := range rows {
		if !a.authorize(r, View, &rows[i]) {
			continue
		}
		if key, ok := a.keyOf(r.Context(), &rows[i]); ok {
			out[key] = a.describe(&rows[i])
		}
	}
	return out, nil
}

func (a *modelAutocomplete[R]) check(r *http.Request, tx *gorm.DB, fieldName string, id int64) error {
	if id <= 0 || !a.authorize(r, List, nil) {
		return model.Errors{fieldName: "Select an available related record."}
	}
	q := a.scope(r, tx.WithContext(r.Context()).Model(new(R)))
	if q == nil {
		return errors.New("admin autocomplete scope returned nil")
	}
	var row R
	if err := q.Clauses(clause.Locking{Strength: "SHARE"}).Where(clause.Eq{Column: currentColumn(a.pk), Value: id}).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.Errors{fieldName: "Select an available related record."}
		}
		return err
	}
	if !a.authorize(r, View, &row) {
		return model.Errors{fieldName: "Select an available related record."}
	}
	return nil
}

type autocompleteOption struct {
	Value    string
	Label    string
	Selected bool
}

type autocompleteOptionsView struct {
	Required    bool
	HasSelected bool
	Options     []autocompleteOption
}

type autocompleteFieldView struct {
	ID       string
	Name     string
	Label    string
	URL      string
	HXURL    string
	Required bool
	Error    string
	Options  autocompleteOptionsView
}

func buildAutocompleteOptions(results []AutocompleteResult, selectedID string, selectedLabel string, hasSelected bool, required bool) autocompleteOptionsView {
	view := autocompleteOptionsView{Required: required, HasSelected: hasSelected}
	seenSelected := false
	for _, item := range results {
		id := strconv.FormatInt(item.ID, 10)
		sel := hasSelected && id == selectedID
		if sel {
			seenSelected = true
		}
		view.Options = append(view.Options, autocompleteOption{Value: id, Label: item.Label, Selected: sel})
	}
	if hasSelected && !seenSelected {
		view.Options = append([]autocompleteOption{{Value: selectedID, Label: selectedLabel, Selected: true}}, view.Options...)
	}
	return view
}

var fieldNamePattern = regexp.MustCompile(`^[A-Z][A-Za-z0-9_]*$`)

func autocompleteHandler(resolve func() autocompleteBackend, db *gorm.DB, gate func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Add("Vary", "HX-Request")
		if gate != nil && !gate(r) {
			response.Error(w, 403)
			return
		}
		backend := resolve()
		if backend == nil {
			response.Error(w, 404)
			return
		}
		query := r.URL.Query()
		rawQ, err := single(query, SearchParam)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		rawPage, err := single(query, PageParam)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		page := 1
		if rawPage != "" {
			n, parseErr := strconv.Atoi(rawPage)
			if parseErr != nil || n < 1 || n > MaxAutocompletePage {
				response.Error(w, 400)
				return
			}
			page = n
		}
		rawSelected, err := single(query, "selected")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		rawField, err := single(query, "field")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if rawField != "" {
			if !fieldNamePattern.MatchString(rawField) {
				response.Error(w, 400)
				return
			}
			if !query.Has("selected") {
				rawSelected, err = single(query, rawField)
				if err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
			}
		}
		var selectedID int64
		if rawSelected != "" {
			n, parseErr := strconv.ParseInt(rawSelected, 10, 64)
			if parseErr != nil || n <= 0 {
				response.Error(w, 400)
				return
			}
			selectedID = n
		}
		rawRequired, err := single(query, "required")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if rawRequired != "" && rawRequired != "true" && rawRequired != "false" {
			response.Error(w, 400)
			return
		}
		resp, err := backend.search(r, db, rawQ, page)
		switch {
		case errors.Is(err, errDenied):
			response.Error(w, 403)
			return
		case errors.Is(err, errBadList):
			http.Error(w, err.Error(), 400)
			return
		case err != nil:
			response.Error(w, 500)
			return
		}
		if htmx.IsRequest(r) {
			var selectedLabel string
			hasSelected := false
			if selectedID > 0 {
				for _, item := range resp.Results {
					if item.ID == selectedID {
						selectedLabel = item.Label
						hasSelected = true
						break
					}
				}
				if !hasSelected {
					lbl, ok, err := backend.label(r, db, selectedID)
					if err != nil {
						response.Error(w, 500)
						return
					}
					if ok {
						selectedLabel = lbl
						hasSelected = true
					}
				}
			}
			opts := buildAutocompleteOptions(resp.Results, rawSelected, selectedLabel, hasSelected, rawRequired == "true")
			if err := (ui.Renderer{}).HTML(r.Context(), w, 200, ui.Fragment(adminAutocompleteOptions(opts))); err != nil && !ui.Committed(err) {
				response.Error(w, 500)
			}
			return
		}
		_ = response.JSON(w, 200, resp)
	}
}
