package workflows

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildSampleWorkflowProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	writeProjectFile(t, root, "apps/articles/views.go", `package articles

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow ADMIN-01 role=admin cadence=daily title="Publish Article"
// As an admin, I want to publish articles so that members can read updates.
// cicadel:deny member="403 Forbidden" anonymous="302 /accounts/login"
// cicadel:handoff MEMBER-01 "Published article appears in member feed"
func handlePublish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow MEMBER-01 role=member cadence=daily title="Read Feed"
// As a member, I want to read published articles so that I stay informed.
// cicadel:handoff PUBLIC-01 "Shared article is readable publicly"
func handleFeed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow PUBLIC-01 role=public cadence=self-service title="Public Article"
// As a public visitor, I want to view shared articles so that I learn from them.
func handlePublic(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func Routes() []urls.Route {
	return urls.Include("/articles", "articles",
		urls.Path("POST", "/publish", "publish", handlePublish),
		urls.Path("GET", "/feed", "feed", handleFeed),
		urls.LoginNotRequired(urls.Path("GET", "/public", "public", handlePublic)),
		urls.InternalRoute(urls.Path("GET", "/health", "health", handlePublic), "health probe"),
	)
}
`)

	writeProjectFile(t, root, "apps/billing/views.go", `package billing

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow ADMIN-02 role=admin,manager cadence=monthly title="Export Invoices"
// As an admin, I want to export monthly invoices so that accounting can reconcile revenue.
func handleExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/billing/export", "billing:export", handleExport),
	}
}
`)

	writeProjectFile(t, root, "apps/articles/e2e_test.go", `package articles

import "testing"

// cicadel:e2e ADMIN-01, MEMBER-01
func TestArticleLifecycleE2E(t *testing.T) {}
`)

	return root
}

