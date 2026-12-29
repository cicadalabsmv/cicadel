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
	if rep.Backfill != nil {
		t.Fatalf("expected nil Backfill on clean passing project, got %+v", rep.Backfill)
	}
}

func TestCheckUnknownPartTargetMissingSpecGuidanceAndBackfillFooter(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "apps/checkout/views.go", `package checkout

import "net/http"

// cicadel:workflow CHECKOUT-01 role=customer
// As a customer, I want to complete checkout so that my order ships.
func HandleStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow-part MISSING-99 step="orphan"
func HandleOrphanPart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow-part bad-part-id step="invalid"
func HandleBadPartID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func HandleExtra(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}
`)
	writeProjectFile(t, root, "apps/checkout/urls.go", `package checkout

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/checkout", "checkout:start", HandleStart),
		urls.Path("POST", "/checkout/orphan", "checkout:orphan", HandleOrphanPart),
		urls.Path("POST", "/checkout/bad", "checkout:bad", HandleBadPartID),
		urls.Path("GET", "/checkout/extra", "checkout:extra", HandleExtra),
	}
}
`)

	rep, err := Check(CheckOptions{Dir: root, Strict: false, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.OK {
		t.Fatal("expected check to fail in non-strict mode when unknown_part_target / invalid_id errors exist")
	}

	var foundUnknownPart, foundBadPartID, foundMissingSpec bool
	for _, f := range rep.Findings {
		switch f.Code {
		case CodeUnknownPartTarget:
			if f.Severity != SeverityError || f.WorkflowID != "MISSING-99" {
				t.Errorf("unexpected unknown_part_target finding: %+v", f)
			}
			foundUnknownPart = true
		case CodeInvalidID:
			if f.Severity != SeverityError || f.WorkflowID != "bad-part-id" {
				t.Errorf("unexpected invalid_id finding: %+v", f)
			}
			foundBadPartID = true
		case CodeMissingSpec:
			foundMissingSpec = true
			if !strings.Contains(f.Message, "HandleExtra") || !strings.Contains(f.Message, "apps/checkout/views.go:") {
				t.Errorf("missing_spec message should include view symbol and handler file:line, got: %q", f.Message)
			}
			for _, wantHint := range []string{"cicadel:workflow", "cicadel:workflow-part", "urls.WithWorkflowPart", "cicadel:workflow-internal", "urls.InternalRoute"} {
				if !strings.Contains(f.FixHint, wantHint) {
					t.Errorf("missing_spec FixHint missing %q: %q", wantHint, f.FixHint)
				}
			}
		}
	}
	if !foundUnknownPart || !foundBadPartID || !foundMissingSpec {
		t.Fatalf("missing expected findings: unknownPart=%v badPartID=%v missingSpec=%v all=%+v", foundUnknownPart, foundBadPartID, foundMissingSpec, rep.Findings)
	}

	if rep.Backfill == nil || rep.Backfill.UnconnectedViews != 1 || rep.Backfill.Command != "cicadel workflows backfill" {
		t.Fatalf("unexpected CheckReport.Backfill: %+v", rep.Backfill)
	}

	var buf bytes.Buffer
	if err := FormatCheckText(&buf, rep); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "backfill:") || !strings.Contains(out, "cicadel workflows backfill") {
		t.Fatalf("expected backfill guidance footer in FormatCheckText:\n%s", out)
	}
}

