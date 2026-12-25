package migrations

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type ReplacementMember struct {
	Ref    Ref    `json:"ref"`
	SHA256 string `json:"sha256"`
}
type Replacement struct {
	Format  int    `json:"format"`
	App     string `json:"app"`
	Through int64  `json:"through"`
	// RendererVersion records the renderer that produced Up when a format-2
	// schema-only chain was rerendered from its endpoint snapshots. Zero means
	// Up carries the original statements. Validation rerenders with this
	// version, so a later renderer never invalidates a committed bundle.
	RendererVersion int                 `json:"renderer_version,omitempty"`
	Members         []ReplacementMember `json:"members"`
	Up              string              `json:"up"`
	Down            string              `json:"down"`
	Path            string              `json:"-"`
	SHA256          string              `json:"-"`
}

// replacementRendererVersion and renderReplacement render the endpoint of an
// optimizable chain. They are variables so tests can simulate a later renderer.
var (
	replacementRendererVersion = CurrentRendererVersion
	renderReplacement          = func(before, after State, version int) (SchemaSQL, error) {
		return PostgreSQLRenderer{}.Render(before, after, RenderOptions{Version: version})
	}
)

// Merge records an explicit merge of all current compatible heads. Conflicting
// operations fail; it never invents a resolution or rewrites either branch.
func Merge(d Definition, options Options) (Result, error) {
	g, err := readGraph(d)
	if err != nil {
		return Result{}, err
	}
	if len(g.Heads) < 2 {
		return Result{}, fmt.Errorf("merge requires divergent heads")
	}
	state, err := g.state(g.Heads)
	if err != nil {
		return Result{}, err
	}
	options.Merge = true
	options.Parents = g.Heads
	return Record(d, state, options)
}

