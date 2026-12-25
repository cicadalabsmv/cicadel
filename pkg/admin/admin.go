// Package admin provides explicit-field, permission-checked model administration.
// Mount behind authenticated session and CSRF middleware. Permissions deny by default.
package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	widget "github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

type Action string

const (
	List   Action = "list"
	View   Action = "view"
	Create Action = "create"
	Update Action = "update"
	Delete Action = "delete"
)

type Field struct {
	Name, Label string
	Required    bool
	MaxLength   int
	Widget      string
	Step        string
	Choices     []forms.Choice
	// ReadOnly displays the field in the list and on the edit page without
	// accepting submitted values. Read-only fields may name primary keys,
	// generated timestamps and non-editable columns; they are omitted from
	// create forms and from Change.Fields, and submitted values for them are
	// ignored.
	ReadOnly bool
	// Autocomplete renders a searchable selector for this integer foreign-key
	// field, shows related labels on lists and forms, and validates submitted
	// values inside the save transaction with a SHARE lock. Create with
	// Site.Autocomplete or NewAutocomplete.
	Autocomplete *Autocomplete
}

// Inline implementations render and save related rows with the parent's transaction.
// Optional packages can provide these callbacks without a core dependency on them.
type Inline[T any] struct {
	Render func(*http.Request, *gorm.DB, *T, url.Values, error) (ui.Content, error)
	Save   func(*http.Request, *gorm.DB, *T, url.Values) error
}
type Config[T any] struct {
	DB   *gorm.DB
	Slug string
	// PermissionModel enables app_model.add/change/delete/view permissions in
	// addition to the released slug.create/update/delete/view admin grants.
	// When set, object access needs an explicit Authorize decision.
	PermissionModel string
	Fields          []Field
	Authorize       func(*http.Request, Action, *T) bool
	Scope           func(*http.Request, *gorm.DB) *gorm.DB
	CSRFToken       func(context.Context) string
	Model           model.Config[T]
	Seed            func(*http.Request) T
	Inlines         []Inline[T]

	// List behavior. The zero values keep a list of DefaultPerPage rows per
	// page ordered by primary key, with no search, filters or bulk actions.

	// Search names string fields or dot-separated relation paths (for example
	// "Category.Name", up to MaxSearchDepth hops). Every whitespace-separated
	// term in the SearchParam query must match one of the targets.
	Search []string
	// SearchMode controls matching for both the list and its autocomplete
	// endpoint. The default is case-insensitive substring search.
	SearchMode SearchMode
	// Filters offer equality filters selected through query parameters.
	Filters []Filter
	// Ordering names the fields the list may be ordered by through OrderParam.
	// Listed display fields get sort links in the table header.
	Ordering []string
	// DefaultOrder is the ordering without OrderParam: the primary key or an
	// Ordering field name, prefixed with "-" for descending. Default: primary
	// key ascending.
	DefaultOrder string
	// PerPage is the list page size, from 1 to MaxPerPage. Default DefaultPerPage.
	PerPage int
	// OmitResultCount fetches one extra row instead of counting all matches.
	// Lists show only Previous and Next links and omit the result total.
	OmitResultCount bool
	// Actions run on the rows selected in the list. See DeleteSelected.
	Actions []BulkAction[T]

	// Record, when set, is called for every create, update, delete and every
	// row of a bulk action, inside the transaction that makes the change and
	// after it succeeds. An error rolls the change back and answers 500, so a
	// change is never committed without its record. Read the acting user from
	// the request (for example accounts.CurrentUser) to attribute it.
	Record func(r *http.Request, tx *gorm.DB, change Change) error

	// Title names the model on its pages and on the site index. Default: Slug.
	Title string
	// Label describes an object in change records and history, so entries stay
	// readable after the object is deleted. Default: the first Field's value.
	// Labels are cut to MaxLabelRunes.
	Label func(*T) string
	// History, when set, adds a history page at /admin/<slug>/<id>/history
	// listing the object's entries from the log, and links to it from the edit
	// page. Set Record to History.Record so changes reach the log. Register sets
	// both for every model of a Site.
	History *Log

	// index is the Site index URL, set by Register; pages link to it.
	index string
	// site is the Site registering this Config, set by Register.
	site *Site
	// scriptURL overrides the htmx script URL on pages with autocomplete.
	scriptURL string
	// recordBatch optionally batches bulk-action audit log inserts in one SQL statement.
	recordBatch func(r *http.Request, tx *gorm.DB, changes []Change) error
}

