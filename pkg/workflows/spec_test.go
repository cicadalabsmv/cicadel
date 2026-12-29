package workflows

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestStdlibOnlyDependencies(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(p, ".") {
				t.Errorf("%s imports non-stdlib package %q; pkg/workflows must remain stdlib-only", name, p)
			}
		}
	}
}

func TestValidationHelpers(t *testing.T) {
	validIDs := []string{"ADMIN-01", "MEMBER-03", "TENANT_ADMIN-123", "A-00", "BILLING2-99"}
	for _, id := range validIDs {
		if !ValidWorkflowID(id) {
			t.Errorf("ValidWorkflowID(%q) = false, want true", id)
		}
	}
	invalidIDs := []string{"", "admin-01", "ADMIN-1", "ADMIN", "1ADMIN-01", "ADMIN-01-EXTRA", "ADMIN 01"}
	for _, id := range invalidIDs {
		if ValidWorkflowID(id) {
			t.Errorf("ValidWorkflowID(%q) = true, want false", id)
		}
	}

	validStories := []string{
		"As an admin, I want to create and publish articles so that readers stay informed.",
		"as a member, I want to browse articles so that I can learn new topics",
		"AS AN org_admin, I want to manage billing so that invoices stay accurate.",
		"As a customer-support agent, I want to view tickets so that issues are resolved quickly.",
	}
	for _, s := range validStories {
		if !ValidUserStory(s) {
			t.Errorf("ValidUserStory(%q) = false, want true", s)
		}
	}
	invalidStories := []string{
		"",
		"Manage articles",
		"As admin, I want to create articles so that readers stay informed.",
		"As an admin, I want to create articles",
		"As an admin, I want to   so that readers stay informed.",
		"As an admin, I want to create articles so that   .",
		"As an admin, I want to create articles so that ",
	}
	for _, s := range invalidStories {
		if ValidUserStory(s) {
			t.Errorf("ValidUserStory(%q) = true, want false", s)
		}
	}

	for _, c := range []string{"", "daily", "weekly", "monthly", "setup", "self-service", "on-demand"} {
		if !ValidCadence(c) {
			t.Errorf("ValidCadence(%q) = false, want true", c)
		}
	}
	for _, c := range []string{"hourly", "yearly", "DAILY", "always"} {
		if ValidCadence(c) {
			t.Errorf("ValidCadence(%q) = true, want false", c)
		}
	}

	roleCases := map[string]string{
		"Admin":          "admin",
		"  Org Admin  ":  "org-admin",
		"tenant_manager": "tenant_manager",
		"":               "",
	}
	for in, want := range roleCases {
		if got := NormalizeRole(in); got != want {
			t.Errorf("NormalizeRole(%q) = %q, want %q", in, got, want)
		}
	}

	if got := Link("ADMIN-01"); got != "ADMIN-01" {
		t.Errorf("Link = %q, want ADMIN-01", got)
	}
}

