"""Compile documented application snippets and exercise full/partial HTTP responses."""
import os
from pathlib import Path
import re
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
with tempfile.TemporaryDirectory(prefix='cicadel-doc-examples-') as temporary:
    folder = Path(temporary)
    cli = folder / 'cicadel'
    env = dict(os.environ, GOWORK='off', DATABASE_URL='', CICADEL_DEBUG='true', CICADEL_SECURE_COOKIES='false')
    def run(*args, cwd=ROOT):
        subprocess.run(args, cwd=cwd, env=env, check=True)
    # Use the checkout’s versioned replacements for the CLI. The generated
    # app stays outside the workspace and uses explicit local replacements.
    modules = [path.parent for path in (ROOT / 'contrib').glob('*/go.mod')]
    subprocess.run(['go', 'build', '-o', cli, './cmd/cicadel'], cwd=ROOT, check=True,
                   env=dict(env, GOWORK=str(ROOT / 'go.work')))
    replacements = [f'-replace=github.com/cicadalabsmv/cicadel/contrib/{m.name}={m}' for m in modules]

    def project(name):
        directory = folder / name
        run(str(cli), 'startproject', str(directory), f'example.com/{name}')
        run('go', 'mod', 'edit', f'-replace=github.com/cicadalabsmv/cicadel={ROOT}', *replacements, cwd=directory)
        return directory

    def test_project(directory):
        run('go', 'mod', 'tidy', cwd=directory)
        run(str(cli), 'ui', 'css', 'install', cwd=directory)
        run(str(cli), 'ui', 'build', cwd=directory)
        run(str(cli), 'ui', 'check', '--json', cwd=directory)
        run('go', 'test', '-race', './...', cwd=directory)

    # Compile the displayed excerpts with the imports supplied by the app.
    showcase = (ROOT / 'website/layouts/partials/home/showcase.html').read_text()
    snippets = dict(re.findall(r'\$(\w+) := `([^`]+)`', showcase))
    app = project('board')
    run(str(cli), 'startapp', 'tasks', '--fullstack', 'Task', cwd=app)
    tasks = app / 'apps/tasks'
    run(str(cli), 'generate', 'component', 'tasks:TaskCard', '--kind', 'card',
        '--props', 'Title:string,Status:string', cwd=app)
    (tasks / 'components_task_card.templ').write_text('''package tasks
import "github.com/cicadalabsmv/cicadel/pkg/ui"
import "github.com/cicadalabsmv/cicadel/pkg/ui/kit"

''' + snippets['component'] + '\n')
    (tasks / 'showcase_test.go').write_text('''package tasks_test
import (
    "net/url"
    "testing"
    "example.com/board/project"
    "github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
    "github.com/cicadalabsmv/cicadel/pkg/apptest"
)

''' + snippets['test'] + '\n')

    # The minimal model and its PostgreSQL migration are independent of the
    # generated CRUD model, which also tracks versions and timestamps.
    example = tasks / 'example'
    example.mkdir()
    (example / 'tasks.go').write_text('''package example
import (
    "context"
    "github.com/cicadalabsmv/cicadel/pkg/database"
    "github.com/cicadalabsmv/cicadel/pkg/jobs"
    "gorm.io/gorm"
)

''' + snippets['model'] + '\n\n' + snippets['job'] + '\n')
    (example / '00001_initial.sql').write_text(snippets['migration'])
    (example / 'tasks_test.go').write_text('''package example
import (
    _ "embed"
    "strings"
    "testing"
    "github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
    "github.com/cicadalabsmv/cicadel/pkg/jobs"
)

//go:embed 00001_initial.sql
var migration string

func TestQueueTask(t *testing.T) {
    db := postgres.New(t)
    up, down, ok := strings.Cut(migration, "-- +goose Down")
    if !ok { t.Fatal("missing rollback") }
    if _, err := db.SQL.Exec(up); err != nil { t.Fatal(err) }
    if err := jobs.Migrate(t.Context(), db.SQL); err != nil { t.Fatal(err) }
    if err := createTask(t.Context(), db.DB, "Ship it"); err != nil { t.Fatal(err) }
    var count int
    err := db.SQL.QueryRow(`SELECT count(*) FROM tasks_task t JOIN river_job j
        ON j.args->>'TaskID' = t.id::text
        WHERE t.title = 'Ship it' AND j.kind = 'tasks_notify'`).Scan(&count)
    if err != nil || count != 1 { t.Fatalf("queued tasks = %d, err = %v", count, err) }
    if _, err := db.SQL.Exec(down); err != nil { t.Fatal(err) }
}
''')
    test_project(app)

    # The tutorial replaces project/apps.go, so it needs its own registration.
    app = project('myapp')
    run(str(cli), 'startapp', 'notes', cwd=app)
    count = 0
    for source in (ROOT / 'docs').glob('*.md'):
        for name, code in re.findall(r'<!-- example: ([^ ]+) -->\n```(?:go|templ)\n(.*?)\n```', source.read_text(), re.S):
            dest = app / name.split('/', 1)[1]
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_text(code + '\n')
            count += 1
    assert count >= 7, 'Missing documented examples'
    (app / 'apps/search/app_test.go').write_text('''package search
import (
 "net/http/httptest"
 "strings"
 "testing"
 "github.com/cicadalabsmv/cicadel/pkg/htmx"
)
func TestDocumentedSearch(t *testing.T) {
 for _, tc := range []struct{partial, history bool}{{false,false},{true,false},{true,true}} {
  r := httptest.NewRequest("GET", "/search?q=Go", nil)
  if tc.partial { r.Header.Set("HX-Request", "true"); r.Header.Set("HX-Request-Type", "partial") }
  if tc.history { r.Header.Set("HX-History-Restore-Request", "true") }
  w := httptest.NewRecorder(); Search(w,r); body:=w.Body.String()
  if w.Code!=200 || !strings.Contains(body,"Go notes") || strings.Contains(body,"PostgreSQL notes") { t.Fatal(w.Code,body) }
  full:=!tc.partial || tc.history
  if strings.Contains(body,"<html")!=full || strings.Contains(body,htmx.ScriptPath)!=full { t.Fatal(body) }
 }
 r:=httptest.NewRequest("GET","/search?q=%3Cscript%3Ealert(1)%3C/script%3E",nil)
 w:=httptest.NewRecorder(); Search(w,r)
 if strings.Contains(w.Body.String(),"<script>alert(1)") || !strings.Contains(w.Body.String(),"&lt;script&gt;") { t.Fatal(w.Body.String()) }
 w=httptest.NewRecorder(); htmx.Handler().ServeHTTP(w,httptest.NewRequest("GET",htmx.ScriptPath,nil))
 if w.Code!=200 || w.Body.Len()==0 { t.Fatal(w.Code) }
}
''')
    (app / 'apps/contact/form_test.go').write_text('''package contact
import (
 "net/url"
 "testing"
 "github.com/cicadalabsmv/cicadel/pkg/forms"
)
func TestDocumentedForm(t *testing.T) {
 d,err:=Definition(); if err!=nil { t.Fatal(err) }
 if d.Bind(url.Values{"email":{"invalid"},"accepted":{"false"}}).Valid() { t.Fatal("accepted invalid submission") }
 b:=d.Bind(url.Values{"email":{"reader@example.com"},"accepted":{"true"},"admin":{"true"}})
 if !b.Valid() { t.Fatal(b.Errors()) }
 if email,ok:=forms.Value[string](b,"email"); !ok || email!="reader@example.com" { t.Fatal(email,ok) }
 if _,ok:=forms.Value[string](b,"admin"); ok { t.Fatal("bound undeclared field") }
}
''')
    (app / 'project/docs_test.go').write_text('''package project
import (
 "testing"
 "example.com/myapp/apps/hello"
 "example.com/myapp/apps/search"
 "github.com/cicadalabsmv/cicadel/pkg/apptest"
)
func TestDocumentedRegistration(t *testing.T) {
 apps,err:=InstalledApps(nil); if err!=nil { t.Fatal(err) }
 apps=append(apps,hello.New(),search.New())
 application:=apptest.New(t,apptest.Settings(),apps)
 client:=apptest.NewClient(application)
 client.Get(t,"/notes/").Status(t,200).JSON(t,`{"app":"notes"}`)
 client.Get(t,"/hello/").Status(t,200).JSON(t,`{"message":"Hello"}`)
 client.Get(t,"/search?q=Go").Status(t,200).Contains(t,"Go notes")
}
''')
    test_project(app)
    run('go', 'run', 'manage.go', 'help', cwd=app)
    # Documentation compilation has no PostgreSQL service. The scaffold suite
    # verifies configured runtime checks against a disposable database.
    # Without a database, check still runs every other check and reports the
    # missing database beside them; check --skip-db passes.
    checked = subprocess.run(['go', 'run', 'manage.go', 'check'], cwd=app, env=env, text=True, capture_output=True)
    assert checked.returncode != 0 and 'database:connection' in checked.stdout and 'DATABASE_URL is required' in checked.stdout, checked.stdout + checked.stderr
    skipped = subprocess.run(['go', 'run', 'manage.go', 'check', '--skip-db'], cwd=app, env=env, text=True, capture_output=True)
    assert skipped.returncode == 0 and 'System checks passed (database checks skipped).' in skipped.stdout, skipped.stdout + skipped.stderr
    run('go', 'build', './...', cwd=app)
    print(f'Compiled {count} documented Go/templ files; HTTP and validation examples passed.')
