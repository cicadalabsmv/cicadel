// Package scaffold installs an offline migration entrypoint into a consumer.
package scaffold

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/cicadalabsmv/cicadel/contrib/migrations/discovery"
)

type App struct{ Name, Package string }
type Config struct {
	Directory string
	Apps      []App
}

var appLabel = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Create never opens a database or overwrites authored/generated files. Existing
// registries are subsequently regenerated with cicadel-models, not this initializer.
func Create(ctx context.Context, c Config) error {
	if c.Directory == "" {
		c.Directory = "."
	}
	if len(c.Apps) == 0 {
		return fmt.Errorf("select at least one local app")
	}
	cmd := exec.CommandContext(ctx, "go", "list", "-m", "-json")
	cmd.Dir = c.Directory
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("read consumer module: %w", err)
	}
	var mod struct{ Path, Dir string }
	if err := json.Unmarshal(data, &mod); err != nil {
		return err
	}
	root, err := filepath.Abs(c.Directory)
	if err != nil {
		return err
	}
	if root != mod.Dir {
		return fmt.Errorf("run initialization from the consumer module root")
	}
	apps := append([]App(nil), c.Apps...)
	sort.Slice(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	files := map[string][]byte{}
	var imports, definitions, commands bytes.Buffer
	seen := map[string]bool{}
	for i, app := range apps {
		if !appLabel.MatchString(app.Name) || seen[app.Name] {
			return fmt.Errorf("invalid or duplicate app %s", app.Name)
		}
		seen[app.Name] = true
		if !strings.HasPrefix(app.Package, "./") || !filepath.IsLocal(strings.TrimPrefix(app.Package, "./")) {
			return fmt.Errorf("app package must be local ./path: %s", app.Package)
		}
		selected := []string{app.Package}
		base := strings.TrimPrefix(app.Package, "./")
		if filepath.Base(base) == "models" {
			base = filepath.Dir(base)
		} else if info, err := os.Stat(filepath.Join(root, base, "models")); err == nil && info.IsDir() {
			selected = append(selected, app.Package+"/models")
		}
		source, err := discovery.Generate(ctx, discovery.Config{Directory: root, Packages: selected, PackageName: "models"})
		if err != nil {
			return fmt.Errorf("discover %s: %w", app.Name, err)
		}
		registry := filepath.Join("internal", "migrationmodels", app.Name, "models.gen.go")
		files[registry] = source
		fmt.Fprintf(&imports, "models%d %q\n", i, mod.Path+"/internal/migrationmodels/"+app.Name)
		fmt.Fprintf(&definitions, "{Name:%q,Directory:%q,Models:models%d.Models()},\n", app.Name, filepath.ToSlash(filepath.Join(base, "migrations")), i)
		fmt.Fprintf(&commands, "go tool cicadel-models --package models --out %s %s\n", filepath.ToSlash(registry), strings.Join(selected, " "))
	}
	source := fmt.Sprintf(`// Generated migration entrypoint. Customize Definitions for pinned cross-app references.
package main
import (
 "context"
 "fmt"
 "os"
 migrations "github.com/cicadalabsmv/cicadel/contrib/migrations"
 %s
)
func main(){
 app,err:=migrations.New(migrations.Config{Apps:[]migrations.Definition{
 %s
 }})
 if err==nil{err=app.BuildCommands["makemigrations"](context.Background(),os.Args[1:])}
 if err!=nil{fmt.Fprintln(os.Stderr,err);os.Exit(1)}
}
`, imports.String(), definitions.String())
	formatted, err := format.Source([]byte(source))
	if err != nil {
		return err
	}
	files["cmd/migrations/main.go"] = formatted
	files["cmd/migrations/README.md"] = []byte("# Offline migrations\n\nRun from the project root: `go run ./cmd/migrations APP --name initial`.\nThis entrypoint never opens DATABASE_URL or starts runtime hooks.\nConfigure pinned cross-app References in main.go when needed.\n\nRegenerate model registries after adding/removing marked models:\n\n```sh\n" + commands.String() + "```\n\nAppend `--check` to each discovery command in CI. Check schema changes with\n`go run ./cmd/migrations APP --check`. Review and commit SQL files.\nApply, inspect, target or recover with the separate cicadel-migrate command,\nsupplying every app directory. Never invoke AutoMigrate.\n")
	paths := make([]string, 0, len(files))
	for name := range files {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	for _, name := range paths {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			return fmt.Errorf("refusing to overwrite %s", name)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	for _, name := range paths {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(files[name])
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
