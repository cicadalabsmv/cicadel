package admin

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// List query parameters. Filter parameters use the filter's field name, which
// starts with an upper-case letter and cannot collide with these.
const (
	// SearchParam carries the search text.
	SearchParam = "q"
	// OrderParam carries the ordering: a field name, or "-" and a field name for
	// descending order.
	OrderParam = "o"
	// PageParam carries the 1-based page number.
	PageParam = "page"
)

const (
	// DefaultPerPage is the list page size when Config.PerPage is zero.
	DefaultPerPage = 100
	// MaxPerPage bounds Config.PerPage and so the rows one bulk action may select.
	MaxPerPage = 1000
	// MaxSearchRunes bounds the search text.
	MaxSearchRunes = 200
	// MaxSearchTerms bounds the whitespace-separated search terms.
	MaxSearchTerms = 10
)

// Filter narrows the list to rows whose field equals the selected choice. The
// field must be a bool, integer, unsigned integer, float or string column.
type Filter struct {
	// Name is the model field and the query parameter.
	Name string
	// Label defaults to Name.
	Label string
	// Choices lists the values a request may select, computed per request so
	// they can come from the database or depend on the user. A request selecting
	// any other value is rejected with 400. Nil is allowed only for bool fields,
	// which offer Yes and No.
	Choices func(*http.Request) ([]forms.Choice, error)
}

// BulkAction runs on the rows selected in the list, inside one transaction.
type BulkAction[T any] struct {
	// Name identifies the action in the submitted form: a lower-case slug.
	Name string
	// Label defaults to Name.
	Label string
	// Permission is the Action passed to Config.Authorize: once with a nil
	// object to decide whether the list offers the action, then for every
	// selected row after it is locked. One denial rolls back the whole batch
	// and answers 403. Use Update or Delete, or a custom Action such as
	// Action("publish").
	Permission Action
	// Run receives the selected rows, loaded through Config.Scope, locked with
	// FOR UPDATE and ordered by primary key, and the transaction to change them
	// in. Returning an error rolls back. An error with a FormError() string
	// method is shown on the list with status 422; other errors answer 500.
	Run func(r *http.Request, tx *gorm.DB, objects []*T) error
}

// DeleteSelected returns the bulk action that deletes the selected rows. It
// requires the Delete permission for the request and for every row.
func DeleteSelected[T any]() BulkAction[T] {
	return BulkAction[T]{Name: "delete", Label: "Delete selected", Permission: Delete, Run: func(r *http.Request, tx *gorm.DB, objects []*T) error {
		if len(objects) == 0 {
			return nil
		}
		return tx.Delete(&objects).Error
	}}
}

var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

type ordering struct {
	field *schema.Field
	desc  bool
}

// listConfig is the validated list behavior of one Config.
type listConfig[T any] struct {
	schema   *schema.Schema
	pk       *schema.Field
	search   searchConfig
	filters  []Filter
	sortable map[string]*schema.Field
	order    ordering
	perPage  int
	actions  []BulkAction[T]
}

