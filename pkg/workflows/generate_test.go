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
// cicadel:ears WHEN an admin submits a valid article, THE system SHALL publish the article and display a confirmation notice.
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

	// Every generated Markdown file must pass strict schema validation.
	for name, data := range snapshot {
		if schemaErrs := ValidateWorkflowMarkdown(name, data); len(schemaErrs) != 0 {
			t.Errorf("%s failed ValidateWorkflowMarkdown: %+v\n%s", name, schemaErrs, string(data))
		}
	}

	// Verify README.md strict YAML frontmatter + zero-prose/zero-table structure.
	readme := string(snapshot["README.md"])
	if !strings.HasPrefix(readme, "---\nschema: cicadel.workflows.index.v1\n") {
		t.Errorf("README.md missing YAML frontmatter schema:\n%s", readme)
	}
	if strings.Contains(readme, "\n| ") {
		t.Errorf("README.md must not contain Markdown tables:\n%s", readme)
	}
	for _, expected := range []string{
		"description: Workflow catalog index for this application.",
		"generated_by: cicadel workflows generate",
		"roles:",
		"modules:",
		"module: articles",
		"module: billing",
		"## Roles",
		"[`admin`](./admin.md)",
		"[`member`](./member.md)",
		"## Lifecycle Chains",
		"`ADMIN-01` (admin) -> `MEMBER-01` (member) -> `PUBLIC-01` (public)",
		"## Audit",
		"- `uncovered`: `PUBLIC-01`",
	} {
		if !strings.Contains(readme, expected) {
			t.Errorf("README.md missing %q:\n%s", expected, readme)
		}
	}

	// Verify admin.md starts with YAML frontmatter and jumps immediately to ## ADMIN-01:
	// with zero prose paragraphs or Markdown tables before or inside workflows.
	adminDoc := string(snapshot["admin.md"])
	if !strings.HasPrefix(adminDoc, "---\nschema: cicadel.workflows.v1\nrole: admin\n") {
		t.Errorf("admin.md missing strict YAML frontmatter:\n%s", adminDoc)
	}
	if strings.Contains(adminDoc, "\n| ") {
		t.Errorf("admin.md must not contain Markdown tables:\n%s", adminDoc)
	}
	_, afterFM, hasFM := strings.Cut(strings.TrimPrefix(adminDoc, "---\n"), "\n---\n")
	if !hasFM {
		t.Fatalf("admin.md missing closing frontmatter delimiter:\n%s", adminDoc)
	}
	if !strings.HasPrefix(strings.TrimLeft(afterFM, "\n"), "## ADMIN-01: Publish Article\n") {
		t.Errorf("admin.md must start workflows immediately after frontmatter, got:\n%s", afterFM)
	}
	for _, expected := range []string{
		"description: Admin workflows for this application.",
		"generated_by: cicadel workflows generate",
		"  - id: ADMIN-01",
		"    route: POST /articles/publish",
		"## ADMIN-01: Publish Article",
		"**User Story:** As an admin, I want to publish articles so that members can read updates.",
		"### Acceptance Criteria",
		"1. WHEN an admin submits a valid article, THE system SHALL publish the article and display a confirmation notice.",
		"2. IF member requests `POST /articles/publish`, THEN THE system SHALL enforce 403 Forbidden.",
		"3. IF anonymous requests `POST /articles/publish`, THEN THE system SHALL enforce 302 /accounts/login.",
		"4. WHEN ADMIN-01 completes, THE system SHALL hand off from admin to member (MEMBER-01): Published article appears in member feed.",
		"### Traceability",
		"- `route`: `POST /articles/publish` (`apps/articles/views.go:",
		"- `e2e`: `Full` (`TestArticleLifecycleE2E`, `apps/articles/e2e_test.go:",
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
	if errs := ValidateWorkflowMarkdown("customer.md", docBytes); len(errs) != 0 {
		t.Fatalf("customer.md failed strict schema validation: %+v\n%s", errs, doc)
	}
	for _, want := range []string{
		"## CHECKOUT-01: Complete Checkout",
		"### Traceability",
		"- `views`: `POST /checkout/shipping` (`apps/checkout/views.go:",
		`step: "shipping")`,
		"- `views`: `POST /checkout/confirm` (`apps/checkout/views.go:",
		`step: "confirm")`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("customer.md missing %q:\n%s", want, doc)
		}
	}
}
