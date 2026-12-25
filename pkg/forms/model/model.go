// Package model binds explicitly allowed GORM model fields and persists them in
// PostgreSQL transactions. HTTP authorization and CSRF remain caller concerns.
package model

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Errors contains safe display messages. The empty key denotes a form-wide error.
// Only explicitly returned Errors and built-in messages are shown to users.
type Errors map[string]string

func (e Errors) Error() string { return "form validation failed" }

// Field names an exported Go field, never a client-supplied database column.
// Parse overrides scalar conversion; its result must have exactly the Go field's
// type. Check runs inside the save transaction and can enforce scoped choices.
// Return Errors to display validation messages; other errors abort as operational
// failures. Check and hooks must use tx for all database work.
type Field struct {
	Name     string
	Input    string
	Required bool
	MaxRunes int
	Parse    func(string) (any, error)
	Check    func(context.Context, *gorm.DB, any) error
}

// Config is immutable after New. Hooks run within the transaction, after binding
// (BeforeSave) and after persistence (AfterSave). An error rolls back everything.
// Hooks are trusted application code; BeforeSave may set server-owned fields.
// Schedule external effects such as email with database.OnCommit(tx, ...) so
// they run only after the outermost transaction commits.
type Config[T any] struct {
	VersionField string
	Fields       []Field
	BeforeSave   func(context.Context, *gorm.DB, *T) error
	AfterSave    func(context.Context, *gorm.DB, *T) error
}

type field struct {
	spec   Field
	schema *schema.Field
	parse  func(string) (any, error)
}

// Form is a reusable definition; each Bind returns independent request state.
type Form[T any] struct {
	db       *gorm.DB
	schema   *schema.Schema
	version  *schema.Field
	fields   []field
	config   Config[T]
	omitCols []string
}

// New validates the complete allowlist without querying or changing the database.
// T must be a struct with a primary key. Associations, primary keys, generated
// timestamps, and read-only fields cannot receive submitted values.
func New[T any](db *gorm.DB, config Config[T]) (*Form[T], error) {
	if db == nil || db.Dialector == nil || (db.Dialector.Name() != "postgres" && db.Dialector.Name() != "sqlite") {
		return nil, fmt.Errorf("model forms require PostgreSQL or SQLite")
	}
	typ := reflect.TypeFor[T]()
	if typ.Kind() != reflect.Struct {
		return nil, fmt.Errorf("model form type must be a struct")
	}
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(new(T)); err != nil {
		return nil, err
	}
	s := stmt.Schema
	if len(s.PrimaryFields) == 0 {
		return nil, fmt.Errorf("model forms require a primary key")
	}
	if len(config.Fields) == 0 {
		return nil, fmt.Errorf("model form requires an explicit field allowlist")
	}
	f := &Form[T]{db: db, schema: s, config: config}
	if config.VersionField != "" {
		f.version = s.FieldsByName[config.VersionField]
		if f.version == nil || !isVersionFieldType(f.version.FieldType) || f.version.PrimaryKey || f.version.DBName == "" || f.version.AutoCreateTime != 0 || f.version.AutoUpdateTime != 0 || !f.version.Creatable || !f.version.Updatable {
			return nil, fmt.Errorf("version field must be an editable int or int64 column")
		}
	}
	names, inputs := map[string]bool{}, map[string]bool{}
	for _, spec := range config.Fields {
		sf := s.FieldsByName[spec.Name]
		if sf == nil || sf.DBName == "" || s.FieldsByDBName[sf.DBName] != sf || sf.PrimaryKey || sf == f.version || !sf.Creatable || !sf.Updatable || sf.AutoCreateTime != 0 || sf.AutoUpdateTime != 0 {
			return nil, fmt.Errorf("field %q is not an editable model column", spec.Name)
		}
		if spec.Input == "" {
			spec.Input = sf.DBName
		}
		if spec.Input == "_version" || names[spec.Name] || inputs[spec.Input] || spec.MaxRunes < 0 {
			return nil, fmt.Errorf("invalid or duplicate field %q", spec.Name)
		}
		if spec.Parse == nil && !supported(sf.FieldType) {
			return nil, fmt.Errorf("field %q requires an explicit parser", spec.Name)
		}
		names[spec.Name], inputs[spec.Input] = true, true
		var parser func(string) (any, error)
		if spec.Parse == nil {
			parser = compileParser(sf.FieldType)
		}
		f.fields = append(f.fields, field{spec: spec, schema: sf, parse: parser})
	}
	f.omitCols = make([]string, 0, 1+len(s.PrimaryFields))
	f.omitCols = append(f.omitCols, clause.Associations)
	for _, pkf := range s.PrimaryFields {
		f.omitCols = append(f.omitCols, pkf.DBName)
	}
	return f, nil
}