func newListConfig[T any](c Config[T], s *schema.Schema) (listConfig[T], error) {
	lc := listConfig[T]{schema: s, pk: s.PrimaryFields[0], sortable: map[string]*schema.Field{}, perPage: c.PerPage, order: ordering{field: s.PrimaryFields[0]}}
	if lc.perPage == 0 {
		lc.perPage = DefaultPerPage
	}
	if lc.perPage < 1 || lc.perPage > MaxPerPage {
		return lc, fmt.Errorf("admin PerPage must be from 1 to %d", MaxPerPage)
	}
	column := func(kind, name string) (*schema.Field, error) {
		f := s.FieldsByName[name]
		if f == nil || f.DBName == "" {
			return nil, fmt.Errorf("unknown admin %s field %q", kind, name)
		}
		return f, nil
	}
	search, err := newSearchConfig(s, c.Search, c.SearchMode)
	if err != nil {
		return lc, err
	}
	lc.search = search
	seen := map[string]bool{}
	for _, filter := range c.Filters {
		f, err := column("filter", filter.Name)
		if err != nil {
			return lc, err
		}
		switch fieldDataType(f) {
		case schema.Bool:
		case schema.Int, schema.Uint, schema.Float, schema.String:
			if filter.Choices == nil {
				return lc, fmt.Errorf("admin filter %s requires Choices", filter.Name)
			}
		default:
			return lc, fmt.Errorf("admin filter %s must be a bool, number or string column", filter.Name)
		}
		if seen[filter.Name] {
			return lc, fmt.Errorf("duplicate admin filter %s", filter.Name)
		}
		seen[filter.Name] = true
		if filter.Label == "" {
			filter.Label = filter.Name
		}
		lc.filters = append(lc.filters, filter)
	}
	for _, name := range c.Ordering {
		f, err := column("ordering", name)
		if err != nil {
			return lc, err
		}
		if lc.sortable[name] != nil {
			return lc, fmt.Errorf("duplicate admin ordering field %s", name)
		}
		lc.sortable[name] = f
	}
	if c.DefaultOrder != "" {
		name, desc := strings.CutPrefix(c.DefaultOrder, "-")
		f := lc.sortable[name]
		if f == nil && name == lc.pk.Name {
			f = lc.pk
		}
		if f == nil {
			return lc, fmt.Errorf("admin DefaultOrder %q must name the primary key or an Ordering field", c.DefaultOrder)
		}
		lc.order = ordering{field: f, desc: desc}
	}
	names := map[string]bool{}
	for _, action := range c.Actions {
		if !slugPattern.MatchString(action.Name) {
			return lc, fmt.Errorf("admin action name %q must be a lower-case slug", action.Name)
		}
		if names[action.Name] {
			return lc, fmt.Errorf("duplicate admin action %s", action.Name)
		}
		names[action.Name] = true
		if action.Run == nil || action.Permission == "" {
			return lc, fmt.Errorf("admin action %s requires Run and Permission", action.Name)
		}
		if action.Label == "" {
			action.Label = action.Name
		}
		lc.actions = append(lc.actions, action)
	}
	return lc, nil
}

// errBadList marks a malformed list request (400).
var errBadList = errors.New("invalid admin list request")

func single(query url.Values, name string) (string, error) {
	values := query[name]
	if len(values) > 1 {
		return "", fmt.Errorf("%w: %s must appear once", errBadList, name)
	}
	if len(values) == 0 {
		return "", nil
	}
	return values[0], nil
}

func currentColumn(f *schema.Field) clause.Column {
	return clause.Column{Table: clause.CurrentTable, Name: f.DBName}
}

// escapeLike escapes LIKE wildcards so search text matches literally.
var escapeLike = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// filterValue converts a selected choice to the column's Go type.
func filterValue(f *schema.Field, value string) (any, error) {
	switch fieldDataType(f) {
	case schema.Bool:
		return strconv.ParseBool(value)
	case schema.Int:
		return strconv.ParseInt(value, 10, 64)
	case schema.Uint:
		return strconv.ParseUint(value, 10, 64)
	case schema.Float:
		return strconv.ParseFloat(value, 64)
	default:
		return value, nil
	}
}

type filterView struct {
	Name, Label, Selected string
	Choices               []forms.Choice
}

type columnView struct {
	Label, SortURL, Sort string
}

type actionView struct{ Name, Label string }

type listPage struct {
	Title, Base, CSRF, Error, Search, Order, ActionURL, Index string
	Searchable                                                bool
	Filters                                                   []filterView
	Columns                                                   []columnView
	Rows                                                      []row
	Actions                                                   []actionView
	Messages                                                  []flash.Message
	Nav                                                       paginate.NavProps
	Paged, OmitResultCount                                    bool
	Total, Start, End                                         int64
}

