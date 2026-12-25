package migrations

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// LegacySnapshot is explicit conversion evidence for one handwritten Goose file.
// Supply every historical state, not just today's schema. Reversible is opt-in:
// a preexisting Down statement does not establish recovery of lost data.
type LegacySnapshot struct {
	Version      int64  `json:"version"`
	Schema       State  `json:"schema"`
	Dependencies []Ref  `json:"dependencies,omitempty"`
	Reversible   bool   `json:"reversible,omitempty"`
	Reason       string `json:"reason"`
}
type legacyEntry struct {
	LegacySnapshot
	File      string `json:"file"`
	SQLSHA256 string `json:"sql_sha256"`
}
type legacyManifest struct {
	Format  int           `json:"format"`
	App     string        `json:"app"`
	Entries []legacyEntry `json:"entries"`
}

const legacyManifestName = ".cicadel-legacy.json"

// ImportGoose records reviewed historical snapshots and hashes alongside existing
// SQL without rewriting a byte or touching the database. Existing deployments
// must then use Runner.Adopt to verify their applied state before checksums are
// recorded. Unsupported Goose directives fail before the manifest is published.
func ImportGoose(d Definition, snapshots []LegacySnapshot) (string, error) {
	if d.Source != nil {
		return "", fmt.Errorf("legacy import requires a writable source checkout")
	}
	if !label.MatchString(d.Name) || d.Directory == "" {
		return "", fmt.Errorf("app and directory required")
	}
	if d.Provider != "" && d.Provider != "postgres" {
		return "", fmt.Errorf("PostgreSQL only")
	}
	lockPath := filepath.Join(d.Directory, ".cicadel-generation.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	lock.Close()
	defer os.Remove(lockPath)
	path := filepath.Join(d.Directory, legacyManifestName)
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("legacy conversion metadata already exists")
	}
	supplied := map[int64]LegacySnapshot{}
	for _, snapshot := range snapshots {
		if snapshot.Version <= 0 || strings.TrimSpace(snapshot.Reason) == "" {
			return "", fmt.Errorf("every legacy snapshot requires a positive version and review reason")
		}
		if _, ok := supplied[snapshot.Version]; ok {
			return "", fmt.Errorf("duplicate legacy version")
		}
		if err := snapshot.Schema.validate(); err != nil {
			return "", err
		}
		supplied[snapshot.Version] = snapshot
	}
	entries, err := os.ReadDir(d.Directory)
	if err != nil {
		return "", err
	}
	manifest := legacyManifest{Format: 1, App: d.Name}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		match := migrationFile.FindStringSubmatch(entry.Name())
		if entry.IsDir() || match == nil {
			return "", fmt.Errorf("unsupported file %s", entry.Name())
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			return "", err
		}
		snapshot, ok := supplied[version]
		if !ok {
			return "", fmt.Errorf("missing reviewed historical state for %s", entry.Name())
		}
		delete(supplied, version)
		data, err := os.ReadFile(filepath.Join(d.Directory, entry.Name()))
		if err != nil {
			return "", err
		}
		if bytes.HasPrefix(data, []byte(statePrefix)) {
			return "", fmt.Errorf("import is for an existing handwritten history, not generated files")
		}
		if _, _, err := parseLegacySQL(string(data)); err != nil {
			return "", fmt.Errorf("%s: %w", entry.Name(), err)
		}
		manifest.Entries = append(manifest.Entries, legacyEntry{snapshot, entry.Name(), fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	if len(supplied) > 0 || len(manifest.Entries) == 0 {
		return "", fmt.Errorf("snapshots must match every SQL file exactly")
	}
	sort.Slice(manifest.Entries, func(i, j int) bool { return manifest.Entries[i].Version < manifest.Entries[j].Version })
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	// Validate dependencies, schema transitions and parsing before publication in a
	// temporary directory. Source bytes are preserved unchanged.
	temp, err := os.MkdirTemp("", "cicadel-legacy-verify-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	for _, entry := range manifest.Entries {
		source, err := os.ReadFile(filepath.Join(d.Directory, entry.File))
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(temp, entry.File), source, 0644); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(temp, legacyManifestName), data, 0644); err != nil {
		return "", err
	}
	if _, err := readGraph(Definition{Name: d.Name, Directory: temp}); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(d.Directory, ".legacy-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(f.Name(), 0644); err != nil {
		return "", err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
func readLegacy(d Definition) (map[int64]legacyEntry, error) {
	data, err := readSourceFile(d, legacyManifestName)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var manifest legacyManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	canonical, _ := json.MarshalIndent(manifest, "", "  ")
	canonical = append(canonical, '\n')
	if manifest.Format != 1 || manifest.App != d.Name || !bytes.Equal(data, canonical) {
		return nil, fmt.Errorf("invalid legacy conversion metadata")
	}
	entries := map[int64]legacyEntry{}
	var previous int64
	for _, entry := range manifest.Entries {
		if entry.Version <= previous || entry.Reason == "" {
			return nil, fmt.Errorf("invalid legacy state sequence")
		}
		previous = entry.Version
		entries[entry.Version] = entry
	}
	return entries, nil
}
func parseLegacySQL(source string) (string, string, error) {
	if strings.Contains(source, "\r") {
		return "", "", fmt.Errorf("legacy import currently requires LF SQL files; preserve originals and convert deliberately before adoption")
	}
	section := ""
	up, down := []string{}, []string{}
	hasUp, hasDown := false, false
	block := false
	for _, line := range strings.Split(source, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "-- +goose") {
			switch trim {
			case "-- +goose Up":
				if hasUp || hasDown || block {
					return "", "", fmt.Errorf("invalid Up directive")
				}
				hasUp = true
				section = "up"
			case "-- +goose Down":
				if !hasUp || hasDown || block {
					return "", "", fmt.Errorf("invalid Down directive")
				}
				hasDown = true
				section = "down"
			case "-- +goose StatementBegin":
				if section == "" || block {
					return "", "", fmt.Errorf("invalid statement block")
				}
				block = true
			case "-- +goose StatementEnd":
				if !block {
					return "", "", fmt.Errorf("invalid statement block")
				}
				block = false
			default:
				return "", "", fmt.Errorf("unsupported legacy Goose directive %q", trim)
			}
			continue
		}
		if section == "up" {
			up = append(up, line)
		} else if section == "down" {
			down = append(down, line)
		} else if trim != "" && !strings.HasPrefix(trim, "--") {
			return "", "", fmt.Errorf("SQL before Up is unsupported")
		}
	}
	if !hasUp || block {
		return "", "", fmt.Errorf("missing Up or unclosed statement block")
	}
	u, d := strings.TrimSpace(strings.Join(up, "\n")), strings.TrimSpace(strings.Join(down, "\n"))
	if u == "" {
		return "", "", fmt.Errorf("empty legacy Up")
	}
	if err := validateAuthoredSQL(u, true); err != nil {
		return "", "", err
	}
	if err := validateAuthoredSQL(d, true); err != nil {
		return "", "", err
	}
	return u, d, nil
}
