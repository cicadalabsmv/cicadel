package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGeneratedPaginationAndFlash uses the released core packages from a freshly
// generated module: a PostgreSQL-backed paginated list with flash messages
// after a POST/redirect, rendered with the typed components.
func TestGeneratedPaginationAndFlash(t *testing.T) {
	parallelProject(t)
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	dest := filepath.Join(t.TempDir(), "consumer")
	if err := Project(dest, "example.com/pageconsumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, "project/notes_test.go"), paginateFlashConsumerTest)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}, {"test", "-race", "-run", "TestNotes", "./project"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "CICADEL_TEST_DATABASE_URL": dsn, "CICADEL_TEST_REQUIRE_INTEGRATION": "1", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

const paginateFlashConsumerTest = `package project
import (
 "errors"
 "fmt"
 "net/http"
 "net/http/cookiejar"
 "net/http/httptest"
 "io"
 "strings"
 "testing"
 "github.com/alexedwards/scs/v2/memstore"
 "github.com/cicadalabsmv/cicadel"
 "github.com/cicadalabsmv/cicadel/pkg/apptest"
 "github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
 "github.com/cicadalabsmv/cicadel/pkg/flash"
 "github.com/cicadalabsmv/cicadel/pkg/paginate"
 "github.com/cicadalabsmv/cicadel/pkg/response"
 "github.com/cicadalabsmv/cicadel/pkg/security"
 "github.com/cicadalabsmv/cicadel/pkg/ui"
 "github.com/cicadalabsmv/cicadel/pkg/urls"
)
type Note struct { ID int64; Title string }
func TestNotes(t *testing.T) {
 db := postgres.New(t).DB
 if err := db.Exec("CREATE TABLE notes (id bigserial PRIMARY KEY, title text NOT NULL)").Error; err != nil { t.Fatal(err) }
 for i := 1; i <= 45; i++ { if err := db.Create(&Note{Title: fmt.Sprintf("note %02d", i)}).Error; err != nil { t.Fatal(err) } }
 sessions := security.NewSessions(memstore.New(), false)
 messages := flash.New(sessions)
 list := func(w http.ResponseWriter, r *http.Request) {
  req, err := paginate.Parse(r, paginate.Options{PerPage: 10})
  if err != nil { response.Error(w, 400); return }
  page, err := paginate.Query[Note](r.Context(), db.Order("id"), req)
  if errors.Is(err, paginate.ErrPageNotFound) { response.Error(w, 404); return }
  if err != nil { response.Error(w, 500); return }
  pending, err := messages.Pop(r.Context())
  if err != nil { response.Error(w, 500); return }
  var titles []string
  for _, n := range page.Items { titles = append(titles, n.Title) }
  body := ui.Group(flash.List.Call(flash.ListProps{Messages: pending}, ui.NoSlots{}), ui.Text(strings.Join(titles, ",")), paginate.Nav.Call(paginate.Navigation(page), ui.NoSlots{}))
  if err := (ui.Renderer{}).HTML(r.Context(), w, 200, body); err != nil && !ui.Committed(err) { response.Error(w, 500) }
 }
 create := func(w http.ResponseWriter, r *http.Request) {
  if err := db.WithContext(r.Context()).Create(&Note{Title: "new note"}).Error; err != nil { response.Error(w, 500); return }
  if err := messages.Success(r.Context(), "Note created"); err != nil { response.Error(w, 500); return }
  http.Redirect(w, r, "/notes/?page=5", http.StatusSeeOther)
 }
 settings := apptest.Settings(); settings.AllowedHosts = append(settings.AllowedHosts, "127.0.0.1")
 app := apptest.New(t, settings, []cicadel.App{{Name: "notes", Routes: []urls.Route{urls.Path("GET", "/notes/", "notes:list", list), urls.Path("POST", "/notes/", "notes:create", create)}, Middleware: []cicadel.Middleware{sessions.LoadAndSave}}})
 server := httptest.NewServer(app); defer server.Close()
 jar, _ := cookiejar.New(nil); client := &http.Client{Jar: jar}
 get := func(path string) (int, string) { t.Helper(); res, err := client.Get(server.URL + path); if err != nil { t.Fatal(err) }; defer res.Body.Close(); b, _ := io.ReadAll(res.Body); return res.StatusCode, string(b) }
 status, body := get("/notes/?page=2&q=x")
 if status != 200 || !strings.Contains(body, "note 11,") || !strings.Contains(body, "note 20") || strings.Contains(body, "note 21") || !strings.Contains(body, ` + "`" + `aria-current="page">2</a>` + "`" + `) || !strings.Contains(body, ` + "`" + `href="?page=3&amp;q=x" rel="next"` + "`" + `) { t.Fatal(status, body) }
 if status, _ := get("/notes/?page=6"); status != 404 { t.Fatal(status) }
 if status, _ := get("/notes/?page=abc"); status != 400 { t.Fatal(status) }
 res, err := client.Post(server.URL+"/notes/", "text/plain", nil); if err != nil { t.Fatal(err) }
 b, _ := io.ReadAll(res.Body); res.Body.Close()
 if res.StatusCode != 200 || !strings.Contains(string(b), ` + "`" + `<li role="status" data-level="success">Note created</li>` + "`" + `) || !strings.Contains(string(b), "new note") { t.Fatal(res.StatusCode, string(b)) }
 if _, body := get("/notes/?page=5"); strings.Contains(body, "Note created") { t.Fatal("flash shown twice") }
}
`
