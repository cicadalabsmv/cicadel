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
	CodeInvalidID               = "workflow:invalid_id"
	CodeDuplicateID             = "workflow:duplicate_id"
	CodeInvalidStory            = "workflow:invalid_story"
	CodeInvalidRole             = "workflow:invalid_role"
	CodeInvalidCadence          = "workflow:invalid_cadence"
	CodeUnknownE2EID            = "workflow:unknown_e2e_id"
	CodeUnknownPartTarget       = "workflow:unknown_part_target"
	CodeDocsStale               = "workflow:docs_stale"
	CodeMissingSpec             = "workflow:missing_spec"
	CodeUncoveredE2E            = "workflow:uncovered_e2e"
	CodeDocsMissing             = "workflow:docs_missing"
	CodeMissingScope            = "workflow:missing_scope"
	CodeMissingAuth             = "workflow:missing_auth"
	CodeMissingCSRF             = "workflow:missing_csrf"
	CodeMissingNoStore          = "workflow:missing_no_store"
	CodePublicRoleMismatch      = "workflow:public_role_mismatch"
	CodeE2EMissingMutation      = "workflow:e2e_no_mutation_interaction"
	CodeCrossOriginFormRedirect = "workflow:cross_origin_form_redirect"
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
	Parts           int `json:"parts,omitempty"`
	Internal        int `json:"internal"`
	Roles           int `json:"roles"`
	CoverageFull    int `json:"coverage_full"`
	CoveragePartial int `json:"coverage_partial"`
	CoverageNone    int `json:"coverage_none"`
	Errors          int `json:"errors"`
	Warnings        int `json:"warnings"`
}

// BackfillSummary provides a concise progress snapshot and pointer to the
// guided backfill command when unconnected views, missing docs, or uncovered
// workflows remain.
type BackfillSummary struct {
	UnconnectedViews   int    `json:"unconnected_views"`
	UncoveredWorkflows int    `json:"uncovered_workflows"`
	ConnectedViews     int    `json:"connected_views"`
	TotalViews         int    `json:"total_views"`
	NextStep           string `json:"next_step,omitempty"`
	Command            string `json:"command"`
}

