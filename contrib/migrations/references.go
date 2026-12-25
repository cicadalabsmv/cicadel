package migrations

import (
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
)

// ReferenceSource pins another app's recorded schema; its current model registry
// is not the source of historical truth for a cross-app foreign key.
//
// Deferred marks a reference to an app that itself depends on this app (a
// cross-app foreign key cycle). Until the pinned version is recorded, generation
// omits foreign keys to tables this app does not know and lists them in
// Result.DeferredForeignKeys. Once the pinned version exists, the next generation
// adds them in a later migration that depends on it. Individual migrations, not
// apps, form the dependency graph, so the app-level cycle never becomes a
// migration-level cycle.
type ReferenceSource struct {
	App       string
	Version   int64
	Directory string
	// Source reads an installed package's embedded history when Directory is unavailable.
	Source   fs.FS
	Deferred bool
}
type ReferenceState struct {
	Ref    Ref     `json:"ref"`
	Tables []Table `json:"tables"`
}

// resolveReferences returns the pinned states and the deferred references whose
// pinned version is not recorded yet.
func resolveReferences(sources []ReferenceSource) ([]ReferenceState, []Ref, error) {
	seen := map[string]bool{}
	var result []ReferenceState
	var pending []Ref
	for _, source := range sources {
		if seen[source.App] {
			return nil, nil, fmt.Errorf("duplicate reference app %s", source.App)
		}
		seen[source.App] = true
		ref := Ref{source.App, source.Version}
		if !ref.valid() {
			return nil, nil, fmt.Errorf("invalid reference %s", ref)
		}
		ms, err := ReadHistory(Definition{Name: source.App, Directory: source.Directory, Source: source.Source})
		if source.Deferred && errors.Is(err, fs.ErrNotExist) {
			pending = append(pending, ref)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		found := false
		for _, m := range ms {
			if m.Ref.Version == source.Version {
				result = append(result, ReferenceState{m.Ref, m.Schema.Tables})
				found = true
				break
			}
		}
		switch {
		case !found && source.Deferred:
			pending = append(pending, ref)
		case !found:
			return nil, nil, fmt.Errorf("missing referenced history %s:%d", source.App, source.Version)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Ref.App < result[j].Ref.App })
	return result, pending, nil
}
func (c *Catalog) validateReferences() error {
	for _, m := range c.migrations {
		for _, reference := range m.Schema.References {
			target, ok := c.migrations[reference.Ref]
			if !ok || !reflect.DeepEqual(target.Schema.Tables, reference.Tables) {
				return fmt.Errorf("%s: referenced snapshot differs from %s", m.Ref, reference.Ref)
			}
			found := false
			for _, dep := range m.Dependencies {
				if dep == reference.Ref {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("%s: missing explicit reference dependency %s", m.Ref, reference.Ref)
			}
		}
	}
	return nil
}
