package management

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

func TestRoutesAndDescribeExposeWorkflowMetadata(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	app, err := cicadel.New(s, []cicadel.App{
		{
			Name: "articles",
			Routes: urls.Include("/articles", "articles",
				urls.WithWorkflow(urls.Path("GET", "/", "list", ok), workflows.Spec{
					ID:      "ADMIN-01",
					Roles:   []string{"admin"},
					Title:   "List Articles",
					Story:   "As an admin, I want to list articles so that I can manage publications.",
					Cadence: "daily",
				}),
				urls.InternalRoute(urls.Path("GET", "/health", "health", ok), "health check"),
			),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	m := Manager{App: app, Output: &out}

	// routes --json
	if err := m.Run(t.Context(), []string{"routes", "--json"}); err != nil {
		t.Fatal(err)
	}
	var routes []RouteReport
	if err := json.Unmarshal(out.Bytes(), &routes); err != nil {
		t.Fatalf("unmarshal routes: %v\n%s", err, out.String())
	}
	if len(routes) != 2 {
		t.Fatalf("got %d routes, want 2", len(routes))
	}
	if routes[0].Workflow == nil || routes[0].Workflow.ID != "ADMIN-01" {
		t.Fatalf("articles:list workflow = %+v", routes[0].Workflow)
	}
	if routes[1].Workflow == nil || !routes[1].Workflow.Internal || routes[1].Workflow.InternalReason != "health check" {
		t.Fatalf("articles:health workflow = %+v", routes[1].Workflow)
	}

	// routes text
	out.Reset()
	if err := m.Run(t.Context(), []string{"routes"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "workflow=ADMIN-01") || !strings.Contains(out.String(), "workflow=internal") {
		t.Fatalf("unexpected routes text:\n%s", out.String())
	}

	// describe --json
	out.Reset()
	if err := m.Run(t.Context(), []string{"describe", "--json", "--skip-db"}); err != nil {
		t.Fatal(err)
	}
	var manifest ProjectManifest
	if err := json.Unmarshal(out.Bytes(), &manifest); err != nil {
		t.Fatalf("unmarshal describe: %v\n%s", err, out.String())
	}
	if len(manifest.Routes) != 2 || manifest.Routes[0].Workflow == nil || manifest.Routes[0].Workflow.ID != "ADMIN-01" {
		t.Fatalf("describe routes missing workflow metadata: %+v", manifest.Routes)
	}
}