// Bound retains a private snapshot of submitted values. Mutating the input or
// Values/Errors results cannot change the data that will be saved. A Bound may
// be reused, but each save is a separate operation (not an idempotency key).
type Bound[T any] struct {
	form      *Form[T]
	values    url.Values
	cleanOnce sync.Once
	cleaned   map[string]any
	cleanErrs Errors
	// A positive value is the validated revision from our immutable input.
	checkedVersion atomic.Int64
}

func (f *Form[T]) Bind(values url.Values) *Bound[T] {
	return &Bound[T]{form: f, values: clone(values)}
}
func clone(v url.Values) url.Values {
	c := make(url.Values, len(v))
	for k, x := range v {
		c[k] = append([]string(nil), x...)
	}
	return c
}
func (b *Bound[T]) Values() url.Values { return clone(b.values) }
func (b *Bound[T]) Errors() Errors {
	_, errs := b.clean()
	out := make(Errors, len(errs))
	for k, v := range errs {
		out[k] = v
	}
	return out
}

func (b *Bound[T]) clean() (map[string]any, Errors) {
	b.cleanOnce.Do(func() {
		out := make(map[string]any, len(b.form.fields))
		var errs Errors
		setErr := func(input, msg string) {
			if errs == nil {
				errs = Errors{}
			}
			errs[input] = msg
		}
		for _, f := range b.form.fields {
			raw := b.values[f.spec.Input]
			if len(raw) > 1 {
				setErr(f.spec.Input, "Submit one value.")
				continue
			}
			text := ""
			if len(raw) == 1 {
				text = raw[0]
			}
			if !utf8.ValidString(text) {
				setErr(f.spec.Input, "Enter valid text.")
				continue
			}
			if f.spec.Required && strings.TrimSpace(text) == "" {
				setErr(f.spec.Input, "This field is required.")
				continue
			}
			if f.spec.MaxRunes > 0 && utf8.RuneCountInString(text) > f.spec.MaxRunes {
				setErr(f.spec.Input, fmt.Sprintf("Use at most %d characters.", f.spec.MaxRunes))
				continue
			}
			var value any
			var err error
			if f.spec.Parse != nil {
				value, err = f.spec.Parse(text)
				if err != nil || reflect.TypeOf(value) != f.schema.FieldType {
					setErr(f.spec.Input, "Enter a valid value.")
					continue
				}
			} else {
				value, err = f.parse(text)
				if err != nil {
					setErr(f.spec.Input, "Enter a valid value.")
					continue
				}
			}
			out[f.spec.Name] = value
		}
		b.cleaned = out
		b.cleanErrs = errs
	})
	return b.cleaned, b.cleanErrs
}

// Scope must restrict updates to rows the caller may edit, e.g. tenant/owner.
// The trusted primary key comes from the route/application, never bound input.
type Scope func(*gorm.DB) *gorm.DB

