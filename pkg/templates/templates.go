// Package templates provides immutable, escaped legacy templates.
// Deprecated: use ui and compiled .templ components for new application UI.
// This compatibility API remains for existing experimental and email callers.
package templates

import (
	"bytes"
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
)

type Engine struct{ set *template.Template }

// New reads project sources first, followed by app sources. The first path wins.
// Templates share definitions, so reusable definitions should be namespaced.
func New(funcs template.FuncMap, sources ...fs.FS) (*Engine, error) {
	set := template.New("").Funcs(funcs)
	seen := map[string]bool{}
	for _, source := range sources {
		if source == nil {
			continue
		}
		err := fs.WalkDir(source, ".", func(path string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if d.IsDir() || !strings.HasSuffix(path, ".html") || seen[path] {
				return nil
			}
			b, e := fs.ReadFile(source, path)
			if e != nil {
				return e
			}
			if _, e = set.New(path).Parse(string(b)); e != nil {
				return fmt.Errorf("template %s: %w", path, e)
			}
			seen[path] = true
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return &Engine{set}, nil
}
func (e *Engine) Render(name string, data any) ([]byte, error) {
	var b bytes.Buffer
	if err := e.set.ExecuteTemplate(&b, name, data); err != nil {
		return nil, fmt.Errorf("render %s: %w", name, err)
	}
	return b.Bytes(), nil
}
func (e *Engine) HTML(w http.ResponseWriter, status int, name string, data any) error {
	b, err := e.Render(name, data)
	if err != nil {
		return err
	}
	return response.HTML(w, status, b)
}
