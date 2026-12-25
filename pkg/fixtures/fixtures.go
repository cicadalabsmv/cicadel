// Package fixtures dumps and loads registered model rows as deterministic JSON,
// the equivalent of Django's dumpdata and loaddata.
//
// Fixtures are also the home of seed data: starter rows an application needs
// once, after its migrations. Load them with LoadOptions.IfEmpty (the
// loaddata --if-empty command) so repeating the load never duplicates or
// overwrites rows.
//
// A fixture is a JSON array of records:
//
//	[{"model": "blog.post", "pk": 1, "fields": {"title": "Hello", "author_id": 3}}]
//
// Or, with natural keys:
//
//	[{"model": "blog.tag", "natural_key": ["go"], "fields": {"label": "Go"}}]
//
// "model" is APP.MODEL from the application's model registry, "pk" is the
// primary key (a scalar or ordered array for a composite key; "natural_key" is
// an alternative unique identity),
// and "fields" maps PostgreSQL column names to JSON values decoded into the
// model's Go field types. Fields tagged `fixtures:"-"` or `json:"-"` are
// excluded from dumps by default so secrets and password hashes do not leak.
// Loading never changes schemas: apply recorded migrations first.
package fixtures

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Record is one serialized model row. Exactly one of PK or NaturalKey is set.
type Record struct {
	Model      string                     `json:"model"`
	PK         json.RawMessage            `json:"pk,omitempty"`
	NaturalKey []json.RawMessage          `json:"natural_key,omitempty"`
	Fields     map[string]json.RawMessage `json:"fields"`
}

// Fixture is named fixture content, usually a file or an app-embedded file.
type Fixture struct {
	Name string
	Data []byte
}

// NaturalKeyer may be implemented by a model struct to declare the PostgreSQL
// column names forming its unique natural key (for example []string{"slug"}).
type NaturalKeyer interface {
	NaturalKeyColumns() []string
}

// DumpOptions configures fixture serialization in DumpWithOptions.
type DumpOptions struct {
	// NaturalKeys emits "natural_key" (and omits "pk") for models with a natural
	// key declared via NaturalKeyFields or NaturalKeyer.
	NaturalKeys bool
	// NaturalKeyFields maps "app.model" labels to ordered PostgreSQL column names
	// forming each model's unique natural key. Overrides NaturalKeyer when set.
	NaturalKeyFields map[string][]string
	// ExcludeFields maps "app.model" labels to additional PostgreSQL column names
	// to omit from the dump.
	ExcludeFields map[string][]string
	// IncludeSecrets includes fields tagged `fixtures:"-"` or `json:"-"`.
	// Defaults to false so password hashes and tokens are omitted automatically.
	IncludeSecrets bool
}

// LoadOptions configures fixture loading in LoadWithOptions and LoadFixtures.
type LoadOptions struct {
	// NaturalKeyFields maps "app.model" labels to ordered PostgreSQL column names
	// used to upsert records carrying "natural_key" instead of "pk".
	NaturalKeyFields map[string][]string
	// IfEmpty makes loading idempotent seeding: a fixture is skipped, as a
	// whole, when any table it has records for already contains a row
	// (including soft-deleted rows). Tables are inspected before anything is
	// written, so several fixtures for one empty table all load together.
	// Running the same load again installs nothing and never overwrites rows
	// edited since the first load.
	IfEmpty bool
}

// LoadResult reports what LoadFixtures wrote.
type LoadResult struct {
	// Objects is the number of records upserted.
	Objects int
	// Loaded lists the names of the fixtures that were written, in order.
	Loaded []string
	// Skipped lists the fixtures LoadOptions.IfEmpty left out, in order.
	Skipped []SkippedFixture
}

// SkippedFixture names a fixture LoadOptions.IfEmpty skipped and the first
// model whose table already had rows.
type SkippedFixture struct {
	Fixture string
	Model   string
	Table   string
}

// Label returns the APP.MODEL fixture label of a registered model.
func Label(model cicadel.RegisteredModel) string { return model.App + "." + model.Name }

