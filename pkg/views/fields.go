package views

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

const (
	// DefaultRelatedLimit is the default maximum number of choices loaded by a
	// Related field selector.
	DefaultRelatedLimit = 200
	// MaxRelatedLimit bounds RelatedConfig.Limit.
	MaxRelatedLimit = 1000
	maxLabelRunes   = 200
)

// Field describes one explicitly allowlisted model field across forms, list
// tables, detail lists, search, filtering, and sorting. Unmentioned model
// columns are never bound or rendered by Resource[T].
type Field struct {
	// Name is the exported Go struct field name on T. Required.
	Name string
	// Input is the HTML form and query parameter name. Defaults to the GORM
	// column name (snake_case).
	Input string
	// Label is the human-readable label. Defaults to Name.
	Label string
	// Help is optional helper text displayed below the form input.
	Help string
	// Widget selects the HTML input widget ("text", "textarea", "select",
	// "checkbox", "radio", "date", "datetime-local", "time", "email", "url",
	// "number", "password", "search", "tel", "file", "hidden"). When empty, it
	// is inferred from Choices, Related, or the column type.
	Widget string
	// Step sets the HTML step attribute for numeric or temporal inputs (for
	// example "any" or "0.01"). Float columns using the "number" widget
	// default to "any" when Step is empty.
	Step string
	// Required enforces non-empty input during form binding.
	Required bool
	// MaxRunes bounds text input length during form binding and sets maxlength.
	MaxRunes int
	// Parse overrides scalar string-to-Go conversion for forms/model binding.
	Parse func(string) (any, error)
	// Check validates the bound value inside the save transaction.
	Check func(context.Context, *gorm.DB, any) error
	// ReadOnly renders the field in list/detail views (and disabled on edit)
	// without binding submitted form values. May reference primary keys or
	// generated timestamps.
	ReadOnly bool
	// Choices restricts selectable values in forms and filters and maps raw
	// values to human labels in list/detail views.
	Choices []forms.Choice
	// Format optionally formats the field value for list/detail display.
	Format func(any) string
	// Badge optionally renders the formatted value inside a kit.Badge with the
	// returned tone (an empty tone renders plain text).
	Badge func(any) kit.Tone
	// InList includes this field as a column in the list table (if no field sets
	// InList, all non-hidden fields are shown).
	InList bool
	// InDetail includes this field in the detail list (if no field sets InDetail,
	// all non-hidden fields are shown).
	InDetail bool
	// Searchable enables case-insensitive ILIKE search on this string column.
	Searchable bool
	// Filterable enables an allowlisted equality filter in SearchFilterBar.
	Filterable bool
	// Sortable enables ?o= ordering on this column.
	Sortable bool
	// Related configures scoped foreign-key choices, FOR SHARE validation, and
	// batch label loading on list/detail views without N+1 queries.
	Related *Related
}

// RelatedConfig configures a scoped foreign-key relation R for views.Field.
type RelatedConfig[R any] struct {
	// DB defaults to the owning ResourceConfig.DB when nil.
	DB *gorm.DB
	// Scope restricts selectable and displayable R rows for the request. Required.
	Scope Scope
	// Authorize optionally restricts which R rows may be selected or viewed.
	Authorize func(*http.Request, *R) bool
	// Label formats an R row for display. Defaults to the first string column
	// on R, or its primary key.
	Label func(*R) string
	// OrderBy optionally orders choices (field Name or DBName, optional "-" prefix).
	OrderBy string
	// Limit bounds choices loaded for form/filter dropdowns (1..MaxRelatedLimit).
	// Defaults to DefaultRelatedLimit.
	Limit int
}

// Related holds a validated foreign-key choice and batch-label loader for a
// views.Field. Construct with NewRelated or RelatedFor.
type Related struct {
	backend relatedBackend
	err     error
}

type relatedBackend interface {
	keyCompatible(sf *schema.Field) error
	choices(r *http.Request, fallback *gorm.DB) ([]forms.Choice, bool, error)
	label(r *http.Request, fallback *gorm.DB, rawKey string) (string, bool, error)
	labels(r *http.Request, fallback *gorm.DB, rawKeys []string) (map[string]string, error)
	check(r *http.Request, tx *gorm.DB, input string, value any) error
}