func TestCheckInvalidEARSAndStrictDocSchema(t *testing.T) {
	// 1. Invalid // cicadel:ears directive must fail with workflow:invalid_ears even in non-strict mode.
	earsRoot := t.TempDir()
	writeProjectFile(t, earsRoot, "apps/help/views.go", `package help

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow ADMIN-01 role=admin cadence=daily title="Manage Help Guides"
// As an admin, I want to manage help guides so that users find answers quickly.
// cicadel:ears Admins can edit help guides and see a success message.
func HandleGuides(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/admin/help", "help:index", HandleGuides),
	}
}
`)

	earsRep, err := Check(CheckOptions{Dir: earsRoot, Strict: false, CheckDocs: false})
	if err != nil {
		t.Fatalf("Check invalid EARS: %v", err)
	}
	if earsRep.OK {
		t.Fatal("expected check to fail on invalid EARS acceptance criterion")
	}
	foundInvalidEARS := false
	for _, f := range earsRep.Findings {
		if f.Code == CodeInvalidEARS {
			foundInvalidEARS = true
			if f.Severity != SeverityError || f.WorkflowID != "ADMIN-01" {
				t.Errorf("unexpected invalid_ears finding: %+v", f)
			}
		}
	}
	if !foundInvalidEARS {
		t.Fatalf("expected %s finding, got %+v", CodeInvalidEARS, earsRep.Findings)
	}

	// 2. Strict doc schema validator catches LLM-bloat prose, tables, missing frontmatter,
	//    extra headings, and non-EARS acceptance criteria in agentdocs/workflows/*.md.
	docRoot := t.TempDir()
	writeProjectFile(t, docRoot, "apps/help/views.go", `package help

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow ADMIN-01 role=admin cadence=daily title="Manage Help Guides"
// As an admin, I want to manage help guides so that users find answers quickly.
// cicadel:ears WHEN an admin saves a guide, THE system SHALL persist the guide and show a notice.
func HandleGuides(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/admin/help", "help:index", HandleGuides),
	}
}
`)
	writeProjectFile(t, docRoot, "apps/help/help_e2e_test.go", `package help

import "testing"

// cicadel:e2e ADMIN-01
func TestHelpE2E(t *testing.T) {}
`)
	if _, err := Generate(GenerateOptions{Dir: docRoot}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Hand-edit admin.md with LLM prose, summary table, extra heading, and non-EARS criterion.
	bloatedAdmin := `---
schema: cicadel.workflows.v1
role: admin
description: Admin workflows for this application.
---

This document explains all admin workflows in the application.

| ID | Title |
| --- | --- |
| ADMIN-01 | Manage Help Guides |

## ADMIN-01: Manage Help Guides

**User Story:** As an admin, I want to manage help guides so that users find answers quickly.

### Overview
Some extra freeform paragraph that should not be here.

### Acceptance Criteria
1. Admins can save guides easily.
`
	if err := os.WriteFile(filepath.Join(docRoot, "agentdocs", "workflows", "admin.md"), []byte(bloatedAdmin), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also tamper README.md to have no frontmatter and freeform prose.
	if err := os.WriteFile(filepath.Join(docRoot, "agentdocs", "workflows", "README.md"), []byte("# Workflow Catalog\n\nWelcome to our workflows.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	docRep, err := Check(CheckOptions{Dir: docRoot, Strict: false, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check bloated docs: %v", err)
	}
	if docRep.OK {
		t.Fatal("expected check to fail on schema-violating docs")
	}

	var schemaMsgs []string
	staleFiles := map[string]bool{}
	for _, f := range docRep.Findings {
		switch f.Code {
		case CodeInvalidDocSchema:
			if f.Severity != SeverityError {
				t.Errorf("invalid_doc_schema severity = %q, want error", f.Severity)
			}
			if f.Command != "cicadel workflows generate" {
				t.Errorf("invalid_doc_schema command = %q, want cicadel workflows generate", f.Command)
			}
			schemaMsgs = append(schemaMsgs, f.File+":"+f.Message)
		case CodeDocsStale:
			staleFiles[f.File] = true
		}
	}
	allSchema := strings.Join(schemaMsgs, "\n")
	for _, want := range []string{
		"freeform prose or content before the first",
		"Markdown tables are not allowed",
		`unexpected section heading "### Overview"`,
		"must follow EARS syntax",
		`must start on line 1 with YAML frontmatter delimiter "---"`,
	} {
		if !strings.Contains(allSchema, want) {
			t.Errorf("expected schema finding containing %q, got:\n%s", want, allSchema)
		}
	}
	if !staleFiles["agentdocs/workflows/admin.md"] || !staleFiles["agentdocs/workflows/README.md"] {
		t.Errorf("expected stale findings alongside schema findings, got: %v", staleFiles)
	}

	// Regenerating fixes both invalid_doc_schema and docs_stale.
	if _, err := Generate(GenerateOptions{Dir: docRoot}); err != nil {
		t.Fatalf("regenerate: %v", err)
	}
	cleanRep, err := Check(CheckOptions{Dir: docRoot, Strict: true, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check clean after regenerate: %v", err)
	}
	if !cleanRep.OK || len(cleanRep.Findings) != 0 {
		t.Fatalf("expected clean strict check after regenerate, got ok=%v findings=%+v", cleanRep.OK, cleanRep.Findings)
	}
}

func TestValidateWorkflowMarkdownEdgeCases(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		content  string
		wantSub  string
		wantZero bool
	}{
		{
			name:    "missing frontmatter",
			file:    "admin.md",
			content: "## ADMIN-01: Test\n",
			wantSub: `must start on line 1 with YAML frontmatter delimiter "---"`,
		},
		{
			name:    "unterminated frontmatter",
			file:    "admin.md",
			content: "---\nschema: cicadel.workflows.v1\n",
			wantSub: "unterminated YAML frontmatter",
		},
		{
			name:    "wrong schema version",
			file:    "admin.md",
			content: "---\nschema: legacy.v0\nrole: admin\ndescription: Admin.\n---\n\n## ADMIN-01: Test\n\n**User Story:** As an admin, I want to test so that checks pass.\n",
			wantSub: `frontmatter schema must be "cicadel.workflows.v1"`,
		},
		{
			name:    "role mismatch with filename",
			file:    "admin.md",
			content: "---\nschema: cicadel.workflows.v1\nrole: member\ndescription: Member.\n---\n\n## MEMBER-01: Test\n\n**User Story:** As a member, I want to test so that checks pass.\n",
			wantSub: `does not match filename "admin.md"`,
		},
		{
			name:    "missing user story after heading",
			file:    "admin.md",
			content: "---\nschema: cicadel.workflows.v1\nrole: admin\ndescription: Admin.\n---\n\n## ADMIN-01: Test\n\n### Traceability\n- `e2e`: `None`\n",
			wantSub: `must be immediately followed by "**User Story:**`,
		},
		{
			name:    "invalid traceability bullet",
			file:    "admin.md",
			content: "---\nschema: cicadel.workflows.v1\nrole: admin\ndescription: Admin.\n---\n\n## ADMIN-01: Test\n\n**User Story:** As an admin, I want to test so that checks pass.\n\n### Traceability\n- random note\n",
			wantSub: `lines under "### Traceability"`,
		},
		{
			name:    "readme with table",
			file:    "README.md",
			content: "---\nschema: cicadel.workflows.index.v1\ndescription: Index.\ncounts:\n  workflows: 0\nroles: []\n---\n\n## Roles\n| Role | Count |\n",
			wantSub: "Markdown tables are not allowed",
		},
		{
			name:     "valid minimal role doc",
			file:     "admin.md",
			content:  "---\nschema: cicadel.workflows.v1\nrole: admin\ndescription: Admin workflows.\n---\n\n## ADMIN-01: Manage Guides\n\n**User Story:** As an admin, I want to manage guides so that docs stay current.\n\n### Acceptance Criteria\n1. WHEN an admin saves a guide, THE system SHALL persist the guide.\n\n### Traceability\n- `route`: `CRUD /admin/guides` (`apps/guides/views.go:10`)\n- `e2e`: `Full` (`TestGuidesE2E`, `apps/guides/e2e_test.go:5`)\n",
			wantZero: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateWorkflowMarkdown(tc.file, []byte(tc.content))
			if tc.wantZero {
				if len(errs) != 0 {
					t.Fatalf("expected 0 errors, got %+v", errs)
				}
				return
			}
			if len(errs) == 0 {
				t.Fatalf("expected schema error containing %q, got none", tc.wantSub)
			}
			var msgs []string
			for _, e := range errs {
				msgs = append(msgs, e.Message)
			}
			joined := strings.Join(msgs, "\n")
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("expected error containing %q, got:\n%s", tc.wantSub, joined)
			}
		})
	}
}
