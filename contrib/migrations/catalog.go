package migrations

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Ref struct {
	App     string `json:"app"`
	Version int64  `json:"version"`
}

func (r Ref) String() string { return fmt.Sprintf("%s:%d", r.App, r.Version) }
func (r Ref) valid() bool    { return label.MatchString(r.App) && r.Version > 0 }

type Migration struct {
	Ref                    Ref
	Parents                []Ref
	Before                 State
	Dependencies           []Ref
	Path, SHA256, Up, Down string
	Schema                 State
	Irreversible           bool
	NonTransactional       bool
	SchemaOnly             bool
	explicitOperations     bool
	Operations             []Operation
}

// ReadHistory validates immutable generated files without loading today's models.
func ReadHistory(d Definition) ([]Migration, error) {
	if d.Source == nil && strings.TrimSpace(d.Directory) == "" {
		return nil, fmt.Errorf("migration source is required for %s", d.Name)
	}
	if _, err := readSourceDir(d); err != nil {
		return nil, fmt.Errorf("read migration source for %s: %w", d.Name, err)
	}
	if d.Source != nil && d.Directory != "" {
		return nil, fmt.Errorf("choose a source directory or filesystem, not both")
	}
	if !label.MatchString(d.Name) {
		return nil, fmt.Errorf("invalid app name")
	}
	if d.Provider != "" && d.Provider != "postgres" && d.Provider != "sqlite" {
		return nil, fmt.Errorf("unsupported database provider %q", d.Provider)
	}
	graph, err := readGraph(d)
	if err != nil {
		return nil, err
	}
	var result []Migration
	for _, node := range graph.Nodes {
		a := node.Artifact
		var up, down string
		irreversible := false
		if node.Imported != nil {
			var err error
			up, down, err = parseLegacySQL(string(node.Data))
			if err != nil {
				return nil, err
			}
			irreversible = !node.Imported.Reversible || strings.TrimSpace(down) == ""
			if irreversible {
				down = irreversibleSQL
			}
		} else {
			body := strings.SplitN(string(node.Data), "-- +goose Up\n", 2)
			parts := strings.SplitN(body[1], "-- +goose Down\n", 2)
			clean := func(s string) string {
				s = strings.ReplaceAll(s, "-- +goose StatementBegin\n", "")
				return strings.ReplaceAll(s, "-- +goose StatementEnd", "")
			}
			up, down = clean(parts[0]), clean(parts[1])
			irreversible = strings.Contains(down, irreversibleSQL)
		}
		// Authored operation sequences can contain data effects that a snapshot
		// alone cannot prove safe to collapse into a replacement bundle.
		schemaOnly := node.Imported == nil && len(a.Operations) == 0
		for _, change := range a.Changes {
			if change.Kind == "data" || change.Kind == "schema" || change.Using != "" || change.ReverseUsing != "" || change.Backfill != "" || change.Up != "" || change.Down != "" {
				schemaOnly = false
			}
		}
		nonTransactional := a.ConcurrentIndex != "" || a.NonTransactionalData || len(a.Operations) == 1 && (a.Operations[0].Kind == "create_index_concurrently" || a.Operations[0].Kind == "drop_index_concurrently")
		m := Migration{NonTransactional: nonTransactional, SchemaOnly: schemaOnly, Ref: Ref{a.App, a.Version}, Before: node.Before, Dependencies: append([]Ref(nil), a.Dependencies...), Path: node.Path, SHA256: node.Hash, Up: up, Down: down, Schema: a.Schema, Irreversible: irreversible}
		if node.Imported == nil {
			m.Operations = node.Ops
			m.explicitOperations = len(a.Operations) > 0
		}

		for _, v := range node.Parents {
			ref := Ref{a.App, v}
			m.Parents = append(m.Parents, ref)
			m.Dependencies = append(m.Dependencies, ref)
		}
		result = append(result, m)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Ref.Version < result[j].Ref.Version })
	return result, nil
}

type Catalog struct {
	migrations   map[Ref]Migration
	replacements []Replacement
	order        []Ref
	retired      map[string]int64
}

// Replacements returns detached replacement descriptions in source order.
func (c *Catalog) Replacements() []Replacement {
	result := make([]Replacement, len(c.replacements))
	for i, replacement := range c.replacements {
		result[i] = replacement
		result[i].Members = append([]ReplacementMember(nil), replacement.Members...)
	}
	return result
}

