package workflows

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// Finding severity constants.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Diagnostic codes emitted by ValidateSpec, ScanDir, and Check.
const (
	CodeInvalidID          = "workflow:invalid_id"
	CodeDuplicateID        = "workflow:duplicate_id"
	CodeInvalidStory       = "workflow:invalid_story"
	CodeInvalidRole        = "workflow:invalid_role"
	CodeInvalidCadence     = "workflow:invalid_cadence"
	CodeUnknownE2EID       = "workflow:unknown_e2e_id"
	CodeDocsStale          = "workflow:docs_stale"
	CodeMissingSpec        = "workflow:missing_spec"
	CodeUncoveredE2E       = "workflow:uncovered_e2e"
	CodeDocsMissing        = "workflow:docs_missing"
	CodeMissingScope       = "workflow:missing_scope"
	CodeMissingAuth        = "workflow:missing_auth"
	CodeMissingCSRF        = "workflow:missing_csrf"
	CodeMissingNoStore     = "workflow:missing_no_store"
	CodePublicRoleMismatch = "workflow:public_role_mismatch"
)

// CheckOptions configures the workflow quality gate.
type CheckOptions struct {
	Dir       string `json:"dir"`
	OutDir    string `json:"out_dir,omitempty"`
	Strict    bool   `json:"strict,omitempty"`
	CheckDocs bool   `json:"check_docs,omitempty"`
}

// Finding is one actionable diagnostic produced by Check.
type Finding struct {
	Code       string `json:"code"`
	Severity   string `json:"severity"` // "error" or "warning"
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	WorkflowID string `json:"workflow_id,omitempty"`
	Message    string `json:"message"`
	FixHint    string `json:"fix_hint,omitempty"`
	Command    string `json:"command,omitempty"`
}

// CheckSummary aggregates catalog and diagnostic counts for a CheckReport.
type CheckSummary struct {
	Workflows       int `json:"workflows"`
	Internal        int `json:"internal"`
	Roles           int `json:"roles"`
	CoverageFull    int `json:"coverage_full"`
	CoveragePartial int `json:"coverage_partial"`
	CoverageNone    int `json:"coverage_none"`
	Errors          int `json:"errors"`
	Warnings        int `json:"warnings"`
}

// CheckReport is the structured result of running the workflow quality gate.
type CheckReport struct {
	OK       bool         `json:"ok"`
	Strict   bool         `json:"strict"`
	Summary  CheckSummary `json:"summary"`
	Findings []Finding    `json:"findings"`
	Catalog  *Catalog     `json:"catalog,omitempty"`
}