// makeReplacement builds the bundle for app through a version. rendererVersion
// selects how an optimizable format-2 chain is rendered: a new bundle passes
// replacementRendererVersion and falls back to the original statements when
// rendering fails; validation passes the version recorded in the bundle (zero
// for original statements) and reports a render failure as an error.
func makeReplacement(c *Catalog, app string, through int64, format, rendererVersion int, validate bool) (Replacement, error) {
	target := Ref{app, through}
	if _, ok := c.migrations[target]; !ok {
		return Replacement{}, fmt.Errorf("unknown squash target %s", target)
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
	include(target)
	result := Replacement{Format: format, App: app, Through: through}
	var up, down []string
	var first, last Migration
	optimizable := format >= 2
	for _, ref := range c.order {
		if !wanted[ref] {
			continue
		}
		m := c.migrations[ref]
		if len(result.Members) == 0 {
			first = m
		} else if len(m.Parents) != 1 || m.Parents[0] != last.Ref {
			optimizable = false
		}
		last = m
		optimizable = optimizable && m.SchemaOnly
		if m.NonTransactional {
			return Replacement{}, fmt.Errorf("nontransactional migration %s cannot be included in a transactional replacement", ref)
		}
		result.Members = append(result.Members, ReplacementMember{ref, m.SHA256})
		// These statements are recorded history. Carry them byte for byte;
		// only a new endpoint snapshot may be rendered again below.
		up = append(up, m.Up)
		down = append([]string{m.Down}, down...)
	}
	if len(result.Members) < 2 {
		return Replacement{}, fmt.Errorf("squash requires at least two migrations")
	}
	result.Up = strings.Join(up, "\n")
	result.Down = strings.Join(down, "\n")
	if validate && rendererVersion != 0 && !optimizable {
		return Replacement{}, fmt.Errorf("replacement %s:%d records renderer %d but its members cannot be rerendered", app, through, rendererVersion)
	}
	if optimizable && rendererVersion != 0 {
		// Rerender the final snapshot only when the chain has no authored data,
		// conversion or backfill SQL. Retain the original reverse path so that
		// rollback has the same behavior as the historical migrations.
		sql, err := renderReplacement(first.Before, last.Schema, rendererVersion)
		if err != nil && validate {
			return Replacement{}, fmt.Errorf("render replacement %s:%d with renderer %d: %w", app, through, rendererVersion, err)
		}
		if err == nil {
			result.RendererVersion = rendererVersion
			result.Up = sql.Up
			if strings.TrimSpace(result.Up) == "" {
				result.Up = "SELECT 1;"
			}
		}
	}
	return result, nil
}

// Squash writes a verified replacement bundle without deleting its source files.
// Fresh databases can execute the bundle in one transaction. Partial histories
// execute their remaining originals. Keeping originals supports every old prefix.
// Pure schema chains may be rerendered from their endpoint snapshots. Authored
// data, backfills and conversions retain their original SQL order.
func Squash(definitions []Definition, app string, through int64, name string) (string, error) {
	if !label.MatchString(name) {
		return "", fmt.Errorf("invalid replacement name")
	}
	var directory string
	for _, d := range definitions {
		if d.Name == app {
			if d.Source != nil {
				return "", fmt.Errorf("squash in the source checkout; embedded histories are read-only")
			}
			directory = d.Directory
		}
	}
	if directory == "" {
		return "", fmt.Errorf("unknown replacement app")
	}
	lockPath := filepath.Join(directory, ".cicadel-generation.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	lock.Close()
	defer os.Remove(lockPath)
	c, err := Load(definitions...)
	if err != nil {
		return "", err
	}
	for _, existing := range c.replacements {
		if existing.App == app && existing.Through == through {
			return "", fmt.Errorf("replacement already exists for %s:%d", app, through)
		}
	}
	replacement, err := makeReplacement(c, app, through, 2, replacementRendererVersion, false)
	if err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(replacement, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	path := filepath.Join(directory, fmt.Sprintf("%05d_%s.squash.json", through, name))
	tmp, err := os.CreateTemp(directory, ".squash-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0644); err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
func (c *Catalog) loadReplacements(definitions []Definition) error {
	seen := map[Ref]bool{}
	for _, d := range definitions {
		entries, err := readSourceDir(d)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".retire.json") {
				data, err := readSourceFile(d, entry.Name())
				if err != nil {
					return err
				}
				var manifest retirement
				if err := json.Unmarshal(data, &manifest); err != nil {
					return err
				}
				bundle, err := readSourceFile(d, manifest.Replacement)
				if err != nil {
					return err
				}
				var base Replacement
				if err := json.Unmarshal(bundle, &base); err != nil {
					return err
				}
				if base.App != d.Name {
					return fmt.Errorf("retirement %s belongs to another app", entry.Name())
				}
				if base.Through > c.retired[d.Name] {
					c.retired[d.Name] = base.Through
				}
			}
			if !strings.HasSuffix(entry.Name(), ".squash.json") {
				continue
			}
			path := filepath.Join(d.Directory, entry.Name())
			data, err := readSourceFile(d, entry.Name())
			if err != nil {
				return err
			}
			var r Replacement
			if err := json.Unmarshal(data, &r); err != nil {
				return err
			}
			if r.App != d.Name || (r.Format != 1 && r.Format != 2) {
				return fmt.Errorf("incompatible replacement %s", path)
			}
			if r.Format == 1 && r.RendererVersion != 0 {
				return fmt.Errorf("incompatible replacement %s", path)
			}
			expected, err := makeReplacement(c, r.App, r.Through, r.Format, r.RendererVersion, true)
			if err != nil {
				return err
			}
			canonical, _ := json.MarshalIndent(expected, "", "  ")
			canonical = append(canonical, '\n')
			if !bytes.Equal(data, canonical) {
				return fmt.Errorf("replacement %s has been edited or its sources changed", path)
			}
			ref := Ref{r.App, r.Through}
			if seen[ref] {
				return fmt.Errorf("duplicate replacement %s", ref)
			}
			seen[ref] = true
			r.Path = path
			r.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
			c.replacements = append(c.replacements, r)
		}
	}
	for i, left := range c.replacements {
		for _, right := range c.replacements[i+1:] {
			if left.App != right.App {
				continue
			}
			shorter, longer := left, right
			if len(shorter.Members) > len(longer.Members) {
				shorter, longer = longer, shorter
			}
			overlaps := false
			for _, a := range shorter.Members {
				for _, b := range longer.Members {
					if a.Ref == b.Ref {
						overlaps = true
					}
				}
			}
			if !overlaps {
				continue
			}
			if len(shorter.Members) == len(longer.Members) {
				return fmt.Errorf("inconsistent overlapping replacements %s and %s have equal coverage", left.Path, right.Path)
			}
			for j, member := range shorter.Members {
				if j >= len(longer.Members) || longer.Members[j] != member {
					return fmt.Errorf("inconsistent overlapping replacements %s and %s", left.Path, right.Path)
				}
			}
		}
	}
	return nil
}
func (c *Catalog) groupReplacements(steps []Step, applied map[Ref]string) []Step {
	var result []Step
	for i := 0; i < len(steps); {
		var chosen *Replacement
		for _, candidate := range c.replacements {
			if len(candidate.Members) > len(steps)-i {
				continue
			}
			matches := true
			for j, member := range candidate.Members {
				if _, ok := applied[member.Ref]; ok || steps[i+j].Down || steps[i+j].Migration.Ref != member.Ref {
					matches = false
					break
				}
			}
			if matches && (chosen == nil || len(candidate.Members) > len(chosen.Members)) {
				copy := candidate
				chosen = &copy
			}
		}
		if chosen == nil {
			result = append(result, steps[i])
			i++
			continue
		}
		last := steps[i+len(chosen.Members)-1].Migration
		last.Up = chosen.Up
		last.Down = chosen.Down
		result = append(result, Step{Migration: last, Replacement: chosen})
		i += len(chosen.Members)
	}
	return result
}