func (rel *Related) resolvedBackend() (relatedBackend, error) {
	if rel == nil {
		return nil, errors.New("views.Related: nil relation")
	}
	if rel.err != nil {
		return nil, rel.err
	}
	if rel.backend == nil {
		return nil, errors.New("views.Related: uninitialized relation")
	}
	return rel.backend, nil
}

// Choices returns the scoped, authorized choices for this relation.
func (rel *Related) Choices(r *http.Request, fallback *gorm.DB) ([]forms.Choice, bool, error) {
	b, err := rel.resolvedBackend()
	if err != nil {
		return nil, false, err
	}
	return b.choices(r, fallback)
}

// Label resolves the display label for rawKey if scoped and authorized.
func (rel *Related) Label(r *http.Request, fallback *gorm.DB, rawKey string) (string, bool, error) {
	b, err := rel.resolvedBackend()
	if err != nil {
		return "", false, err
	}
	return b.label(r, fallback, rawKey)
}

// Labels batch-resolves display labels for rawKeys in one query.
func (rel *Related) Labels(r *http.Request, fallback *gorm.DB, rawKeys []string) (map[string]string, error) {
	b, err := rel.resolvedBackend()
	if err != nil {
		return nil, err
	}
	return b.labels(r, fallback, rawKeys)
}

// Check validates value inside tx using a FOR SHARE lock and the relation's Scope/Authorize.
func (rel *Related) Check(r *http.Request, tx *gorm.DB, input string, value any) error {
	b, err := rel.resolvedBackend()
	if err != nil {
		return err
	}
	return b.check(r, tx, input, value)
}

func cloneFields(fields []Field) []Field {
	if len(fields) == 0 {
		return nil
	}
	out := make([]Field, len(fields))
	for i, f := range fields {
		f.Choices = slices.Clone(f.Choices)
		out[i] = f
	}
	return out
}

// NewRelated validates cfg and returns a reusable *Related descriptor.
func NewRelated[R any](cfg RelatedConfig[R]) (*Related, error) {
	if cfg.Scope == nil {
		return nil, fmt.Errorf("views.NewRelated: Scope is required")
	}
	limit := cfg.Limit
	if limit == 0 {
		limit = DefaultRelatedLimit
	}
	if limit < 1 || limit > MaxRelatedLimit {
		return nil, fmt.Errorf("views.NewRelated: Limit must be from 1 to %d", MaxRelatedLimit)
	}
	if reflect.TypeFor[R]().Kind() != reflect.Struct {
		return nil, fmt.Errorf("views.NewRelated: model type must be a struct")
	}
	var s *schema.Schema
	if cfg.DB != nil {
		stmt := &gorm.Statement{DB: cfg.DB}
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
		return nil, fmt.Errorf("views.NewRelated: related model requires one primary key")
	}
	pk := s.PrimaryFields[0]
	switch pk.FieldType.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.String:
	default:
		return nil, fmt.Errorf("views.NewRelated: unsupported primary key type %s", pk.FieldType)
	}

	orderCol := pk
	orderDesc := false
	if cfg.OrderBy != "" {
		name, desc := strings.CutPrefix(cfg.OrderBy, "-")
		f := s.FieldsByName[name]
		if f == nil {
			f = s.FieldsByDBName[name]
		}
		if f == nil || f.DBName == "" {
			return nil, fmt.Errorf("views.NewRelated: unknown OrderBy field %q", cfg.OrderBy)
		}
		orderCol = f
		orderDesc = desc
	}

	labelFn := cfg.Label
	if labelFn == nil {
		var first *schema.Field
		for _, f := range s.Fields {
			if f.DBName != "" && !f.PrimaryKey && fieldDataType(f) == schema.String {
				first = f
				break
			}
		}
		if first == nil {
			first = pk
		}
		labelFn = func(obj *R) string {
			v, _ := first.ValueOf(context.Background(), reflect.ValueOf(obj))
			return formatValue(v)
		}
	}
	describe := func(obj *R) string {
		text := strings.ToValidUTF8(labelFn(obj), "\uFFFD")
		if utf8.RuneCountInString(text) > maxLabelRunes {
			text = string([]rune(text)[:maxLabelRunes])
		}
		return text
	}

	return &Related{
		backend: &modelRelated[R]{
			db:        cfg.DB,
			schema:    s,
			pk:        pk,
			parsePK:   compilePrimaryKeyParser(pk),
			scope:     cfg.Scope,
			authorize: cfg.Authorize,
			describe:  describe,
			orderCol:  orderCol,
			orderDesc: orderDesc,
			limit:     limit,
		},
	}, nil
}

