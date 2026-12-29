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

func TestValidateSpec(t *testing.T) {
	valid := Spec{
		ID:      "ADMIN-01",
		Roles:   []string{"admin", "manager"},
		Title:   "Manage Articles",
		Story:   "As an admin, I want to create and publish articles so that readers stay informed.",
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
		Handoffs: []Handoff{
			{ToWorkflowID: "nope"},
		},
	}
	errs := ValidateSpec(broken)
	codes := make([]string, 0, len(errs))
	for _, e := range errs {
		codes = append(codes, e.Code)
	}
	for _, want := range []string{CodeInvalidID, CodeInvalidRole, CodeInvalidStory, CodeInvalidCadence} {
		if !slices.Contains(codes, want) {
			t.Errorf("expected error code %q in %v", want, codes)
		}
	}

	// Clone independence
	valid.Endpoints = []Endpoint{{Method: "POST", Path: "/articles/confirm", Step: "confirm"}}
	cloned := valid.Clone()
	cloned.Roles[0] = "mutated"
	cloned.Endpoints[0].Step = "tampered"
	if valid.Roles[0] != "admin" {
		t.Fatal("Clone shared Roles backing array")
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
// cicadel:workflow ADMIN-01 role=admin,manager cadence=daily title="Manage Articles" route="POST /articles"
// As an admin, I want to create and publish articles
// so that readers stay informed.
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
	if spec.Cadence != "daily" || spec.Title != "Manage Articles" {
		t.Errorf("Cadence=%q Title=%q", spec.Cadence, spec.Title)
	}
	if spec.Method != "POST" || spec.Path != "/articles" {
		t.Errorf("Method=%q Path=%q", spec.Method, spec.Path)
	}
	wantStory := "As an admin, I want to create and publish articles so that readers stay informed."
	if spec.Story != wantStory {
		t.Errorf("Story = %q, want %q", spec.Story, wantStory)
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