func Load(definitions ...Definition) (*Catalog, error) {
	c := &Catalog{migrations: map[Ref]Migration{}, retired: map[string]int64{}}
	apps := map[string]bool{}
	for _, d := range definitions {
		if apps[d.Name] {
			return nil, fmt.Errorf("duplicate app %s", d.Name)
		}
		apps[d.Name] = true
		ms, err := ReadHistory(d)
		if err != nil {
			return nil, err
		}
		heads := map[Ref]bool{}
		for _, m := range ms {
			c.migrations[m.Ref] = m
			heads[m.Ref] = true
			for _, p := range m.Parents {
				delete(heads, p)
			}
		}
		if len(heads) > 1 {
			return nil, fmt.Errorf("branch conflict in %s: explicit merge required", d.Name)
		}
	}
	refs := make([]Ref, 0, len(c.migrations))
	for r := range c.migrations {
		refs = append(refs, r)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].App != refs[j].App {
			return refs[i].App < refs[j].App
		}
		return refs[i].Version < refs[j].Version
	})
	status := map[Ref]int{}
	var stack []string
	var visit func(Ref) error
	visit = func(r Ref) error {
		m, ok := c.migrations[r]
		if !ok {
			return fmt.Errorf("missing migration dependency %s", r)
		}
		if status[r] == 1 {
			// Cross-app foreign key cycles must be split: record one side's
			// constraint in a later migration through a Deferred reference.
			start := 0
			for i, s := range stack {
				if s == r.String() {
					start = i
				}
			}
			return fmt.Errorf("migration dependency cycle %s -> %s; move one foreign key into a later migration with a Deferred ReferenceSource", strings.Join(stack[start:], " -> "), r)
		}
		if status[r] == 2 {
			return nil
		}
		status[r] = 1
		stack = append(stack, r.String())
		defer func() { stack = stack[:len(stack)-1] }()
		deps := append([]Ref(nil), m.Dependencies...)
		sort.Slice(deps, func(i, j int) bool { return deps[i].String() < deps[j].String() })
		for _, d := range deps {
			if err := visit(d); err != nil {
				return err
			}
		}
		status[r] = 2
		c.order = append(c.order, r)
		return nil
	}
	for _, r := range refs {
		if err := visit(r); err != nil {
			return nil, err
		}
	}
	if err := c.validateReferences(); err != nil {
		return nil, err
	}
	if err := c.loadReplacements(definitions); err != nil {
		return nil, err
	}
	return c, nil
}

// Ordered returns a detached catalog in deterministic dependency order.
func (c *Catalog) Ordered() []Migration {
	result := make([]Migration, 0, len(c.order))
	for _, r := range c.order {
		result = append(result, cloneMigration(c.migrations[r]))
	}
	return result
}

// ResolveTarget accepts a numeric version, the recorded filename, or its
// descriptive suffix. Ambiguous names are rejected rather than guessed.
func (c *Catalog) ResolveTarget(app, target string) (int64, error) {
	if target == "zero" || target == "0" {
		return 0, nil
	}
	if version, err := strconv.ParseInt(target, 10, 64); err == nil {
		if _, ok := c.migrations[Ref{app, version}]; ok {
			return version, nil
		}
		return 0, fmt.Errorf("unknown target %s:%s", app, target)
	}
	var matches []int64
	for _, r := range c.order {
		m := c.migrations[r]
		if m.Ref.App != app {
			continue
		}
		base := filepath.Base(m.Path)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		_, suffix, _ := strings.Cut(stem, "_")
		if target == base || target == stem || target == suffix {
			matches = append(matches, m.Ref.Version)
		}
	}
	if len(matches) != 1 {
		return 0, fmt.Errorf("target %s:%s matches %d migrations", app, target, len(matches))
	}
	return matches[0], nil
}

// PlanApp changes only the selected app and dependencies needed by its target.
// Already applied migrations in other apps remain selected; a rollback that
// would orphan one of them is rejected by Plan.
func (c *Catalog) PlanApp(applied map[Ref]string, app string, target int64) ([]Step, error) {
	if target < 0 {
		return nil, fmt.Errorf("unknown target %s:%d", app, target)
	}
	latest := map[string]int64{}
	for _, ref := range c.order {
		latest[ref.App] = 0
	}
	for ref := range applied {
		if ref.Version > latest[ref.App] {
			latest[ref.App] = ref.Version
		}
	}
	latest[app] = target
	seen := map[Ref]bool{}
	var visit func(Ref)
	visit = func(ref Ref) {
		if seen[ref] {
			return
		}
		seen[ref] = true
		m, ok := c.migrations[ref]
		if !ok {
			return
		}
		for _, dep := range m.Dependencies {
			if dep.Version > latest[dep.App] {
				latest[dep.App] = dep.Version
			}
			visit(dep)
		}
	}
	if target > 0 {
		visit(Ref{app, target})
	}
	return c.Plan(applied, latest)
}