// apply narrows q to the request's search and filters and orders it. It
// returns the page state that describes them.
func (lc listConfig[T]) apply(r *http.Request, q *gorm.DB, p *listPage) (*gorm.DB, error) {
	query := r.URL.Query()
	search, err := single(query, SearchParam)
	if err != nil {
		return nil, err
	}
	q, search, err = applySearch(q, lc.search, search)
	if err != nil {
		return nil, err
	}
	p.Search, p.Searchable = search, len(lc.search.targets) > 0
	for _, filter := range lc.filters {
		selected, err := single(query, filter.Name)
		if err != nil {
			return nil, err
		}
		var choices []forms.Choice
		if filter.Choices == nil {
			choices = []forms.Choice{{Value: "true", Label: "Yes"}, {Value: "false", Label: "No"}}
		} else if choices, err = filter.Choices(r); err != nil {
			return nil, fmt.Errorf("admin filter %s choices: %w", filter.Name, err)
		}
		p.Filters = append(p.Filters, filterView{Name: filter.Name, Label: filter.Label, Selected: selected, Choices: choices})
		if selected == "" {
			continue
		}
		if !slices.ContainsFunc(choices, func(c forms.Choice) bool { return c.Value == selected }) {
			return nil, fmt.Errorf("%w: %s is not an available choice", errBadList, filter.Name)
		}
		f := lc.schema.FieldsByName[filter.Name]
		value, err := filterValue(f, selected)
		if err != nil {
			return nil, fmt.Errorf("%w: %s choice does not match the field type", errBadList, filter.Name)
		}
		q = q.Where(clause.Eq{Column: currentColumn(f), Value: value})
	}
	order := lc.order
	requested, err := single(query, OrderParam)
	if err != nil {
		return nil, err
	}
	if requested != "" {
		name, desc := strings.CutPrefix(requested, "-")
		f := lc.sortable[name]
		if f == nil {
			return nil, fmt.Errorf("%w: cannot order by %q", errBadList, requested)
		}
		order = ordering{field: f, desc: desc}
		p.Order = requested
	}
	columns := []clause.OrderByColumn{{Column: currentColumn(order.field), Desc: order.desc}}
	if order.field != lc.pk {
		// The primary key breaks ties so pages never repeat or skip rows.
		columns = append(columns, clause.OrderByColumn{Column: currentColumn(lc.pk)})
	}
	q = q.Order(clause.OrderBy{Columns: columns})
	return q, nil
}

// sortURL links to the current list ordered by field, toggling the direction
// when it is already the ordering. It returns the link and the current state.
func sortURL(query url.Values, name, current string) (string, string) {
	next, state := name, ""
	switch current {
	case name:
		next, state = "-"+name, "ascending"
	case "-" + name:
		state = "descending"
	}
	values := url.Values{}
	for k, v := range query {
		values[k] = append([]string(nil), v...)
	}
	values.Del(PageParam)
	values.Set(OrderParam, next)
	return "?" + values.Encode(), state
}

func displayValue(v any) string {
	if v == nil {
		return ""
	}
	rv := reflect.ValueOf(v)
	if rv.IsValid() && rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return ""
		}
		v = rv.Elem().Interface()
	}
	if t, ok := v.(time.Time); ok {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	return fmt.Sprint(v)
}

type actionError interface{ FormError() string }

// listItems loads the scoped, ordered rows before per-object authorization.
func listItems[T any](r *http.Request, q *gorm.DB, req paginate.Request, p *listPage) ([]T, error) {
	if !p.OmitResultCount {
		page, err := paginate.Query[T](r.Context(), q, req)
		if err != nil {
			return nil, err
		}
		p.Total, p.Start, p.End = page.Total, page.Start(), page.End()
		p.Paged = page.Pages > 1
		if p.Paged {
			p.Nav = paginate.Navigation(page)
		}
		return page.Items, nil
	}

	var items []T
	if err := q.WithContext(r.Context()).Offset((req.Number - 1) * req.Size).Limit(req.Size + 1).Find(&items).Error; err != nil {
		return nil, err
	}
	values := r.URL.Query()
	if req.Number > 1 {
		if len(items) == 0 {
			return nil, paginate.ErrPageNotFound
		}
		values.Del(PageParam)
		if req.Number > 2 {
			values.Set(PageParam, strconv.Itoa(req.Number-1))
		}
		p.Nav.Previous = "?" + values.Encode()
	}
	if len(items) > req.Size {
		items = items[:req.Size:req.Size]
		if req.Number < paginate.MaxPageNumber {
			values.Set(PageParam, strconv.Itoa(req.Number+1))
			p.Nav.Next = "?" + values.Encode()
		}
	}
	p.Paged = p.Nav.Previous != "" || p.Nav.Next != ""
	return items, nil
}

