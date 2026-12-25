// Package migrations generates reviewable PostgreSQL migrations from registered
// GORM models. It never connects to a database or calls AutoMigrate.
package migrations

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gorm.io/gorm/schema"
)

var ErrChanges = errors.New("model changes require a migration")
var label = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
var migrationFile = regexp.MustCompile(`^([0-9]+)_([a-z][a-z0-9_]*)\.sql$`)

const statePrefix = "-- cicadel-model-state: "

type Definition struct {
	// Alias is the PostgreSQL database containing this app's migration history.
	// Empty is the historical default database.
	Alias       string
	CustomTypes map[string]CustomType
	// IndexIncludes adds PostgreSQL INCLUDE columns to named GORM indexes.
	IndexIncludes map[string][]string
	// Exclusions declares PostgreSQL exclusion constraints by table name.
	Exclusions map[string][]ExclusionConstraint
	// Source supports embedded/package-owned histories for read-only catalog loading.
	Source         fs.FS
	References     []ReferenceSource
	Name           string
	Directory      string
	Models         []any
	NamingStrategy schema.Namer
	// SQLite validates portability before writing the shared PostgreSQL artifact.
	Provider string
}
type Options struct {
	ConcurrentIndex string
	// NonTransactionalData runs one recorded data step outside a transaction.
	// A durable dirty marker requires explicit recovery after an interrupted run.
	NonTransactionalData bool
	Parents              []int64
	Version              int64
	Merge                bool
	Dependencies         []Ref
	Name                 string
	Check, DryRun        bool
	Changes              []Change
}
type Result struct {
	Path    string
	SQL     string
	Changed bool
	Version int64
	// DeferredForeignKeys lists "table.constraint" foreign keys omitted because a
	// Deferred reference's pinned version is not recorded yet. Generate again
	// after it is recorded to add them in a later migration.
	DeferredForeignKeys []string
}
type artifact struct {
	DatabaseAlias        string      `json:"database_alias,omitempty"`
	Operations           []Operation `json:"operations,omitempty"`
	RendererVersion      int         `json:"renderer_version,omitempty"`
	ConcurrentIndex      string      `json:"concurrent_index,omitempty"`
	NonTransactionalData bool        `json:"nontransactional_data,omitempty"`
	Parents              []parent    `json:"parents,omitempty"`
	Merge                bool        `json:"merge,omitempty"`
	Dependencies         []Ref       `json:"dependencies,omitempty"`
	Format               int         `json:"format"`
	Provider             string      `json:"provider"`
	App                  string      `json:"app"`
	Version              int64       `json:"version"`
	ParentSHA256         string      `json:"parent_sha256"`
	Schema               State       `json:"schema"`
	Changes              []Change    `json:"changes,omitempty"`
}

func encode(a artifact, before State) ([]byte, error) {
	data, _, err := encodeWithOps(a, before)
	return data, err
}

