package workflows

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// GenerateOptions configures deterministic workflow Markdown generation.
type GenerateOptions struct {
	Dir    string `json:"dir"`
	OutDir string `json:"out_dir,omitempty"`
	DryRun bool   `json:"dry_run,omitempty"`
}

// GeneratedFile describes a single generated, updated, unchanged, or removed
// Markdown file in the workflow catalog directory.
type GeneratedFile struct {
	Path   string `json:"path"`
	Role   string `json:"role,omitempty"`
	Action string `json:"action"` // "created", "updated", "unchanged", "removed", "would_create", "would_update", "would_remove"
	Bytes  int    `json:"bytes"`
}

// GenerateResult summarizes the files produced by Generate.
type GenerateResult struct {
	OutDir  string          `json:"out_dir"`
	DryRun  bool            `json:"dry_run"`
	Files   []GeneratedFile `json:"files"`
	Catalog *Catalog        `json:"catalog,omitempty"`
}

// StaleFile describes drift between generated Markdown bytes and disk.
type StaleFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"` // "missing", "modified", "orphaned"
}

// DefaultOutDir returns the default workflow documentation directory for dir.
func DefaultOutDir(dir string) string {
	if dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "agentdocs", "workflows")
}

// Generate scans opts.Dir and deterministically renders {role}.md files and
// README.md into opts.OutDir (defaulting to <dir>/agentdocs/workflows).
func Generate(opts GenerateOptions) (GenerateResult, error) {
	if opts.Dir == "" {
		opts.Dir = "."
	}
	outDir := opts.OutDir
	if outDir == "" {
		outDir = DefaultOutDir(opts.Dir)
	}
	absOutDir, err := filepath.Abs(outDir)
	if err != nil {
		return GenerateResult{}, fmt.Errorf("workflows.Generate: %w", err)
	}

	cat, err := ScanDir(opts.Dir)
	if err != nil {
		return GenerateResult{}, err
	}

	rendered := RenderCatalog(cat)
	names := make([]string, 0, len(rendered))
	for name := range rendered {
		names = append(names, name)
	}
	sort.Strings(names)

	res := GenerateResult{
		OutDir:  absOutDir,
		DryRun:  opts.DryRun,
		Files:   make([]GeneratedFile, 0, len(names)),
		Catalog: cat,
	}

	if !opts.DryRun {
		if err := os.MkdirAll(absOutDir, 0o755); err != nil {
			return GenerateResult{}, fmt.Errorf("workflows.Generate: mkdir %s: %w", absOutDir, err)
		}
	}

	for _, name := range names {
		content := rendered[name]
		targetPath := filepath.Join(absOutDir, name)
		role := ""
		if name != "README.md" && strings.HasSuffix(name, ".md") {
			role = strings.TrimSuffix(name, ".md")
		}

		existing, readErr := os.ReadFile(targetPath)
		var action string
		switch {
		case os.IsNotExist(readErr):
			if opts.DryRun {
				action = "would_create"
			} else {
				if err := writeFileAtomic(targetPath, content); err != nil {
					return GenerateResult{}, fmt.Errorf("workflows.Generate: write %s: %w", targetPath, err)
				}
				action = "created"
			}
		case readErr != nil:
			return GenerateResult{}, fmt.Errorf("workflows.Generate: read %s: %w", targetPath, readErr)
		case bytes.Equal(existing, content):
			action = "unchanged"
		default:
			if opts.DryRun {
				action = "would_update"
			} else {
				if err := writeFileAtomic(targetPath, content); err != nil {
					return GenerateResult{}, fmt.Errorf("workflows.Generate: write %s: %w", targetPath, err)
				}
				action = "updated"
			}
		}

		res.Files = append(res.Files, GeneratedFile{
			Path:   name,
			Role:   role,
			Action: action,
			Bytes:  len(content),
		})
	}

	// Detect and remove orphaned *.md files in outDir.
	if entries, err := os.ReadDir(absOutDir); err == nil {
		var orphans []string
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			if _, expected := rendered[entry.Name()]; !expected {
				orphans = append(orphans, entry.Name())
			}
		}
		sort.Strings(orphans)
		for _, orphan := range orphans {
			action := "would_remove"
			if !opts.DryRun {
				if err := os.Remove(filepath.Join(absOutDir, orphan)); err != nil && !os.IsNotExist(err) {
					return GenerateResult{}, fmt.Errorf("workflows.Generate: remove orphan %s: %w", orphan, err)
				}
				action = "removed"
			}
			res.Files = append(res.Files, GeneratedFile{
				Path:   orphan,
				Role:   strings.TrimSuffix(orphan, ".md"),
				Action: action,
			})
		}
	}

	return res, nil
}