// SaveOptions customizes persistence inside an existing transaction or with
// request-scoped hooks. Zero values behave identically to Create / Update.
type SaveOptions[T any] struct {
	// Tx executes persistence directly on Tx without starting a new
	// transaction or nested savepoint. Callers must pass a transaction started
	// by database.Atomic.
	Tx *gorm.DB
	// Locked supplies a row already locked with SELECT ... FOR UPDATE inside
	// Tx, skipping the redundant locking SELECT in Update.
	Locked *T
	// BeforeSave runs inside the transaction immediately after
	// Config.BeforeSave, before primary-key immutability and version
	// advancement checks.
	BeforeSave func(context.Context, *gorm.DB, *T) error
}

// Create combines submitted fields with a trusted server seed. It returns a
// model only after commit. A single generated key must be zero; a composite
// key is supplied by trusted server code in seed, never from submitted fields.
func (b *Bound[T]) Create(ctx context.Context, seed T) (*T, error) {
	return b.saveWithOptions(ctx, &seed, nil, nil, SaveOptions[T]{})
}

// CreateWithOptions behaves like Create while applying opts (such as reusing an
// active database.Atomic transaction or adding a request-scoped BeforeSave hook).
func (b *Bound[T]) CreateWithOptions(ctx context.Context, seed T, opts SaveOptions[T]) (*T, error) {
	return b.saveWithOptions(ctx, &seed, nil, nil, opts)
}

// Update locks and reloads the authorized row, then applies all form fields.
// Missing fields mean zero/nil, not PATCH. No matching row returns
// gorm.ErrRecordNotFound and never falls back to insertion.
func (b *Bound[T]) Update(ctx context.Context, id any, scope Scope) (*T, error) {
	return b.UpdateWithOptions(ctx, id, scope, SaveOptions[T]{})
}

// UpdateWithOptions behaves like Update while applying opts (such as reusing an
// active database.Atomic transaction, passing an already FOR UPDATE-locked row,
// or adding a request-scoped BeforeSave hook).
func (b *Bound[T]) UpdateWithOptions(ctx context.Context, id any, scope Scope, opts SaveOptions[T]) (*T, error) {
	if opts.Locked == nil && (scope == nil || id == nil) {
		return nil, fmt.Errorf("update requires a primary key and authorization scope")
	}
	if opts.Locked == nil && len(b.form.schema.PrimaryFields) > 1 {
		key, ok := id.(map[string]any)
		if !ok || len(key) != len(b.form.schema.PrimaryFields) {
			return nil, fmt.Errorf("composite primary key requires a map of every database column")
		}
		for _, field := range b.form.schema.PrimaryFields {
			if key[field.DBName] == nil {
				return nil, fmt.Errorf("composite primary key missing %s", field.DBName)
			}
		}
	}
	return b.saveWithOptions(ctx, nil, id, scope, opts)
}

