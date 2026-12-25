package migrations

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
)

func cloneLiteral(l *Literal) *Literal {
	if l == nil {
		return nil
	}
	c := *l
	return &c
}

func cloneCustomType(ct *CustomType) *CustomType {
	if ct == nil {
		return nil
	}
	c := *ct
	return &c
}

func cloneColumn(c Column) Column {
	c.Custom = cloneCustomType(c.Custom)
	c.Default = cloneLiteral(c.Default)
	return c
}

func cloneIndex(idx Index) Index {
	idx.Columns = slices.Clone(idx.Columns)
	idx.OpClasses = slices.Clone(idx.OpClasses)
	idx.Expressions = slices.Clone(idx.Expressions)
	idx.Collations = slices.Clone(idx.Collations)
	idx.Sorts = slices.Clone(idx.Sorts)
	idx.Include = slices.Clone(idx.Include)
	return idx
}

func cloneForeignKey(fk ForeignKey) ForeignKey {
	fk.Columns = slices.Clone(fk.Columns)
	fk.References = slices.Clone(fk.References)
	return fk
}

func cloneExclusion(ex ExclusionConstraint) ExclusionConstraint {
	ex.Expressions = slices.Clone(ex.Expressions)
	ex.Operators = slices.Clone(ex.Operators)
	return ex
}

func cloneTable(t Table) Table {
	if t.Columns != nil {
		cols := make([]Column, len(t.Columns))
		for i, c := range t.Columns {
			cols[i] = cloneColumn(c)
		}
		t.Columns = cols
	}
	if t.Indexes != nil {
		idxs := make([]Index, len(t.Indexes))
		for i, idx := range t.Indexes {
			idxs[i] = cloneIndex(idx)
		}
		t.Indexes = idxs
	}
	if t.ForeignKeys != nil {
		fks := make([]ForeignKey, len(t.ForeignKeys))
		for i, fk := range t.ForeignKeys {
			fks[i] = cloneForeignKey(fk)
		}
		t.ForeignKeys = fks
	}
	t.Checks = slices.Clone(t.Checks)
	if t.Exclusions != nil {
		exs := make([]ExclusionConstraint, len(t.Exclusions))
		for i, ex := range t.Exclusions {
			exs[i] = cloneExclusion(ex)
		}
		t.Exclusions = exs
	}
	return t
}

func cloneState(s State) State {
	if s.References != nil {
		refs := make([]ReferenceState, len(s.References))
		for i, ref := range s.References {
			if ref.Tables != nil {
				tables := make([]Table, len(ref.Tables))
				for j, t := range ref.Tables {
					tables[j] = cloneTable(t)
				}
				ref.Tables = tables
			}
			refs[i] = ref
		}
		s.References = refs
	}
	if s.Tables != nil {
		tables := make([]Table, len(s.Tables))
		for i, t := range s.Tables {
			tables[i] = cloneTable(t)
		}
		s.Tables = tables
	}
	return s
}

func cloneOperation(op Operation) Operation {
	if op.PreviousComment != nil {
		v := *op.PreviousComment
		op.PreviousComment = &v
	}
	if op.Before != nil {
		c := cloneColumn(*op.Before)
		op.Before = &c
	}
	if op.Definition != nil {
		t := cloneTable(*op.Definition)
		op.Definition = &t
	}
	if op.Column != nil {
		c := cloneColumn(*op.Column)
		op.Column = &c
	}
	if op.Index != nil {
		idx := cloneIndex(*op.Index)
		op.Index = &idx
	}
	if op.ForeignKey != nil {
		fk := cloneForeignKey(*op.ForeignKey)
		op.ForeignKey = &fk
	}
	if op.Check != nil {
		chk := *op.Check
		op.Check = &chk
	}
	if op.Exclusion != nil {
		ex := cloneExclusion(*op.Exclusion)
		op.Exclusion = &ex
	}
	op.PrimaryKey = slices.Clone(op.PrimaryKey)
	if op.SourceState != nil {
		st := cloneState(*op.SourceState)
		op.SourceState = &st
	}
	op.RenameSequences = slices.Clone(op.RenameSequences)
	return op
}

func cloneMigration(m Migration) Migration {
	m.Parents = slices.Clone(m.Parents)
	m.Before = cloneState(m.Before)
	m.Dependencies = slices.Clone(m.Dependencies)
	m.Schema = cloneState(m.Schema)
	if m.Operations != nil {
		ops := make([]Operation, len(m.Operations))
		for i, op := range m.Operations {
			ops[i] = cloneOperation(op)
		}
		m.Operations = ops
	}
	return m
}

