package workflows

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeProjectFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanDirRoutesResourcesAnomaliesAndE2E(t *testing.T) {
	root := t.TempDir()

	// App 1: articles with doc-comment route, typed WithWorkflow, InternalRoute, views.NewResource + Action, and anomalies.
	writeProjectFile(t, root, "apps/articles/views.go", `package articles

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

type Article struct{ ID int64 }

// cicadel:workflow ADMIN-01 role=admin cadence=daily title="Publish Article"
// As an admin, I want to create and publish articles so that readers stay informed.
// cicadel:deny member="403 Forbidden" anonymous="302 /accounts/login"
// cicadel:handoff MEMBER-01 "Published article appears in member feed"
func handlePublish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// cicadel:workflow MEMBER-01 role=member cadence=daily title="Read Member Feed"
// As a member, I want to read published articles so that I stay up to date.
func handleFeedNoStoreMissing(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Feed</h1>"))
}

// cicadel:workflow PUBLIC-01 role=public cadence=self-service title="Public Home"
// As a public visitor, I want to browse featured articles so that I can evaluate the site.
func handlePublicHome(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Home</h1>"))
}

// cicadel:workflow PUBLIC-02 role=public title="Public Missing LoginNotRequired"
// As a public visitor, I want to read FAQ so that my questions are answered.
func handlePublicMismatch(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>FAQ</h1>"))
}

func handleAdminBadPublic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func handleUnannotated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func Routes() []urls.Route {
	var routes []urls.Route
	routes = append(routes, urls.Include("/articles", "articles",
		urls.Path("POST", "/publish", "publish", handlePublish),
		urls.Path("GET", "/feed", "feed", handleFeedNoStoreMissing),
		urls.LoginNotRequired(urls.Path("GET", "/home", "home", handlePublicHome)),
		urls.Path("GET", "/faq", "faq", handlePublicMismatch),
		urls.LoginNotRequired(urls.WithWorkflow(
			urls.Path("GET", "/admin-leak", "admin-leak", handleAdminBadPublic),
			workflows.Spec{
				ID:      "ADMIN-02",
				Roles:   []string{"admin"},
				Title:   "Admin Dashboard",
				Story:   "As an admin, I want to inspect dashboard metrics so that I spot anomalies.",
				Cadence: "daily",
			},
		)),
		urls.InternalRoute(urls.Path("GET", "/health", "health", handleHealth), "liveness probe"),
		urls.Path("GET", "/unannotated", "unannotated", handleUnannotated),
	)...)
	return routes
}

func ResourceRoutes() {
	_, _ = views.NewResource(views.ResourceConfig[Article]{
		Prefix:    "/manage/articles",
		Namespace: "manage_articles",
		Title:     "Manage Articles",
		Scope:     nil,
		Workflow: &workflows.Spec{
			ID:      "ADMIN-03",
			Roles:   []string{"admin", "manager"},
			Story:   "As an admin, I want to manage article records so that the catalog stays accurate.",
			Cadence: "daily",
		},
		Actions: []views.Action[Article]{
			{
				Name: "archive",
				Workflow: &workflows.Spec{
					ID:    "ADMIN-04",
					Roles: []string{"admin"},
					Title: "Archive Article",
					Story: "As an admin, I want to archive old articles so that feeds stay clean.",
				},
			},
		},
	})
}
`)

	// Generated templ file and skipped directories must be ignored.
	writeProjectFile(t, root, "apps/articles/page_templ.go", `package articles
// cicadel:workflow IGNORED-01 role=admin
// As an admin, I want to ignore templ so that generated files do not pollute scans.
func ignoredTempl() {}
`)
	writeProjectFile(t, root, "testdata/fake/views.go", `package fake
// cicadel:workflow IGNORED-02 role=admin
// As an admin, I want to ignore testdata so that fixtures do not pollute scans.
func ignoredTestdata() {}
`)
	writeProjectFile(t, root, "vendor/dep/views.go", `package dep
// cicadel:workflow IGNORED-03 role=admin
// As an admin, I want to ignore vendor so that deps do not pollute scans.
func ignoredVendor() {}
`)

	// E2E & unit test file linking workflows.
	writeProjectFile(t, root, "apps/articles/articles_test.go", `package articles

import (
	"testing"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

type fakeE2E struct{}
type workflowMeta struct{ ID string }
func (fakeE2E) Workflow(m workflowMeta) {}

// cicadel:e2e PUBLIC-01
func TestPublicHomeE2E(t *testing.T) {}

func TestAdminPublishE2E(t *testing.T) {
	var e2e fakeE2E
	e2e.Workflow(workflowMeta{ID: "ADMIN-01"})
	_ = workflows.Link("MEMBER-01")
	e2e.Workflow(workflowMeta{ID: "ADMIN-03"})
	e2e.Workflow(workflowMeta{ID: "GHOST-99"})
}
`)

	cat, err := ScanDir(root)
	if err != nil {
		t.Fatalf("ScanDir: %v", err)
	}

	// Verify ignored files did not appear.
	byID := map[string]Spec{}
	for _, w := range cat.Workflows {
		byID[w.ID] = w
	}
	for _, ignored := range []string{"IGNORED-01", "IGNORED-02", "IGNORED-03"} {
		if _, exists := byID[ignored]; exists {
			t.Errorf("ignored workflow %q should not have been scanned", ignored)
		}
	}

	// Verify expected workflows discovered.
	for _, wantID := range []string{"ADMIN-01", "ADMIN-02", "ADMIN-03", "ADMIN-04", "MEMBER-01", "PUBLIC-01", "PUBLIC-02"} {
		if _, ok := byID[wantID]; !ok {
			t.Fatalf("missing workflow %q in catalog (got %v)", wantID, byID)
		}
	}

	// Verify route metadata & handoff role resolution.
	a1 := byID["ADMIN-01"]
	if a1.Method != "POST" || a1.Path != "/articles/publish" || a1.RouteName != "articles:publish" {
		t.Errorf("ADMIN-01 route = %s %s (%s)", a1.Method, a1.Path, a1.RouteName)
	}
	if len(a1.Handoffs) != 1 || a1.Handoffs[0].FromRole != "admin" || a1.Handoffs[0].ToRole != "member" {
		t.Errorf("ADMIN-01 resolved handoff = %+v", a1.Handoffs)
	}
	if a1.E2ECoverage != CoverageFull {
		t.Errorf("ADMIN-01 coverage = %q, want Full", a1.E2ECoverage)
	}
	if byID["MEMBER-01"].E2ECoverage != CoveragePartial {
		t.Errorf("MEMBER-01 coverage = %q, want Partial", byID["MEMBER-01"].E2ECoverage)
	}
	if byID["PUBLIC-01"].E2ECoverage != CoverageFull {
		t.Errorf("PUBLIC-01 coverage = %q, want Full", byID["PUBLIC-01"].E2ECoverage)
	}
	if byID["ADMIN-04"].E2ECoverage != CoverageNone {
		t.Errorf("ADMIN-04 coverage = %q, want None", byID["ADMIN-04"].E2ECoverage)
	}
	if byID["ADMIN-04"].Method != "POST" || byID["ADMIN-04"].Path != "/manage/articles/{id}/archive" {
		t.Errorf("ADMIN-04 action route = %s %s", byID["ADMIN-04"].Method, byID["ADMIN-04"].Path)
	}

	// Verify internal opt-out and unannotated route.
	if len(cat.Internal) != 1 || cat.Internal[0].InternalReason != "liveness probe" {
		t.Errorf("Internal = %+v", cat.Internal)
	}
	if len(cat.Unannotated) != 1 || cat.Unannotated[0].Path != "/articles/unannotated" {
		t.Errorf("Unannotated = %+v", cat.Unannotated)
	}

	// Verify all expected RBAC & parity anomalies fired.
	anomalyCodes := map[string]int{}
	for _, a := range cat.Anomalies {
		anomalyCodes[a.Code]++
	}
	for _, code := range []string{
		CodeMissingScope,
		CodeMissingAuth,
		CodeMissingCSRF,
		CodeMissingNoStore,
		CodePublicRoleMismatch,
	} {
		if anomalyCodes[code] == 0 {
			t.Errorf("expected anomaly %q, got anomalies: %+v", code, cat.Anomalies)
		}
	}
	if anomalyCodes[CodePublicRoleMismatch] != 2 {
		t.Errorf("expected 2 public_role_mismatch anomalies (PUBLIC-02 + ADMIN-02), got %d: %+v", anomalyCodes[CodePublicRoleMismatch], cat.Anomalies)
	}
	if anomalyCodes[CodeMissingNoStore] != 1 {
		t.Errorf("expected exactly 1 missing_no_store anomaly (MEMBER-01), got %d: %+v", anomalyCodes[CodeMissingNoStore], cat.Anomalies)
	}

	// Verify roles sorted deterministically.
	wantRoles := []string{"admin", "manager", "member", "public"}
	if !slices.Equal(cat.Roles, wantRoles) {
		t.Errorf("Roles = %v, want %v", cat.Roles, wantRoles)
	}
}