type modelInfo struct {
	index        int
	label        string
	model        cicadel.RegisteredModel
	schema       *schema.Schema
	pk           *schema.Field
	pks          []*schema.Field
	fields       []*schema.Field
	fieldsByCol  map[string]*schema.Field
	naturalKey   []*schema.Field
	excludedCols map[string]bool
}

func isSecretField(f *schema.Field) bool {
	if f.StructField.Tag.Get("fixtures") == "-" {
		return true
	}
	if jt := f.StructField.Tag.Get("json"); jt == "-" {
		return true
	}
	return false
}

func inspect(db *gorm.DB, models []cicadel.RegisteredModel, nkOverrides map[string][]string, excludeOverrides map[string][]string, includeSecrets bool) ([]*modelInfo, map[string]*modelInfo, error) {
	list := make([]*modelInfo, 0, len(models))
	byLabel := map[string]*modelInfo{}
	for i, model := range models {
		instance := reflect.New(model.Type).Interface()
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(instance); err != nil {
			return nil, nil, fmt.Errorf("fixtures: model %s: %w", Label(model), err)
		}
		s := stmt.Schema
		if s.Table != model.Table {
			return nil, nil, fmt.Errorf("fixtures: model %s declares table %s but GORM uses %s", Label(model), model.Table, s.Table)
		}
		if len(s.PrimaryFields) == 0 {
			return nil, nil, fmt.Errorf("fixtures: model %s needs a primary key", Label(model))
		}
		info := &modelInfo{
			index:        i,
			label:        Label(model),
			model:        model,
			schema:       s,
			pk:           s.PrimaryFields[0],
			pks:          s.PrimaryFields,
			fieldsByCol:  map[string]*schema.Field{},
			excludedCols: map[string]bool{},
		}
		for _, col := range excludeOverrides[info.label] {
			info.excludedCols[col] = true
		}
		for _, field := range s.Fields {
			if field.DBName != "" && !field.PrimaryKey && field.Readable && field.Creatable {
				info.fields = append(info.fields, field)
				info.fieldsByCol[field.DBName] = field
				if !includeSecrets && isSecretField(field) {
					info.excludedCols[field.DBName] = true
				}
			}
		}

		// Resolve natural key columns from explicit override or NaturalKeyer.
		var nkCols []string
		if override, ok := nkOverrides[info.label]; ok {
			nkCols = override
		} else if nker, ok := instance.(NaturalKeyer); ok {
			nkCols = nker.NaturalKeyColumns()
		}
		if len(nkCols) > 0 {
			seen := map[string]bool{}
			for _, col := range nkCols {
				if seen[col] {
					return nil, nil, fmt.Errorf("fixtures: model %s: duplicate natural key column %q", info.label, col)
				}
				seen[col] = true
				f, ok := info.fieldsByCol[col]
				if !ok {
					return nil, nil, fmt.Errorf("fixtures: model %s: unknown natural key column %q", info.label, col)
				}
				info.naturalKey = append(info.naturalKey, f)
			}
		}

		list = append(list, info)
		byLabel[info.label] = info
	}
	return list, byLabel, nil
}

// Select returns the registered models named by APP or APP.MODEL labels, in
// registry order. No labels selects every model.
func Select(models []cicadel.RegisteredModel, labels ...string) ([]cicadel.RegisteredModel, error) {
	if len(labels) == 0 {
		return slices.Clone(models), nil
	}
	chosen := make([]bool, len(models))
	for _, label := range labels {
		found := false
		for i, model := range models {
			if label == model.App || label == Label(model) {
				chosen[i], found = true, true
			}
		}
		if !found {
			return nil, fmt.Errorf("fixtures: unknown app or model %q", label)
		}
	}
	var selected []cicadel.RegisteredModel
	for i, model := range models {
		if chosen[i] {
			selected = append(selected, model)
		}
	}
	return selected, nil
}

// Dump writes every row of models as a JSON fixture, ordered by registry order
// and then by primary key, one record per line. Soft-deleted rows are included.
// Fields tagged `fixtures:"-"` or `json:"-"` are omitted.
func Dump(ctx context.Context, db *gorm.DB, models []cicadel.RegisteredModel, w io.Writer) error {
	return DumpWithOptions(ctx, db, models, w, DumpOptions{})
}