// Check scans opts.Dir, validates all discovered workflow specs, checks for
// duplicate IDs, unknown E2E references, unannotated routes/resources, E2E
// coverage gaps, pre-E2E RBAC/parity anomalies, and optional Markdown catalog
// freshness.
func Check(opts CheckOptions) (CheckReport, error) {
	if opts.Dir == "" {
		opts.Dir = "."
	}
	outDir := opts.OutDir
	if outDir == "" {
		outDir = DefaultOutDir(opts.Dir)
	}

	cat, err := ScanDir(opts.Dir)
	if err != nil {
		return CheckReport{}, err
	}

	warnOrErr := SeverityWarning
	if opts.Strict {
		warnOrErr = SeverityError
	}

	findings := make([]Finding, 0)

	// 1. Spec validation & duplicate ID detection.
	seenIDs := make(map[string]string, len(cat.Workflows))
	knownIDs := make(map[string]bool, len(cat.Workflows)+len(cat.Internal))

	for _, w := range cat.Workflows {
		for _, verr := range ValidateSpec(w) {
			findings = append(findings, Finding{
				Code:       verr.Code,
				Severity:   SeverityError,
				File:       w.File,
				Line:       w.Line,
				WorkflowID: w.ID,
				Message:    verr.Message,
				FixHint:    fixHintForCode(verr.Code),
			})
		}
		if w.ID != "" {
			knownIDs[w.ID] = true
			if firstLoc, dup := seenIDs[w.ID]; dup {
				findings = append(findings, Finding{
					Code:       CodeDuplicateID,
					Severity:   SeverityError,
					File:       w.File,
					Line:       w.Line,
					WorkflowID: w.ID,
					Message:    fmt.Sprintf("duplicate workflow ID %q (first declared at %s)", w.ID, firstLoc),
					FixHint:    "Assign a unique workflow ID matching ^[A-Z][A-Z0-9_]*-[0-9]{2,}$ to each workflow.",
				})
			} else {
				seenIDs[w.ID] = formatSourceLoc(w.File, w.Line)
			}
		}
		if w.E2ECoverage != CoverageFull {
			findings = append(findings, Finding{
				Code:       CodeUncoveredE2E,
				Severity:   warnOrErr,
				File:       w.File,
				Line:       w.Line,
				WorkflowID: w.ID,
				Message:    fmt.Sprintf("workflow %q has %s E2E coverage", w.ID, firstNonEmpty(w.E2ECoverage, CoverageNone)),
				FixHint:    fmt.Sprintf("Add a browser E2E test calling e2e.Workflow(..., e2e.WorkflowMeta{ID: %q}) or annotate with // cicadel:e2e %s.", w.ID, w.ID),
			})
		}
	}

	for _, w := range cat.Internal {
		for _, verr := range ValidateSpec(w) {
			findings = append(findings, Finding{
				Code:       verr.Code,
				Severity:   SeverityError,
				File:       w.File,
				Line:       w.Line,
				WorkflowID: w.ID,
				Message:    verr.Message,
				FixHint:    fixHintForCode(verr.Code),
			})
		}
		if w.ID != "" {
			knownIDs[w.ID] = true
			if firstLoc, dup := seenIDs[w.ID]; dup {
				findings = append(findings, Finding{
					Code:       CodeDuplicateID,
					Severity:   SeverityError,
					File:       w.File,
					Line:       w.Line,
					WorkflowID: w.ID,
					Message:    fmt.Sprintf("duplicate workflow ID %q (first declared at %s)", w.ID, firstLoc),
					FixHint:    "Assign a unique workflow ID to each workflow.",
				})
			} else {
				seenIDs[w.ID] = formatSourceLoc(w.File, w.Line)
			}
		}
	}

	// 2. Unannotated routes/resources.
	for _, u := range cat.Unannotated {
		findings = append(findings, Finding{
			Code:     CodeMissingSpec,
			Severity: warnOrErr,
			File:     u.File,
			Line:     u.Line,
			Message:  fmt.Sprintf("%s %s %s has no workflow spec or internal opt-out", u.Kind, u.Method, u.Path),
			FixHint:  "Attach a // cicadel:workflow comment, urls.WithWorkflow(...), ResourceConfig.Workflow, or mark as internal with urls.InternalRoute / // cicadel:workflow-internal.",
		})
	}

	// 3. Bidirectional traceability: unknown E2E workflow IDs are always errors.
	for _, link := range cat.E2ELinks {
		if !knownIDs[link.WorkflowID] {
			findings = append(findings, Finding{
				Code:       CodeUnknownE2EID,
				Severity:   SeverityError,
				File:       link.File,
				Line:       link.Line,
				WorkflowID: link.WorkflowID,
				Message:    fmt.Sprintf("E2E test %s references unknown workflow ID %q", firstNonEmpty(link.TestName, link.File), link.WorkflowID),
				FixHint:    "Fix the workflow ID in the test or declare a matching workflow specification.",
			})
		}
	}

	// 4. Pre-E2E RBAC & parity anomalies.
	for _, a := range cat.Anomalies {
		findings = append(findings, Finding{
			Code:       a.Code,
			Severity:   warnOrErr,
			File:       a.File,
			Line:       a.Line,
			WorkflowID: a.WorkflowID,
			Message:    a.Message,
			FixHint:    a.FixHint,
		})
	}

	// 5. Generated Markdown catalog freshness check.
	if opts.CheckDocs {
		_, statErr := os.Stat(outDir)
		switch {
		case os.IsNotExist(statErr):
			if len(cat.Workflows) > 0 {
				findings = append(findings, Finding{
					Code:     CodeDocsMissing,
					Severity: warnOrErr,
					File:     "agentdocs/workflows",
					Message:  "workflow catalog documentation has not been generated yet",
					FixHint:  "Generate deterministic role catalogs and README index.",
					Command:  "cicadel workflows generate",
				})
			}
		case statErr != nil:
			return CheckReport{}, fmt.Errorf("workflows.Check: stat %s: %w", outDir, statErr)
		default:
			stale, err := checkCatalogFreshness(cat, outDir)
			if err != nil {
				return CheckReport{}, err
			}
			for _, sf := range stale {
				findings = append(findings, Finding{
					Code:     CodeDocsStale,
					Severity: SeverityError,
					File:     "agentdocs/workflows/" + sf.Path,
					Message:  fmt.Sprintf("generated workflow doc %q is %s", sf.Path, sf.Reason),
					FixHint:  "Regenerate the workflow catalog so agentdocs/workflows matches code.",
					Command:  "cicadel workflows generate",
				})
			}
		}
	}

	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Severity != b.Severity {
			return a.Severity == SeverityError
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.WorkflowID < b.WorkflowID
	})

	full, partial, none := countCoverage(cat.Workflows)
	summary := CheckSummary{
		Workflows:       len(cat.Workflows),
		Internal:        len(cat.Internal),
		Roles:           len(cat.Roles),
		CoverageFull:    full,
		CoveragePartial: partial,
		CoverageNone:    none,
	}
	for _, f := range findings {
		if f.Severity == SeverityError {
			summary.Errors++
		} else {
			summary.Warnings++
		}
	}

	return CheckReport{
		OK:       summary.Errors == 0,
		Strict:   opts.Strict,
		Summary:  summary,
		Findings: findings,
		Catalog:  cat,
	}, nil
}

