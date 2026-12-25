package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestGeneratedProjectHTTPStreamingSecurityAndPGSearch(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	ctx := t.Context()

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "httpsearchapp")
	if err := Project(dest, "example.com/httpsearchapp"); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{
			"GOWORK":                    "off",
			"DATABASE_URL":              fixture.URL,
			"CICADEL_TEST_DATABASE_URL": os.Getenv("CICADEL_TEST_DATABASE_URL"),
			"CICADEL_DEBUG":             "true",
			"CICADEL_SECURE_COOKIES":    "false",
		})
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	modArgs := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		modArgs = append(modArgs, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(modArgs...)

	consumerTest := `package project_test

import (
	"bufio"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/compress"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/timeouts"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/pgsearch"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type noteMeta struct {
	Tags []string ` + "`json:\"tags\"`" + `
}

type searchNote struct {
	ID    int64                  ` + "`gorm:\"primaryKey\"`" + `
	Title string                 ` + "`gorm:\"not null\"`" + `
	Body  string                 ` + "`gorm:\"not null\"`" + `
	Meta  fields.JSON[noteMeta]  ` + "`gorm:\"type:jsonb;not null\"`" + `
}

func (searchNote) TableName() string { return "consumer_search_notes" }

func TestConsumerV053Capabilities(t *testing.T) {
	fix := postgres.New(t)
	if q, err := database.QuoteQualified("public", "consumer_search_notes"); err != nil || q != "\"public\".\"consumer_search_notes\"" {
		t.Fatalf("QuoteQualified = (%q, %v)", q, err)
	}
	if err := fix.DB.Exec(` + "`" + `
		CREATE TABLE consumer_search_notes (
			id BIGSERIAL PRIMARY KEY,
			title TEXT NOT NULL,
			body TEXT NOT NULL,
			meta JSONB NOT NULL DEFAULT '{}'::jsonb
		);
		CREATE INDEX idx_consumer_notes_meta ON consumer_search_notes USING GIN (meta);
	` + "`" + `).Error; err != nil {
		t.Fatal(err)
	}
	if err := fix.DB.Create(&[]searchNote{
		{Title: "Cicadel Streaming", Body: "SSE events flush cleanly through middleware.", Meta: fields.NewJSON(noteMeta{Tags: []string{"http", "sse"}})},
		{Title: "Other Topic", Body: "Nothing related here.", Meta: fields.NewJSON(noteMeta{Tags: []string{"misc"}})},
	}).Error; err != nil {
		t.Fatal(err)
	}

	s := apptest.LiveSettings()
	s.SecretKey = signing.GenerateKey()
	s.AllowedHosts = append(s.AllowedHosts, ".example.com")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gzipMW, err := compress.Gzip(compress.Config{MinBytes: 32})
	if err != nil {
		t.Fatal(err)
	}

	app := apptest.New(t, s, []cicadel.App{{
		Name: "demo",
		Routes: []urls.Route{
			urls.Path("GET", "/search", "demo:search", func(w http.ResponseWriter, r *http.Request) {
				media, ok := response.NegotiateVary(w, r, "application/json", "text/plain")
				if !ok {
					response.Error(w, http.StatusNotAcceptable)
					return
				}
				vec := pgsearch.Vector{Columns: []pgsearch.Column{
					{Name: "title", Weight: pgsearch.WeightA},
					{Name: "body", Weight: pgsearch.WeightB},
				}}
				searchScope, err := pgsearch.Search(vec, r.URL.Query().Get("q"), pgsearch.Options{Config: "english"}, "id")
				if err != nil {
					response.Error(w, http.StatusBadRequest)
					return
				}
				tagScope, err := pgsearch.JSONContains("meta", map[string]any{"tags": []string{"sse"}})
				if err != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				var notes []searchNote
				if err := fix.DB.WithContext(r.Context()).Scopes(searchScope, tagScope).Find(&notes).Error; err != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				if media == "text/plain" {
					_ = response.Text(w, http.StatusOK, notes[0].Title)
					return
				}
				_ = response.JSON(w, http.StatusOK, notes)
			}),
			urls.Path("POST", "/cookie", "demo:cookie_set", func(w http.ResponseWriter, r *http.Request) {
				if err := response.SetSignedCookie(w, r, "prefs", "theme", "dark", response.CookieOptions{AllowInsecure: true, MaxAge: time.Hour}); err != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				response.NoContent(w)
			}),
			urls.Path("GET", "/cookie", "demo:cookie_get", func(w http.ResponseWriter, r *http.Request) {
				v, err := response.SignedCookie(r, "prefs", "theme", time.Hour)
				if err != nil {
					response.Error(w, http.StatusUnauthorized)
					return
				}
				_ = response.Text(w, http.StatusOK, v)
			}),
			urls.Path("GET", "/stream", "demo:stream", timeouts.Write(5*time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = response.SSE(w, r, func(sw *response.SSEWriter) error {
					return sw.Send(response.SSEEvent{ID: "1", Event: "ready", Data: "ok"})
				})
			})).ServeHTTP),
		},
	}}, cicadel.Chain(
		observability.Middleware(logger, nil),
		errorpages.Middleware(errorpages.Options{Logger: logger}),
		gzipMW,
		response.Conditional(1<<20),
	))

	srv := apptest.StartServer(t, app)
	srv.Request(t, http.MethodGet, "/search?q=streaming", nil, http.Header{"Accept": {"application/json"}}).
		Status(t, http.StatusOK).HeaderContains(t, "Vary", "Accept").Contains(t, "Cicadel Streaming")
	srv.Request(t, http.MethodGet, "/search?q=streaming", nil, http.Header{"Accept": {"text/plain"}}).
		Status(t, http.StatusOK).Contains(t, "Cicadel Streaming")

	srv.Request(t, http.MethodPost, "/cookie", nil, nil).Status(t, http.StatusNoContent)
	srv.Get(t, "/cookie").Status(t, http.StatusOK).Contains(t, "dark")

	resp, err := srv.Client.Get(srv.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	var got string
	for sc.Scan() {
		got += sc.Text() + "\n"
	}
	if !strings.Contains(got, "event: ready") || !strings.Contains(got, "data: ok") {
		t.Fatalf("unexpected SSE payload: %q", got)
	}
}
`
	if err := os.WriteFile(filepath.Join(dest, "project", "v053_consumer_test.go"), []byte(consumerTest), 0o644); err != nil {
		t.Fatal(err)
	}
	run("mod", "tidy")
	run("test", "-race", "./project", "-run", "TestConsumerV053Capabilities")
}
