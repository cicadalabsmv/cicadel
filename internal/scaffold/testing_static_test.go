package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestGeneratedProjectStaticGzipTestingAndDiagnostics(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	ctx := t.Context()

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "completeapp")
	if err := Project(dest, "example.com/completeapp"); err != nil {
		t.Fatal(err)
	}

	dsn := fixture.URL
	run := func(wantFailure bool, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{
			"GOWORK":                       "off",
			"DATABASE_URL":                 dsn,
			"CICADEL_TEST_DATABASE_URL":    os.Getenv("CICADEL_TEST_DATABASE_URL"),
			"CICADEL_DEBUG":                "true",
			"CICADEL_SECURE_COOKIES":       "false",
			"CICADEL_CSRF_TRUSTED_ORIGINS": "https://portal.example.com",
		})
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantFailure {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return string(out)
	}
	modArgs := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		modArgs = append(modArgs, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(false, "go", modArgs...)
	run(false, "go", "mod", "tidy")
	manage := buildManage(t, dest)

	// Offline findstatic works even with an unreachable database URL.
	dsn = "postgres://offline@127.0.0.1:1/unavailable?sslmode=disable"
	findOut := run(false, manage, "findstatic", "app.css")
	if !strings.Contains(findOut, "project/app.css -> /static/project/app.") || !strings.Contains(findOut, "bytes gz") {
		t.Fatalf("unexpected findstatic output:\n%s", findOut)
	}
	jsonOut := run(false, manage, "findstatic", "--json", "project/app.css")
	if !strings.Contains(jsonOut, `"gzip_size"`) {
		t.Fatalf("expected gzip_size for starter Tailwind CSS in findstatic --json:\n%s", jsonOut)
	}

	// Offline collectstatic --compress writes .gz sidecars alongside hashed CSS.
	outDir := filepath.Join(t.TempDir(), "public")
	run(false, manage, "collectstatic", "--compress", outDir)
	if _, err := os.Stat(filepath.Join(outDir, "project", "app.css.gz")); err != nil {
		t.Fatalf("expected precompressed starter app.css.gz: %v", err)
	}

	// Write a consumer test inside the generated project exercising live TLS
	// server, deferred UI responses, CSRF trusted origins, query stats and
	// PostgreSQL error classification / health checks.
	consumerTest := `package project_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/mail"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

func TestConsumerV052Capabilities(t *testing.T) {
	fix := postgres.New(t)
	if _, err := database.Health(t.Context(), fix.DB); err != nil {
		t.Fatalf("database.Health: %v", err)
	}
	if _, err := fix.SQL.ExecContext(t.Context(), "CREATE TABLE c_items (id BIGSERIAL PRIMARY KEY, code TEXT NOT NULL UNIQUE)"); err != nil {
		t.Fatal(err)
	}
	if err := fix.DB.Exec("INSERT INTO c_items (code) VALUES (?)", "x").Error; err != nil {
		t.Fatal(err)
	}
	if c, ok := database.Classify(fix.DB.Exec("INSERT INTO c_items (code) VALUES (?)", "x").Error); !ok || !errors.Is(c, database.ErrUniqueViolation) {
		t.Fatalf("expected ErrUniqueViolation, got %v %v", c, ok)
	}

	box, sender := apptest.NewMail()
	cacheClient := apptest.NewCache(t)
	if err := cacheClient.Set(t.Context(), "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), true)
	var observedQueries int
	db := fix.DB.Session(&gorm.Session{Logger: observability.NewQueryLogger(nil, time.Second)})

	app := apptest.New(t, apptest.LiveSettings(), []cicadel.App{{
		Name: "demo",
		Routes: []urls.Route{
			urls.Path("GET", "/page", "page", ui.Handle(func(r *http.Request) (*ui.Response, error) {
				var count int64
				_ = db.WithContext(r.Context()).Raw("SELECT count(*) FROM c_items").Scan(&count).Error
				_ = sender.Send(r.Context(), mail.Message{From: "a@example.com", To: []string{"b@example.com"}, Subject: "Hi", Text: "ok"})
				return ui.NewResponse(200, ui.Text("full")).WithFragment(ui.Text("partial")), nil
			}).ServeHTTP),
			urls.Path("POST", "/act", "act", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}),
			urls.Path("GET", "/tok", "tok", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(sessions.CSRFToken(r.Context())))
			}),
		},
	}},
		observability.QueryStatsMiddleware(observability.QueryStatsOptions{
			OnComplete: func(_ context.Context, _ *http.Request, s observability.QuerySummary) {
				observedQueries += s.Count
			},
		}),
		sessions.LoadAndSave,
		sessions.CSRFWithOptions(security.CSRFOptions{TrustedOrigins: []string{"https://portal.example.com"}}),
	)

	srv := apptest.StartTLSServer(t, app)
	srv.Get(t, "/page").Status(t, 200).Contains(t, "full")
	srv.Request(t, http.MethodGet, "/page", nil, http.Header{"HX-Request": {"true"}, "HX-Request-Type": {"partial"}}).
		Status(t, 200).Contains(t, "partial")
	box.AssertCount(t, 2)
	if observedQueries < 2 {
		t.Fatalf("expected >= 2 observed queries, got %d", observedQueries)
	}
	tok := string(srv.Get(t, "/tok").Status(t, 200).Body)
	srv.Request(t, http.MethodPost, "/act", nil, http.Header{
		"X-CSRF-Token":   {tok},
		"Origin":         {"https://portal.example.com"},
		"Sec-Fetch-Site": {"cross-site"},
	}).Status(t, http.StatusNoContent)
	srv.Request(t, http.MethodPost, "/act", nil, http.Header{
		"X-CSRF-Token":   {tok},
		"Origin":         {"https://evil.example.com"},
		"Sec-Fetch-Site": {"cross-site"},
	}).Status(t, http.StatusForbidden)
}
`
	if err := os.WriteFile(filepath.Join(dest, "project", "v052_consumer_test.go"), []byte(consumerTest), 0o644); err != nil {
		t.Fatal(err)
	}
	dsn = fixture.URL
	run(false, "go", "mod", "tidy")
	run(false, "go", "test", "-race", "./project", "-run", "TestConsumerV052Capabilities")
}
