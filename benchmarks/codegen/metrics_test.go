package codegenbench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/internal/scaffold"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type locCount struct {
	Lines    int
	NonBlank int
}

func countFileLOC(t *testing.T, path string) locCount {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out locCount
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out.Lines++
		if strings.TrimSpace(sc.Text()) != "" {
			out.NonBlank++
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

func sumLOC(t *testing.T, paths ...string) locCount {
	t.Helper()
	var total locCount
	for _, p := range paths {
		c := countFileLOC(t, p)
		total.Lines += c.Lines
		total.NonBlank += c.NonBlank
	}
	return total
}

func countStringLOC(src string) locCount {
	var out locCount
	for line := range strings.SplitSeq(strings.TrimSuffix(src, "\n"), "\n") {
		out.Lines++
		if strings.TrimSpace(line) != "" {
			out.NonBlank++
		}
	}
	return out
}

type securityCheck struct {
	Name string
	Pass bool
}

func TestCodegenBenchmarkMetrics(t *testing.T) {
	dsn := apptest.RequireEnv(t, "CICADEL_TEST_DATABASE_URL")

	// 1. Authored non-generated LOC (excluding *_templ.go, *_test.go, and SQL migrations).
	b1PreLOC := sumLOC(t, "b1_manual.go", "b1_manual.templ")
	b1PostLOC := sumLOC(t, "b1_resource.go")
	b2PreLOC := sumLOC(t, "b2_manual.go", "b2_manual.templ")
	b2PostLOC := sumLOC(t, "b2_resource.go")
	b3PreLOC := sumLOC(t, "b3_manual.go", "b3_manual.templ")

	// B3 generated hand-authored code: Product model struct + thin app wiring (excluding codegen-emitted files).
	b3ModelLOC := countStringLOC(catalogProductModelsSrc)
	b3AppLOC := countStringLOC(catalogAppGoSrc)
	b3PostHandLOC := locCount{
		Lines:    b3ModelLOC.Lines + b3AppLOC.Lines,
		NonBlank: b3ModelLOC.NonBlank + b3AppLOC.NonBlank,
	}

	type appMetrics struct {
		Name            string
		Resources       int
		PreLOC          locCount
		PostLOC         locCount
		PreFiles        int
		PostFiles       int
		PreRoutes       int
		PostRoutes      int
		PreListQueries  int
		PostListQueries int
		PreDetQueries   int
		PostDetQueries  int
	}

	var results []appMetrics
	var secChecks []securityCheck

	// --- B1 Live Measurements ---
	{
		dbPre, statsPre := setupB1DB(t)
		var preRoutes int
		hPre := buildBenchApp(t, dbPre, statsPre, func(s *security.Sessions) ([]urls.Route, error) {
			r, err := NewB1Manual(B1Config{
				DB: dbPre, CSRFToken: s.CSRFToken,
				UserID:   func(r *http.Request) int64 { id, _ := s.Get(r.Context(), "uid").(int64); return id },
				LoginURL: "/accounts/login",
			})
			preRoutes = len(r)
			return r, err
		})
		dbPost, statsPost := setupB1DB(t)
		var postRoutes int
		hPost := buildBenchApp(t, dbPost, statsPost, func(s *security.Sessions) ([]urls.Route, error) {
			r, err := NewB1Resource(B1Config{
				DB: dbPost, CSRFToken: s.CSRFToken,
				UserID:   func(r *http.Request) int64 { id, _ := s.Get(r.Context(), "uid").(int64); return id },
				LoginURL: "/accounts/login",
			})
			postRoutes = len(r)
			return r, err
		})

		seedB1 := func(db *gorm.DB) int64 {
			var cats []BlogCategory
			for i := 1; i <= 5; i++ {
				c := BlogCategory{Name: fmt.Sprintf("Cat-%d", i), Slug: fmt.Sprintf("cat-%d", i), Version: 1}
				if err := db.Create(&c).Error; err != nil {
					t.Fatal(err)
				}
				cats = append(cats, c)
			}
			var firstID int64
			for i := 1; i <= 15; i++ {
				cid := cats[(i-1)%len(cats)].ID
				p := BlogPost{CategoryID: &cid, AuthorID: 1, Title: fmt.Sprintf("Post-%02d", i), Slug: fmt.Sprintf("post-%02d", i), Body: "Body", Published: true, Version: 1}
				if err := db.Create(&p).Error; err != nil {
					t.Fatal(err)
				}
				if firstID == 0 {
					firstID = p.ID
				}
			}
			return firstID
		}
		preID := seedB1(dbPre)
		postID := seedB1(dbPost)

		cPre := apptest.NewClient(hPre.App)
		statsPre.Reset()
		cPre.Get(t, "/posts/").Status(t, http.StatusOK)
		preListQ := statsPre.Snapshot().Count
		statsPre.Reset()
		cPre.Get(t, fmt.Sprintf("/posts/%d", preID)).Status(t, http.StatusOK)
		preDetQ := statsPre.Snapshot().Count

		cPost := apptest.NewClient(hPost.App)
		statsPost.Reset()
		cPost.Get(t, "/posts/").Status(t, http.StatusOK)
		postListQ := statsPost.Snapshot().Count
		statsPost.Reset()
		cPost.Get(t, fmt.Sprintf("/posts/%d", postID)).Status(t, http.StatusOK)
		postDetQ := statsPost.Snapshot().Count

		authorA := loginClient(t, hPost.App, 1, 0, "author")
		authorB := loginClient(t, hPost.App, 2, 0, "author")

		// Optimistic lock 409 check on B1 declarative resource.
		tok := authorA.CSRFToken(t, fmt.Sprintf("/posts/%d/edit", postID))
		authorA.PostForm(t, fmt.Sprintf("/posts/%d/edit", postID), url.Values{
			"csrf_token": {tok}, "title": {"Post v2"}, "slug": {"post-v2"}, "body": {"Updated"}, "_version": {"1"},
		}).Status(t, http.StatusSeeOther)
		tok2 := authorA.CSRFToken(t, fmt.Sprintf("/posts/%d/edit", postID))
		conflictB1 := authorA.PostForm(t, fmt.Sprintf("/posts/%d/edit", postID), url.Values{
			"csrf_token": {tok2}, "title": {"Stale"}, "slug": {"stale"}, "body": {"Stale"}, "_version": {"1"},
		})

		smokeOpts := apptest.DefaultSmokeOptions()
		smokeOpts.IgnorePrefixes = []string{"/accounts/"}
		apptest.AssertSiteSmokeWithOptions(t, authorA, smokeOpts, "/posts/", "/categories/")

		secChecks = append(secChecks,
			securityCheck{"B1_Resource_CSRF_Create", authorA.PostForm(t, "/posts/new", url.Values{"title": {"x"}}).HTTP.StatusCode == http.StatusForbidden},
			securityCheck{"B1_Resource_Unauth_Write", cPost.Get(t, "/posts/new").HTTP.StatusCode == http.StatusSeeOther},
			securityCheck{"B1_Resource_CrossAuthor_Edit", authorB.Get(t, fmt.Sprintf("/posts/%d/edit", postID)).HTTP.StatusCode == http.StatusForbidden},
			securityCheck{"B1_Resource_OptimisticLock_409", conflictB1.HTTP.StatusCode == http.StatusConflict},
			securityCheck{"B1_Resource_Zero_NPlus1", postListQ <= 4},
			securityCheck{"B1_Resource_SiteSmoke", true},
		)

		results = append(results, appMetrics{
			Name:            "B1 Editorial/Blog",
			Resources:       2,
			PreLOC:          b1PreLOC,
			PostLOC:         b1PostLOC,
			PreFiles:        2,
			PostFiles:       1,
			PreRoutes:       preRoutes,
			PostRoutes:      postRoutes,
			PreListQueries:  preListQ,
			PostListQueries: postListQ,
			PreDetQueries:   preDetQ,
			PostDetQueries:  postDetQ,
		})
	}

	// --- B2 Live Measurements ---
	{
		dbPre, statsPre := setupB2DB(t)
		var preRoutes int
		hPre := buildBenchApp(t, dbPre, statsPre, func(s *security.Sessions) ([]urls.Route, error) {
			r, err := NewB2Manual(B2Config{
				DB: dbPre, CSRFToken: s.CSRFToken,
				UserID:   func(r *http.Request) int64 { id, _ := s.Get(r.Context(), "uid").(int64); return id },
				TenantID: func(r *http.Request) int64 { tid, _ := s.Get(r.Context(), "tid").(int64); return tid },
				Role:     func(r *http.Request) string { role, _ := s.Get(r.Context(), "role").(string); return role },
				LoginURL: "/accounts/login",
			})
			preRoutes = len(r)
			return r, err
		})
		dbPost, statsPost := setupB2DB(t)
		var postRoutes int
		hPost := buildBenchApp(t, dbPost, statsPost, func(s *security.Sessions) ([]urls.Route, error) {
			r, err := NewB2Resource(B2Config{
				DB: dbPost, CSRFToken: s.CSRFToken,
				UserID:   func(r *http.Request) int64 { id, _ := s.Get(r.Context(), "uid").(int64); return id },
				TenantID: func(r *http.Request) int64 { tid, _ := s.Get(r.Context(), "tid").(int64); return tid },
				Role:     func(r *http.Request) string { role, _ := s.Get(r.Context(), "role").(string); return role },
				LoginURL: "/accounts/login",
			})
			postRoutes = len(r)
			return r, err
		})

		seedB2 := func(db *gorm.DB) int64 {
			ws1 := SaasWorkspace{Name: "T1", Slug: "t1", Version: 1}
			ws2 := SaasWorkspace{Name: "T2", Slug: "t2", Version: 1}
			if err := db.Create(&ws1).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&ws2).Error; err != nil {
				t.Fatal(err)
			}
			var projs []SaasProject
			for i := 1; i <= 5; i++ {
				p := SaasProject{TenantID: ws1.ID, OwnerID: 1, Name: fmt.Sprintf("Proj-%d", i), Code: fmt.Sprintf("P%d", i), Version: 1}
				if err := db.Create(&p).Error; err != nil {
					t.Fatal(err)
				}
				projs = append(projs, p)
			}
			var firstTaskID int64
			for i := 1; i <= 15; i++ {
				task := SaasTask{TenantID: ws1.ID, OwnerID: 1, ProjectID: projs[(i-1)%len(projs)].ID, Title: fmt.Sprintf("Task-%02d", i), Status: "open", Priority: "normal", Version: 1}
				if err := db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
				if firstTaskID == 0 {
					firstTaskID = task.ID
				}
			}
			return firstTaskID
		}
		preTaskID := seedB2(dbPre)
		postTaskID := seedB2(dbPost)

		edPre := loginClient(t, hPre.App, 1, 1, "editor")
		statsPre.Reset()
		edPre.Get(t, "/tasks/").Status(t, http.StatusOK)
		preListQ := statsPre.Snapshot().Count
		statsPre.Reset()
		edPre.Get(t, fmt.Sprintf("/tasks/%d", preTaskID)).Status(t, http.StatusOK)
		preDetQ := statsPre.Snapshot().Count

		edPost := loginClient(t, hPost.App, 1, 1, "editor")
		edPostB := loginClient(t, hPost.App, 2, 2, "editor")
		viewerPost := loginClient(t, hPost.App, 99, 1, "viewer")
		statsPost.Reset()
		edPost.Get(t, "/tasks/").Status(t, http.StatusOK)
		postListQ := statsPost.Snapshot().Count
		statsPost.Reset()
		edPost.Get(t, fmt.Sprintf("/tasks/%d", postTaskID)).Status(t, http.StatusOK)
		postDetQ := statsPost.Snapshot().Count

		tok := edPost.CSRFToken(t, fmt.Sprintf("/tasks/%d/edit", postTaskID))
		var taskObj SaasTask
		dbPost.First(&taskObj, postTaskID)
		projStr := strconv.FormatInt(taskObj.ProjectID, 10)
		edPost.PostForm(t, fmt.Sprintf("/tasks/%d/edit", postTaskID), url.Values{
			"csrf_token": {tok}, "title": {"Lock v2"}, "project_id": {projStr}, "status": {"open"}, "priority": {"normal"}, "_version": {"1"},
		}).Status(t, http.StatusSeeOther)
		tok2 := edPost.CSRFToken(t, fmt.Sprintf("/tasks/%d/edit", postTaskID))
		conflictResp := edPost.PostForm(t, fmt.Sprintf("/tasks/%d/edit", postTaskID), url.Values{
			"csrf_token": {tok2}, "title": {"Stale"}, "project_id": {projStr}, "status": {"open"}, "priority": {"normal"}, "_version": {"1"},
		})

		smokeOpts := apptest.DefaultSmokeOptions()
		smokeOpts.IgnorePrefixes = []string{"/accounts/"}
		apptest.AssertSiteSmokeWithOptions(t, edPost, smokeOpts, "/tasks/", "/projects/")

		secChecks = append(secChecks,
			securityCheck{"B2_Resource_CSRF_Action", edPost.PostForm(t, fmt.Sprintf("/tasks/%d/complete", postTaskID), nil).HTTP.StatusCode == http.StatusForbidden},
			securityCheck{"B2_Resource_Role_Authz", viewerPost.Get(t, "/tasks/").HTTP.StatusCode == http.StatusForbidden},
			securityCheck{"B2_Resource_Tenant_Isolation", edPostB.Get(t, fmt.Sprintf("/tasks/%d", postTaskID)).HTTP.StatusCode == http.StatusNotFound},
			securityCheck{"B2_Resource_OptimisticLock_409", conflictResp.HTTP.StatusCode == http.StatusConflict},
			securityCheck{"B2_Resource_Zero_NPlus1", postListQ <= 4},
			securityCheck{"B2_Resource_SiteSmoke", true},
		)

		results = append(results, appMetrics{
			Name:            "B2 Multi-Tenant SaaS",
			Resources:       2,
			PreLOC:          b2PreLOC,
			PostLOC:         b2PostLOC,
			PreFiles:        2,
			PostFiles:       1,
			PreRoutes:       preRoutes,
			PostRoutes:      postRoutes,
			PreListQueries:  preListQ,
			PostListQueries: postListQ,
			PreDetQueries:   preDetQ,
			PostDetQueries:  postDetQ,
		})
	}

	// --- B3 Live Measurements (Manual vs codegen.GenerateCRUD) ---
	var b3GeneratedAuthoredLOC locCount
	{
		dbPre, statsPre := setupB3DB(t)
		var preRoutes int
		hPre := buildBenchApp(t, dbPre, statsPre, func(s *security.Sessions) ([]urls.Route, error) {
			r, err := NewB3Manual(B3Config{
				DB: dbPre, CSRFToken: s.CSRFToken,
				IsAuth:    func(r *http.Request) bool { id, _ := s.Get(r.Context(), "uid").(int64); return id > 0 },
				CanManage: func(r *http.Request) bool { role, _ := s.Get(r.Context(), "role").(string); return role == "manager" },
				LoginURL:  "/accounts/login",
			})
			preRoutes = len(r)
			return r, err
		})
		for i := 1; i <= 15; i++ {
			if err := dbPre.Create(&Product{Name: fmt.Sprintf("Item-%02d", i), SKU: fmt.Sprintf("SKU-%02d", i), PriceCents: int64(i * 100), Version: 1}).Error; err != nil {
				t.Fatal(err)
			}
		}
		mgr := loginClient(t, hPre.App, 1, 0, "manager")
		statsPre.Reset()
		mgr.Get(t, "/products/").Status(t, http.StatusOK)
		preListQ := statsPre.Snapshot().Count
		statsPre.Reset()
		mgr.Get(t, "/products/1").Status(t, http.StatusOK)
		preDetQ := statsPre.Snapshot().Count

		// Measure live codegen.GenerateCRUD output, routes, and PostgreSQL query counts on a scaffolded project.
		repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			t.Fatal(err)
		}
		fixture := postgres.New(t)
		dest := filepath.Join(t.TempDir(), "b3metrics")
		if err := scaffold.Project(dest, "example.com/b3metrics"); err != nil {
			t.Fatal(err)
		}
		if err := scaffold.App(filepath.Join(dest, "apps", "catalog"), "catalog"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, "apps", "catalog", "models.go"), []byte(catalogProductModelsSrc), 0o644); err != nil {
			t.Fatal(err)
		}
		crudOpts := codegen.DefaultCRUDOptions("catalog:Product")
		crudOpts.ProjectRoot = dest
		crudOpts.Actions = []string{"publish"}
		crudRep, err := codegen.GenerateCRUD(crudOpts)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range crudRep.Files {
			if strings.HasSuffix(f.Path, "_templ.go") || strings.HasSuffix(f.Path, "_test.go") {
				continue
			}
			c := countFileLOC(t, filepath.Join(dest, filepath.FromSlash(f.Path)))
			b3GeneratedAuthoredLOC.Lines += c.Lines
			b3GeneratedAuthoredLOC.NonBlank += c.NonBlank
		}
		if _, err := codegen.GenerateComponent(codegen.ComponentOptions{
			ProjectRoot: dest, Target: "catalog:ProductCard",
			PropsSpec: "Title:string,SKU:string,PriceCents:int64,Published:bool",
			SlotsSpec: "Header,Children", Kind: "card",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := codegen.GeneratePage(codegen.PageOptions{
			ProjectRoot: dest, Target: "catalog:CatalogPortal",
			Shell: "app", Route: "/catalog/portal",
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, "apps", "catalog", "app.go"), []byte(catalogAppGoSrc), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, "apps", "catalog", "app_test.go"), []byte("package catalog\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Add a tiny metrics probe test inside the generated catalog app to measure live route & SQL counts.
		probeTest := `package catalog

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	cicadelmigrations "github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func TestB3MetricsProbe(t *testing.T) {
	fixture := postgres.New(t)
	db, queries := postgres.Capture(fixture.DB)
	migDir := filepath.Join(t.TempDir(), "catalog")
	if _, err := cicadelmigrations.Generate(cicadelmigrations.Definition{
		Name: "catalog", Directory: migDir, Models: []any{Product{}},
	}, cicadelmigrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	apptest.Migrate(t, fixture.DB, accounts.Descriptor(), cicadel.App{
		Name: "catalog", Migrations: os.DirFS(migDir), Models: Models(),
	})
	service, err := accounts.New(accounts.Options{DB: db, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SyncPermissions(t.Context(), "catalog", []string{"catalog_product"}, []cicadel.Permission{{Model: "catalog_product", Action: "publish"}}); err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	authApp, err := browser.HTMLApp(accounts.Pages{Brand: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	messages := flash.New(sessions)
	routes, err := ProductURLs(ProductCRUDConfig{DB: db, Service: service, Browser: browser, CSRFToken: browser.CSRFToken})
	if err != nil {
		t.Fatal(err)
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{authApp, {Name: "catalog", Middleware: []cicadel.Middleware{browser.Middleware}, Routes: routes}}, messages.Middleware)
	for i := 1; i <= 15; i++ {
		if err := db.Create(&Product{Name: fmt.Sprintf("Item-%02d", i), SKU: fmt.Sprintf("SKU-%02d", i), PriceCents: int64(i * 100), Version: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	ed := apptest.NewClient(app)
	accountstest.CreateAndLogin(t, ed, service, "mgr@example.test", "strong-password-1",
		"catalog_product.view", "catalog_product.add", "catalog_product.change", "catalog_product.delete", "catalog_product.publish")

	queries.Reset()
	ed.Get(t, "/products/").Status(t, http.StatusOK)
	listQ := len(queries.Snapshot())
	queries.Reset()
	ed.Get(t, "/products/1").Status(t, http.StatusOK)
	detQ := len(queries.Snapshot())

	out, _ := json.Marshal(struct {
		Routes        int ` + "`json:\"routes\"`" + `
		ListQueries   int ` + "`json:\"list_queries\"`" + `
		DetailQueries int ` + "`json:\"detail_queries\"`" + `
	}{len(routes), listQ, detQ})
	t.Logf("B3_PROBE_JSON=%s", string(out))
}
`
		if err := os.WriteFile(filepath.Join(dest, "apps", "catalog", "metrics_probe_test.go"), []byte(probeTest), 0o644); err != nil {
			t.Fatal(err)
		}
		env := append(os.Environ(),
			"GOWORK=off",
			"CICADEL_DEBUG=true",
			"CICADEL_SECURE_COOKIES=false",
			"CICADEL_ALLOWED_HOSTS=localhost,127.0.0.1,testserver",
			"DATABASE_URL="+fixture.URL,
			"CICADEL_TEST_DATABASE_URL="+dsn,
		)
		runOut := func(args ...string) string {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "go", args...)
			cmd.Dir = dest
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go %v: %v\n%s", args, err, out)
			}
			return string(out)
		}
		runOut("mod", "edit",
			"-replace=github.com/cicadalabsmv/cicadel="+repoRoot,
			"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(repoRoot, "contrib/migrations"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(repoRoot, "contrib/querygen"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(repoRoot, "contrib/formsets"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(repoRoot, "contrib/accounts"),
		)
		runOut("mod", "tidy")
		probeOut := runOut("test", "-v", "-count=1", "-run", "^TestB3MetricsProbe$", "./apps/catalog")

		var probe struct {
			Routes        int `json:"routes"`
			ListQueries   int `json:"list_queries"`
			DetailQueries int `json:"detail_queries"`
		}
		idx := strings.Index(probeOut, "B3_PROBE_JSON=")
		if idx < 0 {
			t.Fatalf("missing B3_PROBE_JSON in output:\n%s", probeOut)
		}
		line := probeOut[idx+len("B3_PROBE_JSON="):]
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &probe); err != nil {
			t.Fatalf("unmarshal B3_PROBE_JSON %q: %v", line, err)
		}

		viewsSrc := readGeneratedViews(t, dest, "apps/catalog/views_product.go")
		secChecks = append(secChecks,
			securityCheck{"B3_Generated_FailClosed_Guard", strings.Contains(viewsSrc, "accounts.WebPolicy[")},
		)

		results = append(results, appMetrics{
			Name:            "B3 Catalog Portal (codegen)",
			Resources:       1,
			PreLOC:          b3PreLOC,
			PostLOC:         b3PostHandLOC,
			PreFiles:        2,
			PostFiles:       2,
			PreRoutes:       preRoutes,
			PostRoutes:      probe.Routes,
			PreListQueries:  preListQ,
			PostListQueries: probe.ListQueries,
			PreDetQueries:   preDetQ,
			PostDetQueries:  probe.DetailQueries,
		})
	}

	// Verify 100% security invariant pass rate and LOC reduction across all 3 apps.
	passed := 0
	for _, sc := range secChecks {
		if sc.Pass {
			passed++
		} else {
			t.Errorf("security invariant %s failed", sc.Name)
		}
	}
	if passed != len(secChecks) {
		t.Fatalf("security invariant pass rate = %d/%d, want 100%%", passed, len(secChecks))
	}

	t.Logf("=== Codegen Quantitative Benchmark Summary ===")
	t.Logf("B3 codegen.GenerateCRUD generated editable Go+.templ LOC (excl *_templ.go/*_test.go): %d lines (%d non-blank)", b3GeneratedAuthoredLOC.Lines, b3GeneratedAuthoredLOC.NonBlank)
	for _, r := range results {
		prePerRes := float64(r.PreLOC.Lines) / float64(r.Resources)
		postPerRes := float64(r.PostLOC.Lines) / float64(r.Resources)
		reduction := (1.0 - postPerRes/prePerRes) * 100.0
		if reduction < 70.0 {
			t.Errorf("%s LOC reduction %.1f%% < 70%%", r.Name, reduction)
		}
		t.Logf("%-25s | Res=%d | Pre=%d LOC (%d non-blank, %.0f/res, %d files, %d routes) | Post=%d LOC (%d non-blank, %.0f/res, %d files, %d routes) | -%.1f%% LOC | Queries(list/det): Pre %d/%d, Post %d/%d",
			r.Name, r.Resources,
			r.PreLOC.Lines, r.PreLOC.NonBlank, prePerRes, r.PreFiles, r.PreRoutes,
			r.PostLOC.Lines, r.PostLOC.NonBlank, postPerRes, r.PostFiles, r.PostRoutes,
			reduction,
			r.PreListQueries, r.PreDetQueries, r.PostListQueries, r.PostDetQueries,
		)
	}
	t.Logf("Security invariants: %d/%d passed (100.0%%)", passed, len(secChecks))
}

func readGeneratedViews(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