// FormatCheckText writes a human-readable summary of rep to w.
func FormatCheckText(w io.Writer, rep CheckReport) error {
	status := "OK"
	if !rep.OK {
		status = "FAILED"
	}
	mode := "standard"
	if rep.Strict {
		mode = "strict"
	}
	if _, err := fmt.Fprintf(w, "workflows check: %s (%s)\n", status, mode); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "workflows=%d internal=%d roles=%d e2e_full=%d e2e_partial=%d e2e_none=%d errors=%d warnings=%d\n",
		rep.Summary.Workflows,
		rep.Summary.Internal,
		rep.Summary.Roles,
		rep.Summary.CoverageFull,
		rep.Summary.CoveragePartial,
		rep.Summary.CoverageNone,
		rep.Summary.Errors,
		rep.Summary.Warnings,
	); err != nil {
		return err
	}
	for _, f := range rep.Findings {
		loc := formatSourceLoc(f.File, f.Line)
		var meta []string
		if loc != "" {
			meta = append(meta, loc)
		}
		if f.WorkflowID != "" {
			meta = append(meta, f.WorkflowID)
		}
		prefix := fmt.Sprintf("[%s] %s", strings.ToUpper(f.Severity), f.Code)
		if len(meta) > 0 {
			prefix += " (" + strings.Join(meta, ", ") + ")"
		}
		if _, err := fmt.Fprintf(w, "  %s: %s\n", prefix, f.Message); err != nil {
			return err
		}
		if f.FixHint != "" {
			if _, err := fmt.Fprintf(w, "    hint: %s\n", f.FixHint); err != nil {
				return err
			}
		}
		if f.Command != "" {
			if _, err := fmt.Fprintf(w, "    run:  %s\n", f.Command); err != nil {
				return err
			}
		}
	}
	return nil
}

func fixHintForCode(code string) string {
	switch code {
	case CodeInvalidID:
		return "Use an uppercase workflow ID such as ADMIN-01 or MEMBER-03 (^[A-Z][A-Z0-9_]*-[0-9]{2,}$)."
	case CodeInvalidRole:
		return "Use lowercase role slugs such as admin, manager, member, customer, or public."
	case CodeInvalidStory:
		return `Write a user story matching "As a(n) <role>, I want to <action> so that <outcome>".`
	case CodeInvalidCadence:
		return "Use one of: daily, weekly, monthly, setup, self-service, on-demand (or omit cadence)."
	default:
		return ""
	}
}