// applySchemaDelta replays one branch's changes on an aggregate historical state.
// An object touched by another branch must still match this branch's base. Even
// identical concurrent additions conflict: executing both CREATEs would fail.
func applySchemaDelta(actual, before, after State) (State, error) {
	result := cloneState(actual)
	current := map[string]Table{}
	old := map[string]Table{}
	next := map[string]Table{}
	keys := map[string]bool{}
	for _, t := range result.Tables {
		current[t.Name] = t
	}
	for _, t := range before.Tables {
		old[t.Name] = t
		keys[t.Name] = true
	}
	for _, t := range after.Tables {
		next[t.Name] = t
		keys[t.Name] = true
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		prior, had := old[name]
		desired, has := next[name]
		live, present := current[name]
		if had == has && reflect.DeepEqual(prior, desired) {
			continue
		}
		if !had || !has {
			if present != had || !reflect.DeepEqual(live, prior) {
				return State{}, fmt.Errorf("branch schema conflict on table %s", name)
			}
			if has {
				current[name] = desired
			} else {
				delete(current, name)
			}
			continue
		}
		if !present {
			return State{}, fmt.Errorf("branch schema conflict: missing table %s", name)
		}
		var err error
		live.Columns, err = mergeColumns(live.Columns, prior.Columns, desired.Columns)
		if err != nil {
			return State{}, fmt.Errorf("%s columns: %w", name, err)
		}
		live.Indexes, err = mergeObjects(live.Indexes, prior.Indexes, desired.Indexes, func(c Index) string { return c.Name })
		if err != nil {
			return State{}, fmt.Errorf("%s indexes: %w", name, err)
		}
		live.ForeignKeys, err = mergeObjects(live.ForeignKeys, prior.ForeignKeys, desired.ForeignKeys, func(c ForeignKey) string { return c.Name })
		if err != nil {
			return State{}, fmt.Errorf("%s foreign keys: %w", name, err)
		}
		live.Checks, err = mergeObjects(live.Checks, prior.Checks, desired.Checks, func(c CheckConstraint) string { return c.Name })
		if err != nil {
			return State{}, fmt.Errorf("%s checks: %w", name, err)
		}
		current[name] = live
	}
	result.Tables = nil
	for _, t := range current {
		result.Tables = append(result.Tables, t)
	}
	sort.Slice(result.Tables, func(i, j int) bool { return result.Tables[i].Name < result.Tables[j].Name })
	refMap := map[string]ReferenceState{}
	for _, ref := range result.References {
		refMap[ref.Ref.App] = ref
	}
	for _, ref := range before.References {
		delete(refMap, ref.Ref.App)
	}
	for _, ref := range after.References {
		refMap[ref.Ref.App] = ref
	}
	var refs []ReferenceState
	for _, ref := range refMap {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Ref.App < refs[j].Ref.App })
	// In a whole-project state referenced tables are already owned by their apps.
	result.References = nil
	for _, ref := range refs {
		var external []Table
		for _, t := range ref.Tables {
			if _, owned := current[t.Name]; !owned {
				external = append(external, t)
			}
		}
		if len(external) > 0 {
			ref.Tables = external
			result.References = append(result.References, ref)
		}
	}
	return result, result.validate()
}
// mergeColumns merges table columns while preserving existing column order
// (which determines composite PRIMARY KEY column order in PostgreSQL DDL).
func mergeColumns(actual, before, after []Column) ([]Column, error) {
	if reflect.DeepEqual(before, after) {
		return actual, nil
	}
	current := make(map[string]Column, len(actual))
	order := make([]string, 0, len(actual)+len(after))
	old := make(map[string]Column, len(before))
	next := make(map[string]Column, len(after))
	keys := make(map[string]bool, len(before)+len(after))
	for _, v := range actual {
		current[v.Name] = v
		order = append(order, v.Name)
	}
	for _, v := range before {
		old[v.Name] = v
		keys[v.Name] = true
	}
	for _, v := range after {
		next[v.Name] = v
		keys[v.Name] = true
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	var added []string
	for _, name := range names {
		prior, had := old[name]
		desired, has := next[name]
		live, present := current[name]
		if had == has && reflect.DeepEqual(prior, desired) {
			continue
		}
		if present != had || !reflect.DeepEqual(live, prior) {
			return nil, fmt.Errorf("branch schema conflict on %s", name)
		}
		if has {
			current[name] = desired
			if !present {
				added = append(added, name)
			}
		} else {
			delete(current, name)
		}
	}
	result := make([]Column, 0, len(current))
	for _, name := range order {
		if col, ok := current[name]; ok {
			result = append(result, col)
		}
	}
	for _, name := range added {
		result = append(result, current[name])
	}
	return result, nil
}

func mergeObjects[T any](actual, before, after []T, key func(T) string) ([]T, error) {
	current := map[string]T{}
	old := map[string]T{}
	next := map[string]T{}
	keys := map[string]bool{}
	for _, v := range actual {
		current[key(v)] = v
	}
	for _, v := range before {
		old[key(v)] = v
		keys[key(v)] = true
	}
	for _, v := range after {
		next[key(v)] = v
		keys[key(v)] = true
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		prior, had := old[name]
		desired, has := next[name]
		live, present := current[name]
		if had == has && reflect.DeepEqual(prior, desired) {
			continue
		}
		if present != had || !reflect.DeepEqual(live, prior) {
			return nil, fmt.Errorf("branch schema conflict on %s", name)
		}
		if has {
			current[name] = desired
		} else {
			delete(current, name)
		}
	}
	names = nil
	for name := range current {
		names = append(names, name)
	}
	sort.Strings(names)
	var result []T
	for _, name := range names {
		result = append(result, current[name])
	}
	return result, nil
}