type Step struct {
	Migration   Migration
	Down        bool
	Replacement *Replacement
}

// Plan validates the complete applied set and checksums before planning. Targets
// override individual apps; omitted apps target their latest available version.
// A target may be zero. Dependencies are never silently rolled back or ignored.
func (c *Catalog) Plan(applied map[Ref]string, targets map[string]int64) ([]Step, error) {
	latest := map[string]int64{}
	for _, r := range c.order {
		if r.Version > latest[r.App] {
			latest[r.App] = r.Version
		}
	}
	for app, target := range targets {
		if boundary := c.retired[app]; boundary > 0 && target < boundary {
			return nil, fmt.Errorf("%s history is retired through %d; rollback below this boundary requires restoring the original migration files from the retirement manifest and a database backup", app, boundary)
		}
		_, ok := latest[app]
		_, exists := c.migrations[Ref{app, target}]
		if !ok || target < 0 || (target != 0 && !exists) {
			return nil, fmt.Errorf("unknown target %s:%d", app, target)
		}
		latest[app] = target
	}
	wanted := map[Ref]bool{}
	var include func(Ref)
	include = func(r Ref) {
		if wanted[r] {
			return
		}
		wanted[r] = true
		for _, p := range c.migrations[r].Parents {
			include(p)
		}
	}
	for app, v := range latest {
		if v > 0 {
			include(Ref{app, v})
		}
	}

	for r, hash := range applied {
		m, ok := c.migrations[r]
		if !ok {
			return nil, fmt.Errorf("missing applied migration %s", r)
		}
		if m.SHA256 != hash {
			return nil, fmt.Errorf("edited applied migration %s", r)
		}
		for _, d := range m.Dependencies {
			if _, ok := applied[d]; !ok {
				return nil, fmt.Errorf("inconsistent applied dependency %s -> %s", r, d)
			}
		}
	}
	for app, boundary := range c.retired {
		count := 0
		for ref := range applied {
			if ref.App == app && ref.Version <= boundary {
				count++
			}
		}
		if count > 0 {
			for _, m := range c.migrations {
				if m.Ref.App == app && m.Ref.Version <= boundary {
					if _, ok := applied[m.Ref]; !ok {
						return nil, fmt.Errorf("%s has a partially applied retired history through %d; restore original migrations from the retirement manifest, migrate, then deploy the retired history", app, boundary)
					}
				}
			}
		}
	}
	for _, r := range c.order {
		if wanted[r] {
			for _, d := range c.migrations[r].Dependencies {
				if !wanted[d] {
					return nil, fmt.Errorf("target %s requires %s", r, d)
				}
			}
		}
	}
	wantedState := map[Ref]string{}
	for ref := range wanted {
		wantedState[ref] = c.migrations[ref].SHA256
	}
	if _, err := c.state(wantedState); err != nil {
		return nil, err
	}
	var steps []Step
	for i := len(c.order) - 1; i >= 0; i-- {
		r := c.order[i]
		if _, ok := applied[r]; ok && !wanted[r] {
			m := c.migrations[r]
			if m.Irreversible {
				return nil, fmt.Errorf("irreversible migration %s; restore backup or forward repair", r)
			}
			steps = append(steps, Step{Migration: m, Down: true})
		}
	}
	for _, r := range c.order {
		if _, ok := applied[r]; !ok && wanted[r] {
			steps = append(steps, Step{Migration: c.migrations[r]})
		}
	}
	return c.groupReplacements(steps, applied), nil
}

func (c *Catalog) state(applied map[Ref]string) (State, error) {
	var state State
	for _, ref := range c.order {
		if _, ok := applied[ref]; !ok {
			continue
		}
		m := c.migrations[ref]
		var err error
		state, err = applySchemaDelta(state, m.Before, m.Schema)
		if err != nil {
			return State{}, fmt.Errorf("%s: %w", ref, err)
		}
	}
	return state, nil
}