func TestGenerateDeterminismAndFreshness(t *testing.T) {
	root := buildSampleWorkflowProject(t)
	outDir := filepath.Join(root, "agentdocs", "workflows")

	// Dry-run does not create directory or files.
	dry, err := Generate(GenerateOptions{Dir: root, DryRun: true})
	if err != nil {
		t.Fatalf("Generate dry-run: %v", err)
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %s", outDir)
	}
	if len(dry.Files) != 5 { // README.md, admin.md, manager.md, member.md, public.md
		t.Fatalf("dry-run files = %+v, want 5", dry.Files)
	}
	for _, f := range dry.Files {
		if f.Action != "would_create" {
			t.Errorf("dry-run file %s action = %q, want would_create", f.Path, f.Action)
		}
	}

	// Real generation.
	res1, err := Generate(GenerateOptions{Dir: root})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, f := range res1.Files {
		if f.Action != "created" {
			t.Errorf("first generate %s action = %q, want created", f.Path, f.Action)
		}
	}

	// Snapshot bytes and re-run to assert 100% byte-for-byte determinism.
	snapshot := map[string][]byte{}
	for _, name := range []string{"README.md", "admin.md", "manager.md", "member.md", "public.md"} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		snapshot[name] = data
	}

	res2, err := Generate(GenerateOptions{Dir: root})
	if err != nil {
		t.Fatalf("second Generate: %v", err)
	}
	for _, f := range res2.Files {
		if f.Action != "unchanged" {
			t.Errorf("second generate %s action = %q, want unchanged", f.Path, f.Action)
		}
		after, err := os.ReadFile(filepath.Join(outDir, f.Path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(snapshot[f.Path], after) {
			t.Errorf("%s not byte-identical across runs", f.Path)
		}
	}

	// Verify README.md sections and content.
	readme := string(snapshot["README.md"])
	for _, expected := range []string{
		"## Role Index",
		"[admin.md](./admin.md)",
		"[member.md](./member.md)",
		"## Role x Module Capability Matrix",
		"| `articles` |",
		"| `billing` |",
		"`ADMIN-01`",
		"`ADMIN-02`",
		"## Cross-Role End-to-End Lifecycle Chains",
		"`ADMIN-01` (admin) -> `MEMBER-01` (member) -> `PUBLIC-01` (public)",
		"## E2E Coverage & Parity Audit",
		"`PUBLIC-01`",
	} {
		if !strings.Contains(readme, expected) {
			t.Errorf("README.md missing %q:\n%s", expected, readme)
		}
	}

	// Verify admin.md excludes internal routes and includes detail fields.
	adminDoc := string(snapshot["admin.md"])
	for _, expected := range []string{
		"## ADMIN-01: Publish Article",
		"As an admin, I want to publish articles so that members can read updates.",
		"`POST /articles/publish`",
		"member: 403 Forbidden",
		"`admin` -> `member` (`MEMBER-01`): Published article appears in member feed",
		"`TestArticleLifecycleE2E`",
	} {
		if !strings.Contains(adminDoc, expected) {
			t.Errorf("admin.md missing %q:\n%s", expected, adminDoc)
		}
	}
	if strings.Contains(adminDoc, "health probe") {
		t.Errorf("admin.md should exclude internal routes:\n%s", adminDoc)
	}

	// Freshness should be clean right after generation.
	stale, err := CheckFreshness(root, outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 0 {
		t.Fatalf("expected clean freshness, got %+v", stale)
	}

	// Introduce drift: modify admin.md, remove public.md, add orphan ghost.md.
	if err := os.WriteFile(filepath.Join(outDir, "admin.md"), []byte("drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(outDir, "public.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "ghost.md"), []byte("orphan\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stale, err = CheckFreshness(root, outDir)
	if err != nil {
		t.Fatal(err)
	}
	wantReasons := map[string]string{
		"admin.md":  "modified",
		"ghost.md":  "orphaned",
		"public.md": "missing",
	}
	if len(stale) != len(wantReasons) {
		t.Fatalf("stale = %+v, want %v", stale, wantReasons)
	}
	for _, sf := range stale {
		if wantReasons[sf.Path] != sf.Reason {
			t.Errorf("stale %s reason = %q, want %q", sf.Path, sf.Reason, wantReasons[sf.Path])
		}
	}

	// Re-running Generate fixes modified/missing and removes orphan.
	res3, err := Generate(GenerateOptions{Dir: root})
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]string{}
	for _, f := range res3.Files {
		actions[f.Path] = f.Action
	}
	if actions["admin.md"] != "updated" || actions["public.md"] != "created" || actions["ghost.md"] != "removed" {
		t.Errorf("unexpected repair actions: %+v", actions)
	}
	if _, err := os.Stat(filepath.Join(outDir, "ghost.md")); !os.IsNotExist(err) {
		t.Fatal("orphan ghost.md was not removed")
	}
}

func TestGenerateRendersMultiViewConnectedEndpoints(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "apps/checkout/views.go", `package checkout

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow CHECKOUT-01 role=customer cadence=on-demand title="Complete Checkout"
// As a customer, I want to enter shipping and confirm my order so that my items ship.
func handleStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow-part CHECKOUT-01 step="shipping"
func handleShipping(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func handleConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	return urls.Include("/checkout", "checkout",
		urls.Path("GET", "/", "start", handleStart),
		urls.Path("POST", "/shipping", "shipping", handleShipping),
		urls.WithWorkflowPart(urls.Path("POST", "/confirm", "confirm", handleConfirm), "CHECKOUT-01", "confirm"),
	)
}
`)

	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	docBytes, err := os.ReadFile(filepath.Join(root, "agentdocs", "workflows", "customer.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(docBytes)
	for _, want := range []string{
		"## CHECKOUT-01: Complete Checkout",
		"- **Connected Views:**",
		"`POST /checkout/shipping` (`handleShipping`) — shipping (`apps/checkout/views.go:",
		"`POST /checkout/confirm` (`handleConfirm`) — confirm (`apps/checkout/views.go:",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("customer.md missing %q:\n%s", want, doc)
		}
	}
}