// CheckReport is the structured result of running the workflow quality gate.
type CheckReport struct {
	OK       bool             `json:"ok"`
	Strict   bool             `json:"strict"`
	Summary  CheckSummary     `json:"summary"`
	Findings []Finding        `json:"findings"`
	Backfill *BackfillSummary `json:"backfill,omitempty"`
	Catalog  *Catalog         `json:"catalog,omitempty"`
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
	workflowIDs := make(map[string]bool, len(cat.Workflows))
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
			workflowIDs[w.ID] = true
			knownIDs[w.ID] = true
			if firstLoc, dup := seenIDs[w.ID]; dup {
				findings = append(findings, Finding{
					Code:       CodeDuplicateID,
					Severity:   SeverityError,
					File:       w.File,
					Line:       w.Line,
					WorkflowID: w.ID,
					Message:    fmt.Sprintf("duplicate workflow ID %q (first declared at %s)", w.ID, firstLoc),
					FixHint:    "Assign a unique workflow ID matching ^[A-Z][A-Z0-9_]*-[0-9]{2,}$ to each workflow, or link additional views with // cicadel:workflow-part <ID> / urls.WithWorkflowPart.",
				})
			} else {
				seenIDs[w.ID] = formatSourceLoc(w.File, w.Line)
			}
		}
		if w.E2ECoverage != CoverageFull {
			fixHint := fmt.Sprintf("Add a browser E2E test calling e2e.Workflow(..., e2e.WorkflowMeta{ID: %q}) or annotate with // cicadel:e2e %s.", w.ID, w.ID)
			if muts := workflowMutationEndpoints(w); len(muts) > 0 {
				fixHint += fmt.Sprintf(" Exercise mutation route(s) (%s) in Chrome using form/button interactions (Fill, FillForm, SelectOption, Click, Submit, SubmitForm, ConfirmAction).", strings.Join(muts, ", "))
			}
			findings = append(findings, Finding{
				Code:       CodeUncoveredE2E,
				Severity:   warnOrErr,
				File:       w.File,
				Line:       w.Line,
				WorkflowID: w.ID,
				Message:    fmt.Sprintf("workflow %q has %s E2E coverage", w.ID, firstNonEmpty(w.E2ECoverage, CoverageNone)),
				FixHint:    fixHint,
			})
		} else if muts := workflowMutationEndpoints(w); len(muts) > 0 && !workflowHasBrowserMutation(w) {
			testNames := linkedBrowserTestNames(w)
			testLabel := "linked browser E2E test(s)"
			if len(testNames) > 0 {
				testLabel = fmt.Sprintf("linked browser E2E test(s) (%s)", strings.Join(testNames, ", "))
			}
			findings = append(findings, Finding{
				Code:       CodeE2EMissingMutation,
				Severity:   warnOrErr,
				File:       w.File,
				Line:       w.Line,
				WorkflowID: w.ID,
				Message:    fmt.Sprintf("workflow %q owns mutation route(s) (%s) but %s perform zero browser mutation/interaction calls", w.ID, strings.Join(muts, ", "), testLabel),
				FixHint:    fmt.Sprintf("Update %s to actually exercise %s in Chrome via browser interaction calls (Click, Fill, FillForm, SelectOption, Submit, SubmitForm, ConfirmAction, PressKey, InsertText, or ClickAt).", testLabel, strings.Join(muts, ", ")),
			})
		}
	}

	// Validate workflow parts and verify each part references a declared workflow ID.
	for _, p := range cat.Parts {
		for _, verr := range ValidateSpec(p) {
			findings = append(findings, Finding{
				Code:       verr.Code,
				Severity:   SeverityError,
				File:       p.File,
				Line:       p.Line,
				WorkflowID: p.PartOf,
				Message:    verr.Message,
				FixHint:    fixHintForCode(verr.Code),
			})
		}
		if p.PartOf != "" && ValidWorkflowID(p.PartOf) && !workflowIDs[p.PartOf] {
			findings = append(findings, Finding{
				Code:       CodeUnknownPartTarget,
				Severity:   SeverityError,
				File:       p.File,
				Line:       p.Line,
				WorkflowID: p.PartOf,
				Message:    fmt.Sprintf("workflow part %s references unknown workflow ID %q", formatPartTarget(p), p.PartOf),
				FixHint:    fmt.Sprintf("Declare workflow %q with // cicadel:workflow or urls.WithWorkflow, or update cicadel:workflow-part / urls.WithWorkflowPart to reference an existing workflow ID.", p.PartOf),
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
			Message:  formatMissingSpecMessage(u),
			FixHint:  "Declare a new workflow (// cicadel:workflow <ID>, urls.WithWorkflow, or ResourceConfig.Workflow), connect this view to an existing multi-view workflow (// cicadel:workflow-part <ID> or urls.WithWorkflowPart), or opt out as internal (// cicadel:workflow-internal or urls.InternalRoute).",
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
		Parts:           len(cat.Parts),
		Internal:        len(cat.Internal),
		Roles:           len(cat.Roles),
		CoverageFull:    full,
		CoveragePartial: partial,
		CoverageNone:    none,
	}
	docsNeedAction := false
	for _, f := range findings {
		if f.Severity == SeverityError {
			summary.Errors++
		} else {
			summary.Warnings++
		}
		if f.Code == CodeDocsMissing || f.Code == CodeDocsStale {
			docsNeedAction = true
		}
	}

	var backfill *BackfillSummary
	unconnected := len(cat.Unannotated)
	uncovered := partial + none
	connected := len(cat.Workflows) + len(cat.Parts) + len(cat.Internal)
	totalViews := connected + unconnected
	if unconnected > 0 || uncovered > 0 || docsNeedAction {
		nextStep := ""
		switch {
		case unconnected > 0:
			modSet := map[string]bool{}
			for _, u := range cat.Unannotated {
				modSet[firstNonEmpty(u.Module, "app")] = true
			}
			mods := sortedKeys(modSet)
			nextStep = fmt.Sprintf("connect %d unconnected view(s) across %d module(s) (start with %q)", unconnected, len(mods), mods[0])
		case docsNeedAction:
			nextStep = "generate workflow role catalogs with cicadel workflows generate"
		case uncovered > 0:
			nextStep = fmt.Sprintf("add browser E2E tests for %d uncovered workflow(s)", uncovered)
		}
		backfill = &BackfillSummary{
			UnconnectedViews:   unconnected,
			UncoveredWorkflows: uncovered,
			ConnectedViews:     connected,
			TotalViews:         totalViews,
			NextStep:           nextStep,
			Command:            "cicadel workflows backfill",
		}
	}

	return CheckReport{
		OK:       summary.Errors == 0,
		Strict:   opts.Strict,
		Summary:  summary,
		Findings: findings,
		Backfill: backfill,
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
	if rep.Backfill != nil {
		if _, err := fmt.Fprintf(w, "backfill: %d/%d views connected (%d unconnected), %d uncovered workflow(s) — %s\n",
			rep.Backfill.ConnectedViews,
			rep.Backfill.TotalViews,
			rep.Backfill.UnconnectedViews,
			rep.Backfill.UncoveredWorkflows,
			rep.Backfill.NextStep,
		); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "  run: %s\n", rep.Backfill.Command); err != nil {
			return err
		}
	}
	return nil
}

func formatMissingSpecMessage(u UnannotatedTarget) string {
	target := strings.TrimSpace(fmt.Sprintf("%s %s %s", u.Kind, u.Method, u.Path))
	if u.Symbol != "" {
		if u.HandlerFile != "" && (u.HandlerFile != u.File || u.HandlerLine != u.Line) {
			return fmt.Sprintf("%s (%s at %s) has no workflow spec or internal opt-out", target, u.Symbol, formatSourceLoc(u.HandlerFile, u.HandlerLine))
		}
		return fmt.Sprintf("%s (%s) has no workflow spec or internal opt-out", target, u.Symbol)
	}
	return fmt.Sprintf("%s has no workflow spec or internal opt-out", target)
}

func formatPartTarget(p Spec) string {
	route := strings.TrimSpace(p.Method + " " + p.Path)
	switch {
	case route != "" && p.Symbol != "":
		return fmt.Sprintf("%s (%s)", route, p.Symbol)
	case route != "":
		return route
	case p.Symbol != "":
		return p.Symbol
	default:
		return formatSourceLoc(p.File, p.Line)
	}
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

func isMutationMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "POST", "PUT", "PATCH", "DELETE", "CRUD":
		return true
	default:
		return false
	}
}

func workflowMutationEndpoints(w Spec) []string {
	var out []string
	seen := map[string]bool{}
	add := func(label string) {
		label = strings.TrimSpace(label)
		if label != "" && !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	if isMutationMethod(w.Method) {
		add(strings.TrimSpace(strings.ToUpper(strings.TrimSpace(w.Method)) + " " + w.Path))
	}
	for _, ep := range w.Endpoints {
		if !isMutationMethod(ep.Method) {
			continue
		}
		label := strings.TrimSpace(strings.ToUpper(strings.TrimSpace(ep.Method)) + " " + ep.Path)
		if ep.Step != "" {
			label += " [" + ep.Step + "]"
		}
		add(label)
	}
	return out
}

func workflowHasBrowserMutation(w Spec) bool {
	for _, link := range w.E2ETests {
		if (link.Kind == E2EKindBrowser || link.Kind == E2EKindComment) && link.HasMutationInteraction {
			return true
		}
	}
	return false
}

func linkedBrowserTestNames(w Spec) []string {
	seen := map[string]bool{}
	var names []string
	for _, link := range w.E2ETests {
		if link.Kind != E2EKindBrowser && link.Kind != E2EKindComment {
			continue
		}
		name := firstNonEmpty(link.TestName, link.File)
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}