// CheckFreshness compares freshly rendered workflow catalog Markdown against
// outDir on disk, reporting missing, modified, and orphaned files.
func CheckFreshness(dir, outDir string) ([]StaleFile, error) {
	if dir == "" {
		dir = "."
	}
	if outDir == "" {
		outDir = DefaultOutDir(dir)
	}
	cat, err := ScanDir(dir)
	if err != nil {
		return nil, err
	}
	return checkCatalogFreshness(cat, outDir)
}

func checkCatalogFreshness(cat *Catalog, outDir string) ([]StaleFile, error) {
	rendered := RenderCatalog(cat)
	var stale []StaleFile

	names := make([]string, 0, len(rendered))
	for name := range rendered {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		targetPath := filepath.Join(outDir, name)
		diskBytes, err := os.ReadFile(targetPath)
		if os.IsNotExist(err) {
			stale = append(stale, StaleFile{Path: name, Reason: "missing"})
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("workflows.CheckFreshness: read %s: %w", targetPath, err)
		}
		if !bytes.Equal(diskBytes, rendered[name]) {
			stale = append(stale, StaleFile{Path: name, Reason: "modified"})
		}
	}

	if entries, err := os.ReadDir(outDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			if _, expected := rendered[entry.Name()]; !expected {
				stale = append(stale, StaleFile{Path: entry.Name(), Reason: "orphaned"})
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("workflows.CheckFreshness: readdir %s: %w", outDir, err)
	}

	sort.Slice(stale, func(i, j int) bool {
		if stale[i].Path != stale[j].Path {
			return stale[i].Path < stale[j].Path
		}
		return stale[i].Reason < stale[j].Reason
	})
	return stale, nil
}

// RenderCatalog deterministically renders README.md and one {role}.md file per
// discovered role (excluding internal opt-outs).
func RenderCatalog(cat *Catalog) map[string][]byte {
	files := make(map[string][]byte)
	if cat == nil {
		cat = &Catalog{}
	}

	byRole := map[string][]Spec{}
	roleSet := map[string]bool{}
	for _, w := range cat.Workflows {
		if w.Internal {
			continue
		}
		for _, role := range w.Roles {
			if role == "" {
				continue
			}
			roleSet[role] = true
			byRole[role] = append(byRole[role], w)
		}
	}

	roles := sortedKeys(roleSet)
	for _, role := range roles {
		specs := byRole[role]
		sortSpecsDeterministic(specs)
		files[role+".md"] = renderRoleMarkdown(role, specs)
	}
	files["README.md"] = renderReadmeMarkdown(cat, roles, byRole)
	return files
}

func sortSpecsDeterministic(specs []Spec) {
	sort.Slice(specs, func(i, j int) bool {
		a, b := specs[i], specs[j]
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
}

func renderRoleMarkdown(role string, specs []Spec) []byte {
	var b strings.Builder
	full, partial, none := countCoverage(specs)
	roleLabel := firstNonEmpty(humanizeSlug(role), role)

	b.WriteString("---\n")
	fmt.Fprintf(&b, "schema: %s\n", SchemaVersionRole)
	fmt.Fprintf(&b, "role: %s\n", yamlScalar(role))
	fmt.Fprintf(&b, "description: %s\n", yamlScalar(fmt.Sprintf("%s workflows for this application.", roleLabel)))
	b.WriteString("generated_by: cicadel workflows generate\n")
	b.WriteString("counts:\n")
	fmt.Fprintf(&b, "  workflows: %d\n", len(specs))
	fmt.Fprintf(&b, "  coverage_full: %d\n", full)
	fmt.Fprintf(&b, "  coverage_partial: %d\n", partial)
	fmt.Fprintf(&b, "  coverage_none: %d\n", none)
	if len(specs) == 0 {
		b.WriteString("workflows: []\n")
	} else {
		b.WriteString("workflows:\n")
		for _, w := range specs {
			fmt.Fprintf(&b, "  - id: %s\n", yamlScalar(w.ID))
			fmt.Fprintf(&b, "    title: %s\n", yamlScalar(w.Title))
			if w.Description != "" {
				fmt.Fprintf(&b, "    description: %s\n", yamlScalar(w.Description))
			}
			if w.Module != "" {
				fmt.Fprintf(&b, "    module: %s\n", yamlScalar(w.Module))
			}
			if route := formatRouteTarget(w); route != "" {
				fmt.Fprintf(&b, "    route: %s\n", yamlScalar(route))
			}
			if w.Cadence != "" {
				fmt.Fprintf(&b, "    cadence: %s\n", yamlScalar(w.Cadence))
			}
			if w.AuthSummary != "" {
				fmt.Fprintf(&b, "    auth: %s\n", yamlScalar(w.AuthSummary))
			}
			fmt.Fprintf(&b, "    e2e_coverage: %s\n", yamlScalar(firstNonEmpty(w.E2ECoverage, CoverageNone)))
			if loc := formatSourceLoc(w.File, w.Line); loc != "" {
				fmt.Fprintf(&b, "    source: %s\n", yamlScalar(loc))
			}
		}
	}
	b.WriteString("---\n")

	for _, w := range specs {
		fmt.Fprintf(&b, "\n## %s: %s\n\n", w.ID, w.Title)
		if strings.TrimSpace(w.Story) != "" {
			fmt.Fprintf(&b, "**User Story:** %s\n", strings.TrimSpace(w.Story))
		} else {
			b.WriteString("**User Story:** (missing user story)\n")
		}

		if criteria := buildAcceptanceCriteria(role, w); len(criteria) > 0 {
			b.WriteString("\n### Acceptance Criteria\n")
			for i, item := range criteria {
				fmt.Fprintf(&b, "%d. %s\n", i+1, item)
			}
		}

		b.WriteString("\n### Traceability\n")
		fmt.Fprintf(&b, "- `route`: %s\n", formatRouteTraceability(w))
		for _, ep := range w.Endpoints {
			fmt.Fprintf(&b, "- `views`: %s\n", formatEndpointTraceability(ep))
		}
		fmt.Fprintf(&b, "- `e2e`: %s\n", formatE2ETraceability(w))
	}

	return []byte(b.String())
}

func renderReadmeMarkdown(cat *Catalog, roles []string, byRole map[string][]Spec) []byte {
	var b strings.Builder
	totalFull, totalPartial, totalNone := countCoverage(cat.Workflows)

	b.WriteString("---\n")
	fmt.Fprintf(&b, "schema: %s\n", SchemaVersionIndex)
	b.WriteString("description: Workflow catalog index for this application.\n")
	b.WriteString("generated_by: cicadel workflows generate\n")
	b.WriteString("counts:\n")
	fmt.Fprintf(&b, "  workflows: %d\n", len(cat.Workflows))
	fmt.Fprintf(&b, "  roles: %d\n", len(roles))
	fmt.Fprintf(&b, "  internal_routes: %d\n", len(cat.Internal))
	fmt.Fprintf(&b, "  coverage_full: %d\n", totalFull)
	fmt.Fprintf(&b, "  coverage_partial: %d\n", totalPartial)
	fmt.Fprintf(&b, "  coverage_none: %d\n", totalNone)

	if len(roles) == 0 {
		b.WriteString("roles: []\n")
	} else {
		b.WriteString("roles:\n")
		for _, role := range roles {
			specs := byRole[role]
			full, partial, none := countCoverage(specs)
			fmt.Fprintf(&b, "  - role: %s\n", yamlScalar(role))
			fmt.Fprintf(&b, "    file: %s\n", yamlScalar(role+".md"))
			fmt.Fprintf(&b, "    workflows: %d\n", len(specs))
			fmt.Fprintf(&b, "    coverage_full: %d\n", full)
			fmt.Fprintf(&b, "    coverage_partial: %d\n", partial)
			fmt.Fprintf(&b, "    coverage_none: %d\n", none)
		}
	}

	if len(cat.Modules) > 0 {
		modWorkflows := map[string][]string{}
		for _, w := range cat.Workflows {
			if w.Module == "" || w.ID == "" {
				continue
			}
			if !slices.Contains(modWorkflows[w.Module], w.ID) {
				modWorkflows[w.Module] = append(modWorkflows[w.Module], w.ID)
			}
		}
		b.WriteString("modules:\n")
		for _, mod := range cat.Modules {
			ids := modWorkflows[mod]
			sort.Strings(ids)
			fmt.Fprintf(&b, "  - module: %s\n", yamlScalar(mod))
			fmt.Fprintf(&b, "    workflows: %s\n", yamlInlineStringList(ids))
		}
	}
	b.WriteString("---\n")

	// 1. Role index (immediately after frontmatter; zero prose or tables).
	b.WriteString("\n## Roles\n")
	if len(roles) == 0 {
		b.WriteString("- none\n")
	} else {
		for _, role := range roles {
			specs := byRole[role]
			full, partial, none := countCoverage(specs)
			label := "workflows"
			if len(specs) == 1 {
				label = "workflow"
			}
			fmt.Fprintf(&b, "- [`%s`](./%s.md) — %d %s (%d Full, %d Partial, %d None)\n",
				role, role, len(specs), label, full, partial, none)
		}
	}

	// 2. Cross-role lifecycle chains (only when declared).
	if chains := buildLifecycleChains(cat.Workflows); len(chains) > 0 {
		b.WriteString("\n## Lifecycle Chains\n")
		for _, chain := range chains {
			fmt.Fprintf(&b, "- %s\n", chain)
		}
	}

	// 3. E2E coverage & RBAC/parity audit (only when items exist).
	var uncovered []Spec
	for _, w := range cat.Workflows {
		if w.E2ECoverage != CoverageFull {
			uncovered = append(uncovered, w)
		}
	}
	if len(uncovered) > 0 || len(cat.Anomalies) > 0 || len(cat.Unannotated) > 0 {
		b.WriteString("\n## Audit\n")
		for _, w := range uncovered {
			cov := firstNonEmpty(w.E2ECoverage, CoverageNone)
			route := firstNonEmpty(formatRouteTarget(w), "unspecified")
			loc := firstNonEmpty(formatSourceLoc(w.File, w.Line), "unknown")
			fmt.Fprintf(&b, "- `uncovered`: `%s` (`%s`, `%s`, `%s`, `%s`)\n",
				w.ID, strings.Join(w.Roles, ", "), cov, route, loc)
		}
		for _, a := range cat.Anomalies {
			fmt.Fprintf(&b, "- `anomaly`: `%s` (`%s`): %s\n",
				a.Code, formatSourceLoc(a.File, a.Line), a.Message)
		}
		for _, u := range cat.Unannotated {
			fmt.Fprintf(&b, "- `anomaly`: `%s` (`%s`): unannotated %s `%s %s`\n",
				CodeMissingSpec, formatSourceLoc(u.File, u.Line), u.Kind, u.Method, u.Path)
		}
	}

	return []byte(b.String())
}

func buildAcceptanceCriteria(role string, w Spec) []string {
	var criteria []string
	for _, ac := range w.AcceptanceCriteria {
		if trimmed := strings.TrimSpace(ac); trimmed != "" {
			criteria = append(criteria, trimmed)
		}
	}
	for _, nb := range w.NegativeBoundaries {
		if stmt := negativeBoundaryToEARS(nb, w); stmt != "" {
			criteria = append(criteria, stmt)
		}
	}
	for _, h := range w.Handoffs {
		if stmt := handoffToEARS(role, w, h); stmt != "" {
			criteria = append(criteria, stmt)
		}
	}
	return criteria
}

func negativeBoundaryToEARS(nb string, w Spec) string {
	trimmed := strings.TrimSpace(nb)
	if trimmed == "" {
		return ""
	}
	if ValidEARSStatement(trimmed) {
		return ensureTrailingPeriod(trimmed)
	}
	target := formatRouteTarget(w)
	if actor, outcome, ok := strings.Cut(trimmed, ": "); ok && isShortActorLabel(actor) && strings.TrimSpace(outcome) != "" {
		actor = strings.TrimSpace(actor)
		outcome = strings.TrimSpace(outcome)
		if target != "" {
			return ensureTrailingPeriod(fmt.Sprintf("IF %s requests `%s`, THEN THE system SHALL enforce %s", actor, target, outcome))
		}
		return ensureTrailingPeriod(fmt.Sprintf("IF %s invokes this workflow, THEN THE system SHALL enforce %s", actor, outcome))
	}
	if target != "" {
		return ensureTrailingPeriod(fmt.Sprintf("IF a restricted request targets `%s`, THEN THE system SHALL enforce: %s", target, trimmed))
	}
	return ensureTrailingPeriod(fmt.Sprintf("IF a restricted request invokes this workflow, THEN THE system SHALL enforce: %s", trimmed))
}

func handoffToEARS(role string, w Spec, h Handoff) string {
	if h.ToWorkflowID == "" && strings.TrimSpace(h.Description) == "" {
		return ""
	}
	from := firstNonEmpty(h.FromRole, role)
	to := firstNonEmpty(h.ToRole, "target")
	wfLabel := firstNonEmpty(w.ID, "this workflow")
	desc := strings.TrimSpace(h.Description)
	if desc != "" {
		if ValidEARSStatement(desc) {
			return ensureTrailingPeriod(desc)
		}
		return ensureTrailingPeriod(fmt.Sprintf("WHEN %s completes, THE system SHALL hand off from %s to %s (%s): %s", wfLabel, from, to, h.ToWorkflowID, desc))
	}
	return ensureTrailingPeriod(fmt.Sprintf("WHEN %s completes, THE system SHALL hand off from %s to %s (%s)", wfLabel, from, to, h.ToWorkflowID))
}

func isShortActorLabel(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.ContainsAny(trimmed, ",;.") {
		return false
	}
	fields := strings.Fields(trimmed)
	return len(fields) >= 1 && len(fields) <= 3
}

func ensureTrailingPeriod(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	last := trimmed[len(trimmed)-1]
	if last == '.' || last == '!' || last == '?' {
		return trimmed
	}
	return trimmed + "."
}

func buildLifecycleChains(workflows []Spec) []string {
	byID := make(map[string]Spec, len(workflows))
	inDegree := make(map[string]int, len(workflows))
	hasHandoff := false

	for _, w := range workflows {
		if w.ID != "" {
			byID[w.ID] = w
		}
	}
	for _, w := range workflows {
		for _, h := range w.Handoffs {
			if h.ToWorkflowID != "" {
				hasHandoff = true
				inDegree[h.ToWorkflowID]++
			}
		}
	}
	if !hasHandoff {
		return nil
	}

	var lines []string
	// Start chains from roots (workflows with outgoing handoffs and inDegree == 0),
	// plus any remaining workflows in cycles so nothing is dropped.
	emittedEdge := map[string]bool{}

	var trace func(cur Spec, path []string, descs []string, visited map[string]bool)
	trace = func(cur Spec, path []string, descs []string, visited map[string]bool) {
		if len(cur.Handoffs) == 0 {
			if len(path) > 1 {
				line := strings.Join(path, " -> ")
				if len(descs) > 0 {
					line += " (" + strings.Join(descs, "; ") + ")"
				}
				lines = append(lines, line)
			}
			return
		}
		for _, h := range cur.Handoffs {
			edgeKey := cur.ID + "->" + h.ToWorkflowID
			emittedEdge[edgeKey] = true
			toRole := h.ToRole
			nextSpec, exists := byID[h.ToWorkflowID]
			if toRole == "" && exists && len(nextSpec.Roles) > 0 {
				toRole = nextSpec.Roles[0]
			}
			nextLabel := formatChainNode(h.ToWorkflowID, toRole)
			nextPath := append(slices.Clone(path), nextLabel)
			nextDescs := slices.Clone(descs)
			if h.Description != "" {
				nextDescs = append(nextDescs, h.Description)
			}
			if !exists || visited[h.ToWorkflowID] {
				line := strings.Join(nextPath, " -> ")
				if len(nextDescs) > 0 {
					line += " (" + strings.Join(nextDescs, "; ") + ")"
				}
				lines = append(lines, line)
				continue
			}
			nextVisited := cloneMap(visited)
			nextVisited[h.ToWorkflowID] = true
			trace(nextSpec, nextPath, nextDescs, nextVisited)
		}
	}

	for _, w := range workflows {
		if len(w.Handoffs) == 0 || inDegree[w.ID] > 0 {
			continue
		}
		fromRole := ""
		if len(w.Roles) > 0 {
			fromRole = w.Roles[0]
		}
		trace(w, []string{formatChainNode(w.ID, fromRole)}, nil, map[string]bool{w.ID: true})
	}

	// Emit any edges that belonged exclusively to cycles.
	for _, w := range workflows {
		for _, h := range w.Handoffs {
			edgeKey := w.ID + "->" + h.ToWorkflowID
			if emittedEdge[edgeKey] {
				continue
			}
			fromRole := h.FromRole
			if fromRole == "" && len(w.Roles) > 0 {
				fromRole = w.Roles[0]
			}
			line := fmt.Sprintf("%s -> %s", formatChainNode(w.ID, fromRole), formatChainNode(h.ToWorkflowID, h.ToRole))
			if h.Description != "" {
				line += " (" + h.Description + ")"
			}
			lines = append(lines, line)
		}
	}

	return lines
}

func formatChainNode(id, role string) string {
	if role != "" {
		return fmt.Sprintf("`%s` (%s)", id, role)
	}
	return fmt.Sprintf("`%s`", id)
}

func countCoverage(specs []Spec) (full, partial, none int) {
	for _, w := range specs {
		switch w.E2ECoverage {
		case CoverageFull:
			full++
		case CoveragePartial:
			partial++
		default:
			none++
		}
	}
	return full, partial, none
}

func formatRouteTarget(w Spec) string {
	if w.Method != "" && w.Path != "" {
		return w.Method + " " + w.Path
	}
	return w.Path
}

func formatRouteTraceability(w Spec) string {
	target := formatRouteTarget(w)
	if target == "" {
		target = w.Symbol
	}
	if target == "" {
		target = "unspecified"
	}
	loc := formatSourceLoc(w.File, w.Line)
	if loc != "" {
		return fmt.Sprintf("`%s` (`%s`)", target, loc)
	}
	return fmt.Sprintf("`%s`", target)
}

func formatEndpointTraceability(ep Endpoint) string {
	target := strings.TrimSpace(ep.Method + " " + ep.Path)
	if target == "" {
		target = ep.Symbol
	}
	if target == "" {
		target = "connected view"
	}
	loc := formatSourceLoc(ep.File, ep.Line)
	if loc == "" {
		loc = formatSourceLoc(ep.HandlerFile, ep.HandlerLine)
	}
	var meta []string
	if loc != "" {
		meta = append(meta, fmt.Sprintf("`%s`", loc))
	}
	if ep.Symbol != "" && ep.Symbol != target {
		meta = append(meta, fmt.Sprintf("`%s`", ep.Symbol))
	}
	if ep.Step != "" {
		meta = append(meta, fmt.Sprintf("step: %q", ep.Step))
	}
	if len(meta) > 0 {
		return fmt.Sprintf("`%s` (%s)", target, strings.Join(meta, ", "))
	}
	return fmt.Sprintf("`%s`", target)
}

func formatE2ETraceability(w Spec) string {
	cov := firstNonEmpty(w.E2ECoverage, CoverageNone)
	if len(w.E2ETests) == 0 {
		return fmt.Sprintf("`%s`", cov)
	}
	refs := make([]string, 0, len(w.E2ETests))
	for _, link := range w.E2ETests {
		name := firstNonEmpty(link.TestName, "(file-level)")
		loc := formatSourceLoc(link.File, link.Line)
		if loc != "" {
			refs = append(refs, fmt.Sprintf("`%s`, `%s`", name, loc))
		} else {
			refs = append(refs, fmt.Sprintf("`%s`", name))
		}
	}
	return fmt.Sprintf("`%s` (%s)", cov, strings.Join(refs, "; "))
}

func formatSourceLoc(file string, line int) string {
	if file == "" {
		return ""
	}
	if line > 0 {
		return fmt.Sprintf("%s:%d", file, line)
	}
	return file
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cicadel-wf-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
