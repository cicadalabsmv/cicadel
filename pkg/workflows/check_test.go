package workflows

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckStrictVsNonStrictAndAllCodes(t *testing.T) {
	// Project with only warning-level issues (passes standard, fails strict).
	warnRoot := t.TempDir()
	writeProjectFile(t, warnRoot, "apps/tasks/views.go", `package tasks

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

type Task struct{ ID int64 }

// cicadel:workflow ADMIN-01 role=admin cadence=daily
// As an admin, I want to manage tasks so that team work is tracked.
func handleTasks(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("<h1>Tasks</h1>"))
}

// cicadel:workflow PUBLIC-01 role=public
// As a public visitor, I want to see status so that uptime is transparent.
func handleStatus(w http.ResponseWriter, r *http.Request) {}

func handleUnannotated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	_, _ = views.NewResource(views.ResourceConfig[Task]{
		Prefix:    "/tasks/res",
		Namespace: "tasks_res",
		Workflow: &workflows.Spec{
			ID:    "ADMIN-02",
			Roles: []string{"admin"},
			Story: "As an admin, I want to edit tasks so that assignments stay current.",
		},
	})
	return []urls.Route{
		urls.Path("GET", "/tasks", "tasks:list", handleTasks),
		urls.Path("GET", "/status", "tasks:status", handleStatus),
		urls.Path("GET", "/extra", "tasks:extra", handleUnannotated),
	}
}
`)

	nonStrict, err := Check(CheckOptions{Dir: warnRoot, Strict: false, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check non-strict: %v", err)
	}
	if !nonStrict.OK {
		t.Fatalf("expected non-strict check to pass (warnings only), got findings: %+v", nonStrict.Findings)
	}
	if nonStrict.Summary.Errors != 0 || nonStrict.Summary.Warnings == 0 {
		t.Fatalf("unexpected non-strict summary: %+v", nonStrict.Summary)
	}

	warnCodes := map[string]string{}
	for _, f := range nonStrict.Findings {
		warnCodes[f.Code] = f.Severity
	}
	for _, code := range []string{
		CodeMissingSpec,
		CodeUncoveredE2E,
		CodeDocsMissing,
		CodeMissingScope,
		CodeMissingAuth,
		CodeMissingCSRF,
		CodeMissingNoStore,
		CodePublicRoleMismatch,
	} {
		if warnCodes[code] != SeverityWarning {
			t.Errorf("non-strict code %q severity = %q, want warning (all: %+v)", code, warnCodes[code], warnCodes)
		}
	}

	strictRep, err := Check(CheckOptions{Dir: warnRoot, Strict: true, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check strict: %v", err)
	}
	if strictRep.OK {
		t.Fatal("expected strict check to fail when warnings exist")
	}
	if strictRep.Summary.Warnings != 0 || strictRep.Summary.Errors == 0 {
		t.Fatalf("expected all warnings escalated to errors in strict mode: %+v", strictRep.Summary)
	}
	for _, f := range strictRep.Findings {
		if f.Severity != SeverityError {
			t.Errorf("strict finding %s has severity %q, want error", f.Code, f.Severity)
		}
	}

	// Verify text formatter.
	var buf bytes.Buffer
	if err := FormatCheckText(&buf, strictRep); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "workflows check: FAILED (strict)") || !strings.Contains(out, CodeMissingScope) {
		t.Fatalf("unexpected FormatCheckText output:\n%s", out)
	}
}

func TestCheckAlwaysErrorCodesAndStaleDocs(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "apps/broken/views.go", `package broken

import "net/http"

// cicadel:workflow bad-id role=Admin cadence=hourly
// Not a valid user story
func HandleOne(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow ADMIN-01 role=admin
// As an admin, I want to create records so that data is captured.
func HandleDupA(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow ADMIN-01 role=admin
// As an admin, I want to update records so that data stays accurate.
func HandleDupB(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}
`)
	writeProjectFile(t, root, "apps/broken/e2e_test.go", `package broken

import "testing"

// cicadel:e2e ADMIN-01, UNKNOWN-99
func TestBrokenE2E(t *testing.T) {}
`)

	// Generate docs, then tamper with them so workflow:docs_stale fires as error even in non-strict mode.
	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agentdocs", "workflows", "README.md"), []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Check(CheckOptions{Dir: root, Strict: false, CheckDocs: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("expected check to fail on always-error codes")
	}

	errCodes := map[string]string{}
	for _, f := range rep.Findings {
		errCodes[f.Code] = f.Severity
	}
	for _, code := range []string{
		CodeInvalidID,
		CodeDuplicateID,
		CodeInvalidStory,
		CodeInvalidRole,
		CodeInvalidCadence,
		CodeUnknownE2EID,
		CodeDocsStale,
	} {
		if errCodes[code] != SeverityError {
			t.Errorf("code %q severity = %q, want error (all findings: %+v)", code, errCodes[code], rep.Findings)
		}
	}
}

func TestCheckCleanPassingProject(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "apps/notes/views.go", `package notes

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow MEMBER-01 role=member cadence=daily title="View Notes"
// As a member, I want to view my notes so that I can recall key ideas.
func handleNotes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/notes", "notes:list", handleNotes),
	}
}
`)
	writeProjectFile(t, root, "apps/notes/e2e_test.go", `package notes

import "testing"

// cicadel:e2e MEMBER-01
func TestNotesE2E(t *testing.T) {}
`)

	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatal(err)
	}

	rep, err := Check(CheckOptions{Dir: root, Strict: true, CheckDocs: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || len(rep.Findings) != 0 {
		t.Fatalf("expected clean strict check, got ok=%v findings=%+v", rep.OK, rep.Findings)
	}
}
