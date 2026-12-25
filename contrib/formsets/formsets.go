package formsets

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Config defines editable fields and limits. MaxForms bounds submitted rows
// (including deleted rows), while MinItems/MaxItems bound the stored collection.
// MaxForms defaults to 100, MaxItems to MaxForms. Deletion is opt-in.
type Config[T any] struct {
	Model                        model.Config[T]
	Prefix                       string
	MaxForms, MinItems, MaxItems int
	AllowDelete                  bool
	IgnoreEmptyNew               bool
	// Validate runs after writes, before commit. Use tx to validate cross-row rules;
	// returning any error rolls back the entire set, including model hooks.
	Validate func(context.Context, *gorm.DB) error
	// BeforeDelete/AfterDelete receive a locked authorized row and the same tx.
	BeforeDelete, AfterDelete func(context.Context, *gorm.DB, *T) error
}

type Set[T any] struct {
	db     *gorm.DB
	config Config[T]
	form   *model.Form[T]
	schema *schema.Schema
}

var prefixPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

func New[T any](db *gorm.DB, c Config[T]) (*Set[T], error) {
	if c.Prefix == "" {
		c.Prefix = "rows"
	}
	if c.MaxForms == 0 {
		c.MaxForms = 100
	}
	if c.MaxItems == 0 {
		c.MaxItems = c.MaxForms
	}
	if !prefixPattern.MatchString(c.Prefix) || c.MaxForms < 1 || c.MaxForms > 1000 || c.MinItems < 0 || c.MaxItems < c.MinItems || c.MaxItems < 1 {
		return nil, fmt.Errorf("invalid formset prefix or limits")
	}
	f, err := model.New[T](db, c.Model)
	if err != nil {
		return nil, err
	}
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(new(T)); err != nil {
		return nil, err
	}
	if len(stmt.Schema.PrimaryFields) != 1 {
		return nil, fmt.Errorf("formsets require one integer primary key; composite primary keys are unsupported")
	}
	switch stmt.Schema.PrimaryFields[0].FieldType.Kind() {
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
	default:
		return nil, fmt.Errorf("formsets require an integer primary key")
	}
	for _, field := range c.Model.Fields {
		input := field.Input
		if input == "" {
			input = stmt.Schema.FieldsByName[field.Name].DBName
		}
		if input == "id" || input == "DELETE" || strings.Contains(input, "-") {
			return nil, fmt.Errorf("reserved or ambiguous input name %q", input)
		}
	}
	c.Model.Fields = append([]model.Field(nil), c.Model.Fields...)
	return &Set[T]{db, c, f, stmt.Schema}, nil
}

// Errors identifies original submission row indexes. General errors cover
// collection-wide validation. Only these messages are safe for display.
type Errors struct {
	Rows    map[int]model.Errors
	General []string
	cause   error
}

func (e *Errors) Unwrap() error { return e.cause }
func (e *Errors) Error() string { return "formset validation failed" }
func (e *Errors) empty() bool   { return len(e.Rows) == 0 && len(e.General) == 0 }
func (e *Errors) row(i int, key, message string) {
	if e.Rows == nil {
		e.Rows = map[int]model.Errors{}
	}
	if e.Rows[i] == nil {
		e.Rows[i] = model.Errors{}
	}
	e.Rows[i][key] = message
}

type row struct {
	index  int
	id     uint64
	remove bool
	values url.Values
}
type Bound[T any] struct {
	set       *Set[T]
	rows      []row
	invalid   *Errors
	firstSave sync.Once
	prepared  []*model.Bound[T]
}