func encodeWithOps(a artifact, before State) ([]byte, []Operation, error) {
	if a.Format < 1 || a.Format > FormatVersion {
		return nil, nil, fmt.Errorf("unsupported history format %d", a.Format)
	}
	if a.Format < 3 && (a.Merge || len(a.Parents) > 0) {
		return nil, nil, fmt.Errorf("legacy format cannot contain graph parents or merges")
	}
	rendererVersion := a.RendererVersion
	if rendererVersion == 0 {
		rendererVersion = 1 // Existing recorded artifacts predate this field.
	}
	if rendererVersion < 1 || rendererVersion > CurrentRendererVersion {
		return nil, nil, fmt.Errorf("unsupported PostgreSQL renderer version %d", rendererVersion)
	}
	for _, dep := range a.Dependencies {
		if !dep.valid() || dep.App == a.App {
			return nil, nil, fmt.Errorf("dependency must name another app and positive version")
		}
	}
	var prefix, suffix string
	var irreversible bool
	if a.Format == 1 && (len(a.Changes) > 0 || len(a.Dependencies) > 0) {
		return nil, nil, errors.New("format 1 cannot contain declarations")
	}
	if a.Format >= 2 {
		var e error
		before, prefix, suffix, irreversible, e = declaredVersion(rendererVersion, before, a.Changes)
		if e != nil {
			return nil, nil, e
		}
	}
	var ops []Operation
	var err error
	if len(a.Operations) > 0 {
		if a.Format < 3 || len(a.Changes) > 0 {
			return nil, nil, fmt.Errorf("recorded operations require format 3 and cannot mix with changes")
		}
		ops = a.Operations
	} else if a.Format == 1 {
		ops, err = diffV1(before, a.Schema)
	} else {
		ops, err = Diff(before, a.Schema)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(ops) == 0 && len(a.Changes) == 0 && !a.Merge {
		return nil, nil, errors.New("empty migration in history")
	}
	up, down, err := renderOperations(rendererVersion, ops)
	if err != nil {
		return nil, nil, err
	}
	if a.Format >= 2 {
		if prefix != "" {
			up = strings.TrimSpace(prefix + "\n\n" + up)
		}
		if irreversible {
			down = "-- +goose StatementBegin\n" + irreversibleSQL + "\n-- +goose StatementEnd"
		} else if suffix != "" {
			down = strings.TrimSpace(down + "\n\n" + suffix)
		}
	}
	if a.Merge && up == "" {
		up = "SELECT 1;"
		down = "SELECT 1;"
	}
	header := ""
	if a.NonTransactionalData {
		if a.Format < 3 || a.ConcurrentIndex != "" || a.Merge || len(ops) != 0 || len(a.Changes) != 1 || a.Changes[0].Kind != "data" || a.Changes[0].Down == "" {
			return nil, nil, fmt.Errorf("nontransactional data migration requires exactly one reversible data step and no schema changes")
		}
		header = "-- +goose NO TRANSACTION\n"
	}
	if a.ConcurrentIndex != "" {
		if a.Format < 3 || len(a.Changes) > 0 || a.Merge || len(ops) != 1 || ops[0].Kind != "create_index" || ops[0].Index.Constraint || ops[0].Index.Name != a.ConcurrentIndex {
			return nil, nil, fmt.Errorf("concurrent migration must contain exactly one explicitly named added index")
		}
		up = strings.Replace(up, "INDEX ", "INDEX CONCURRENTLY ", 1)
		down = strings.Replace(down, "INDEX ", "INDEX CONCURRENTLY ", 1)
		header = "-- +goose NO TRANSACTION\n"
	}
	if len(a.Operations) > 0 {
		for _, op := range a.Operations {
			if op.Kind == "create_index_concurrently" || op.Kind == "drop_index_concurrently" {
				if len(a.Operations) != 1 || a.ConcurrentIndex != "" || a.NonTransactionalData {
					return nil, nil, fmt.Errorf("concurrent index operation must be the only operation in its migration")
				}
				header = "-- +goose NO TRANSACTION\n"
			}
		}
	}
	data, err := json.Marshal(a)
	if err != nil {
		return nil, nil, err
	}
	recordedOps := ops
	if a.ConcurrentIndex != "" && len(recordedOps) == 1 {
		recordedOps = append([]Operation(nil), recordedOps...)
		recordedOps[0].Kind = "create_index_concurrently"
	}
	return []byte(statePrefix + string(data) + "\n-- Generated by Cicadel. Review before applying; do not edit recorded history.\n" + header + "-- +goose Up\n" + up + "\n-- +goose Down\n" + down + "\n"), recordedOps, nil
}

// Generate records a model change as one atomically published SQL file containing
// its schema snapshot. Check and DryRun do not create directories or files.
func Generate(d Definition, options Options) (Result, error) { return generate(d, options, nil, true) }

// Record writes a historical schema transition without loading current models.
// Use explicit schema/data declarations; authored models remain authoritative for
// the ordinary Generate workflow.
func Record(d Definition, after State, options Options) (Result, error) {
	return generate(d, options, &after, true)
}

// RecordOperations writes typed operations and their resulting schema snapshot
// into an installable package's immutable migration history. The package author
// owns the snapshot; the renderer validates operations before publishing SQL.
func RecordOperations(d Definition, after State, operations []Operation, options Options) (Result, error) {
	if len(operations) == 0 || len(options.Changes) > 0 {
		return Result{}, fmt.Errorf("record operations requires operations and no declared changes")
	}
	return generateOperations(d, options, &after, operations, true)
}

// RecordData records SQL against the latest historical snapshot, independently
// of today's model definitions.
func RecordData(d Definition, up, down string, options Options) (Result, error) {
	before, _, err := history(d)
	if err != nil {
		return Result{}, err
	}
	options.Changes = append(options.Changes, Change{Kind: "data", Up: up, Down: down})
	// The schema is the recorded head, which an earlier release may have
	// written under older rules; a data step must not be refused for it.
	return generate(d, options, &before.Schema, false)
}

// HistoricalState reconstructs a validated app snapshot without loading current
// Go models. Version zero is the empty state; a missing or edited file fails.
func HistoricalState(d Definition, version int64) (State, error) {
	g, err := readGraph(d)
	if err != nil {
		return State{}, err
	}
	if version == 0 {
		return State{}, nil
	}
	if _, ok := g.Nodes[version]; !ok {
		return State{}, fmt.Errorf("missing historical snapshot %s:%d", d.Name, version)
	}
	return g.state([]int64{version})
}
func generate(d Definition, options Options, historical *State, strict bool) (Result, error) {
	return generateOperations(d, options, historical, nil, strict)
}

// strict applies validateGenerated to the new snapshot; it is false only when
// the snapshot is the recorded head itself (RecordData).
func generateOperations(d Definition, options Options, historical *State, operations []Operation, strict bool) (Result, error) {
	options.Dependencies = append([]Ref(nil), options.Dependencies...)
	var result Result
	if d.Source != nil {
		return result, fmt.Errorf("generate in the source checkout; embedded histories are read-only")
	}
	if !label.MatchString(d.Name) || strings.TrimSpace(d.Directory) == "" {
		return result, errors.New("app name and migration directory are required")
	}
	if d.Provider != "" && d.Provider != "postgres" && d.Provider != "sqlite" {
		return result, fmt.Errorf("provider %q is not supported", d.Provider)
	}
	if options.Name == "" {
		options.Name = "models"
	}
	if !label.MatchString(options.Name) {
		return result, errors.New("migration name must be a lowercase identifier of at most 40 characters")
	}
	if options.Check && options.DryRun {
		return result, errors.New("check and dry-run are mutually exclusive")
	}
	var current State
	var deferred []string
	var err error
	if historical != nil {
		current = *historical
		err = current.validate()
	} else {
		var refs []ReferenceState
		var pending []Ref
		refs, pending, err = resolveReferences(d.References)
		if err == nil {
			var collector *[]string
			if len(pending) > 0 {
				collector = &deferred
			}
			current, err = snapshot(d.Models, d.NamingStrategy, refs, d.CustomTypes, collector)
			if err == nil {
				err = applyIndexAndExclusionDeclarations(&current, d.IndexIncludes, d.Exclusions)
			}
			sort.Strings(deferred)
			deferred = slices.Compact(deferred)
		}
	}
	if err == nil && strict {
		err = current.validateGenerated()
	}
	if err != nil {
		return result, err
	}
	for _, reference := range current.References {
		found := false
		for _, dep := range options.Dependencies {
			if dep == reference.Ref {
				found = true
			}
		}
		if !found {
			options.Dependencies = append(options.Dependencies, reference.Ref)
		}
	}
	sort.Slice(options.Dependencies, func(i, j int) bool {
		if options.Dependencies[i].App != options.Dependencies[j].App {
			return options.Dependencies[i].App < options.Dependencies[j].App
		}
		return options.Dependencies[i].Version < options.Dependencies[j].Version
	})
	for i, dep := range options.Dependencies {
		if i > 0 && dep == options.Dependencies[i-1] {
			return Result{}, fmt.Errorf("duplicate dependency %s", dep)
		}
	}
	// Validate against history before creating a directory, then re-read under lock.
	plan := func() (Result, error) {
		graph, e := readGraph(d)
		if e != nil {
			return Result{}, e
		}
		parents := append([]int64(nil), options.Parents...)
		if len(parents) == 0 {
			parents = append(parents, graph.Heads...)
		}
		sort.Slice(parents, func(i, j int) bool { return parents[i] < parents[j] })
		if len(parents) > 1 && !options.Merge {
			return Result{}, fmt.Errorf("branch conflict: heads %v; explicit Merge is required", parents)
		}
		if options.Merge && len(parents) < 2 {
			return Result{}, fmt.Errorf("merge requires at least two parents")
		}
		if options.Merge && !slices.Equal(parents, graph.Heads) {
			return Result{}, fmt.Errorf("merge parents %v must be all current branch heads %v", parents, graph.Heads)
		}
		for i, v := range parents {
			if i > 0 && v == parents[i-1] {
				return Result{}, fmt.Errorf("duplicate parent %d", v)
			}
		}
		before, e := graph.state(parents)
		if e != nil {
			return Result{}, e
		}
		if d.Provider == "sqlite" {
			if options.NonTransactionalData || len(operations) > 0 {
				return Result{}, fmt.Errorf("sqlite: explicit SQL or operations require PostgreSQL generation")
			}
			if _, err := (SQLiteRenderer{}).Render(before, current, RenderOptions{Changes: options.Changes, ConcurrentIndex: options.ConcurrentIndex}); err != nil {
				return Result{}, err
			}
		}
		version := graph.Last + 1
		if options.Version != 0 {
			version = options.Version
		}
		if graph.Last == 0 && version != 1 {
			return Result{}, fmt.Errorf("initial version must be 1")
		}
		if version <= graph.Last {
			return Result{}, fmt.Errorf("new version must exceed existing versions")
		}

		adjusted, _, _, _, e := declared(before, options.Changes)
		if e != nil {
			return Result{}, e
		}
		var ops []Operation
		if len(operations) > 0 {
			ops = operations
		} else {
			ops, e = Diff(adjusted, current)
		}
		if e != nil {
			return Result{}, e
		}
		if options.Merge && (len(ops) != 0 || len(options.Changes) != 0) {
			return Result{}, fmt.Errorf("merge must only join compatible branch schemas; record model changes in a later migration")
		}
		if len(ops) == 0 && len(options.Changes) == 0 && !options.Merge {
			return Result{DeferredForeignKeys: deferred}, nil
		}
		a := artifact{DatabaseAlias: d.Alias, RendererVersion: CurrentRendererVersion, ConcurrentIndex: options.ConcurrentIndex, NonTransactionalData: options.NonTransactionalData, Format: FormatVersion, Provider: "postgres", App: d.Name, Version: version, Merge: options.Merge, Schema: current, Changes: options.Changes, Dependencies: options.Dependencies, Operations: operations}
		for _, v := range parents {
			a.Parents = append(a.Parents, parent{v, graph.Nodes[v].Hash})
		}
		data, e := encode(a, before)
		if e != nil {
			return Result{}, e
		}
		return Result{Changed: true, Version: a.Version, DeferredForeignKeys: deferred, SQL: string(data), Path: filepath.Join(d.Directory, fmt.Sprintf("%05d_%s.sql", a.Version, options.Name))}, nil
	}
	result, err = plan()
	if err != nil || !result.Changed {
		return result, err
	}
	if options.Check {
		return result, ErrChanges
	}
	if options.DryRun {
		return result, nil
	}
	if err = os.MkdirAll(d.Directory, 0755); err != nil {
		return Result{}, err
	}
	lockPath := filepath.Join(d.Directory, ".cicadel-generation.lock")
	lock, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return Result{}, fmt.Errorf("acquire migration generation lock (remove a stale lock only after verifying no generator is running): %w", err)
	}
	lock.Close()
	defer os.Remove(lockPath)
	result, err = plan()
	if err != nil || !result.Changed {
		return result, err
	}
	temp, err := os.CreateTemp(d.Directory, ".cicadel-migration-*")
	if err != nil {
		return Result{}, err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.WriteString(result.SQL); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return Result{}, err
	}
	if err = os.Chmod(temp.Name(), 0644); err != nil {
		return Result{}, err
	}
	// Hard-link publishes a complete file without overwriting an existing version.
	if err = os.Link(temp.Name(), result.Path); err != nil {
		return Result{}, err
	}
	return result, nil
}
