package migrations

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type parent struct {
	Version int64  `json:"version"`
	SHA256  string `json:"sha256"`
}
type historyNode struct {
	Imported   *legacyEntry
	Artifact   artifact
	Before     State
	After      State
	Ops        []Operation
	Hash, Path string
	Data       []byte
	Parents    []int64
}
type localHistory struct {
	Nodes map[int64]historyNode
	Heads []int64
	Last  int64
}

func readGraph(d Definition) (*localHistory, error) {
	g := &localHistory{Nodes: map[int64]historyNode{}}
	legacy, legacyErr := readLegacy(d)
	if legacyErr != nil {
		return nil, legacyErr
	}
	entries, err := readSourceDir(d)
	if os.IsNotExist(err) {
		return g, nil
	}
	if err != nil {
		return nil, err
	}
	files := map[int64]string{}
	retired, err := retiredFiles(d, entries)
	if err != nil {
		return nil, err
	}
	var versions []int64
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		match := migrationFile.FindStringSubmatch(entry.Name())
		if entry.IsDir() || match == nil {
			return nil, fmt.Errorf("unsupported migration file %s", entry.Name())
		}
		v, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("invalid version %s", entry.Name())
		}
		if prior, ok := files[v]; ok {
			return nil, fmt.Errorf("branch version collision: %s and %s; preserve applied files and allocate a distinct version before merging", prior, entry.Name())
		}
		files[v] = entry.Name()
		versions = append(versions, v)
	}
	for name := range retired {
		match := migrationFile.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("invalid retired migration %s", name)
		}
		v, _ := strconv.ParseInt(match[1], 10, 64)
		if files[v] != "" {
			return nil, fmt.Errorf("retired migration %s still has a source file", name)
		}
		files[v] = name
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".squash.json") {
			continue
		}
		data, err := readSourceFile(d, entry.Name())
		if err != nil {
			return nil, err
		}
		var replacement Replacement
		if err := json.Unmarshal(data, &replacement); err != nil {
			return nil, fmt.Errorf("replacement %s: %w", entry.Name(), err)
		}
		for _, member := range replacement.Members {
			if member.Ref.App == d.Name && files[member.Ref.Version] == "" {
				return nil, fmt.Errorf("replacement %s requires missing original migration %s; restore its source or retirement manifest", entry.Name(), member.Ref)
			}
		}
	}
	for v, entry := range legacy {
		if files[v] != entry.File {
			return nil, fmt.Errorf("missing or renamed imported migration %s", entry.File)
		}
	}
	heads := map[int64]bool{}
	for _, v := range versions {
		// Versions identify records, not execution order; gaps permit independent
		// branch allocations. Format 1/2 retain their original contiguous contract.
		path := filepath.Join(d.Directory, files[v])
		data, ok := retired[files[v]]
		if !ok {
			data, err = readSourceFile(d, files[v])
		}
		if err != nil {
			return nil, err
		}
		if entry, imported := legacy[v]; imported {
			if fmt.Sprintf("%x", sha256.Sum256(data)) != entry.SQLSHA256 {
				return nil, fmt.Errorf("imported SQL %s was edited", path)
			}
			if _, _, err := parseLegacySQL(string(data)); err != nil {
				return nil, err
			}
			if err := entry.Schema.validate(); err != nil {
				return nil, err
			}
			for _, dep := range entry.Dependencies {
				if !dep.valid() || dep.App == d.Name {
					return nil, fmt.Errorf("invalid imported dependency")
				}
			}
			var parents []int64
			if g.Last > 0 {
				parents = []int64{g.Last}
			}
			before, err := g.state(parents)
			if err != nil {
				return nil, err
			}
			after, err := applySchemaDelta(before, before, entry.Schema)
			if err != nil {
				return nil, err
			}
			metadata, _ := json.Marshal(entry)
			fingerprint := append(append(metadata, '\n'), data...)
			a := artifact{Format: 3, Provider: "postgres", App: d.Name, Version: v, Schema: entry.Schema, Dependencies: entry.Dependencies}
			g.Nodes[v] = historyNode{Imported: &entry, Artifact: a, Before: before, After: after, Hash: fmt.Sprintf("%x", sha256.Sum256(fingerprint)), Path: path, Data: data, Parents: parents}
			g.Last = v
			heads[v] = true
			for _, p := range parents {
				delete(heads, p)
			}
			continue
		}
		line, _, ok := bytes.Cut(data, []byte("\n"))
		if !ok || !bytes.HasPrefix(line, []byte(statePrefix)) {
			return nil, fmt.Errorf("%s: handwritten histories require explicit recorded schema declarations", path)
		}
		var a artifact
		dec := json.NewDecoder(bytes.NewReader(line[len(statePrefix):]))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return nil, err
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			return nil, fmt.Errorf("trailing state data")
		}
		if a.Provider != "postgres" || a.App != d.Name || a.Version != v || a.Format < 1 || a.Format > FormatVersion {
			return nil, fmt.Errorf("incompatible migration %s", path)
		}
		if a.DatabaseAlias != "" && a.DatabaseAlias != d.Alias {
			return nil, fmt.Errorf("migration %s belongs to database alias %q, configured %q", path, a.DatabaseAlias, d.Alias)
		}
		var parents []int64
		if a.Format < 3 {
			if v != g.Last+1 || len(a.Parents) > 0 {
				return nil, fmt.Errorf("legacy history must be contiguous")
			}
			if v > 1 {
				parents = []int64{v - 1}
			}
			if a.ParentSHA256 != g.Nodes[v-1].Hash {
				return nil, fmt.Errorf("broken legacy hash chain: %s", path)
			}
		} else {
			if a.ParentSHA256 != "" {
				return nil, fmt.Errorf("graph migrations must use explicit parent hashes")
			}
			seen := map[int64]bool{}
			for _, p := range a.Parents {
				node, ok := g.Nodes[p.Version]
				if !ok || p.Version >= v || node.Hash != p.SHA256 || seen[p.Version] {
					return nil, fmt.Errorf("missing, edited or duplicate parent of %s", path)
				}
				seen[p.Version] = true
				parents = append(parents, p.Version)
			}
			if len(g.Nodes) > 0 && len(parents) == 0 {
				return nil, fmt.Errorf("multiple root migrations in app %s", d.Name)
			}
			if a.Merge != (len(parents) > 1) {
				return nil, fmt.Errorf("multiple parents require an explicit merge")
			}
		}
		before, err := g.state(parents)
		if err != nil {
			return nil, err
		}
		canonical, ops, err := encodeWithOps(a, before)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(canonical, data) {
			return nil, fmt.Errorf("%s: recorded migration has been edited", path)
		}
		after, err := applySchemaDelta(before, before, a.Schema)
		if err != nil {
			return nil, err
		}
		node := historyNode{Artifact: a, Before: before, After: after, Ops: ops, Hash: fmt.Sprintf("%x", sha256.Sum256(data)), Path: path, Data: data, Parents: parents}
		g.Nodes[v] = node
		g.Last = v
		heads[v] = true
		for _, p := range parents {
			delete(heads, p)
		}
	}
	for v := range heads {
		g.Heads = append(g.Heads, v)
	}
	sort.Slice(g.Heads, func(i, j int) bool { return g.Heads[i] < g.Heads[j] })
	return g, nil
}
func (g *localHistory) state(heads []int64) (State, error) {
	if len(heads) == 0 {
		return State{}, nil
	}
	// Fast O(1) path for linear single-parent migrations using memoized After state.
	if len(heads) == 1 {
		n, ok := g.Nodes[heads[0]]
		if !ok {
			return State{}, fmt.Errorf("missing parent %d", heads[0])
		}
		return cloneState(n.After), nil
	}
	wanted := map[int64]bool{}
	var visit func(int64) error
	visit = func(v int64) error {
		if wanted[v] {
			return nil
		}
		n, ok := g.Nodes[v]
		if !ok {
			return fmt.Errorf("missing parent %d", v)
		}
		wanted[v] = true
		for _, p := range n.Parents {
			if err := visit(p); err != nil {
				return err
			}
		}
		return nil
	}
	for _, v := range heads {
		if err := visit(v); err != nil {
			return State{}, err
		}
	}
	var versions []int64
	for v := range wanted {
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	var state State
	var err error
	for _, v := range versions {
		n := g.Nodes[v]
		state, err = applySchemaDelta(state, n.Before, n.Artifact.Schema)
		if err != nil {
			return State{}, fmt.Errorf("migration %d: %w", v, err)
		}
	}
	return state, nil
}
func history(d Definition) (artifact, string, error) {
	g, err := readGraph(d)
	if err != nil {
		return artifact{}, "", err
	}
	if len(g.Heads) > 1 {
		return artifact{}, "", fmt.Errorf("branch conflict in %s: heads %v; create an explicit merge", d.Name, g.Heads)
	}
	if len(g.Heads) == 0 {
		return artifact{Format: FormatVersion, Provider: "postgres", App: d.Name}, "", nil
	}
	n := g.Nodes[g.Heads[0]]
	return n.Artifact, n.Hash, nil
}