func (b *Bound[T]) saveWithOptions(ctx context.Context, seed *T, id any, scope Scope, opts SaveOptions[T]) (*T, error) {
	values, errs := b.clean()
	if len(errs) > 0 {
		return nil, errs
	}
	f := b.form
	var result T
	run := func(tx *gorm.DB) error {
		if seed != nil {
			result = *seed
			rv := reflect.ValueOf(&result)
			if len(f.schema.PrimaryFields) == 1 {
				_, zero := f.schema.PrimaryFields[0].ValueOf(ctx, rv)
				if !zero {
					return fmt.Errorf("create seed must have a zero primary key")
				}
			} else {
				for _, field := range f.schema.PrimaryFields {
					_, zero := field.ValueOf(ctx, rv)
					if zero {
						return fmt.Errorf("create seed requires composite key column %s", field.DBName)
					}
				}
			}
		} else if opts.Locked != nil {
			result = *opts.Locked
		} else {
			query := scope(tx.Model(new(T)))
			if query == nil {
				return fmt.Errorf("authorization scope returned nil")
			}
			keys := map[string]any{f.schema.PrimaryFields[0].DBName: id}
			if composite, ok := id.(map[string]any); ok {
				keys = composite
			}
			if err := query.Clauses(clause.Locking{Strength: "UPDATE"}).Where(keys).First(&result).Error; err != nil {
				return err
			}
		}
		var previousVersion int64
		if f.version != nil {
			previousVersion = f.versionInt64(ctx, &result)
			if seed == nil {
				if err := b.checkVersion(previousVersion); err != nil {
					return err
				}
			}
		}
		rv := reflect.ValueOf(&result)
		hasBeforeSave := f.config.BeforeSave != nil || opts.BeforeSave != nil
		var singlePK any
		var multiPK []any
		if hasBeforeSave {
			if len(f.schema.PrimaryFields) == 1 {
				singlePK, _ = f.schema.PrimaryFields[0].ValueOf(ctx, rv)
			} else {
				multiPK = make([]any, len(f.schema.PrimaryFields))
				for i, field := range f.schema.PrimaryFields {
					multiPK[i], _ = field.ValueOf(ctx, rv)
				}
			}
		}
		for _, field := range f.fields {
			value := values[field.spec.Name]
			if field.spec.Check != nil {
				if err := field.spec.Check(ctx, tx, value); err != nil {
					return err
				}
			}
			if err := field.schema.Set(ctx, rv, value); err != nil {
				return err
			}
		}
		if f.config.BeforeSave != nil {
			if err := f.config.BeforeSave(ctx, tx, &result); err != nil {
				return err
			}
		}
		if opts.BeforeSave != nil {
			if err := opts.BeforeSave(ctx, tx, &result); err != nil {
				return err
			}
		}
		if hasBeforeSave {
			if len(f.schema.PrimaryFields) == 1 {
				afterPK, _ := f.schema.PrimaryFields[0].ValueOf(ctx, rv)
				if !samePKValue(singlePK, afterPK) {
					return fmt.Errorf("BeforeSave must not change the primary key")
				}
			} else {
				for i, field := range f.schema.PrimaryFields {
					afterPK, _ := field.ValueOf(ctx, rv)
					if !samePKValue(multiPK[i], afterPK) {
						return fmt.Errorf("BeforeSave must not change the primary key")
					}
				}
			}
		}
		if f.version != nil {
			if err := f.advanceInt64(ctx, &result, previousVersion, seed != nil, hasBeforeSave); err != nil {
				return err
			}
		}
		var write *gorm.DB
		if seed != nil {
			write = tx.Omit(clause.Associations).Create(&result)
		} else {
			write = tx.Model(&result).Select("*").Omit(f.omitCols...).Updates(&result)
		}
		if write.Error != nil {
			return write.Error
		}
		if write.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if f.config.AfterSave != nil {
			return f.config.AfterSave(ctx, tx, &result)
		}
		return nil
	}
	var err error
	if opts.Tx != nil {
		err = run(opts.Tx)
	} else {
		err = database.Atomic(ctx, f.db, run)
	}
	if err != nil {
		return nil, displayConstraint(err)
	}
	return &result, nil
}

func samePKValue(a, b any) bool {
	if a == nil || b == nil {
		return a == b
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta == tb && ta.Comparable() {
		return a == b
	}
	return reflect.DeepEqual(a, b)
}

func displayConstraint(err error) error {
	// PostgreSQL constraints are the authority, including concurrent submissions.
	// Never expose SQL, constraint names, or driver detail in display messages.
	var state interface{ SQLState() string }
	if errors.Is(err, gorm.ErrDuplicatedKey) || (errors.As(err, &state) && state.SQLState() == "23505") {
		return Errors{"": "A record with these values already exists."}
	}
	if errors.Is(err, gorm.ErrForeignKeyViolated) || (errors.As(err, &state) && state.SQLState() == "23503") {
		return Errors{"": "A related record is no longer available."}
	}
	if errors.Is(err, gorm.ErrCheckConstraintViolated) || (errors.As(err, &state) && (state.SQLState() == "23514" || state.SQLState() == "23502")) {
		return Errors{"": "These values do not satisfy the record requirements."}
	}
	return err
}