func TestValidEARSStatement(t *testing.T) {
	valid := []string{
		// Event-driven (comma, optional THEN, or uppercase THE)
		"WHEN an admin submits a valid guide form, THE system SHALL save the guide and display a confirmation notice.",
		"WHEN an admin submits a valid guide form, THEN THE system SHALL save the guide.",
		"WHEN an admin clicks Publish THEN THE publishing service SHALL mark the article live.",
		"WHEN an admin submits a form THE system SHALL persist changes.",
		"when an admin creates, edits, or deletes a guide, the help center shall update the search index.",
		"WHEN an admin deletes a draft, THE system SHALL NOT remove published revisions.",
		// State-driven
		"WHILE a workspace is suspended, THE system SHALL NOT accept write mutations.",
		"while in maintenance mode, the portal shall display a read-only banner.",
		"WHILE a job is running THE worker pool SHALL report live progress.",
		// Unwanted behavior / Conditional (IF ... THEN required)
		"IF a non-admin requests `/admin/help`, THEN THE system SHALL deny access with HTTP 403 or redirect to login.",
		"if the CSRF token is missing THEN the server shall reject the request with HTTP 403.",
		"IF an email address is already registered, THEN THE system SHALL NOT create a duplicate account.",
		// Optional feature
		"WHERE SSO is enabled, THE system SHALL route sign-in through the identity provider.",
		"where audit logging is active, the backend shall record every admin mutation.",
		"WHERE dark mode is configured THE UI kit SHALL apply dark surface tokens.",
		// Ubiquitous
		"THE system SHALL set Cache-Control: no-store on all authenticated HTML responses.",
		"the API gateway shall not expose secrets in error responses.",
		"THE `views.Resource` handler SHALL enforce tenant scoping on every query.",
	}
	for _, stmt := range valid {
		if !ValidEARSStatement(stmt) {
			t.Errorf("ValidEARSStatement(%q) = false, want true", stmt)
		}
	}

	invalid := []string{
		"",
		"   ",
		"Admins can create and edit guides.",
		"System should save the guide.",
		"THE system should save the guide.",
		"THE system must save the guide.",
		"A system SHALL save the guide.",
		"System SHALL save the guide.",
		"THE SHALL save the guide.",
		"THE  SHALL save the guide.",
		"THE system SHALL",
		"THE system SHALL .",
		"THE system SHALL NOT",
		"THE system SHALL NOT .",
		"THE system SHALLNOT fail.",
		"THE system, when busy, SHALL queue requests.",
		"WHEN an admin submits a form, the guide is saved.",
		"WHEN an admin submits the form SHALL save it.",
		"WHEN , THE system SHALL save the guide.",
		"WHILE , THE system SHALL wait.",
		"WHERE , THE system SHALL enable the feature.",
		"IF a non-admin requests /admin/help, THE system SHALL deny access.",
		"IF , THEN THE system SHALL deny access.",
		"IF a non-admin requests /admin/help, THEN THE  SHALL deny access.",
		"THE system SHALL respond\nwith multiple lines.",
		"THE marshaller runs quickly.",
	}
	for _, stmt := range invalid {
		if ValidEARSStatement(stmt) {
			t.Errorf("ValidEARSStatement(%q) = true, want false", stmt)
		}
	}
}

