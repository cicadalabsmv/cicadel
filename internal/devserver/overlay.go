package devserver

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

type problem struct {
	State   phase  `json:"state"`
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
}

var problemTimeout = problem{State: rebuilding, Message: "Still waiting for the application. This page will reload when ready."}

func diagnose(root string, state phase, err error, output string) *problem {
	clean := verify.NewSecretScrubber(root).Scrub
	e := &problem{State: state, Message: clean(strings.TrimSpace(output + "\n" + err.Error()))}
	if state != buildError {
		return e
	}
	var d *ui.Diagnostic
	if !errors.As(err, &d) {
		diagnostics := uic.GoDiagnosticsIn(root, output)
		if len(diagnostics) == 0 {
			return e
		}
		d = diagnostics[0]
	}
	name := filepath.Clean(d.File)
	if filepath.IsAbs(name) {
		name, _ = filepath.Rel(root, name)
	}
	e.File = clean(filepath.ToSlash(name))
	e.Line, e.Column = d.Line, d.Column
	e.Message = clean(strings.TrimSpace(d.Message + " " + d.FixHint))
	if d.Line <= 0 || !filepath.IsLocal(name) {
		return e
	}
	switch filepath.Ext(name) {
	case ".go", ".templ", ".tsx", ".css":
	default:
		return e
	}
	e.Excerpt = diagnostics.Excerpt(root, name, d.Line, clean)
	return e
}

var page = template.Must(template.New("failure").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Cicadel development</title>
<link rel="stylesheet" href="/_cicadel/dev/client.css"></head>
<body><main id="cicadel-failure"><h1>{{.State}}</h1>
{{if .File}}<strong>{{.File}}:{{.Line}}:{{.Column}}</strong>{{end}}
<pre>{{.Message}}</pre><pre>{{.Excerpt}}</pre></main>` + clientScript + `</body></html>`))

func (e *problem) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", settings.DefaultContentSecurityPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]any{"error": e})
		return
	}
	if strings.EqualFold(r.Header.Get("HX-Request"), "true") {
		http.Error(w, e.Message, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	page.Execute(w, e)
}
