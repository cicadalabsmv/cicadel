package workflows

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildBackfillReportAllPhasesAndFilters(t *testing.T) {
	root := t.TempDir()

	// Phase 1: connect_views across 2 modules (billing & orders), with 1 existing workflow in orders.
	writeProjectFile(t, root, "apps/orders/views.go", `package orders

import "net/http"

// cicadel:workflow ORDERS-01 role=admin cadence=daily title="Review Orders"
// As an admin, I want to review orders so that fulfillment stays accurate.
func HandleOrderList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func HandleOrderDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func HandleOrderExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}
`)
	writeProjectFile(t, root, "apps/orders/urls.go", `package orders

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func Routes() []urls.Route {
	return urls.Include("/orders", "orders",
		urls.Path("GET", "/", "list", HandleOrderList),
		urls.Path("GET", "/{id}", "detail", HandleOrderDetail),
		urls.Path("GET", "/export", "export", HandleOrderExport),
	)
}
`)
	writeProjectFile(t, root, "apps/billing/views.go", `package billing

import "net/http"

func HandleInvoices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func HandleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}
`)
	writeProjectFile(t, root, "apps/billing/urls.go", `package billing

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func Routes() []urls.Route {
	return urls.Include("/billing", "billing",
		urls.Path("GET", "/invoices", "invoices", HandleInvoices),
		urls.LoginNotRequired(urls.Path("GET", "/health", "health", HandleHealth)),
	)
}
`)

	// Negative limit must error.
	if _, err := BuildBackfillReport(BackfillOptions{Dir: root, Limit: -1}); err == nil {
		t.Fatal("expected error for negative limit")
	}

	rep1, err := BuildBackfillReport(BackfillOptions{Dir: root})
	if err != nil {
		t.Fatalf("BuildBackfillReport phase 1: %v", err)
	}
	// Read-only: must not create agentdocs.
	if _, err := os.Stat(filepath.Join(root, "agentdocs")); !os.IsNotExist(err) {
		t.Fatal("BuildBackfillReport must be read-only and never write agentdocs")
	}
	if rep1.NextStep.Phase != "connect_views" || rep1.NextStep.Module != "billing" {
		t.Fatalf("phase 1 next step = %+v, want connect_views/billing", rep1.NextStep)
	}
	if rep1.Progress.TotalViews != 5 || rep1.Progress.ConnectedViews != 1 || rep1.Progress.UnconnectedViews != 4 || rep1.Progress.DocsStatus != "missing" || rep1.Progress.ReadyForStrict {
		t.Fatalf("unexpected phase 1 progress: %+v", rep1.Progress)
	}
	if len(rep1.Modules) != 2 || rep1.Modules[0].Module != "billing" || rep1.Modules[1].Module != "orders" {
		t.Fatalf("unexpected module groups: %+v", rep1.Modules)
	}
	if len(rep1.Modules[1].ExistingWorkflows) != 1 || rep1.Modules[1].ExistingWorkflows[0].ID != "ORDERS-01" {
		t.Fatalf("expected existing workflow ORDERS-01 on orders group: %+v", rep1.Modules[1])
	}
	if rep1.Modules[1].Views[0].RouteFile != "apps/orders/urls.go" || rep1.Modules[1].Views[0].HandlerFile != "apps/orders/views.go" {
		t.Fatalf("expected both route and handler coords: %+v", rep1.Modules[1].Views[0])
	}

	// Test --module filter and --limit while preserving total progress counts.
	modRep, err := BuildBackfillReport(BackfillOptions{Dir: root, Module: "orders", Limit: 1})
	if err != nil {
		t.Fatalf("BuildBackfillReport --module --limit: %v", err)
	}
	if modRep.Progress.UnconnectedViews != 4 {
		t.Fatalf("expected total UnconnectedViews=4 preserved under filter, got %d", modRep.Progress.UnconnectedViews)
	}
	if len(modRep.Modules) != 1 || modRep.Modules[0].Module != "orders" || modRep.Modules[0].UnconnectedCount != 2 || len(modRep.Modules[0].Views) != 1 {
		t.Fatalf("unexpected filtered/limited module group: %+v", modRep.Modules)
	}

	var textBuf bytes.Buffer
	if err := FormatBackfillText(&textBuf, rep1); err != nil {
		t.Fatal(err)
	}
	textOut := textBuf.String()
	for _, want := range []string{
		"workflows backfill: phase=connect_views",
		"connected=1/5 unconnected=4",
		"existing workflows: ORDERS-01 (Review Orders)",
		"route: apps/orders/urls.go:",
		"view: apps/orders/views.go:",
		"cicadel:workflow-part",
	} {
		if !strings.Contains(textOut, want) {
			t.Errorf("FormatBackfillText missing %q:\n%s", want, textOut)
		}
	}

	// Phase 2: connect all remaining views (using workflow, workflow-part, and internal) -> phase=generate_docs.
	writeProjectFile(t, root, "apps/orders/views.go", `package orders

import "net/http"

// cicadel:workflow ORDERS-01 role=admin cadence=daily title="Review Orders"
// As an admin, I want to review orders so that fulfillment stays accurate.
func HandleOrderList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow-part ORDERS-01 step="detail"
func HandleOrderDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow-part ORDERS-01 step="export"
func HandleOrderExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}
`)
	writeProjectFile(t, root, "apps/billing/views.go", `package billing

import "net/http"

// cicadel:workflow BILLING-01 role=admin cadence=monthly title="View Invoices"
// As an admin, I want to view invoices so that accounting stays reconciled.
func HandleInvoices(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Invoices</h1>")) // intentionally omit no-store to test fix_anomalies later
}

// cicadel:workflow-internal reason="health probe"
func HandleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}
`)

	rep2, err := BuildBackfillReport(BackfillOptions{Dir: root})
	if err != nil {
		t.Fatalf("BuildBackfillReport phase 2: %v", err)
	}
	if rep2.NextStep.Phase != "generate_docs" || rep2.Progress.UnconnectedViews != 0 || rep2.Progress.WorkflowParts != 2 || rep2.Progress.InternalRoutes != 1 || rep2.Progress.DocsStatus != "missing" {
		t.Fatalf("unexpected phase 2 report: progress=%+v next=%+v", rep2.Progress, rep2.NextStep)
	}

	// Phase 3: generate docs -> phase=add_e2e_tests.
	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	rep3, err := BuildBackfillReport(BackfillOptions{Dir: root})
	if err != nil {
		t.Fatalf("BuildBackfillReport phase 3: %v", err)
	}
	if rep3.NextStep.Phase != "add_e2e_tests" || rep3.Progress.DocsStatus != "up_to_date" || len(rep3.Uncovered) != 2 {
		t.Fatalf("unexpected phase 3 report: progress=%+v next=%+v uncovered=%+v", rep3.Progress, rep3.NextStep, rep3.Uncovered)
	}
	textBuf.Reset()
	if err := FormatBackfillText(&textBuf, rep3); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(textBuf.String(), "ORDERS-01") || !strings.Contains(textBuf.String(), "part: GET /orders/{id} [detail]") {
		t.Fatalf("expected uncovered workflow and connected parts in text output:\n%s", textBuf.String())
	}

	// Phase 4: add E2E tests and regenerate docs, leaving missing_no_store anomaly -> phase=fix_anomalies.
	writeProjectFile(t, root, "apps/orders/e2e_test.go", `package orders

import "testing"

// cicadel:e2e ORDERS-01, BILLING-01
func TestWorkflowsE2E(t *testing.T) {}
`)
	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate after E2E: %v", err)
	}
	rep4, err := BuildBackfillReport(BackfillOptions{Dir: root})
	if err != nil {
		t.Fatalf("BuildBackfillReport phase 4: %v", err)
	}
	if rep4.NextStep.Phase != "fix_anomalies" || rep4.Progress.ReadyForStrict || rep4.Progress.WorkflowsCoveredFull != 2 {
		t.Fatalf("unexpected phase 4 report: progress=%+v next=%+v", rep4.Progress, rep4.NextStep)
	}

	// Phase 5: fix missing_no_store and regenerate docs -> phase=complete, ReadyForStrict=true.
	writeProjectFile(t, root, "apps/billing/views.go", `package billing

import "net/http"

// cicadel:workflow BILLING-01 role=admin cadence=monthly title="View Invoices"
// As an admin, I want to view invoices so that accounting stays reconciled.
func HandleInvoices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("<h1>Invoices</h1>"))
}

// cicadel:workflow-internal reason="health probe"
func HandleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}
`)
	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate final: %v", err)
	}
	rep5, err := BuildBackfillReport(BackfillOptions{Dir: root})
	if err != nil {
		t.Fatalf("BuildBackfillReport phase 5: %v", err)
	}
	if rep5.NextStep.Phase != "complete" || !rep5.Progress.ReadyForStrict || rep5.Progress.Errors != 0 || rep5.Progress.Warnings != 0 {
		t.Fatalf("unexpected phase 5 report: progress=%+v next=%+v", rep5.Progress, rep5.NextStep)
	}
}