// RelatedFor constructs a *Related inline inside a Field literal. Any
// configuration error is surfaced by NewResource.
func RelatedFor[R any](cfg RelatedConfig[R]) *Related {
	rel, err := NewRelated(cfg)
	if err != nil {
		return &Related{err: err}
	}
	return rel
}

type modelRelated[R any] struct {
	db        *gorm.DB
	schema    *schema.Schema
	pk        *schema.Field
	parsePK   func(string) (any, bool)
	scope     Scope
	authorize func(*http.Request, *R) bool
	describe  func(*R) string
	orderCol  *schema.Field
	orderDesc bool
	limit     int
}

func (m *modelRelated[R]) conn(fallback *gorm.DB) *gorm.DB {
	if m.db != nil {
		return m.db
	}
	return fallback
}

func (m *modelRelated[R]) keyCompatible(sf *schema.Field) error {
	ft := sf.FieldType
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	if ft.Kind() != m.pk.FieldType.Kind() {
		return fmt.Errorf("related field %s type %s does not match target primary key %s", sf.Name, sf.FieldType, m.pk.FieldType)
	}
	return nil
}

func (m *modelRelated[R]) choices(r *http.Request, fallback *gorm.DB) ([]forms.Choice, bool, error) {
	db := m.conn(fallback)
	if db == nil {
		return nil, false, errors.New("views.Related: database required")
	}
	q := m.scope(r, gormquery.New(r.Context(), db).Model(new(R)))
	if q == nil {
		return nil, false, errors.New("views.Related: scope returned nil")
	}
	cols := []clause.OrderByColumn{{Column: currentColumn(m.orderCol), Desc: m.orderDesc}}
	if m.orderCol != m.pk {
		cols = append(cols, clause.OrderByColumn{Column: currentColumn(m.pk)})
	}
	var rows []R
	if err := q.Order(clause.OrderBy{Columns: cols}).Limit(m.limit + 1).Find(&rows).Error; err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > m.limit
	if hasMore {
		rows = rows[:m.limit]
	}
	out := make([]forms.Choice, 0, len(rows))
	for i := range rows {
		if m.authorize != nil && !m.authorize(r, &rows[i]) {
			continue
		}
		v, _ := m.pk.ValueOf(r.Context(), reflect.ValueOf(&rows[i]))
		key := formatValue(v)
		if key == "" {
			continue
		}
		out = append(out, forms.Choice{Value: key, Label: m.describe(&rows[i])})
	}
	return out, hasMore, nil
}

func (m *modelRelated[R]) label(r *http.Request, fallback *gorm.DB, rawKey string) (string, bool, error) {
	id, ok := m.parsePK(rawKey)
	if !ok {
		return "", false, nil
	}
	db := m.conn(fallback)
	if db == nil {
		return "", false, errors.New("views.Related: database required")
	}
	q := m.scope(r, gormquery.New(r.Context(), db).Model(new(R)))
	if q == nil {
		return "", false, errors.New("views.Related: scope returned nil")
	}
	var row R
	if err := q.Where(pkEq(m.pk, id)).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	if m.authorize != nil && !m.authorize(r, &row) {
		return "", false, nil
	}
	return m.describe(&row), true, nil
}