type adminRequestKey struct{}

// MaxLabelRunes bounds Change.Label.
const MaxLabelRunes = 200

// Change describes one committed admin change for Config.Record.
type Change struct {
	// Slug is the Config.Slug of the changed model.
	Slug string
	// Action is Create, Update or Delete, or a bulk action's Permission.
	Action Action
	// BulkAction is the bulk action's Name, or empty for single-object pages.
	BulkAction string
	// Key is the changed row's primary key.
	Key int64
	// Fields lists the Config.Fields that changed: every field on create, the
	// fields whose values differ on update (empty when none did), and nil for
	// deletes and bulk actions. Inline changes are not listed.
	Fields []string
	// Label describes the object (Config.Label), taken after a create or update
	// and before a delete.
	Label string
}
type row struct {
	ID     string
	Values []string
}
type readOnlyField struct {
	Name, Label, Value string
}

type formItem struct {
	Control      *widget.FieldProps
	ReadOnly     *readOnlyField
	Autocomplete *autocompleteFieldView
}

type page struct {
	Title, Base, CSRF, ID, Error, Version, Index, History, ScriptURL string
	Fields                                                           []Field
	Items                                                            []formItem
	Inlines                                                          []ui.Content
}

func (p page) scripts() ui.Content {
	if p.ScriptURL == "" {
		return ui.Content{}
	}
	return ui.Script(ui.ScriptProps{Src: p.ScriptURL, Defer: true})
}

func (a autocompleteFieldView) describedBy() string {
	if a.Error == "" {
		return ""
	}
	return a.ID + "-error"
}

var errDenied = errors.New("admin authorization denied")

func Routes[T any](c Config[T]) ([]urls.Route, error) {
	routes, _, err := buildRoutes(c)
	return routes, err
}