func TestValidateSpec(t *testing.T) {
	valid := Spec{
		ID:          "ADMIN-01",
		Roles:       []string{"admin", "manager"},
		Title:       "Manage Articles",
		Description: "Create, edit, and publish editorial articles.",
		Story:       "As an admin, I want to create and publish articles so that readers stay informed.",
		AcceptanceCriteria: []string{
			"WHEN an admin submits a valid article, THE system SHALL publish the article.",
			"IF a non-admin requests `/admin/articles`, THEN THE system SHALL deny access with HTTP 403.",
		},
		Cadence: "daily",
		Handoffs: []Handoff{
			{ToWorkflowID: "MEMBER-02", Description: "Published article appears in feed"},
		},
	}
	if errs := ValidateSpec(valid); len(errs) != 0 {
		t.Fatalf("expected valid spec, got errors: %v", errs)
	}

	internal := Spec{Internal: true, InternalReason: "health check"}
	if errs := ValidateSpec(internal); len(errs) != 0 {
		t.Fatalf("expected valid internal spec, got errors: %v", errs)
	}

	part := PartSpec("CHECKOUT-01", "shipping", "address")
	if part.PartOf != "CHECKOUT-01" || part.Step != "shipping address" || part.ID != "" {
		t.Fatalf("PartSpec = %+v", part)
	}
	if errs := ValidateSpec(part); len(errs) != 0 {
		t.Fatalf("expected valid part spec without roles/story, got errors: %v", errs)
	}

	badPart := PartSpec("bad-id", "shipping")
	partErrs := ValidateSpec(badPart)
	if len(partErrs) != 1 || partErrs[0].Code != CodeInvalidID || partErrs[0].Field != "part_of" {
		t.Fatalf("ValidateSpec(badPart) = %+v, want single invalid_id on part_of", partErrs)
	}

	broken := Spec{
		ID:      "bad",
		Roles:   []string{"Admin", "bad!role"},
		Story:   "just manage stuff",
		Cadence: "hourly",
		AcceptanceCriteria: []string{
			"Admins should be able to save articles without errors.",
		},
		Handoffs: []Handoff{
			{ToWorkflowID: "nope"},
		},
	}
	errs := ValidateSpec(broken)
	codes := make([]string, 0, len(errs))
	for _, e := range errs {
		codes = append(codes, e.Code)
	}
	for _, want := range []string{CodeInvalidID, CodeInvalidRole, CodeInvalidStory, CodeInvalidCadence, CodeInvalidEARS} {
		if !slices.Contains(codes, want) {
			t.Errorf("expected error code %q in %v", want, codes)
		}
	}

	// Clone independence
	valid.Endpoints = []Endpoint{{Method: "POST", Path: "/articles/confirm", Step: "confirm"}}
	cloned := valid.Clone()
	cloned.Roles[0] = "mutated"
	cloned.AcceptanceCriteria[0] = "mutated"
	cloned.Endpoints[0].Step = "tampered"
	if valid.Roles[0] != "admin" {
		t.Fatal("Clone shared Roles backing array")
	}
	if valid.AcceptanceCriteria[0] == "mutated" {
		t.Fatal("Clone shared AcceptanceCriteria backing array")
	}
	if valid.Endpoints[0].Step != "confirm" {
		t.Fatal("Clone shared Endpoints backing array")
	}
	if CloneSpec(nil) != nil {
		t.Fatal("CloneSpec(nil) != nil")
	}
}

func TestParseDocComment(t *testing.T) {
	comment := `
// HandleArticles manages publishing.
//
// cicadel:workflow ADMIN-01 role=admin,manager cadence=daily title="Manage Articles" description="Publish and update articles." route="POST /articles"
// As an admin, I want to create and publish articles
// so that readers stay informed.
// cicadel:ears WHEN an admin submits a valid article, THE system SHALL publish the article and display a confirmation notice.
// cicadel:accept "IF a non-admin requests /articles, THEN THE system SHALL deny access with HTTP 403."
// cicadel:deny member="403 Forbidden" anonymous="302 /accounts/login"
// cicadel:handoff MEMBER-02 "Published article appears in member feed"
`
	spec, ok := ParseDocComment(comment)
	if !ok {
		t.Fatal("expected ParseDocComment to find workflow directive")
	}
	if spec.ID != "ADMIN-01" {
		t.Errorf("ID = %q, want ADMIN-01", spec.ID)
	}
	if !slices.Equal(spec.Roles, []string{"admin", "manager"}) {
		t.Errorf("Roles = %v, want [admin manager]", spec.Roles)
	}
	if spec.Cadence != "daily" || spec.Title != "Manage Articles" || spec.Description != "Publish and update articles." {
		t.Errorf("Cadence=%q Title=%q Description=%q", spec.Cadence, spec.Title, spec.Description)
	}
	if spec.Method != "POST" || spec.Path != "/articles" {
		t.Errorf("Method=%q Path=%q", spec.Method, spec.Path)
	}
	wantStory := "As an admin, I want to create and publish articles so that readers stay informed."
	if spec.Story != wantStory {
		t.Errorf("Story = %q, want %q", spec.Story, wantStory)
	}
	wantEARS := []string{
		"WHEN an admin submits a valid article, THE system SHALL publish the article and display a confirmation notice.",
		"IF a non-admin requests /articles, THEN THE system SHALL deny access with HTTP 403.",
	}
	if !slices.Equal(spec.AcceptanceCriteria, wantEARS) {
		t.Errorf("AcceptanceCriteria = %#v, want %#v", spec.AcceptanceCriteria, wantEARS)
	}
	wantDeny := []string{"member: 403 Forbidden", "anonymous: 302 /accounts/login"}
	if !slices.Equal(spec.NegativeBoundaries, wantDeny) {
		t.Errorf("NegativeBoundaries = %v, want %v", spec.NegativeBoundaries, wantDeny)
	}
	if len(spec.Handoffs) != 1 || spec.Handoffs[0].ToWorkflowID != "MEMBER-02" || spec.Handoffs[0].Description != "Published article appears in member feed" {
		t.Errorf("Handoffs = %+v", spec.Handoffs)
	}

	intSpec, ok := ParseDocComment(`// cicadel:workflow-internal reason="health check"`)
	if !ok || !intSpec.Internal || intSpec.InternalReason != "health check" {
		t.Fatalf("unexpected internal spec: ok=%v spec=%+v", ok, intSpec)
	}

	partSpec, ok := ParseDocComment(`// cicadel:workflow-part CHECKOUT-01 step="save shipping" route="POST /checkout/shipping" module=checkout`)
	if !ok || partSpec.PartOf != "CHECKOUT-01" || partSpec.ID != "" || partSpec.Step != "save shipping" || partSpec.Method != "POST" || partSpec.Path != "/checkout/shipping" || partSpec.Module != "checkout" {
		t.Fatalf("unexpected part spec: ok=%v spec=%+v", ok, partSpec)
	}

	partKeyed, ok := ParseDocComment(`// cicadel:workflow-part workflow=CHECKOUT-01 "confirm order"`)
	if !ok || partKeyed.PartOf != "CHECKOUT-01" || partKeyed.Step != "confirm order" {
		t.Fatalf("unexpected keyed part spec: ok=%v spec=%+v", ok, partKeyed)
	}
}