// listHandlers returns the list page and the bulk-action endpoint.
func listHandlers[T any](c Config[T], lc listConfig[T], base string, query func(*http.Request, *gorm.DB) *gorm.DB, record func(*http.Request, *gorm.DB, Change) error, describe func(*T) string) (list, act http.HandlerFunc) {
	// render writes the list for the request's query string with an optional
	// action error.
	render := func(w http.ResponseWriter, r *http.Request, status int, message string) {
		w.Header().Set("Cache-Control", "no-store")
		if !c.Authorize(r, List, nil) {
			response.Error(w, 403)
			return
		}
		p := listPage{Title: c.Title, Base: base, CSRF: c.CSRFToken(r.Context()), Error: message, Index: c.index}
		// Show pending flash messages, such as a bulk action's result, when the
		// application installs them. Without a store Pop returns none.
		p.Messages, _ = flash.From(r.Context()).Pop(r.Context())
		q := query(r, c.DB)
		if q == nil {
			response.Error(w, 500)
			return
		}
		q, err := lc.apply(r, q, &p)
		if errors.Is(err, errBadList) {
			http.Error(w, err.Error(), 400)
			return
		} else if err != nil {
			response.Error(w, 500)
			return
		}
		pageRequest, err := paginate.Parse(r, paginate.Options{PerPage: lc.perPage, MaxPerPage: lc.perPage, Param: PageParam})
		if err != nil {
			response.Error(w, 400)
			return
		}
		p.OmitResultCount = c.OmitResultCount
		items, err := listItems[T](r, q, pageRequest, &p)
		switch {
		case errors.Is(err, paginate.ErrPageNotFound):
			response.Error(w, 404)
			return
		case err != nil:
			response.Error(w, 500)
			return
		}
		values := r.URL.Query()
		for _, f := range c.Fields {
			column := columnView{Label: f.Label}
			if lc.sortable[f.Name] != nil {
				column.SortURL, column.Sort = sortURL(values, f.Name, p.Order)
			}
			p.Columns = append(p.Columns, column)
		}
		visible := make([]*T, 0, len(items))
		for i := range items {
			obj := &items[i]
			if c.Authorize(r, View, obj) {
				visible = append(visible, obj)
			}
		}
		acLabels := map[string]map[int64]string{}
		for _, f := range c.Fields {
			if f.Autocomplete == nil {
				continue
			}
			backend := resolveAutocomplete(f.Autocomplete)
			if backend == nil {
				continue
			}
			var ids []int64
			sf := lc.schema.FieldsByName[f.Name]
			for _, obj := range visible {
				v, _ := sf.ValueOf(r.Context(), reflect.ValueOf(obj))
				if id, ok := int64Key(v); ok {
					ids = append(ids, id)
				}
			}
			labels, err := backend.labels(r, c.DB, ids)
			if err != nil {
				response.Error(w, 500)
				return
			}
			acLabels[f.Name] = labels
		}
		for _, obj := range visible {
			key, _ := lc.pk.ValueOf(r.Context(), reflect.ValueOf(obj))
			item := row{ID: fmt.Sprint(key)}
			for _, f := range c.Fields {
				v, _ := lc.schema.FieldsByName[f.Name].ValueOf(r.Context(), reflect.ValueOf(obj))
				if labels := acLabels[f.Name]; labels != nil {
					if id, ok := int64Key(v); ok {
						if lbl, found := labels[id]; found {
							item.Values = append(item.Values, lbl)
							continue
						}
					}
				}
				item.Values = append(item.Values, displayValue(v))
			}
			p.Rows = append(p.Rows, item)
		}
		for _, action := range lc.actions {
			if c.Authorize(r, action.Permission, nil) {
				p.Actions = append(p.Actions, actionView{Name: action.Name, Label: action.Label})
			}
		}
		p.ActionURL = base + "/actions"
		if raw := values.Encode(); raw != "" {
			p.ActionURL += "?" + raw
		}
		if err := (ui.Renderer{}).HTML(r.Context(), w, status, ui.Fragment(adminList(p))); err != nil && !ui.Committed(err) {
			response.Error(w, 500)
		}
	}
	list = func(w http.ResponseWriter, r *http.Request) { render(w, r, 200, "") }
	act = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		parsed, err := forms.Parse(r)
		if err != nil {
			response.Error(w, 400)
			return
		}
		name, err := single(parsed.Values, "action")
		if err != nil {
			response.Error(w, 400)
			return
		}
		index := slices.IndexFunc(lc.actions, func(a BulkAction[T]) bool { return a.Name == name })
		if index < 0 {
			response.Error(w, 400)
			return
		}
		action := lc.actions[index]
		if !c.Authorize(r, List, nil) || !c.Authorize(r, action.Permission, nil) {
			response.Error(w, 403)
			return
		}
		selected := parsed.Values["_selected"]
		if len(selected) == 0 {
			render(w, r, 422, "Select at least one record.")
			return
		}
		if len(selected) > lc.perPage {
			response.Error(w, 400)
			return
		}
		keys := make([]int64, 0, len(selected))
		for _, raw := range selected {
			key, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || key <= 0 {
				response.Error(w, 400)
				return
			}
			keys = append(keys, key)
		}
		slices.Sort(keys)
		keys = slices.Compact(keys)
		var count int
		err = database.Atomic(r.Context(), c.DB, func(tx *gorm.DB) error {
			q := query(r, tx)
			if q == nil {
				return fmt.Errorf("nil scope")
			}
			var objects []T
			// Lock in primary-key order so concurrent batches cannot deadlock.
			if err := q.Clauses(clause.Locking{Strength: "UPDATE"}).Where(clause.IN{Column: currentColumn(lc.pk), Values: anySlice(keys)}).Order(clause.OrderByColumn{Column: currentColumn(lc.pk)}).Find(&objects).Error; err != nil {
				return err
			}
			if len(objects) != len(keys) {
				return gorm.ErrRecordNotFound
			}
			pointers := make([]*T, len(objects))
			labels := make(map[int64]string, len(objects))
			for i := range objects {
				if !c.Authorize(r, action.Permission, &objects[i]) {
					return errDenied
				}
				pointers[i] = &objects[i]
				// Describe rows before Run, which may change or delete them.
				key, _ := lc.pk.ValueOf(r.Context(), reflect.ValueOf(&objects[i]))
				labels[reflect.ValueOf(key).Convert(reflect.TypeFor[int64]()).Int()] = describe(&objects[i])
			}
			count = len(pointers)
			if err := action.Run(r, tx, pointers); err != nil {
				return err
			}
			if c.recordBatch != nil {
				changes := make([]Change, len(keys))
				for i, key := range keys {
					changes[i] = Change{Slug: c.Slug, Action: action.Permission, BulkAction: action.Name, Key: key, Label: labels[key]}
				}
				if err := c.recordBatch(r, tx, changes); err != nil {
					return fmt.Errorf("admin record: %w", err)
				}
			} else {
				for _, key := range keys {
					if err := record(r, tx, Change{Action: action.Permission, BulkAction: action.Name, Key: key, Label: labels[key]}); err != nil {
						return err
					}
				}
			}
			return nil
		})
		var formErr actionError
		switch {
		case err == nil:
		case errors.Is(err, errDenied):
			response.Error(w, 403)
			return
		case errors.Is(err, gorm.ErrRecordNotFound):
			response.Error(w, 404)
			return
		case errors.As(err, &formErr):
			render(w, r, 422, formErr.FormError())
			return
		default:
			response.Error(w, 500)
			return
		}
		noun := "records"
		if count == 1 {
			noun = "record"
		}
		// The message is shown when the application installs flash messages.
		_ = flash.From(r.Context()).Success(r.Context(), fmt.Sprintf("%s: %d %s.", action.Label, count, noun))
		target := base + "/"
		if raw := r.URL.Query().Encode(); raw != "" {
			target += "?" + raw
		}
		_ = response.Redirect(w, r, target)
	}
	return list, act
}

func anySlice(keys []int64) []any {
	out := make([]any, len(keys))
	for i, k := range keys {
		out[i] = k
	}
	return out
}
