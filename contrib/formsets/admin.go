package formsets

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	field "github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// AdminConfig adapts an explicit child formset to a parent admin page. Extra
// blank rows are ignored unless filled. The parent key/FK never come from POST.
type AdminConfig[P, T any] struct {
	Set         Config[T]
	ForeignKey  string
	Label       string
	Extra       int
	ParentScope func(*http.Request, *gorm.DB) *gorm.DB
	Widgets     map[string]field.FieldProps
}
type inlineRow struct {
	ID, Version string
	Index       int
	Controls    []field.FieldProps
	Delete      bool
	Error       string
}
type inlinePage struct {
	Label, Prefix string
	Rows          []inlineRow
	AllowDelete   bool
	Error         string
}

type inlineField struct {
	column  *schema.Field
	input   string
	control field.FieldProps
}

type inlineDefinition[T any] struct {
	set      *Set[T]
	parentPK *schema.Field
	fields   []inlineField
}

func (c AdminConfig[P, T]) definition(db *gorm.DB) (*inlineDefinition[T], error) {
	if c.ParentScope == nil || c.Extra < 0 {
		return nil, fmt.Errorf("inline requires parent scope and nonnegative extra rows")
	}
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(new(P)); err != nil {
		return nil, err
	}
	if len(stmt.Schema.PrimaryFields) != 1 {
		return nil, fmt.Errorf("one parent primary key required")
	}
	// New only needs schema metadata. Never retain the first request's
	// statement, transaction, or session-specific callbacks in the definition.
	cfg := *db.Config
	cfg.ConnPool, cfg.Logger, cfg.NowFunc = nil, nil, nil
	c.Set.IgnoreEmptyNew = true
	set, err := New[T](&gorm.DB{Config: &cfg}, c.Set)
	if err != nil {
		return nil, err
	}
	d := &inlineDefinition[T]{set: set, parentPK: stmt.Schema.PrimaryFields[0]}
	for _, f := range set.config.Model.Fields {
		sf := set.schema.FieldsByName[f.Name]
		name := f.Input
		if name == "" {
			name = sf.DBName
		}
		control := c.Widgets[f.Name]
		dt := sf.GORMDataType
		if dt == "" {
			dt = sf.DataType
		}
		if control.Type == "" {
			switch dt {
			case schema.Bool:
				control.Type = "checkbox"
			case schema.Int, schema.Uint, schema.Float:
				control.Type = "number"
			default:
				control.Type = "text"
			}
		}
		if control.Step == "" && control.Type == "number" && dt == schema.Float {
			control.Step = "any"
		}
		if control.Label == "" {
			control.Label = f.Name
		}
		control.MaxLength = f.MaxRunes
		control.Required = f.Required
		d.fields = append(d.fields, inlineField{sf, name, control})
	}
	return d, nil
}