func (m *modelRelated[R]) labels(r *http.Request, fallback *gorm.DB, rawKeys []string) (map[string]string, error) {
	if len(rawKeys) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(rawKeys))
	parsed := make([]any, 0, len(rawKeys))
	for _, raw := range rawKeys {
		if raw == "" {
			continue
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		id, ok := m.parsePK(raw)
		if !ok {
			continue
		}
		seen[raw] = struct{}{}
		parsed = append(parsed, id)
	}
	if len(parsed) == 0 {
		return nil, nil
	}
	db := m.conn(fallback)
	if db == nil {
		return nil, errors.New("views.Related: database required")
	}
	q := m.scope(r, gormquery.New(r.Context(), db).Model(new(R)))
	if q == nil {
		return nil, errors.New("views.Related: scope returned nil")
	}
	var rows []R
	if err := q.Where(clause.IN{Column: currentColumn(m.pk), Values: parsed}).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for i := range rows {
		if m.authorize != nil && !m.authorize(r, &rows[i]) {
			continue
		}
		v, _ := m.pk.ValueOf(r.Context(), reflect.ValueOf(&rows[i]))
		if k := formatValue(v); k != "" {
			out[k] = m.describe(&rows[i])
		}
	}
	return out, nil
}

func (m *modelRelated[R]) check(r *http.Request, tx *gorm.DB, input string, value any) error {
	rv := reflect.ValueOf(value)
	if !rv.IsValid() {
		return model.Errors{input: "Select an available related record."}
	}
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	raw := formatValue(rv.Interface())
	id, ok := m.parsePK(raw)
	if !ok {
		return model.Errors{input: "Select an available related record."}
	}
	q := m.scope(r, gormquery.New(r.Context(), tx).Model(new(R)))
	if q == nil {
		return errors.New("views.Related: scope returned nil")
	}
	var row R
	if err := q.Clauses(clause.Locking{Strength: "SHARE"}).Where(pkEq(m.pk, id)).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.Errors{input: "Select an available related record."}
		}
		return err
	}
	if m.authorize != nil && !m.authorize(r, &row) {
		return model.Errors{input: "Select an available related record."}
	}
	return nil
}

// BuildFieldProps converts field descriptors, form values, and validation errors
// into ui/form.FieldProps suitable for ui/form.Field or ui/kit.ModelForm.
func BuildFieldProps(fields []Field, values url.Values, errs model.Errors) []form.FieldProps {
	if len(fields) == 0 {
		return nil
	}
	out := make([]form.FieldProps, 0, len(fields))
	for _, f := range fields {
		input := f.Input
		if input == "" {
			input = schema.NamingStrategy{}.ColumnName("", f.Name)
		}
		if input == "" {
			input = f.Name
		}
		label := f.Label
		if label == "" {
			label = f.Name
		}
		if label == "" {
			label = input
		}
		errMsg := ""
		if errs != nil {
			errMsg = errs[input]
			if errMsg == "" && f.Name != "" {
				errMsg = errs[f.Name]
			}
		}
		var vals []string
		var val string
		if values != nil {
			if raw, ok := values[input]; ok {
				vals = append([]string(nil), raw...)
				if len(raw) > 0 {
					val = raw[0]
				}
			}
		}
		widgetType, multiline := resolveWidgetProps(f)
		p := form.FieldProps{
			ID:        "field-" + input,
			Name:      input,
			Label:     label,
			Value:     val,
			Values:    vals,
			Error:     errMsg,
			Type:      widgetType,
			Step:      f.Step,
			Required:  f.Required && !f.ReadOnly,
			Multiline: multiline,
			MaxLength: f.MaxRunes,
			Help:      f.Help,
			Choices:   append([]forms.Choice(nil), f.Choices...),
			Checked:   val == "on" || val == "true" || val == "1",
			Disabled:  f.ReadOnly,
		}
		out = append(out, p)
	}
	return out
}

func resolveWidgetProps(f Field) (typ string, multiline bool) {
	switch f.Widget {
	case "textarea":
		return "text", true
	case "":
		if len(f.Choices) > 0 || f.Related != nil {
			return "select", false
		}
		return "text", false
	default:
		return f.Widget, false
	}
}

