package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RetiredFile preserves a source migration and its recorded checksum in a
// replacement's retirement manifest. The SQL is needed to validate later
// graph nodes and to diagnose old database histories after files are removed.
type RetiredFile struct {
	Name            string `json:"name"`
	Version         int64  `json:"version"`
	SHA256          string `json:"sha256"`
	MigrationSHA256 string `json:"migration_sha256"`
	Data            string `json:"data"`
}
type retirement struct {
	Format      int           `json:"format"`
	Replacement string        `json:"replacement"`
	SHA256      string        `json:"sha256"`
	Files       []RetiredFile `json:"files"`
}

func retiredFiles(d Definition, entries []fs.DirEntry) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".retire.json") {
			continue
		}
		data, err := readSourceFile(d, entry.Name())
		if err != nil {
			return nil, err
		}
		var manifest retirement
		if err := json.Unmarshal(data, &manifest); err != nil {
			return nil, fmt.Errorf("retirement %s: %w", entry.Name(), err)
		}
		canonical, _ := json.MarshalIndent(manifest, "", "  ")
		if manifest.Format != 1 || string(data) != string(append(canonical, '\n')) || filepath.Base(manifest.Replacement) != manifest.Replacement || !strings.HasSuffix(manifest.Replacement, ".squash.json") {
			return nil, fmt.Errorf("invalid or edited retirement manifest %s", entry.Name())
		}
		bundle, err := readSourceFile(d, manifest.Replacement)
		if err != nil {
			return nil, fmt.Errorf("retirement %s requires replacement: %w", entry.Name(), err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(bundle)) != manifest.SHA256 {
			return nil, fmt.Errorf("retirement %s has edited replacement", entry.Name())
		}
		var replacement Replacement
		if err := json.Unmarshal(bundle, &replacement); err != nil {
			return nil, err
		}
		members := map[Ref]string{}
		for _, member := range replacement.Members {
			members[member.Ref] = member.SHA256
		}
		if len(manifest.Files) == 0 {
			return nil, fmt.Errorf("empty retirement %s", entry.Name())
		}
		for _, file := range manifest.Files {
			match := migrationFile.FindStringSubmatch(file.Name)
			if match == nil || filepath.Base(file.Name) != file.Name || files[file.Name] != nil {
				return nil, fmt.Errorf("invalid or duplicate retired migration %s", file.Name)
			}
			if fmt.Sprintf("%x", sha256.Sum256([]byte(file.Data))) != file.SHA256 {
				return nil, fmt.Errorf("edited retired migration %s", file.Name)
			}
			version, _ := strconv.ParseInt(match[1], 10, 64)
			if file.Version != version || members[Ref{d.Name, version}] == "" || members[Ref{d.Name, version}] != file.MigrationSHA256 {
				return nil, fmt.Errorf("retirement %s contains migration outside replacement: %s", entry.Name(), file.Name)
			}
			// Full source validation below checks the recorded migration checksum.
			files[file.Name] = []byte(file.Data)
		}
	}
	return files, nil
}

// removeRetiredFile and validateRetirement are variables so tests can inject
// filesystem and validation failures.
var (
	removeRetiredFile  = os.Remove
	validateRetirement = func(definitions []Definition) error {
		_, err := Load(definitions...)
		return err
	}
)

// Retire removes original files only after the connected database has applied
// every member. The manifest is a new immutable sidecar keyed to the unchanged
// replacement hash, so existing replacement audit records stay valid.
func Retire(ctx context.Context, db *sql.DB, definitions []Definition, app string, through int64) (string, error) {
	if db == nil {
		return "", fmt.Errorf("retirement requires a connected database")
	}
	var directory string
	for _, d := range definitions {
		if d.Name == app {
			if d.Source != nil || d.Directory == "" {
				return "", fmt.Errorf("app %s has a read-only migration source", app)
			}
			directory = d.Directory
		}
	}
	if directory == "" {
		return "", fmt.Errorf("unknown retirement app %s", app)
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
	var replacement *Replacement
	for _, candidate := range c.replacements {
		if candidate.App == app && candidate.Through == through {
			copy := candidate
			replacement = &copy
		}
	}
	if replacement == nil {
		return "", fmt.Errorf("no replacement ending at %s:%d", app, through)
	}
	runner := Runner{DB: db, Catalog: c}
	var path string
	err = runner.withLock(ctx, func(conn *sql.Conn) error {
		if err := checkDirty(ctx, conn); err != nil {
			return err
		}
		applied, err := runner.applied(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := c.Plan(applied, nil); err != nil {
			return err
		}
		for _, member := range replacement.Members {
			if applied[member.Ref] != member.SHA256 {
				return fmt.Errorf("database has not crossed replacement %s:%d: missing %s; run migrate before retirement", app, through, member.Ref)
			}
		}
		manifest := retirement{Format: 1, Replacement: filepath.Base(replacement.Path), SHA256: replacement.SHA256}
		for _, member := range replacement.Members {
			m := c.migrations[member.Ref]
			name := filepath.Base(m.Path)
			data, err := os.ReadFile(filepath.Join(directory, name))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			manifest.Files = append(manifest.Files, RetiredFile{Name: name, Version: member.Ref.Version, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), MigrationSHA256: member.SHA256, Data: string(data)})
		}
		if len(manifest.Files) == 0 {
			return fmt.Errorf("replacement %s:%d has no original files to retire", app, through)
		}
		data, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		path = strings.TrimSuffix(replacement.Path, ".squash.json") + ".retire.json"
		// Write the manifest completely under a temporary name, then link it
		// into place: a failed write never leaves a partial manifest, and an
		// existing manifest is never replaced.
		file, err := os.CreateTemp(directory, ".retire-*")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		if _, err := file.Write(data); err != nil {
			file.Close()
			return err
		}
		if err := file.Sync(); err != nil {
			file.Close()
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		if err := os.Chmod(file.Name(), 0644); err != nil {
			return err
		}
		if err := os.Link(file.Name(), path); err != nil {
			return err
		}
		// From here a failure restores every removed source file from the
		// manifest's recorded bytes, then removes the manifest, so the app's
		// history loads as before and retirement can be retried.
		var removed []RetiredFile
		restore := func(cause error) error {
			errs := []error{cause}
			for _, archived := range removed {
				if err := os.WriteFile(filepath.Join(directory, archived.Name), []byte(archived.Data), 0644); err != nil {
					errs = append(errs, fmt.Errorf("restore %s: %w", archived.Name, err))
				}
			}
			if len(errs) == 1 {
				if err := os.Remove(path); err != nil {
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		}
		for _, archived := range manifest.Files {
			if err := removeRetiredFile(filepath.Join(directory, archived.Name)); err != nil {
				return restore(err)
			}
			removed = append(removed, archived)
		}
		if err := validateRetirement(definitions); err != nil {
			return restore(fmt.Errorf("retirement validation: %w", err))
		}
		return nil
	})
	return path, err
}
