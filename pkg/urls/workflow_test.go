package urls

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

func TestWorkflowMetadataPreservation(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}

	spec := workflows.Spec{
		ID:      "ADMIN-01",
		Roles:   []string{"admin"},
		Title:   "Manage Articles",
		Story:   "As an admin, I want to manage articles so that content stays accurate.",
		Cadence: "daily",
	}

	pubSpec := workflows.Spec{
		ID:    "PUBLIC-01",
		Roles: []string{"public"},
		Title: "Public Index",
		Story: "As a public visitor, I want to view the index so that I can discover content.",
	}

	routes := []Route{
		InternalRoute(Path("GET", "/health", "health", ok), "liveness probe"),
		LoginNotRequired(WithWorkflow(Path("GET", "/public", "public", ok), pubSpec)),
	}
	routes = append(routes, Include("/admin", "admin",
		WithWorkflow(Path("GET", "/articles", "articles", ok), spec),
		WithWorkflowPart(Path("POST", "/articles/confirm", "articles-confirm", ok), "ADMIN-01", "confirm"),
	)...)
	routes = append(routes, Include("/admin", "admin",
		LoginNotRequiredRoutes(
			WithWorkflow(Path("GET", "/status", "status", ok), pubSpec),
		)...,
	)...)

	// Mutating caller spec after WithWorkflow must not affect route metadata.
	spec.Roles[0] = "mutated"

	router, err := New(routes...)
	if err != nil {
		t.Fatal(err)
	}

	got := router.Routes()
	byName := make(map[string]RouteInfo, len(got))
	for _, info := range got {
		byName[info.Name] = info
	}

	if h := byName["health"]; h.Workflow == nil || !h.Workflow.Internal || h.Workflow.InternalReason != "liveness probe" {
		t.Fatalf("health workflow = %+v", h.Workflow)
	}
	if a := byName["admin:articles"]; a.Workflow == nil || a.Workflow.ID != "ADMIN-01" || !slices.Equal(a.Workflow.Roles, []string{"admin"}) {
		t.Fatalf("admin:articles workflow = %+v", a.Workflow)
	}
	if part := byName["admin:articles-confirm"]; part.Workflow == nil || part.Workflow.PartOf != "ADMIN-01" || part.Workflow.Step != "confirm" || part.Workflow.ID != "" {
		t.Fatalf("admin:articles-confirm workflow = %+v", part.Workflow)
	}
	if p := byName["public"]; !p.LoginNotRequired || p.Workflow == nil || p.Workflow.ID != "PUBLIC-01" {
		t.Fatalf("public route = %+v", p)
	}
	if s := byName["admin:status"]; !s.LoginNotRequired || s.Workflow == nil || s.Workflow.ID != "PUBLIC-01" {
		t.Fatalf("admin:status route = %+v", s)
	}

	// Router.Match must preserve Workflow and defensively clone it (including PartOf/Step).
	matchedPart, okPart := router.Match(httptest.NewRequest("POST", "/admin/articles/confirm", nil))
	if !okPart || matchedPart.Workflow == nil || matchedPart.Workflow.PartOf != "ADMIN-01" || matchedPart.Workflow.Step != "confirm" {
		t.Fatalf("Match(/admin/articles/confirm) = %+v, %v", matchedPart, okPart)
	}
	matchedPart.Workflow.PartOf = "TAMPERED"
	matchedPart2, _ := router.Match(httptest.NewRequest("POST", "/admin/articles/confirm", nil))
	if matchedPart2.Workflow.PartOf != "ADMIN-01" {
		t.Fatalf("Match leaked mutable Workflow part pointer: %+v", matchedPart2.Workflow)
	}
	matched, okMatch := router.Match(httptest.NewRequest("GET", "/admin/articles", nil))
	if !okMatch || matched.Workflow == nil || matched.Workflow.ID != "ADMIN-01" {
		t.Fatalf("Match(/admin/articles) = %+v, %v", matched, okMatch)
	}
	matched.Workflow.ID = "TAMPERED"
	matched2, _ := router.Match(httptest.NewRequest("GET", "/admin/articles", nil))
	if matched2.Workflow.ID != "ADMIN-01" {
		t.Fatalf("Match leaked mutable Workflow pointer: %+v", matched2.Workflow)
	}

	// JSON marshaling includes workflow when present and omits when nil.
	raw, err := json.Marshal(matched2)
	if err != nil {
		t.Fatal(err)
	}
	var decoded RouteInfo
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Workflow == nil || decoded.Workflow.ID != "ADMIN-01" {
		t.Fatalf("JSON roundtrip failed: %+v", decoded)
	}
}