// AdminInline builds a reusable editor. Only submitted rows are parsed and
// validated. Database rows populate the controls directly.
func AdminInline[P, T any](c AdminConfig[P, T]) admin.Inline[P] {
	// GORM shares parsed schema pointers across sessions and transactions
	// from the same database. Keep one entry so switching databases or naming
	// strategies cannot reuse unrelated metadata or grow an unbounded cache.
	var mu sync.Mutex
	var cached *inlineDefinition[T]
	definition := func(db *gorm.DB) (*inlineDefinition[T], error) {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(new(T)); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if cached != nil && cached.set.schema == stmt.Schema {
			return cached, nil
		}
		d, err := c.definition(db)
		if err == nil {
			cached = d
		}
		return d, err
	}
	collection := func(r *http.Request, parent *P, d *inlineDefinition[T]) Collection[T] {
		id, _ := d.parentPK.ValueOf(r.Context(), reflect.ValueOf(parent))
		scope := func(tx *gorm.DB) *gorm.DB { return c.ParentScope(r, tx) }
		return inlineCollection[P, T](id, c.ForeignKey, scope, d.parentPK.DBName, d.set.schema.FieldsByName[c.ForeignKey])
	}
	return admin.Inline[P]{Save: func(r *http.Request, tx *gorm.DB, parent *P, values url.Values) error {
		d, err := definition(tx)
		if err != nil {
			return err
		}
		set := *d.set
		set.db = tx
		if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); ok {
			set.form, err = set.form.InTransaction(tx)
			if err != nil {
				return err
			}
		}
		_, err = set.Bind(values).Save(r.Context(), collection(r, parent, d))
		return err
	}, Render: func(r *http.Request, db *gorm.DB, parent *P, submitted url.Values, saveErr error) (ui.Content, error) {
		d, err := definition(db)
		if err != nil {
			return ui.Content{}, err
		}
		set := d.set
		p := inlinePage{Label: c.Label, Prefix: set.config.Prefix, AllowDelete: set.config.AllowDelete}
		if p.Label == "" {
			p.Label = p.Prefix
		}
		var rows []T
		var validation *Errors
		errors.As(saveErr, &validation)
		if submitted == nil {
			q := collection(r, parent, d).Scope(db.Model(new(T)))
			if q == nil {
				return ui.Content{}, fmt.Errorf("invalid child scope")
			}
			// One extra record detects collections too large for the configured editor.
			if err := q.Order(clause.OrderByColumn{Column: clause.Column{Name: set.schema.PrimaryFields[0].DBName}}).Limit(set.config.MaxForms + 1).Find(&rows).Error; err != nil {
				return ui.Content{}, err
			}
			if len(rows) > set.config.MaxForms {
				return ui.Content{}, fmt.Errorf("collection exceeds configured editor limit")
			}
			extra := min(c.Extra, set.config.MaxForms-len(rows))
			p.Rows = make([]inlineRow, len(rows)+extra)
		} else if validation != nil {
			// Save already validated the submission. Still bound the row count
			// before allocating, even when redisplaying a wrapped validation error.
			n, _ := set.submittedCount(submitted)
			p.Rows = make([]inlineRow, n)
		} else {
			bound := set.Bind(submitted)
			validation = bound.Errors()
			p.Rows = make([]inlineRow, bound.Len())
		}
		if validation != nil && len(validation.General) > 0 {
			p.Error = validation.General[0]
		}
		for i := range p.Rows {
			prefix := p.Prefix + "-" + strconv.Itoa(i) + "-"
			out := &p.Rows[i]
			out.Index = i
			var item reflect.Value
			if i < len(rows) {
				item = reflect.ValueOf(&rows[i])
				id, _ := set.schema.PrimaryFields[0].ValueOf(r.Context(), item)
				out.ID = fmt.Sprint(id)
				out.Version = set.form.Version(r.Context(), &rows[i])
			} else if submitted != nil {
				out.ID = submitted.Get(prefix + "id")
				out.Version = submitted.Get(prefix + "_version")
				out.Delete = inlineChecked(submitted.Get(prefix + "DELETE"))
			}
			var rowErrors map[string]string
			if validation != nil {
				rowErrors = validation.Rows[i]
				for _, key := range []string{"", "id", "_version", "DELETE"} {
					if msg := rowErrors[key]; msg != "" {
						out.Error = msg
					}
				}
			}
			out.Controls = make([]field.FieldProps, len(d.fields))
			for j, f := range d.fields {
				control := f.control
				control.ID = prefix + f.input
				control.Name = control.ID
				if item.IsValid() {
					v, _ := f.column.ValueOf(r.Context(), item)
					control.Value = inlineValue(v)
				} else {
					control.Value = submitted.Get(control.Name)
				}
				control.Checked = inlineChecked(control.Value)
				// Blank extras are optional until any field is filled.
				control.Required = control.Required && out.ID != ""
				if validation != nil {
					control.Error = rowErrors[f.input]
				}
				out.Controls[j] = control
			}
		}
		return ui.Fragment(inlineEditor(p)), nil
	}}
}

func inlineChecked(value string) bool {
	return value == "true" || value == "on" || value == "1"
}

func inlineValue(v any) string {
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return ""
		}
		v = rv.Elem().Interface()
	}
	return fmt.Sprint(v)
}