func TestParseSpecCompositeLiteralEARSAndDescription(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "apps/help/views.go", `package help

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

func handleGuides(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.WithWorkflow(
			urls.Path("GET", "/admin/help", "help:index", handleGuides),
			workflows.Spec{
				ID:          "ADMIN-01",
				Roles:       []string{"admin"},
				Title:       "Manage Help Guides",
				Description: "Organize help categories and guides.",
				Story:       "As an admin, I want to manage help guides so that users have accurate documentation.",
				AcceptanceCriteria: []string{
					"WHEN an admin saves a guide, THE system SHALL persist the guide and show a confirmation notice.",
					"THE system SHALL set Cache-Control: no-store on authenticated HTML responses.",
				},
			},
		),
	}
}
`)

	cat, err := ScanDir(root)
	if err != nil {
		t.Fatalf("ScanDir: %v", err)
	}
	if len(cat.Workflows) != 1 {
		t.Fatalf("Workflows = %+v, want 1", cat.Workflows)
	}
	w := cat.Workflows[0]
	if w.Description != "Organize help categories and guides." {
		t.Errorf("Description = %q", w.Description)
	}
	if len(w.AcceptanceCriteria) != 2 || !ValidEARSStatement(w.AcceptanceCriteria[0]) || !ValidEARSStatement(w.AcceptanceCriteria[1]) {
		t.Errorf("AcceptanceCriteria = %#v", w.AcceptanceCriteria)
	}
}

func TestDeriveTitle(t *testing.T) {
	if got := DeriveTitle("HandleArticleCreate", "", ""); got != "Article Create" {
		t.Errorf("DeriveTitle = %q, want Article Create", got)
	}
	if got := DeriveTitle("", "articles:list", ""); got != "Articles List" {
		t.Errorf("DeriveTitle = %q, want Articles List", got)
	}
	if got := DeriveTitle("", "", "/billing/invoices"); got != "Billing Invoices" {
		t.Errorf("DeriveTitle = %q, want Billing Invoices", got)
	}
}