func buildRoutes[T any](c Config[T]) ([]urls.Route, autocompleteBackend, error) {
	if c.DB == nil || c.Authorize == nil || c.Scope == nil || c.CSRFToken == nil || len(c.Fields) == 0 || !slugPattern.MatchString(c.Slug) {
		return nil, nil, fmt.Errorf("admin requires database, slug, fields, authorization, scope and CSRF")
	}
	stmt := &gorm.Statement{DB: c.DB}
	if err := stmt.Parse(new(T)); err != nil {
		return nil, nil, err
	}
	s := stmt.Schema
	if len(s.PrimaryFields) != 1 {
		return nil, nil, fmt.Errorf("admin change, delete and history routes require one integer primary key; composite primary keys are unsupported")
	}
	pk := s.PrimaryFields[0]
	if fieldDataType(pk) != schema.Int && fieldDataType(pk) != schema.Uint {
		return nil, nil, fmt.Errorf("admin requires integer primary key")
	}
	c.Fields = append([]Field(nil), c.Fields...)
	c.Model.Fields = append([]model.Field(nil), c.Model.Fields...)
	seenFields := map[string]bool{}
	editableFields := make([]Field, 0, len(c.Fields))
	for i := range c.Fields {
		f := &c.Fields[i]
		if f.Label == "" {
			f.Label = f.Name
		}
		if seenFields[f.Name] {
			return nil, nil, fmt.Errorf("duplicate admin field %s", f.Name)
		}
		seenFields[f.Name] = true
		sf := s.FieldsByName[f.Name]
		if sf == nil || sf.DBName == "" {
			return nil, nil, fmt.Errorf("unknown admin field %s", f.Name)
		}
		if f.ReadOnly {
			if f.Required {
				return nil, nil, fmt.Errorf("read-only admin field %s cannot be required", f.Name)
			}
			if f.Autocomplete != nil {
				return nil, nil, fmt.Errorf("read-only admin field %s cannot use autocomplete", f.Name)
			}
			if len(f.Choices) > 0 {
				return nil, nil, fmt.Errorf("read-only admin field %s cannot set choices", f.Name)
			}
			continue
		}
		if f.Autocomplete != nil {
			if len(f.Choices) > 0 {
				return nil, nil, fmt.Errorf("admin field %s cannot set both Choices and Autocomplete", f.Name)
			}
			if fieldDataType(sf) != schema.Int && fieldDataType(sf) != schema.Uint {
				return nil, nil, fmt.Errorf("admin autocomplete field %s must be an integer column", f.Name)
			}
			ac := f.Autocomplete
			if ac.site != nil {
				if c.site == nil || ac.site != c.site {
					return nil, nil, fmt.Errorf("admin field %s autocomplete belongs to a different site", f.Name)
				}
				if !slugPattern.MatchString(ac.targetSlug) {
					return nil, nil, fmt.Errorf("admin field %s autocomplete has invalid slug %q", f.Name, ac.targetSlug)
				}
			} else if ac.backend == nil {
				return nil, nil, fmt.Errorf("admin field %s has uninitialized autocomplete", f.Name)
			}
		}
		editableFields = append(editableFields, *f)
	}
	if len(editableFields) == 0 {
		return nil, nil, fmt.Errorf("admin requires at least one editable field")
	}
	if c.Title == "" {
		c.Title = c.Slug
	}
	label := c.Label
	if label == nil {
		first := s.FieldsByName[c.Fields[0].Name]
		label = func(obj *T) string {
			if first == nil {
				return ""
			}
			v, _ := first.ValueOf(context.Background(), reflect.ValueOf(obj))
			return displayValue(v)
		}
	}
	describe := func(obj *T) string {
		text := strings.ToValidUTF8(label(obj), "\uFFFD")
		if utf8.RuneCountInString(text) > MaxLabelRunes {
			text = string([]rune(text)[:MaxLabelRunes])
		}
		return text
	}
	// Display and binding use the same editable allowlist, with optional explicit parsers/checks.
	if len(c.Model.Fields) > 0 && len(c.Model.Fields) != len(editableFields) {
		return nil, nil, fmt.Errorf("admin model and display fields must match")
	}
	for i, f := range editableFields {
		if len(c.Model.Fields) < len(editableFields) {
			c.Model.Fields = append(c.Model.Fields, model.Field{Name: f.Name, Input: f.Name, Required: f.Required, MaxRunes: f.MaxLength})
		} else if c.Model.Fields[i].Name != f.Name {
			return nil, nil, fmt.Errorf("admin model and display field order must match")
		}
	}
	// Force consistent request names while retaining configured validators.
	for i, f := range editableFields {
		c.Model.Fields[i].Input = f.Name
		c.Model.Fields[i].Required = c.Model.Fields[i].Required || f.Required
		if c.Model.Fields[i].MaxRunes == 0 {
			c.Model.Fields[i].MaxRunes = f.MaxLength
		}
		if len(f.Choices) > 0 {
			choices := make(map[string]struct{}, len(f.Choices))
			for _, choice := range f.Choices {
				choices[choice.Value] = struct{}{}
			}
			previous := c.Model.Fields[i].Check
			name := f.Name
			c.Model.Fields[i].Check = func(ctx context.Context, tx *gorm.DB, value any) error {
				if _, found := choices[fmt.Sprint(value)]; !found {
					return model.Errors{name: "Select an available choice."}
				}
				if previous != nil {
					return previous(ctx, tx, value)
				}
				return nil
			}
		}
		if f.Autocomplete != nil {
			ac := f.Autocomplete
			previous := c.Model.Fields[i].Check
			name := f.Name
			c.Model.Fields[i].Check = func(ctx context.Context, tx *gorm.DB, value any) error {
				rv := reflect.ValueOf(value)
				if rv.IsValid() && rv.Kind() == reflect.Pointer && rv.IsNil() {
					if previous != nil {
						return previous(ctx, tx, value)
					}
					return nil
				}
				req, _ := ctx.Value(adminRequestKey{}).(*http.Request)
				backend := resolveAutocomplete(ac)
				if backend == nil {
					return fmt.Errorf("admin autocomplete target %q is unavailable", ac.targetSlug)
				}
				targetID, ok := int64Key(value)
				if !ok {
					return model.Errors{name: "Select an available related record."}
				}
				if err := backend.check(req, tx, name, targetID); err != nil {
					return err
				}
				if previous != nil {
					return previous(ctx, tx, value)
				}
				return nil
			}
		}
	}
	lc, err := newListConfig(c, s)
	if err != nil {
		return nil, nil, err
	}
	baseForm, err := model.New[T](c.DB, c.Model)
	if err != nil {
		return nil, nil, err
	}
	for _, inline := range c.Inlines {
		if inline.Render == nil || inline.Save == nil {
			return nil, nil, fmt.Errorf("inline requires render and save callbacks")
		}
	}
	base := "/admin/" + c.Slug
	// record reports a committed-with-the-change entry to Config.Record.
	record := func(r *http.Request, tx *gorm.DB, change Change) error {
		if c.Record == nil {
			return nil
		}
		change.Slug = c.Slug
		if err := c.Record(r, tx, change); err != nil {
			return fmt.Errorf("admin record: %w", err)
		}
		return nil
	}
	query := func(r *http.Request, db *gorm.DB) *gorm.DB {
		return c.Scope(r, db.WithContext(r.Context()).Model(new(T)))
	}
	render := func(w http.ResponseWriter, r *http.Request, status int, p page) {
		if err := (ui.Renderer{}).HTML(r.Context(), w, status, ui.Fragment(adminPage(p))); err != nil && !ui.Committed(err) {
			response.Error(w, 500)
		}
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id := r.PathValue("id")
		p := page{Title: c.Title, Base: base, Fields: c.Fields, ID: id, CSRF: c.CSRFToken(r.Context()), Index: c.index}
		if id != "" && c.History != nil {
			p.History = base + "/" + id + "/history"
		}
		obj := new(T)
		action := Create
		var key int64
		if id != "" {
			parsedKey, parseErr := strconv.ParseInt(id, 10, 64)
			key = parsedKey
			if parseErr != nil || key <= 0 {
				response.Error(w, 404)
				return
			}
			action = Update
			if strings.HasSuffix(r.URL.Path, "/delete") {
				action = Delete
			}
		}
		values := url.Values{}
		readOnlyValues := map[string]string{}
		populateReadOnly := func(target *T) {
			for _, f := range c.Fields {
				if !f.ReadOnly {
					continue
				}
				v, _ := s.FieldsByName[f.Name].ValueOf(r.Context(), reflect.ValueOf(target))
				readOnlyValues[f.Name] = displayValue(v)
			}
		}
		if r.Method != http.MethodPost {
			if id != "" {
				q := query(r, c.DB)
				if q == nil {
					response.Error(w, 500)
					return
				}
				if err := q.First(obj, key).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						response.Error(w, 404)
					} else {
						response.Error(w, 500)
					}
					return
				}
			}
			authTarget := obj
			if action == Create {
				authTarget = nil
				if c.Seed != nil {
					*obj = c.Seed(r)
				}
			}
			if !c.Authorize(r, action, authTarget) {
				response.Error(w, 403)
				return
			}
			for _, f := range c.Fields {
				v, _ := s.FieldsByName[f.Name].ValueOf(r.Context(), reflect.ValueOf(obj))
				text := displayValue(v)
				if f.ReadOnly {
					readOnlyValues[f.Name] = text
					continue
				}
				if action == Create && f.Autocomplete != nil {
					if _, ok := int64Key(v); !ok {
						text = ""
					}
				}
				values.Set(f.Name, text)
			}
			p.Version = baseForm.Version(r.Context(), obj)
		}
		var saveErr error
		status := 200
		if r.Method == http.MethodPost {
			if action == Create && !c.Authorize(r, Create, nil) {
				response.Error(w, 403)
				return
			}
			parsed, e := forms.Parse(r)
			if e != nil {
				response.Error(w, 400)
				return
			}
			values = parsed.Values
			reqCtx := context.WithValue(r.Context(), adminRequestKey{}, r)
			saveErr = database.Atomic(r.Context(), c.DB, func(tx *gorm.DB) error {
				if action == Delete {
					var locked T
					q := query(r, tx)
					if q == nil {
						return fmt.Errorf("nil scope")
					}
					if err := q.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, key).Error; err != nil {
						return err
					}
					if !c.Authorize(r, Delete, &locked) {
						return errDenied
					}
					if err := baseForm.CheckVersion(r.Context(), &locked, values); err != nil {
						return err
					}
					if err := tx.Delete(&locked).Error; err != nil {
						return err
					}
					return record(r, tx, Change{Action: Delete, Key: key, Label: describe(&locked)})
				}
				var current T
				if action == Update {
					q := query(r, tx)
					if q == nil {
						return fmt.Errorf("nil scope")
					}
					if err := q.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, key).Error; err != nil {
						return err
					}
					if !c.Authorize(r, Update, &current) {
						return errDenied
					}
					*obj = current
				}
				saveOpts := model.SaveOptions[T]{
					Tx: tx,
					BeforeSave: func(ctx context.Context, tx *gorm.DB, proposed *T) error {
						if !c.Authorize(r, action, proposed) {
							return errDenied
						}
						return nil
					},
				}
				var saved *T
				if action == Create {
					var seed T
					if c.Seed != nil {
						seed = c.Seed(r)
					}
					saved, e = baseForm.Bind(values).CreateWithOptions(reqCtx, seed, saveOpts)
				} else {
					saveOpts.Locked = &current
					saved, e = baseForm.Bind(values).UpdateWithOptions(reqCtx, key, nil, saveOpts)
				}
				if e != nil {
					return e
				}
				for _, inline := range c.Inlines {
					if err := inline.Save(r, tx, saved, values); err != nil {
						return err
					}
				}
				*obj = *saved
				change := Change{Action: action, Key: key, Fields: []string{}, Label: describe(obj)}
				if action == Create {
					created, _ := pk.ValueOf(r.Context(), reflect.ValueOf(obj))
					change.Key = reflect.ValueOf(created).Convert(reflect.TypeFor[int64]()).Int()
				}
				for _, f := range c.Fields {
					if f.ReadOnly {
						continue
					}
					field := s.FieldsByName[f.Name]
					after, _ := field.ValueOf(r.Context(), reflect.ValueOf(obj))
					if action == Update {
						before, _ := field.ValueOf(r.Context(), reflect.ValueOf(&current))
						if reflect.DeepEqual(before, after) {
							continue
						}
					}
					change.Fields = append(change.Fields, f.Name)
				}
				return record(r, tx, change)
			})
			if saveErr == nil {
				_ = response.Redirect(w, r, base+"/")
				return
			}
			if errors.Is(saveErr, errDenied) {
				response.Error(w, 403)
				return
			}
			if errors.Is(saveErr, gorm.ErrRecordNotFound) {
				response.Error(w, 404)
				return
			}
			var validation model.Errors
			switch {
			case errors.Is(saveErr, model.ErrConflict):
				status = 409
				p.Error = "This record changed. Reload before saving."
			case errors.As(saveErr, &validation):
				status = 422
				p.Error = "Correct the invalid fields."
			default:
				// Optional inline packages expose safe form messages through this contract.
				if _, ok := saveErr.(interface{ FormError() string }); ok {
					status = 422
					p.Error = "Correct the related rows."
				} else {
					response.Error(w, 500)
					return
				}
			}
			p.Version = values.Get("_version")
			if action == Update {
				populateReadOnly(obj)
			}
		}
		var validation model.Errors
		errors.As(saveErr, &validation)
		hasAutocomplete := false
		for _, f := range c.Fields {
			if f.ReadOnly {
				if action == Create {
					continue
				}
				ro := readOnlyField{Name: f.Name, Label: f.Label, Value: readOnlyValues[f.Name]}
				p.Items = append(p.Items, formItem{ReadOnly: &ro})
				continue
			}
			if f.Autocomplete != nil {
				hasAutocomplete = true
				backend := resolveAutocomplete(f.Autocomplete)
				if backend == nil {
					response.Error(w, 500)
					return
				}
				resp, err := backend.search(r, c.DB, "", 1)
				if err != nil && !errors.Is(err, errDenied) {
					response.Error(w, 500)
					return
				}
				value := values.Get(f.Name)
				var selectedLabel string
				hasSelected := false
				if selID, err := strconv.ParseInt(value, 10, 64); err == nil && selID > 0 {
					for _, item := range resp.Results {
						if item.ID == selID {
							selectedLabel = item.Label
							hasSelected = true
							break
						}
					}
					if !hasSelected {
						lbl, ok, err := backend.label(r, c.DB, selID)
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
				endpoint := autocompleteEndpoint(f.Autocomplete, base, f.Name)
				q := url.Values{}
				q.Set("field", f.Name)
				if f.Required {
					q.Set("required", "true")
				}
				hxURL := endpoint + "?" + q.Encode()
				acView := autocompleteFieldView{
					ID:       f.Name,
					Name:     f.Name,
					Label:    f.Label,
					URL:      endpoint,
					HXURL:    hxURL,
					Required: f.Required,
					Error:    validation[f.Name],
					Options:  buildAutocompleteOptions(resp.Results, value, selectedLabel, hasSelected, f.Required),
				}
				p.Items = append(p.Items, formItem{Autocomplete: &acView})
				continue
			}
			kind := f.Widget
			multiline := false
			sf := s.FieldsByName[f.Name]
			if kind == "textarea" {
				kind = "text"
				multiline = true
			} else if kind == "" {
				switch fieldDataType(sf) {
				case schema.Bool:
					kind = "checkbox"
				case schema.Int, schema.Uint, schema.Float:
					kind = "number"
				default:
					kind = "text"
				}
			}
			step := f.Step
			if step == "" && kind == "number" && fieldDataType(sf) == schema.Float {
				step = "any"
			}
			value := values.Get(f.Name)
			ctrl := widget.FieldProps{ID: f.Name, Name: f.Name, Label: f.Label, Value: value, Type: kind, Step: step, Choices: f.Choices, Checked: value == "true" || value == "on" || value == "1", Required: f.Required, MaxLength: f.MaxLength, Multiline: multiline, Error: validation[f.Name]}
			p.Items = append(p.Items, formItem{Control: &ctrl})
		}
		if hasAutocomplete {
			if c.scriptURL != "" {
				p.ScriptURL = c.scriptURL
			} else {
				p.ScriptURL = htmx.ScriptPath
			}
		}
		for _, inline := range c.Inlines {
			var submitted url.Values
			if r.Method == http.MethodPost {
				submitted = values
			}
			content, e := inline.Render(r, c.DB, obj, submitted, saveErr)
			if e != nil {
				response.Error(w, 500)
				return
			}
			p.Inlines = append(p.Inlines, content)
		}
		render(w, r, status, p)
	}
	list, act := listHandlers(c, lc, base, query, record, describe)
	routes := []urls.Route{urls.Path("GET", base+"/", "admin:"+c.Slug+":list", list), urls.Path("POST", base+"/actions", "admin:"+c.Slug+":actions", act), urls.Path("GET", base+"/new", "admin:"+c.Slug+":new", handler), urls.Path("POST", base+"/new", "admin:"+c.Slug+":create", handler), urls.Path("GET", base+"/{id}", "admin:"+c.Slug+":edit", handler), urls.Path("POST", base+"/{id}", "admin:"+c.Slug+":update", handler), urls.Path("POST", base+"/{id}/delete", "admin:"+c.Slug+":delete", handler)}
	if c.History != nil {
		routes = append(routes, urls.Path("GET", base+"/{id}/history", "admin:"+c.Slug+":history", historyHandler(c, base, query)))
	}
	var modelAC autocompleteBackend
	if len(lc.search.targets) > 0 {
		modelAC = newModelAutocomplete[T](c.DB, s, lc.search, c.Scope, c.Authorize, describe, DefaultAutocompleteLimit)
		routes = append(routes, urls.Path("GET", base+"/autocomplete", "admin:"+c.Slug+":autocomplete", autocompleteHandler(func() autocompleteBackend { return modelAC }, c.DB, nil)))
	}
	for _, f := range c.Fields {
		if f.Autocomplete != nil && f.Autocomplete.site == nil {
			backend := f.Autocomplete.backend
			gate := func(r *http.Request) bool {
				return c.Authorize(r, Create, nil) || c.Authorize(r, Update, nil)
			}
			routes = append(routes, urls.Path("GET", base+"/autocomplete/"+f.Name, "admin:"+c.Slug+":autocomplete:"+f.Name, autocompleteHandler(func() autocompleteBackend { return backend }, c.DB, gate)))
		}
	}
	return routes, modelAC, nil
}