// Bind snapshots values and validates management data before allocating rows.
// Wire format: rows-TOTAL_FORMS, rows-0-id, rows-0-DELETE, rows-0-title.
// Blank id creates a row. Existing IDs must be canonical positive integers.
// Omitted existing rows are preserved; omission never requests deletion.
func (s *Set[T]) Bind(values url.Values) *Bound[T] {
	b := &Bound[T]{set: s, invalid: &Errors{}}
	prefix := s.config.Prefix + "-"
	n, ok := s.submittedCount(values)
	if !ok {
		b.invalid.General = []string{"Invalid submitted row count."}
		return b
	}
	b.rows = make([]row, n)
	b.prepared = make([]*model.Bound[T], n)
	for i := range b.rows {
		b.rows[i] = row{index: i, values: url.Values{}}
	}
	for key, v := range values {
		if !strings.HasPrefix(key, prefix) || key == prefix+"TOTAL_FORMS" {
			continue
		}
		index, name, found := strings.Cut(strings.TrimPrefix(key, prefix), "-")
		if !found {
			b.invalid.General = append(b.invalid.General, "Invalid row field.")
			continue
		}
		i, e := strconv.Atoi(index)
		if e != nil || i < 0 || i >= n || strconv.Itoa(i) != index {
			b.invalid.General = append(b.invalid.General, "Invalid row index.")
			continue
		}
		b.rows[i].values[name] = append([]string(nil), v...)
	}
	seen := map[uint64]bool{}
	for i := range b.rows {
		r := &b.rows[i]
		raw, ok := optionalSingle(r.values["id"])
		if !ok {
			b.invalid.row(i, "id", "Submit one identity.")
		} else if raw != "" {
			id, e := strconv.ParseUint(raw, 10, 63)
			if e != nil || id == 0 || strconv.FormatUint(id, 10) != raw {
				b.invalid.row(i, "id", "Invalid row identity.")
			} else {
				// Reject values outside the actual Go key type, not just PostgreSQL bigint.
				pk := s.schema.PrimaryFields[0].FieldType
				bits := pk.Bits()
				unsigned := pk.Kind() >= reflect.Uint && pk.Kind() <= reflect.Uint64
				if (!unsigned && bits < 64 && id >= uint64(1)<<(bits-1)) || (unsigned && bits < 64 && id >= uint64(1)<<bits) {
					b.invalid.row(i, "id", "Invalid row identity.")
				}
				r.id = id
				if seen[id] {
					b.invalid.row(i, "id", "Row submitted more than once.")
				}
				seen[id] = true
			}
		}
		flag, ok := optionalSingle(r.values["DELETE"])
		if !ok {
			b.invalid.row(i, "DELETE", "Submit one delete value.")
		} else {
			switch flag {
			case "", "0", "false":
			case "1", "true", "on":
				r.remove = true
			default:
				b.invalid.row(i, "DELETE", "Invalid delete value.")
			}
		}
		if r.remove && !s.config.AllowDelete {
			b.invalid.row(i, "DELETE", "Deletion is disabled.")
		}
		if !r.remove && r.id == 0 && s.config.IgnoreEmptyNew {
			empty := true
			for _, f := range s.config.Model.Fields {
				name := f.Input
				if name == "" {
					name = s.schema.FieldsByName[f.Name].DBName
				}
				for _, v := range r.values[name] {
					if strings.TrimSpace(v) != "" {
						empty = false
					}
				}
			}
			if empty {
				r.remove = true
			}
		}

		if !r.remove {
			b.prepared[i] = s.form.Bind(r.values)
			for key, msg := range b.prepared[i].Errors() {
				b.invalid.row(i, key, msg)
			}
		}
	}
	return b
}

func (s *Set[T]) submittedCount(values url.Values) (int, bool) {
	total, ok := single(values[s.config.Prefix+"-TOTAL_FORMS"])
	n, err := strconv.Atoi(total)
	if !ok || err != nil || strconv.Itoa(n) != total || n < 0 || n > s.config.MaxForms {
		return 0, false
	}
	return n, true
}