func validateWidget(widget string) error {
	switch widget {
	case "", "text", "textarea", "password", "email", "number", "search", "tel", "url", "select", "checkbox", "radio", "date", "datetime-local", "time", "file", "hidden":
		return nil
	default:
		return fmt.Errorf("views: unsupported field widget %q", widget)
	}
}

func fieldDataType(sf *schema.Field) schema.DataType {
	if sf == nil {
		return ""
	}
	if sf.GORMDataType != "" {
		return sf.GORMDataType
	}
	return sf.DataType
}

func inferWidget(sf *schema.Field) string {
	if sf == nil {
		return "text"
	}
	switch fieldDataType(sf) {
	case schema.Bool:
		return "checkbox"
	case schema.Int, schema.Uint, schema.Float:
		return "number"
	default:
		return "text"
	}
}

func inferStep(sf *schema.Field, widget string) string {
	if widget == "number" && fieldDataType(sf) == schema.Float {
		return "any"
	}
	return ""
}

func fieldsFromModelConfig(s *schema.Schema, modelFields []model.Field) []Field {
	out := make([]Field, 0, len(modelFields))
	for _, mf := range modelFields {
		sf := s.FieldsByName[mf.Name]
		input := mf.Input
		if input == "" && sf != nil {
			input = sf.DBName
		}
		widget := inferWidget(sf)
		out = append(out, Field{
			Name:     mf.Name,
			Input:    input,
			Label:    mf.Name,
			Required: mf.Required,
			MaxRunes: mf.MaxRunes,
			Widget:   widget,
			Step:     inferStep(sf, widget),
		})
	}
	return out
}

func currentColumn(f *schema.Field) clause.Column {
	return clause.Column{Table: clause.CurrentTable, Name: f.DBName}
}

func displayFieldValue(val any) string {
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
	if b, ok := val.(bool); ok {
		if b {
			return "Yes"
		}
		return "No"
	}
	if t, ok := val.(time.Time); ok {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("2006-01-02 15:04")
	}
	return formatValue(val)
}

func formatInputValue(val any, widget string) string {
	if val == nil {
		return ""
	}
	if widget == "date" || widget == "datetime-local" {
		if t, ok := derefTime(val); ok {
			if t.IsZero() {
				return ""
			}
			if widget == "date" {
				return t.UTC().Format("2006-01-02")
			}
			return t.UTC().Format("2006-01-02T15:04")
		}
	}
	return formatValue(val)
}

func derefTime(val any) (time.Time, bool) {
	if val == nil {
		return time.Time{}, false
	}
	rv := reflect.ValueOf(val)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return time.Time{}, false
		}
		rv = rv.Elem()
	}
	t, ok := rv.Interface().(time.Time)
	return t, ok
}

var timeType = reflect.TypeFor[time.Time]()

func isTimeFieldType(ft reflect.Type) bool {
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	return ft == timeType
}

func compileDateTimeParser(ft reflect.Type, widget string) func(string) (any, error) {
	isPtr := ft.Kind() == reflect.Pointer
	return func(raw string) (any, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			if isPtr {
				return (*time.Time)(nil), nil
			}
			return time.Time{}, nil
		}
		var layouts []string
		if widget == "date" {
			layouts = []string{"2006-01-02", time.RFC3339Nano}
		} else {
			layouts = []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02", time.RFC3339Nano}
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

func choiceLabel(choices []forms.Choice, raw string) (string, bool) {
	for _, c := range choices {
		if c.Value == raw {
			return c.Label, true
		}
	}
	return "", false
}

func withBlankChoiceIfNeeded(choices []forms.Choice, required bool, currentValue string) []forms.Choice {
	if slices.ContainsFunc(choices, func(c forms.Choice) bool { return c.Value == "" }) {
		return choices
	}
	if !required || currentValue == "" {
		out := make([]forms.Choice, 0, len(choices)+1)
		out = append(out, forms.Choice{Value: "", Label: "—"})
		out = append(out, choices...)
		return out
	}
	return choices
}