func TestScanDirInsideTestdataAllowed(t *testing.T) {
	base := t.TempDir()
	td := filepath.Join(base, "testdata", "sampleapp")
	writeProjectFile(t, td, "views.go", `package sampleapp

import "net/http"

// cicadel:workflow ADMIN-01 role=admin
// As an admin, I want to view settings so that configuration stays correct.
func HandleSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}
`)
	cat, err := ScanDir(td)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Workflows) != 1 || cat.Workflows[0].ID != "ADMIN-01" {
		t.Fatalf("expected root inside testdata to be scanned, got %+v", cat.Workflows)
	}
}

func TestScanDirMultiViewWorkflowPartsAndHandlerCoords(t *testing.T) {
	root := t.TempDir()

	writeProjectFile(t, root, "apps/checkout/views.go", `package checkout

import "net/http"

// cicadel:workflow CHECKOUT-01 role=customer cadence=on-demand title="Complete Checkout"
// As a customer, I want to complete checkout so that my order ships.
func HandleStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("<h1>Checkout</h1>"))
}

// cicadel:workflow-part CHECKOUT-01 step="shipping"
func HandleShipping(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Shipping</h1>"))
}

func HandleConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("<h1>Confirm</h1>"))
}

func HandleReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("<h1>Review</h1>"))
}

func HandleReceipt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("<h1>Receipt</h1>"))
}

// cicadel:workflow-part CHECKOUT-01 step="standalone helper" route="POST /checkout/coupon"
func HandleStandaloneCoupon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("<h1>Coupon</h1>"))
}

// cicadel:workflow PUBLIC-01 role=public title="Public Catalog"
// As a visitor, I want to browse products so that I can decide what to buy.
func HandlePublicCatalog(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Catalog</h1>"))
}

// cicadel:workflow-part PUBLIC-01 step="detail"
func HandlePublicDetail(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Product Detail</h1>"))
}

func HandleUnconnected(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
`)

	writeProjectFile(t, root, "apps/checkout/urls.go", `package checkout

import (
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

func Routes() []urls.Route {
	reviewSpec := workflows.PartSpec("CHECKOUT-01", "review")
	receiptRoute := urls.Path("GET", "/receipt", "receipt", HandleReceipt)
	receiptRoute = urls.WithWorkflowPart(receiptRoute, "CHECKOUT-01", "receipt")

	return urls.Include("/checkout", "checkout",
		urls.Path("GET", "/", "start", HandleStart),
		urls.Path("POST", "/shipping", "shipping", HandleShipping),
		urls.WithWorkflowPart(urls.Path("POST", "/confirm", "confirm", HandleConfirm), "CHECKOUT-01", "confirm"),
		urls.WithWorkflow(urls.Path("GET", "/review", "review", HandleReview), reviewSpec),
		receiptRoute,
		urls.LoginNotRequired(urls.Path("GET", "/catalog", "catalog", HandlePublicCatalog)),
		urls.LoginNotRequired(urls.Path("GET", "/catalog/{id}", "detail", HandlePublicDetail)),
		urls.Path("GET", "/unconnected", "unconnected", HandleUnconnected),
	)
}
`)

	cat, err := ScanDir(root)
	if err != nil {
		t.Fatalf("ScanDir: %v", err)
	}

	if len(cat.Workflows) != 2 {
		t.Fatalf("Workflows count = %d, want 2: %+v", len(cat.Workflows), cat.Workflows)
	}
	if len(cat.Parts) != 6 {
		t.Fatalf("Parts count = %d, want 6: %+v", len(cat.Parts), cat.Parts)
	}
	if len(cat.Unannotated) != 1 {
		t.Fatalf("Unannotated count = %d, want 1: %+v", len(cat.Unannotated), cat.Unannotated)
	}
	u := cat.Unannotated[0]
	if u.Symbol != "HandleUnconnected" || u.File != "apps/checkout/urls.go" || u.HandlerFile != "apps/checkout/views.go" || u.HandlerLine == 0 {
		t.Fatalf("expected distinct route & handler coords on UnannotatedTarget, got %+v", u)
	}

	byID := map[string]Spec{}
	for _, w := range cat.Workflows {
		byID[w.ID] = w
	}
	co := byID["CHECKOUT-01"]
	if co.Method != "GET" || co.Path != "/checkout/" {
		t.Fatalf("primary workflow endpoint corrupted: %s %s", co.Method, co.Path)
	}
	if len(co.Endpoints) != 5 {
		t.Fatalf("CHECKOUT-01 Endpoints count = %d, want 5: %+v", len(co.Endpoints), co.Endpoints)
	}
	steps := make([]string, 0, len(co.Endpoints))
	for _, ep := range co.Endpoints {
		steps = append(steps, ep.Step)
		if ep.HandlerFile == "" || ep.HandlerLine == 0 {
			t.Errorf("endpoint %+v missing HandlerFile/HandlerLine", ep)
		}
	}
	for _, wantStep := range []string{"shipping", "confirm", "review", "receipt", "standalone helper"} {
		if !slices.Contains(steps, wantStep) {
			t.Errorf("CHECKOUT-01 Endpoints missing step %q (got %v)", wantStep, steps)
		}
	}

	// Authenticated HTML part (HandleShipping) without Cache-Control: no-store must trigger missing_no_store,
	// while public workflow part (HandlePublicDetail) must NOT trigger missing_no_store.
	var noStoreAnoms []Anomaly
	for _, a := range cat.Anomalies {
		if a.Code == CodeMissingNoStore {
			noStoreAnoms = append(noStoreAnoms, a)
		}
	}
	if len(noStoreAnoms) != 1 || noStoreAnoms[0].Symbol != "HandleShipping" || noStoreAnoms[0].WorkflowID != "CHECKOUT-01" {
		t.Fatalf("expected single missing_no_store on HandleShipping (CHECKOUT-01), got %+v", noStoreAnoms)
	}
}
