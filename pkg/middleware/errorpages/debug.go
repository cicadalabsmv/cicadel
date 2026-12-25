package errorpages

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type debugInfo struct {
	Error
	diagnostics.Stack
	Message, Request, Headers, Query string
	SQL                              *observability.QuerySummary
}

func requestScrubber(r *http.Request) diagnostics.SecretScrubber {
	var secrets []string
	query := r.URL.Query()
	for _, fields := range []map[string][]string{r.Header, query} {
		for name, values := range fields {
			if diagnostics.Sensitive(name) {
				secrets = append(secrets, values...)
			}
		}
	}
	for _, cookie := range r.Cookies() {
		secrets = append(secrets, cookie.Value)
	}
	if _, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok {
		secrets = append(secrets, token)
	}
	return diagnostics.NewSecretScrubber(".").WithValues(secrets...)
}

func debugPage(r *http.Request, e Error, message string, stack []byte) ui.Content {
	root, _ := os.Getwd()
	query := r.URL.Query()
	clean := requestScrubber(r).Scrub
	metadata := func(fields map[string][]string) string {
		var lines []string
		for name, values := range fields {
			value := settings.Redacted
			if !diagnostics.Sensitive(name) {
				value = clean(strings.Join(values, ", "))
			}
			lines = append(lines, clean(name)+": "+value)
		}
		slices.Sort(lines)
		return strings.Join(lines, "\n")
	}
	e.RequestID = clean(e.RequestID)
	d := debugInfo{Error: e, Message: clean(message), Request: clean(r.Method + " " + r.URL.Path), Headers: metadata(r.Header), Query: metadata(query)}
	d.Stack = diagnostics.ParseStack(root, string(stack), clean, func(f *diagnostics.Frame) {
		f.Excerpt = diagnostics.Excerpt(root, f.File, f.Line, clean)
	})
	if stats, ok := observability.QueryStatsFrom(r.Context()); ok {
		summary := stats.Snapshot()
		d.SQL = &summary
	}
	return ui.Fragment(debugDocument(d))
}

func (d debugInfo) summary() string {
	s := d.SQL
	noun := "queries"
	if s.Count == 1 {
		noun = "query"
	}
	return fmt.Sprintf("%d %s · %s total · %s longest · %d rows · %d slow · %d failed", s.Count, noun, s.TotalDuration, s.MaxDuration, s.TotalRows, s.SlowCount, s.FailedCount)
}
