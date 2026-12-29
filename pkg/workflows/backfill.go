package workflows

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
)

// BackfillOptions configures deterministic backfill guidance generation.
type BackfillOptions struct {
	Dir    string `json:"dir"`
	OutDir string `json:"out_dir,omitempty"`
	Module string `json:"module,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// BackfillProgress tracks exact repository-wide workflow adoption metrics.
type BackfillProgress struct {
	TotalViews           int    `json:"total_views"`
	ConnectedViews       int    `json:"connected_views"`
	UnconnectedViews     int    `json:"unconnected_views"`
	WorkflowsTotal       int    `json:"workflows_total"`
	WorkflowParts        int    `json:"workflow_parts"`
	InternalRoutes       int    `json:"internal_routes"`
	WorkflowsCoveredFull int    `json:"workflows_covered_full"`
	WorkflowsUncovered   int    `json:"workflows_uncovered"`
	DocsStatus           string `json:"docs_status"` // "up_to_date", "missing", "stale", "none"
	Errors               int    `json:"errors"`
	Warnings             int    `json:"warnings"`
	ReadyForStrict       bool   `json:"ready_for_strict"`
}

// BackfillExistingWorkflow summarizes a workflow already declared in a module
// so developers and agents know which IDs can accept cicadel:workflow-part links.
type BackfillExistingWorkflow struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	Route string `json:"route,omitempty"`
}

// BackfillView describes one unconnected route or resource view with both route
// registration and handler definition coordinates.
type BackfillView struct {
	Symbol           string `json:"symbol,omitempty"`
	Kind             string `json:"kind"`
	Method           string `json:"method,omitempty"`
	Path             string `json:"path,omitempty"`
	RouteName        string `json:"route_name,omitempty"`
	RouteFile        string `json:"route_file,omitempty"`
	RouteLine        int    `json:"route_line,omitempty"`
	HandlerFile      string `json:"handler_file,omitempty"`
	HandlerLine      int    `json:"handler_line,omitempty"`
	LoginNotRequired bool   `json:"login_not_required,omitempty"`
}

// BackfillModuleGroup groups unconnected views under a single module together
// with workflows already declared in that module.
type BackfillModuleGroup struct {
	Module            string                     `json:"module"`
	UnconnectedCount  int                        `json:"unconnected_count"`
	ExistingWorkflows []BackfillExistingWorkflow `json:"existing_workflows,omitempty"`
	Views             []BackfillView             `json:"views"`
}

// BackfillUncovered describes a declared workflow that lacks Full browser E2E coverage.
type BackfillUncovered struct {
	ID                string     `json:"id"`
	Roles             []string   `json:"roles,omitempty"`
	Title             string     `json:"title,omitempty"`
	Story             string     `json:"story,omitempty"`
	Module            string     `json:"module,omitempty"`
	Method            string     `json:"method,omitempty"`
	Path              string     `json:"path,omitempty"`
	File              string     `json:"file,omitempty"`
	Line              int        `json:"line,omitempty"`
	Coverage          string     `json:"coverage"`
	Endpoints         []Endpoint `json:"endpoints,omitempty"`
	MutationEndpoints []string   `json:"mutation_endpoints,omitempty"`
}

// BackfillMutationGap describes a workflow that has linked browser E2E test(s)
// but zero browser mutation/interaction calls exercising its mutation route(s).
type BackfillMutationGap struct {
	ID                string   `json:"id"`
	Title             string   `json:"title,omitempty"`
	Module            string   `json:"module,omitempty"`
	File              string   `json:"file,omitempty"`
	Line              int      `json:"line,omitempty"`
	LinkedTests       []string `json:"linked_tests,omitempty"`
	MutationEndpoints []string `json:"mutation_endpoints"`
}

// BackfillNextStep identifies the single highest-priority next action in the
// incremental backfill loop.
type BackfillNextStep struct {
	Phase       string         `json:"phase"` // "connect_views", "generate_docs", "add_e2e_tests", "fix_anomalies", "complete"
	Summary     string         `json:"summary"`
	Module      string         `json:"module,omitempty"`
	Views       []BackfillView `json:"views,omitempty"`
	WorkflowIDs []string       `json:"workflow_ids,omitempty"`
	Guidance    string         `json:"guidance"`
	Command     string         `json:"command,omitempty"`
}

// BackfillReport is the read-only, deterministic roadmap for adopting workflow
// specs, living role catalogs, and browser E2E coverage in an existing project.
type BackfillReport struct {
	Dir            string                `json:"dir"`
	ModuleFilter   string                `json:"module_filter,omitempty"`
	Limit          int                   `json:"limit,omitempty"`
	Progress       BackfillProgress      `json:"progress"`
	NextStep       BackfillNextStep      `json:"next_step"`
	Modules        []BackfillModuleGroup `json:"modules,omitempty"`
	Uncovered      []BackfillUncovered   `json:"uncovered,omitempty"`
	MutationGaps   []BackfillMutationGap `json:"mutation_gaps,omitempty"`
	Errors         []Finding             `json:"errors,omitempty"`
	AnomalySummary int                   `json:"anomaly_count,omitempty"`
}

// BuildBackfillReport scans opts.Dir in read-only mode and builds a
// deterministic, step-by-step backfill report without invoking any LLM or
// modifying any files.
func BuildBackfillReport(opts BackfillOptions) (BackfillReport, error) {
	if opts.Dir == "" {
		opts.Dir = "."
	}
	if opts.Limit < 0 {
		return BackfillReport{}, fmt.Errorf("workflows.BuildBackfillReport: limit must be >= 0 (got %d)", opts.Limit)
	}

	checkRep, err := Check(CheckOptions{
		Dir:       opts.Dir,
		OutDir:    opts.OutDir,
		Strict:    false,
		CheckDocs: true,
	})
	if err != nil {
		return BackfillReport{}, err
	}
	cat := checkRep.Catalog
	if cat == nil {
		cat = &Catalog{Dir: opts.Dir}
	}

	docsStatus := "up_to_date"
	if len(cat.Workflows) == 0 {
		docsStatus = "none"
	} else {
		for _, f := range checkRep.Findings {
			if f.Code == CodeDocsMissing {
				docsStatus = "missing"
				break
			}
			if f.Code == CodeDocsStale {
				docsStatus = "stale"
			}
		}
	}

	connected := len(cat.Workflows) + len(cat.Parts) + len(cat.Internal)
	unconnected := len(cat.Unannotated)
	full, partial, none := countCoverage(cat.Workflows)
	progress := BackfillProgress{
		TotalViews:           connected + unconnected,
		ConnectedViews:       connected,
		UnconnectedViews:     unconnected,
		WorkflowsTotal:       len(cat.Workflows),
		WorkflowParts:        len(cat.Parts),
		InternalRoutes:       len(cat.Internal),
		WorkflowsCoveredFull: full,
		WorkflowsUncovered:   partial + none,
		DocsStatus:           docsStatus,
		Errors:               checkRep.Summary.Errors,
		Warnings:             checkRep.Summary.Warnings,
		ReadyForStrict:       checkRep.Summary.Errors == 0 && checkRep.Summary.Warnings == 0,
	}

	// Index existing workflows per module.
	existingByMod := map[string][]BackfillExistingWorkflow{}
	for _, w := range cat.Workflows {
		mod := firstNonEmpty(w.Module, "app")
		route := strings.TrimSpace(w.Method + " " + w.Path)
		existingByMod[mod] = append(existingByMod[mod], BackfillExistingWorkflow{
			ID:    w.ID,
			Title: w.Title,
			Route: route,
		})
	}
	for mod := range existingByMod {
		sort.Slice(existingByMod[mod], func(i, j int) bool {
			return existingByMod[mod][i].ID < existingByMod[mod][j].ID
		})
	}

	// Group unconnected views by module.
	viewsByMod := map[string][]BackfillView{}
	modSet := map[string]bool{}
	for _, u := range cat.Unannotated {
		mod := firstNonEmpty(u.Module, "app")
		if opts.Module != "" && mod != opts.Module {
			continue
		}
		modSet[mod] = true
		viewsByMod[mod] = append(viewsByMod[mod], BackfillView{
			Symbol:           u.Symbol,
			Kind:             u.Kind,
			Method:           u.Method,
			Path:             u.Path,
			RouteName:        u.RouteName,
			RouteFile:        u.File,
			RouteLine:        u.Line,
			HandlerFile:      u.HandlerFile,
			HandlerLine:      u.HandlerLine,
			LoginNotRequired: u.LoginNotRequired,
		})
	}

	modNames := sortedKeys(modSet)
	groups := make([]BackfillModuleGroup, 0, len(modNames))
	remainingLimit := opts.Limit
	for _, mod := range modNames {
		views := viewsByMod[mod]
		sort.Slice(views, func(i, j int) bool {
			a, b := views[i], views[j]
			if a.RouteFile != b.RouteFile {
				return a.RouteFile < b.RouteFile
			}
			if a.RouteLine != b.RouteLine {
				return a.RouteLine < b.RouteLine
			}
			if a.Method != b.Method {
				return a.Method < b.Method
			}
			if a.Path != b.Path {
				return a.Path < b.Path
			}
			return a.Symbol < b.Symbol
		})
		totalInMod := len(views)
		if opts.Limit > 0 {
			if remainingLimit <= 0 {
				break
			}
			if len(views) > remainingLimit {
				views = views[:remainingLimit]
			}
			remainingLimit -= len(views)
		}
		groups = append(groups, BackfillModuleGroup{
			Module:            mod,
			UnconnectedCount:  totalInMod,
			ExistingWorkflows: slices.Clone(existingByMod[mod]),
			Views:             views,
		})
	}

	// Collect uncovered workflows and E2E mutation gaps (respecting --module and --limit).
	var allUncovered []BackfillUncovered
	var allMutationGaps []BackfillMutationGap
	for _, w := range cat.Workflows {
		mod := firstNonEmpty(w.Module, "app")
		if opts.Module != "" && mod != opts.Module {
			continue
		}
		muts := workflowMutationEndpoints(w)
		if w.E2ECoverage == CoverageFull {
			if len(muts) > 0 && !workflowHasBrowserMutation(w) {
				allMutationGaps = append(allMutationGaps, BackfillMutationGap{
					ID:                w.ID,
					Title:             w.Title,
					Module:            mod,
					File:              w.File,
					Line:              w.Line,
					LinkedTests:       linkedBrowserTestNames(w),
					MutationEndpoints: muts,
				})
			}
			continue
		}
		allUncovered = append(allUncovered, BackfillUncovered{
			ID:                w.ID,
			Roles:             slices.Clone(w.Roles),
			Title:             w.Title,
			Story:             w.Story,
			Module:            mod,
			Method:            w.Method,
			Path:              w.Path,
			File:              w.File,
			Line:              w.Line,
			Coverage:          firstNonEmpty(w.E2ECoverage, CoverageNone),
			Endpoints:         slices.Clone(w.Endpoints),
			MutationEndpoints: muts,
		})
	}
	sort.Slice(allUncovered, func(i, j int) bool {
		if allUncovered[i].ID != allUncovered[j].ID {
			return allUncovered[i].ID < allUncovered[j].ID
		}
		return allUncovered[i].File < allUncovered[j].File
	})
	sort.Slice(allMutationGaps, func(i, j int) bool {
		if allMutationGaps[i].ID != allMutationGaps[j].ID {
			return allMutationGaps[i].ID < allMutationGaps[j].ID
		}
		return allMutationGaps[i].File < allMutationGaps[j].File
	})
	shownUncovered := allUncovered
	if opts.Limit > 0 && len(shownUncovered) > opts.Limit {
		shownUncovered = shownUncovered[:opts.Limit]
	}
	shownMutationGaps := allMutationGaps
	if opts.Limit > 0 && len(shownMutationGaps) > opts.Limit {
		shownMutationGaps = shownMutationGaps[:opts.Limit]
	}

	// Collect hard errors so agents see contract/target errors immediately.
	var hardErrors []Finding
	for _, f := range checkRep.Findings {
		if f.Severity == SeverityError {
			hardErrors = append(hardErrors, f)
		}
	}

	nextStep := computeBackfillNextStep(opts, progress, groups, shownUncovered)

	return BackfillReport{
		Dir:            cat.Dir,
		ModuleFilter:   opts.Module,
		Limit:          opts.Limit,
		Progress:       progress,
		NextStep:       nextStep,
		Modules:        groups,
		Uncovered:      shownUncovered,
		MutationGaps:   shownMutationGaps,
		Errors:         hardErrors,
		AnomalySummary: len(cat.Anomalies),
	}, nil
}

func computeBackfillNextStep(
	opts BackfillOptions,
	progress BackfillProgress,
	groups []BackfillModuleGroup,
	uncovered []BackfillUncovered,
) BackfillNextStep {
	if len(groups) > 0 {
		first := groups[0]
		var existingIDs []string
		for _, ew := range first.ExistingWorkflows {
			existingIDs = append(existingIDs, ew.ID)
		}
		summary := fmt.Sprintf("Connect %d unconnected view(s) in module %q", first.UnconnectedCount, first.Module)
		if progress.UnconnectedViews > first.UnconnectedCount {
			summary += fmt.Sprintf(" (%d total unconnected across repository)", progress.UnconnectedViews)
		}
		return BackfillNextStep{
			Phase:       "connect_views",
			Summary:     summary,
			Module:      first.Module,
			Views:       slices.Clone(first.Views),
			WorkflowIDs: existingIDs,
			Guidance:    "Model high-level capability workflows (for example one ADMIN-01 'Manage Projects' workflow covering Create -> View -> Edit -> Delete CRUD across all its views) via ResourceConfig.Workflow or one primary // cicadel:workflow <ID> (or urls.WithWorkflow) plus // cicadel:workflow-part <ID> step=\"...\" (or urls.WithWorkflowPart) on sibling views—instead of splitting CRUD into separate micro-workflows or 1-to-1 IDs per handler. Mark health checks, webhooks, and non-user endpoints with // cicadel:workflow-internal or urls.InternalRoute.",
			Command:     fmt.Sprintf("cicadel workflows backfill --module %s", first.Module),
		}
	}

	if progress.UnconnectedViews > 0 && opts.Module != "" {
		return BackfillNextStep{
			Phase:    "connect_views",
			Summary:  fmt.Sprintf("Module %q has no remaining unconnected views (%d unconnected remain in other modules)", opts.Module, progress.UnconnectedViews),
			Guidance: "Run cicadel workflows backfill without --module to inspect the next module with unconnected views.",
			Command:  "cicadel workflows backfill",
		}
	}

	if progress.DocsStatus == "missing" || progress.DocsStatus == "stale" {
		verb := "Generate"
		if progress.DocsStatus == "stale" {
			verb = "Regenerate"
		}
		return BackfillNextStep{
			Phase:    "generate_docs",
			Summary:  fmt.Sprintf("%s living role workflow catalogs under agentdocs/workflows/", verb),
			Guidance: "All discovered routes and resources are connected to workflows or opted out as internal. Generate deterministic {role}.md files and README.md before adding browser E2E tests.",
			Command:  "cicadel workflows generate",
		}
	}

	if len(uncovered) > 0 || progress.WorkflowsUncovered > 0 {
		var ids []string
		for i, u := range uncovered {
			if i >= 10 {
				break
			}
			ids = append(ids, u.ID)
		}
		count := len(uncovered)
		if count == 0 {
			count = progress.WorkflowsUncovered
		}
		return BackfillNextStep{
			Phase:       "add_e2e_tests",
			Summary:     fmt.Sprintf("Add browser E2E tests for %d uncovered workflow(s)", count),
			WorkflowIDs: ids,
			Guidance:    "Write one cohesive pure-Go pkg/apptest/e2e test per capability workflow calling suite.Workflow(e2e.WorkflowMeta{ID: \"...\"}) (or // cicadel:e2e <ID>) exercising the full end-to-end flow (such as Create -> View -> Edit -> Delete across its connected views) so each capability produces one clear video chapter. Run cicadel e2e test, then record review reels with cicadel e2e record --profile showcase --frame.",
			Command:     "cicadel e2e test && cicadel e2e record --profile showcase --frame",
		}
	}

	if progress.Errors > 0 || progress.Warnings > 0 {
		return BackfillNextStep{
			Phase:    "fix_anomalies",
			Summary:  fmt.Sprintf("Resolve %d error(s) and %d warning(s) reported by workflows check", progress.Errors, progress.Warnings),
			Guidance: "Fix remaining workflow spec contract errors, unknown workflow part/E2E targets, browser E2E mutation gaps (workflow:e2e_no_mutation_interaction), cross-origin POST redirect CSP helpers (workflow:cross_origin_form_redirect), or pre-E2E RBAC/parity anomalies (Scope, Policy/Authorize, CSRFToken, Cache-Control: no-store, LoginNotRequired parity).",
			Command:  "cicadel workflows check --strict",
		}
	}

	return BackfillNextStep{
		Phase:    "complete",
		Summary:  "All views are connected, workflow catalogs are up to date, and all workflows have Full E2E coverage",
		Guidance: "Enable cicadel workflows check --strict (or CICADEL_WORKFLOW_STRICT=1) in CI and record chaptered review reels when UI changes.",
		Command:  "cicadel workflows check --strict && cicadel e2e record --profile showcase --frame",
	}
}

// FormatBackfillText writes a scannable, agent-friendly backfill report to w.
func FormatBackfillText(w io.Writer, rep BackfillReport) error {
	p := rep.Progress
	if _, err := fmt.Fprintf(w, "workflows backfill: phase=%s\n", rep.NextStep.Phase); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "progress: connected=%d/%d unconnected=%d workflows=%d (parts=%d internal=%d) e2e_full=%d/%d docs=%s strict_ready=%t\n",
		p.ConnectedViews,
		p.TotalViews,
		p.UnconnectedViews,
		p.WorkflowsTotal,
		p.WorkflowParts,
		p.InternalRoutes,
		p.WorkflowsCoveredFull,
		p.WorkflowsTotal,
		p.DocsStatus,
		p.ReadyForStrict,
	); err != nil {
		return err
	}
	if rep.ModuleFilter != "" {
		if _, err := fmt.Fprintf(w, "filter: module=%s\n", rep.ModuleFilter); err != nil {
			return err
		}
	}

	// Next up section.
	if _, err := fmt.Fprintf(w, "\nNext up (%s): %s\n", rep.NextStep.Phase, rep.NextStep.Summary); err != nil {
		return err
	}
	if rep.NextStep.Guidance != "" {
		if _, err := fmt.Fprintf(w, "  guidance: %s\n", rep.NextStep.Guidance); err != nil {
			return err
		}
	}
	if rep.NextStep.Command != "" {
		if _, err := fmt.Fprintf(w, "  run:      %s\n", rep.NextStep.Command); err != nil {
			return err
		}
	}
	if len(rep.NextStep.Views) > 0 {
		for _, v := range rep.NextStep.Views {
			if _, err := fmt.Fprintf(w, "  - %s\n", formatBackfillViewLine(v)); err != nil {
				return err
			}
		}
	}

	// Hard errors section, if any.
	if len(rep.Errors) > 0 {
		if _, err := fmt.Fprintf(w, "\nErrors (%d):\n", len(rep.Errors)); err != nil {
			return err
		}
		for _, e := range rep.Errors {
			loc := formatSourceLoc(e.File, e.Line)
			if loc != "" {
				if _, err := fmt.Fprintf(w, "  - [%s] (%s) %s\n", e.Code, loc, e.Message); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintf(w, "  - [%s] %s\n", e.Code, e.Message); err != nil {
					return err
				}
			}
		}
	}

	// Grouped unconnected views section.
	if len(rep.Modules) > 0 {
		shownCount := 0
		for _, g := range rep.Modules {
			shownCount += len(g.Views)
		}
		header := fmt.Sprintf("\nUnconnected views by module (%d total", p.UnconnectedViews)
		if rep.Limit > 0 && shownCount < p.UnconnectedViews {
			header += fmt.Sprintf(", showing %d; pass --limit 0 for all", shownCount)
		}
		header += "):\n"
		if _, err := io.WriteString(w, header); err != nil {
			return err
		}
		for _, g := range rep.Modules {
			if _, err := fmt.Fprintf(w, "\n  module %s (%d unconnected):\n", g.Module, g.UnconnectedCount); err != nil {
				return err
			}
			if len(g.ExistingWorkflows) > 0 {
				var labels []string
				for _, ew := range g.ExistingWorkflows {
					if ew.Title != "" {
						labels = append(labels, fmt.Sprintf("%s (%s)", ew.ID, ew.Title))
					} else {
						labels = append(labels, ew.ID)
					}
				}
				if _, err := fmt.Fprintf(w, "    existing workflows: %s\n", strings.Join(labels, ", ")); err != nil {
					return err
				}
			}
			for _, v := range g.Views {
				if _, err := fmt.Fprintf(w, "    - %s\n", formatBackfillViewLine(v)); err != nil {
					return err
				}
			}
		}
	}

	// Uncovered workflows section (when in add_e2e_tests or when uncovered workflows exist).
	if len(rep.Uncovered) > 0 {
		if _, err := fmt.Fprintf(w, "\nUncovered workflows (%d lacking Full E2E coverage):\n", p.WorkflowsUncovered); err != nil {
			return err
		}
		for _, u := range rep.Uncovered {
			route := strings.TrimSpace(u.Method + " " + u.Path)
			loc := formatSourceLoc(u.File, u.Line)
			roles := strings.Join(u.Roles, ",")
			if _, err := fmt.Fprintf(w, "  - %s [%s] (%s) %s (%s) — %s\n", u.ID, roles, u.Coverage, route, loc, firstNonEmpty(u.Title, u.Story)); err != nil {
				return err
			}
			for _, ep := range u.Endpoints {
				epRoute := strings.TrimSpace(ep.Method + " " + ep.Path)
				epLoc := formatSourceLoc(ep.File, ep.Line)
				step := ""
				if ep.Step != "" {
					step = " [" + ep.Step + "]"
				}
				if _, err := fmt.Fprintf(w, "      part: %s%s (%s)\n", firstNonEmpty(epRoute, ep.Symbol), step, epLoc); err != nil {
					return err
				}
			}
			if len(u.MutationEndpoints) > 0 {
				if _, err := fmt.Fprintf(w, "      mutations to exercise in Chrome: %s\n", strings.Join(u.MutationEndpoints, ", ")); err != nil {
					return err
				}
			}
		}
	}

	// Browser E2E mutation interaction gaps section.
	if len(rep.MutationGaps) > 0 {
		if _, err := fmt.Fprintf(w, "\nE2E mutation gaps (%d workflow(s) missing browser form/mutation interaction):\n", len(rep.MutationGaps)); err != nil {
			return err
		}
		for _, g := range rep.MutationGaps {
			loc := formatSourceLoc(g.File, g.Line)
			tests := strings.Join(g.LinkedTests, ", ")
			if tests == "" {
				tests = "linked E2E test"
			}
			if _, err := fmt.Fprintf(w, "  - %s (%s) [%s] — exercise in Chrome: %s\n", g.ID, loc, tests, strings.Join(g.MutationEndpoints, ", ")); err != nil {
				return err
			}
		}
	}

	// Concise multi-view workflow cheat sheet when work remains.
	if rep.NextStep.Phase != "complete" {
		if _, err := io.WriteString(w, "\nMulti-view & capability workflow conventions:\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "  - Model capabilities: one workflow per user capability (e.g. ADMIN-01 \"Manage Projects\" covering Create -> View -> Edit -> Delete CRUD across all its views, verified by one cohesive E2E test and one video chapter)\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "  - Primary flow:  // cicadel:workflow <ID> role=<slug> ... (or urls.WithWorkflow / ResourceConfig.Workflow)\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "  - Sibling views: // cicadel:workflow-part <ID> step=\"...\" (or urls.WithWorkflowPart)\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "  - Internal only: // cicadel:workflow-internal reason=\"...\" (or urls.InternalRoute)\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "  - Finish loop:   cicadel workflows generate && cicadel e2e test && cicadel e2e record --profile showcase --frame\n"); err != nil {
			return err
		}
	}
	return nil
}

func formatBackfillViewLine(v BackfillView) string {
	route := strings.TrimSpace(fmt.Sprintf("%s %s", v.Method, v.Path))
	if route == "" {
		route = v.Kind
	}
	var b strings.Builder
	b.WriteString(route)
	if v.Symbol != "" {
		fmt.Fprintf(&b, " [%s]", v.Symbol)
	}
	routeLoc := formatSourceLoc(v.RouteFile, v.RouteLine)
	handlerLoc := formatSourceLoc(v.HandlerFile, v.HandlerLine)
	switch {
	case routeLoc != "" && handlerLoc != "" && handlerLoc != routeLoc:
		fmt.Fprintf(&b, " (route: %s, view: %s)", routeLoc, handlerLoc)
	case routeLoc != "":
		fmt.Fprintf(&b, " (%s)", routeLoc)
	case handlerLoc != "":
		fmt.Fprintf(&b, " (%s)", handlerLoc)
	}
	if v.LoginNotRequired {
		b.WriteString(" [public/LoginNotRequired]")
	}
	return b.String()
}