// DumpWithOptions writes every row of models as deterministic JSON with support
// for natural keys and explicit field/secret exclusion.
func DumpWithOptions(ctx context.Context, db *gorm.DB, models []cicadel.RegisteredModel, w io.Writer, opts DumpOptions) error {
	infos, _, err := inspect(db, models, opts.NaturalKeyFields, opts.ExcludeFields, opts.IncludeSecrets)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(w, 64<<10)
	if err := bw.WriteByte('['); err != nil {
		return err
	}
	var lineBuf bytes.Buffer
	lineBuf.Grow(512)
	enc := json.NewEncoder(&lineBuf)
	enc.SetEscapeHTML(true)
	first := true
	for _, info := range infos {
		useNK := opts.NaturalKeys && len(info.naturalKey) > 0
		nkSet := map[string]bool{}
		if useNK {
			for _, nkf := range info.naturalKey {
				nkSet[nkf.DBName] = true
			}
		}
		type dumpField struct {
			field   *schema.Field
			keyJSON []byte
		}
		dumpFields := make([]dumpField, 0, len(info.fields))
		for _, field := range info.fields {
			if info.excludedCols[field.DBName] || nkSet[field.DBName] {
				continue
			}
			keyJSON, err := json.Marshal(field.DBName)
			if err != nil {
				return fmt.Errorf("fixtures: %s.%s: %w", info.label, field.DBName, err)
			}
			dumpFields = append(dumpFields, dumpField{field: field, keyJSON: keyJSON})
		}
		sort.Slice(dumpFields, func(i, j int) bool { return dumpFields[i].field.DBName < dumpFields[j].field.DBName })
		modelPrefix, err := json.Marshal(info.label)
		if err != nil {
			return fmt.Errorf("fixtures: %s: %w", info.label, err)
		}

		rows := reflect.New(reflect.SliceOf(info.model.Type))
		// FindInBatches orders by primary key and pages with keyset bounds.
		result := db.WithContext(ctx).Session(&gorm.Session{SkipHooks: true}).Unscoped().
			Table(info.model.Table).FindInBatches(rows.Interface(), 500, func(tx *gorm.DB, _ int) error {
			batch := rows.Elem()
			for i := range batch.Len() {
				row := batch.Index(i)
				lineBuf.Reset()
				lineBuf.WriteString(`{"model":`)
				lineBuf.Write(modelPrefix)
				if useNK {
					lineBuf.WriteString(`,"natural_key":[`)
					for j, nkf := range info.naturalKey {
						if j > 0 {
							lineBuf.WriteByte(',')
						}
						if err := encodeValue(enc, &lineBuf, nkf.ReflectValueOf(ctx, row).Interface()); err != nil {
							return fmt.Errorf("fixtures: %s natural key %s: %w", info.label, nkf.DBName, err)
						}
					}
					lineBuf.WriteByte(']')
				} else {
					lineBuf.WriteString(`,"pk":`)
					var key any = info.pk.ReflectValueOf(ctx, row).Interface()
					if len(info.pks) > 1 {
						parts := make([]any, len(info.pks))
						for j, field := range info.pks {
							parts[j] = field.ReflectValueOf(ctx, row).Interface()
						}
						key = parts
					}
					if err := encodeValue(enc, &lineBuf, key); err != nil {
						return fmt.Errorf("fixtures: %s primary key: %w", info.label, err)
					}
				}
				lineBuf.WriteString(`,"fields":{`)
				for j, df := range dumpFields {
					if j > 0 {
						lineBuf.WriteByte(',')
					}
					lineBuf.Write(df.keyJSON)
					lineBuf.WriteByte(':')
					if err := encodeValue(enc, &lineBuf, df.field.ReflectValueOf(ctx, row).Interface()); err != nil {
						return fmt.Errorf("fixtures: %s.%s: %w", info.label, df.field.DBName, err)
					}
				}
				lineBuf.WriteString(`}}`)

				separator := ",\n"
				if first {
					separator, first = "\n", false
				}
				if _, err := bw.WriteString(separator); err != nil {
					return err
				}
				if _, err := bw.Write(lineBuf.Bytes()); err != nil {
					return err
				}
			}
			return nil
		})
		if result.Error != nil {
			return fmt.Errorf("fixtures: dump %s: %w", info.label, result.Error)
		}
	}
	if !first {
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	if _, err := bw.WriteString("]\n"); err != nil {
		return err
	}
	return bw.Flush()
}

func encodeValue(enc *json.Encoder, buf *bytes.Buffer, v any) error {
	if err := enc.Encode(v); err != nil {
		return err
	}
	// json.Encoder.Encode always appends '\n'; trim it in place.
	if b := buf.Bytes(); len(b) > 0 && b[len(b)-1] == '\n' {
		buf.Truncate(len(b) - 1)
	}
	return nil
}

type decoded struct {
	fixture      int
	info         *modelInfo
	keyLabel     string
	conflictCols []clause.Column
	columns      map[string]any
	updates      []string
}

// Load decodes every fixture before writing, then upserts all records by
// primary key (or natural key) in one transaction.
func Load(ctx context.Context, db *gorm.DB, models []cicadel.RegisteredModel, fixtures ...Fixture) (int, error) {
	return LoadWithOptions(ctx, db, models, LoadOptions{}, fixtures...)
}

// LoadWithOptions decodes every fixture before writing, then upserts all
// records by primary key or natural key in one transaction. Only the key and
// the columns listed in "fields" are written: an omitted column keeps its
// PostgreSQL default on insert and its current value on update. Records load
// in registry order, keeping file order within a model, after SET CONSTRAINTS
// ALL DEFERRED. Serial and identity sequences of loaded tables are reset to the
// maximum primary key. GORM hooks and automatic timestamps do not run. Any
// error rolls back every write. It returns the number of records written;
// LoadFixtures also reports which fixtures LoadOptions.IfEmpty skipped.
func LoadWithOptions(ctx context.Context, db *gorm.DB, models []cicadel.RegisteredModel, opts LoadOptions, fixtures ...Fixture) (int, error) {
	result, err := LoadFixtures(ctx, db, models, opts, fixtures...)
	return result.Objects, err
}

// LoadFixtures loads fixtures exactly as LoadWithOptions does and reports
// the fixtures written and skipped. With LoadOptions.IfEmpty it is the
// idempotent seeding primitive behind "loaddata --if-empty": call it after
// migrations on every deploy and the seed rows are inserted once.
func LoadFixtures(ctx context.Context, db *gorm.DB, models []cicadel.RegisteredModel, opts LoadOptions, fixtures ...Fixture) (LoadResult, error) {
	var result LoadResult
	if db.Dialector.Name() != "postgres" && db.Dialector.Name() != "sqlite" {
		return result, errors.New("fixtures: loaddata requires PostgreSQL or SQLite")
	}
	infos, byLabel, err := inspect(db, models, opts.NaturalKeyFields, nil, true)
	if err != nil {
		return result, err
	}
	var records []decoded
	for index, fixture := range fixtures {
		var raw []Record
		decoder := json.NewDecoder(bytes.NewReader(fixture.Data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&raw); err != nil {
			return result, fmt.Errorf("fixtures: %s: invalid fixture JSON: %w", fixture.Name, err)
		}
		if decoder.More() {
			return result, fmt.Errorf("fixtures: %s: trailing data after fixture array", fixture.Name)
		}
		for i, record := range raw {
			row, err := decode(ctx, byLabel, record)
			if err != nil {
				return result, fmt.Errorf("fixtures: %s record %d: %w", fixture.Name, i+1, err)
			}
			row.fixture = index
			records = append(records, row)
		}
	}
	// A fixture's models in file order, for the IfEmpty report.
	fixtureModels := make([][]*modelInfo, len(fixtures))
	for _, record := range records {
		if !slices.Contains(fixtureModels[record.fixture], record.info) {
			fixtureModels[record.fixture] = append(fixtureModels[record.fixture], record.info)
		}
	}
	slices.SortStableFunc(records, func(a, b decoded) int { return a.info.index - b.info.index })
	skipped := make([]bool, len(fixtures))
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if tx.Dialector.Name() == "postgres" {
			if err := tx.Exec("SET CONSTRAINTS ALL DEFERRED").Error; err != nil {
				return err
			}
		}
		if opts.IfEmpty {
			// Decide every fixture before the first write, so fixtures that
			// share an empty table load together.
			populated := map[*modelInfo]bool{}
			for index := range fixtures {
				for _, info := range fixtureModels[index] {
					hasRows, checked := populated[info]
					if !checked {
						if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM ?)", clause.Table{Name: info.model.Table}).Scan(&hasRows).Error; err != nil {
							return fmt.Errorf("fixtures: inspect %s: %w", info.label, err)
						}
						populated[info] = hasRows
					}
					if hasRows {
						skipped[index] = true
						result.Skipped = append(result.Skipped, SkippedFixture{Fixture: fixtures[index].Name, Model: info.label, Table: info.model.Table})
						break
					}
				}
			}
		}
		touched := map[*modelInfo]bool{}

		const (
			maxBatchRows   = 250
			maxBatchParams = 65000
		)
		var (
			batchInfo         *modelInfo
			batchConflictCols []clause.Column
			batchUpdates      []string
			batchColSig       string
			batchFirstKey     string
			batchRows         []map[string]any
			batchSeenKeys     = map[string]struct{}{}
			batchMaxRows      = maxBatchRows
		)
		flushBatch := func() error {
			if len(batchRows) == 0 {
				return nil
			}
			conflict := clause.OnConflict{Columns: batchConflictCols, DoNothing: len(batchUpdates) == 0}
			if len(batchUpdates) > 0 {
				conflict.DoUpdates = clause.AssignmentColumns(batchUpdates)
			}
			// A map insert writes exactly the given columns; struct inserts
			// would replace zero values with GORM defaults and timestamps.
			var payload any = batchRows
			if len(batchRows) == 1 {
				payload = batchRows[0]
			}
			write := tx.Table(batchInfo.model.Table).Clauses(conflict).Create(payload)
			if write.Error != nil {
				return fmt.Errorf("fixtures: load %s %s: %w", batchInfo.label, batchFirstKey, write.Error)
			}
			touched[batchInfo] = true
			batchRows = batchRows[:0]
			clear(batchSeenKeys)
			batchInfo = nil
			return nil
		}

		for _, record := range records {
			if skipped[record.fixture] {
				continue
			}
			result.Objects++
			info := record.info
			// For an existing composite-key row identified by a natural key,
			// update directly: PostgreSQL checks missing primary-key parts before
			// ON CONFLICT can match the natural-key constraint.
			if len(info.pks) > 1 && len(record.conflictCols) != len(info.pks) {
				if err := flushBatch(); err != nil {
					return err
				}
				key := map[string]any{}
				for _, col := range record.conflictCols {
					key[col.Name] = record.columns[col.Name]
				}
				updates := map[string]any{}
				for _, col := range record.updates {
					updates[col] = record.columns[col]
				}
				if len(updates) > 0 {
					write := tx.Table(info.model.Table).Where(key).Updates(updates)
					if write.Error != nil {
						return fmt.Errorf("fixtures: load %s %s: %w", info.label, record.keyLabel, write.Error)
					}
					if write.RowsAffected == 1 {
						touched[info] = true
						continue
					}
				} else {
					var exists int64
					if err := tx.Table(info.model.Table).Where(key).Count(&exists).Error; err != nil {
						return fmt.Errorf("fixtures: load %s %s: %w", info.label, record.keyLabel, err)
					}
					if exists == 1 {
						touched[info] = true
						continue
					}
				}
				conflict := clause.OnConflict{Columns: record.conflictCols, DoNothing: len(record.updates) == 0}
				if len(record.updates) > 0 {
					conflict.DoUpdates = clause.AssignmentColumns(record.updates)
				}
				write := tx.Table(info.model.Table).Clauses(conflict).Create(record.columns)
				if write.Error != nil {
					return fmt.Errorf("fixtures: load %s %s: %w", info.label, record.keyLabel, write.Error)
				}
				touched[info] = true
				continue
			}

			colSig := recordColumnSignature(record)
			_, dupKey := batchSeenKeys[record.keyLabel]
			if batchInfo != nil && (batchInfo != info || colSig != batchColSig || dupKey || len(batchRows) >= batchMaxRows) {
				if err := flushBatch(); err != nil {
					return err
				}
			}
			if batchInfo == nil {
				batchInfo = info
				batchConflictCols = record.conflictCols
				batchUpdates = record.updates
				batchColSig = colSig
				batchFirstKey = record.keyLabel
				cols := max(len(record.columns), 1)
				batchMaxRows = min(maxBatchRows, max(1, maxBatchParams/cols))
			}
			batchSeenKeys[record.keyLabel] = struct{}{}
			batchRows = append(batchRows, record.columns)
		}
		if err := flushBatch(); err != nil {
			return err
		}
		for _, info := range infos {
			if touched[info] {
				if err := resetSequence(tx, info); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return LoadResult{}, err
	}
	for index, fixture := range fixtures {
		if !skipped[index] {
			result.Loaded = append(result.Loaded, fixture.Name)
		}
	}
	return result, nil
}

func decode(ctx context.Context, byLabel map[string]*modelInfo, record Record) (decoded, error) {
	info := byLabel[record.Model]
	if info == nil {
		return decoded{}, fmt.Errorf("unknown model %q", record.Model)
	}
	hasPK := len(record.PK) > 0 && string(record.PK) != "null"
	hasNK := len(record.NaturalKey) > 0
	if hasPK && hasNK {
		return decoded{}, fmt.Errorf("%s: specify either pk or natural_key, not both", info.label)
	}
	if !hasPK && !hasNK {
		return decoded{}, fmt.Errorf("%s: pk or natural_key is required", info.label)
	}

	// Decode into the model's Go field types, then take GORM's database
	// values so Valuer and serializer fields write as they do at runtime.
	row := reflect.New(info.model.Type).Elem()
	result := decoded{info: info, columns: map[string]any{}}
	keyCols := map[string]bool{}

	if hasPK {
		parts := []json.RawMessage{record.PK}
		if len(info.pks) > 1 {
			if err := json.Unmarshal(record.PK, &parts); err != nil || len(parts) != len(info.pks) {
				return decoded{}, fmt.Errorf("%s pk: composite key needs %d ordered values", info.label, len(info.pks))
			}
		}
		result.keyLabel = "pk " + string(record.PK)
		for i, field := range info.pks {
			if len(parts[i]) == 0 || string(parts[i]) == "null" {
				return decoded{}, fmt.Errorf("%s pk: column %s must not be null", info.label, field.DBName)
			}
			if err := json.Unmarshal(parts[i], field.ReflectValueOf(ctx, row).Addr().Interface()); err != nil {
				return decoded{}, fmt.Errorf("%s pk %s: %w", info.label, field.DBName, err)
			}
			result.conflictCols = append(result.conflictCols, clause.Column{Name: field.DBName})
			result.columns[field.DBName], _ = field.ValueOf(ctx, row)
			keyCols[field.DBName] = true
		}
	} else {
		if len(info.naturalKey) == 0 {
			return decoded{}, fmt.Errorf("%s: model has no natural key configured", info.label)
		}
		if len(record.NaturalKey) != len(info.naturalKey) {
			return decoded{}, fmt.Errorf("%s: natural_key has %d value(s), want %d", info.label, len(record.NaturalKey), len(info.naturalKey))
		}
		var parts []string
		for i, nkf := range info.naturalKey {
			rawVal := record.NaturalKey[i]
			if len(rawVal) == 0 || string(rawVal) == "null" {
				return decoded{}, fmt.Errorf("%s: natural_key column %q must not be null", info.label, nkf.DBName)
			}
			if err := json.Unmarshal(rawVal, nkf.ReflectValueOf(ctx, row).Addr().Interface()); err != nil {
				return decoded{}, fmt.Errorf("%s natural_key %s: %w", info.label, nkf.DBName, err)
			}
			result.columns[nkf.DBName], _ = nkf.ValueOf(ctx, row)
			result.conflictCols = append(result.conflictCols, clause.Column{Name: nkf.DBName})
			keyCols[nkf.DBName] = true
			parts = append(parts, string(rawVal))
		}
		result.keyLabel = "natural_key [" + strings.Join(parts, ",") + "]"
	}

	for _, field := range info.fields {
		raw, ok := record.Fields[field.DBName]
		if !ok {
			continue
		}
		if keyCols[field.DBName] {
			return decoded{}, fmt.Errorf("%s: key column %q must not be repeated in fields", info.label, field.DBName)
		}
		if err := json.Unmarshal(raw, field.ReflectValueOf(ctx, row).Addr().Interface()); err != nil {
			return decoded{}, fmt.Errorf("%s.%s: %w", info.label, field.DBName, err)
		}
		result.columns[field.DBName], _ = field.ValueOf(ctx, row)
		result.updates = append(result.updates, field.DBName)
	}
	if len(result.updates) != len(record.Fields) {
		for name := range record.Fields {
			if keyCols[name] {
				return decoded{}, fmt.Errorf("%s: key column %q must not be repeated in fields", info.label, name)
			}
			if _, ok := result.columns[name]; !ok {
				return decoded{}, fmt.Errorf("%s: unknown field %q", info.label, name)
			}
		}
	}
	return result, nil
}

func resetSequence(tx *gorm.DB, info *modelInfo) error {
	if tx.Dialector.Name() == "sqlite" {
		return nil
	} // SQLite advances AUTOINCREMENT on explicit inserts.
	var sequence *string
	quotedTable := `"` + info.model.Table + `"`
	if err := tx.Raw("SELECT pg_get_serial_sequence(?, ?)", quotedTable, info.pk.DBName).Scan(&sequence).Error; err != nil {
		return fmt.Errorf("fixtures: find %s sequence: %w", info.label, err)
	}
	if sequence == nil {
		return nil
	}
	column := `"` + strings.ReplaceAll(info.pk.DBName, `"`, `""`) + `"`
	query := "SELECT setval(?, COALESCE(MAX(" + column + "), 1), MAX(" + column + ") IS NOT NULL) FROM " + quotedTable
	if err := tx.Exec(query, *sequence).Error; err != nil {
		return fmt.Errorf("fixtures: reset %s sequence: %w", info.label, err)
	}
	return nil
}

// Find locates a fixture by name in the apps' Fixtures filesystems. NAME may
// omit the .json extension. A name present in more than one app is ambiguous;
// qualify it as APP/NAME.
func Find(apps []cicadel.App, name string) (Fixture, error) {
	appName, file, qualified := strings.Cut(name, "/")
	if !qualified {
		appName, file = "", name
	} else if appName == "" {
		return Fixture{}, fmt.Errorf("fixtures: no fixture named %q; qualify it as APP/NAME", name)
	}
	var matches []Fixture
	for _, app := range apps {
		if app.Fixtures == nil || appName != "" && app.Name != appName {
			continue
		}
		for _, candidate := range []string{file, file + ".json"} {
			if !fs.ValidPath(candidate) || path.Ext(candidate) != ".json" {
				continue
			}
			data, err := fs.ReadFile(app.Fixtures, candidate)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return Fixture{}, fmt.Errorf("fixtures: read %s/%s: %w", app.Name, candidate, err)
			}
			matches = append(matches, Fixture{Name: app.Name + "/" + candidate, Data: data})
			break
		}
	}
	switch len(matches) {
	case 0:
		return Fixture{}, fmt.Errorf("fixtures: no fixture named %q", name)
	case 1:
		return matches[0], nil
	}
	return Fixture{}, fmt.Errorf("fixtures: fixture %q is ambiguous; qualify it as APP/%s", name, file)
}

func recordColumnSignature(r decoded) string {
	var b strings.Builder
	for i, c := range r.conflictCols {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(c.Name)
	}
	b.WriteByte('|')
	cols := make([]string, 0, len(r.columns))
	for k := range r.columns {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	for i, k := range cols {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
	}
	b.WriteByte('|')
	for i, u := range r.updates {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(u)
	}
	return b.String()
}