func single(v []string) (string, bool) {
	if len(v) != 1 {
		return "", false
	}
	return v[0], true
}
func optionalSingle(v []string) (string, bool) {
	if len(v) == 0 {
		return "", true
	}
	return single(v)
}
func (b *Bound[T]) Errors() *Errors {
	if b.invalid.empty() {
		return nil
	}
	out := &Errors{General: append([]string(nil), b.invalid.General...), Rows: map[int]model.Errors{}}
	for i, e := range b.invalid.Rows {
		out.Rows[i] = model.Errors{}
		for k, v := range e {
			out.Rows[i][k] = v
		}
	}
	return out
}

// Values returns an independent row snapshot for redisplaying invalid input.
func (b *Bound[T]) Values(index int) url.Values {
	out := url.Values{}
	if index < 0 || index >= len(b.rows) {
		return out
	}
	for k, v := range b.rows[index].values {
		out[k] = append([]string(nil), v...)
	}
	return out
}
func (b *Bound[T]) Len() int { return len(b.rows) }

// Collection defines a trusted ownership boundary. Lock must serialize all
// writers to this collection, including empty collections. Scope must constrain
// child rows on the supplied transaction. Seed supplies server-owned values for
// new rows. Protected fields cannot be submitted or changed by model hooks.
// Inline constructs these contracts for a foreign-key collection automatically.
type Collection[T any] struct {
	Lock      func(context.Context, *gorm.DB) error
	Scope     model.Scope
	Seed      func(context.Context, *gorm.DB) (T, error)
	Protected []string
}

// Result is returned only after the whole collection commits. Saved follows
// submission order (excluding deleted/discarded rows); Deleted lists removed IDs.
type Result[T any] struct {
	Saved   []T
	Deleted []uint64
}

func (b *Bound[T]) Save(ctx context.Context, c Collection[T]) (*Result[T], error) {
	if err := b.Errors(); err != nil {
		return nil, err
	}
	if c.Lock == nil || c.Scope == nil || c.Seed == nil {
		return nil, fmt.Errorf("collection lock, scope and seed are required")
	}
	s := b.set
	for _, name := range c.Protected {
		sf := s.schema.FieldsByName[name]
		if sf == nil || sf.DBName == "" {
			return nil, fmt.Errorf("unknown protected field %q", name)
		}
		for _, f := range s.config.Model.Fields {
			if f.Name == name {
				return nil, fmt.Errorf("collection field %q cannot be editable", name)
			}
		}
	}
	result := &Result[T]{}
	err := database.Atomic(ctx, s.db, func(tx *gorm.DB) error {
		if err := c.Lock(ctx, tx); err != nil {
			return err
		}
		forms := b.formsForSave()
		query := func() *gorm.DB { return c.Scope(tx.Model(new(T))) }
		if query() == nil {
			return fmt.Errorf("collection scope returned nil")
		}
		pkField := s.schema.PrimaryFields[0]
		pkCol := clause.Column{Table: clause.CurrentTable, Name: pkField.DBName}
		// Batch-lock all submitted existing identities in primary-key order before writing anything.
		ordered := append([]row(nil), b.rows...)
		sort.Slice(ordered, func(i, j int) bool { return ordered[i].id < ordered[j].id })
		existingIDs := make([]any, 0, len(ordered))
		for _, r := range ordered {
			if r.id != 0 {
				existingIDs = append(existingIDs, r.id)
			}
		}
		loaded := make(map[uint64]T, len(existingIDs))
		if len(existingIDs) > 0 {
			var lockedItems []T
			if err := query().Clauses(clause.Locking{Strength: "UPDATE"}).
				Where(clause.IN{Column: pkCol, Values: existingIDs}).
				Order(clause.OrderByColumn{Column: pkCol}).
				Find(&lockedItems).Error; err != nil {
				return err
			}
			for _, item := range lockedItems {
				pkVal, _ := pkField.ValueOf(ctx, reflect.ValueOf(&item))
				id, ok := uint64PK(pkVal)
				if !ok {
					return fmt.Errorf("unexpected primary key type %T", pkVal)
				}
				loaded[id] = item
			}
			for _, r := range ordered {
				if r.id == 0 {
					continue
				}
				item, ok := loaded[r.id]
				if !ok {
					return rowError(r.index, "id", "Row is unavailable.")
				}
				var err error
				if r.remove {
					err = s.form.CheckVersion(ctx, &item, r.values)
				} else {
					err = forms[r.index].CheckVersion(ctx, &item)
				}
				if err != nil {
					return wrapRow(r.index, err)
				}
			}
		}
		var count int64
		if err := query().Count(&count).Error; err != nil {
			return err
		}
		final := count
		for _, r := range b.rows {
			if r.remove && r.id != 0 {
				final--
				result.Deleted = append(result.Deleted, r.id)
			}
			if !r.remove && r.id == 0 {
				final++
			}
		}
		if final < int64(s.config.MinItems) || final > int64(s.config.MaxItems) {
			return &Errors{General: []string{fmt.Sprintf("Keep between %d and %d items.", s.config.MinItems, s.config.MaxItems)}}
		}
		// Explicit deletes run first, permitting replacement of a unique value.
		if len(result.Deleted) > 0 {
			if err := b.deleteRows(ctx, tx, result.Deleted, loaded); err != nil {
				return err
			}
		}
		// Share successful Related locks only for this save. Hooks can change
		// related rows despite our own locks, so keep their per-row checks.
		saveTx := tx
		if len(b.rows) > 1 && s.config.Model.BeforeSave == nil && s.config.Model.AfterSave == nil &&
			!s.schema.BeforeCreate && !s.schema.AfterCreate && !s.schema.BeforeUpdate && !s.schema.AfterUpdate &&
			!s.schema.BeforeSave && !s.schema.AfterSave {
			saveTx = tx.WithContext(ctx)
			saveTx.Statement.Settings.Store("cicadel:formsets:related", s.schema.Table)
		}
		type savedEntry struct {
			id       uint64
			original T
		}
		var entries []savedEntry
		var savedIDs []any
		for _, r := range b.rows {
			if r.remove {
				continue
			}
			bound := forms[r.index]
			var err error
			var saved *T
			var original T
			if r.id == 0 {
				original, err = c.Seed(ctx, tx)
				if err == nil {
					saved, err = bound.CreateWithOptions(ctx, original, model.SaveOptions[T]{Tx: saveTx})
				}
			} else {
				original = loaded[r.id]
				saved, err = bound.UpdateWithOptions(ctx, r.id, nil, model.SaveOptions[T]{Tx: saveTx, Locked: &original})
			}
			if err != nil {
				return wrapRow(r.index, err)
			}
			pkVal, _ := pkField.ValueOf(ctx, reflect.ValueOf(saved))
			id, ok := uint64PK(pkVal)
			if !ok {
				return fmt.Errorf("unexpected primary key type %T", pkVal)
			}
			entries = append(entries, savedEntry{id: id, original: original})
			savedIDs = append(savedIDs, pkVal)
		}
		// Batch re-fetch all saved rows in one query to inspect persisted data
		// (AfterSave/GORM hooks may issue their own SQL) and enforce c.Protected.
		if len(entries) > 0 {
			var persistedItems []T
			if err := query().Where(clause.IN{Column: pkCol, Values: savedIDs}).Find(&persistedItems).Error; err != nil {
				return err
			}
			byID := make(map[uint64]T, len(persistedItems))
			for _, item := range persistedItems {
				pkVal, _ := pkField.ValueOf(ctx, reflect.ValueOf(&item))
				id, ok := uint64PK(pkVal)
				if !ok {
					return fmt.Errorf("unexpected primary key type %T", pkVal)
				}
				byID[id] = item
			}
			result.Saved = make([]T, 0, len(entries))
			for _, entry := range entries {
				persisted, ok := byID[entry.id]
				if !ok {
					return gorm.ErrRecordNotFound
				}
				for _, name := range c.Protected {
					sf := s.schema.FieldsByName[name]
					before, _ := sf.ValueOf(ctx, reflect.ValueOf(&entry.original))
					after, _ := sf.ValueOf(ctx, reflect.ValueOf(&persisted))
					if !reflect.DeepEqual(before, after) {
						return fmt.Errorf("save changed protected collection field %q", name)
					}
				}
				result.Saved = append(result.Saved, persisted)
			}
		}
		if s.config.Validate != nil {
			if err := s.config.Validate(ctx, tx); err != nil {
				return err
			}
		}
		if err := query().Count(&count).Error; err != nil {
			return err
		}
		if count < int64(s.config.MinItems) || count > int64(s.config.MaxItems) {
			return &Errors{General: []string{"Save hooks changed the collection beyond its item limits."}}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (b *Bound[T]) formsForSave() []*model.Bound[T] {
	// A hook can mutate a parsed pointer or slice. Give each save its own
	// forms, using Bind's already-cleaned values for the first attempt.
	var forms []*model.Bound[T]
	b.firstSave.Do(func() {
		forms, b.prepared = b.prepared, nil
	})
	if forms == nil {
		forms = make([]*model.Bound[T], len(b.rows))
		for i, r := range b.rows {
			if !r.remove {
				forms[i] = b.set.form.Bind(r.values)
			}
		}
	}
	return forms
}

func (b *Bound[T]) deleteRows(ctx context.Context, tx *gorm.DB, ids []uint64, loaded map[uint64]T) error {
	s := b.set
	if len(ids) > 1 && s.config.BeforeDelete == nil && s.config.AfterDelete == nil &&
		!s.schema.BeforeDelete && !s.schema.AfterDelete {
		write := tx.Delete(new(T), ids)
		if write.Error != nil {
			return write.Error
		}
		if write.RowsAffected != int64(len(ids)) {
			return gorm.ErrRecordNotFound
		}
		return nil
	}
	for _, r := range b.rows {
		if !r.remove || r.id == 0 {
			continue
		}
		item := loaded[r.id]
		if s.config.BeforeDelete != nil {
			if err := s.config.BeforeDelete(ctx, tx, &item); err != nil {
				return wrapRow(r.index, err)
			}
		}
		pk, _ := s.schema.PrimaryFields[0].ValueOf(ctx, reflect.ValueOf(&item))
		if fmt.Sprint(pk) != strconv.FormatUint(r.id, 10) {
			return fmt.Errorf("delete hook changed row identity")
		}
		write := tx.Delete(&item)
		if write.Error != nil {
			return wrapRow(r.index, write.Error)
		}
		if write.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if s.config.AfterDelete != nil {
			if err := s.config.AfterDelete(ctx, tx, &item); err != nil {
				return wrapRow(r.index, err)
			}
		}
	}
	return nil
}

func uint64PK(v any) (uint64, bool) {
	switch x := v.(type) {
	case uint:
		return uint64(x), true
	case uint64:
		return x, true
	case uint32:
		return uint64(x), true
	case uint16:
		return uint64(x), true
	case uint8:
		return uint64(x), true
	case int:
		return uint64(x), x >= 0
	case int64:
		return uint64(x), x >= 0
	case int32:
		return uint64(x), x >= 0
	case int16:
		return uint64(x), x >= 0
	case int8:
		return uint64(x), x >= 0
	default:
		n, err := strconv.ParseUint(fmt.Sprint(v), 10, 64)
		return n, err == nil
	}
}

func rowError(index int, key, msg string) *Errors {
	return &Errors{Rows: map[int]model.Errors{index: {key: msg}}}
}
func wrapRow(index int, err error) error {
	if errors.Is(err, model.ErrConflict) {
		e := rowError(index, "_version", "This row changed. Reload before saving.")
		e.cause = err
		return e
	}
	var validation model.Errors
	if errors.As(err, &validation) {
		return &Errors{Rows: map[int]model.Errors{index: validation}}
	}
	return err
}

// FormError identifies validation errors for generic HTTP/admin integrations.
func (e *Errors) FormError() string { return "Correct the related rows." }
