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
	b.WriteString("<!-- Code generated by cicadel workflows; DO NOT EDIT. -->\n\n")
	fmt.Fprintf(&b, "# %s Workflows\n\n", humanizeSlug(role))

	full, partial, none := countCoverage(specs)
	pct := coveragePercent(full, len(specs))
	fmt.Fprintf(&b, "- **Role:** `%s`\n", role)
	fmt.Fprintf(&b, "- **Total Workflows:** %d\n", len(specs))
	fmt.Fprintf(&b, "- **E2E Coverage:** %d Full, %d Partial, %d None (%.0f%% Full)\n\n", full, partial, none, pct)

	b.WriteString("## Summary\n\n")
	b.WriteString("| ID | Title | Cadence | Route | Module | E2E Coverage |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	for _, w := range specs {
		route := formatRouteCell(w)
		cadence := w.Cadence
		if cadence == "" {
			cadence = "—"
		}
		mod := w.Module
		if mod == "" {
			mod = "—"
		}
		cov := w.E2ECoverage
		if cov == "" {
			cov = CoverageNone
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | `%s` | %s |\n",
			escapeTableCell(w.ID),
			escapeTableCell(w.Title),
			escapeTableCell(cadence),
			route,
			escapeTableCell(mod),
			escapeTableCell(cov),
		)
	}
	b.WriteString("\n")

	for _, w := range specs {
		fmt.Fprintf(&b, "## %s: %s\n\n", w.ID, w.Title)
		if w.Story != "" {
			fmt.Fprintf(&b, "- **Requirement:** %s\n", w.Story)
		} else {
			b.WriteString("- **Requirement:** _(missing user story)_\n")
		}
		if w.Cadence != "" {
			fmt.Fprintf(&b, "- **Cadence:** `%s`\n", w.Cadence)
		} else {
			b.WriteString("- **Cadence:** unspecified\n")
		}
		fmt.Fprintf(&b, "- **Route:** %s", formatRouteDetail(w))
		if w.RouteName != "" {
			fmt.Fprintf(&b, " (name: `%s`)", w.RouteName)
		}
		b.WriteString("\n")
		if w.Symbol != "" || w.File != "" {
			loc := formatSourceLoc(w.File, w.Line)
			if w.Symbol != "" && loc != "" {
				fmt.Fprintf(&b, "- **Source:** `%s` (`%s`)\n", w.Symbol, loc)
			} else if w.Symbol != "" {
				fmt.Fprintf(&b, "- **Source:** `%s`\n", w.Symbol)
			} else {
				fmt.Fprintf(&b, "- **Source:** `%s`\n", loc)
			}
		}
		if len(w.Endpoints) > 0 {
			b.WriteString("- **Connected Views:**\n")
			for _, ep := range w.Endpoints {
				fmt.Fprintf(&b, "  - %s\n", formatEndpointMarkdown(ep))
			}
		}
		if w.Module != "" {
			fmt.Fprintf(&b, "- **Module:** `%s`\n", w.Module)
		}
		if w.AuthSummary != "" {
			fmt.Fprintf(&b, "- **Auth / Policy:** %s\n", w.AuthSummary)
		} else {
			b.WriteString("- **Auth / Policy:** unspecified\n")
		}

		b.WriteString("- **Negative Access Boundaries:**\n")
		if len(w.NegativeBoundaries) == 0 {
			b.WriteString("  - None documented\n")
		} else {
			for _, nb := range w.NegativeBoundaries {
				fmt.Fprintf(&b, "  - %s\n", nb)
			}
		}

		b.WriteString("- **Cross-Role Handoffs:**\n")
		if len(w.Handoffs) == 0 {
			b.WriteString("  - None\n")
		} else {
			for _, h := range w.Handoffs {
				from := firstNonEmpty(h.FromRole, role)
				to := firstNonEmpty(h.ToRole, "unknown")
				if h.Description != "" {
					fmt.Fprintf(&b, "  - `%s` -> `%s` (`%s`): %s\n", from, to, h.ToWorkflowID, h.Description)
				} else {
					fmt.Fprintf(&b, "  - `%s` -> `%s` (`%s`)\n", from, to, h.ToWorkflowID)
				}
			}
		}

		cov := w.E2ECoverage
		if cov == "" {
			cov = CoverageNone
		}
		fmt.Fprintf(&b, "- **E2E Coverage:** %s\n", cov)
		if len(w.E2ETests) > 0 {
			for _, link := range w.E2ETests {
				testLabel := link.TestName
				if testLabel == "" {
					testLabel = "(file-level)"
				}
				fmt.Fprintf(&b, "  - `%s` (`%s`) [%s]\n", testLabel, formatSourceLoc(link.File, link.Line), link.Kind)
			}
		}
		b.WriteString("\n")
	}

	return []byte(b.String())
}

func renderReadmeMarkdown(cat *Catalog, roles []string, byRole map[string][]Spec) []byte {
	var b strings.Builder
	b.WriteString("<!-- Code generated by cicadel workflows; DO NOT EDIT. -->\n\n")
	b.WriteString("# Workflow Catalog\n\n")

	totalFull, totalPartial, totalNone := countCoverage(cat.Workflows)
	fmt.Fprintf(&b, "- **Total Workflows:** %d\n", len(cat.Workflows))
	fmt.Fprintf(&b, "- **Roles:** %d\n", len(roles))
	fmt.Fprintf(&b, "- **Internal Routes:** %d\n", len(cat.Internal))
	fmt.Fprintf(&b, "- **E2E Coverage:** %d Full, %d Partial, %d None (%.0f%% Full)\n\n",
		totalFull, totalPartial, totalNone, coveragePercent(totalFull, len(cat.Workflows)))

	// 1. Role Directory Index
	b.WriteString("## Role Index\n\n")
	if len(roles) == 0 {
		b.WriteString("_No user-facing workflows discovered._\n\n")
	} else {
		b.WriteString("| Role | Catalog | Workflows | Full | Partial | None | Full Coverage |\n")
		b.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: |\n")
		for _, role := range roles {
			specs := byRole[role]
			full, partial, none := countCoverage(specs)
			pct := coveragePercent(full, len(specs))
			fmt.Fprintf(&b, "| `%s` | [%s.md](./%s.md) | %d | %d | %d | %d | %.0f%% |\n",
				role, role, role, len(specs), full, partial, none, pct)
		}
		b.WriteString("\n")
	}

	// 2. Role x Module Capability Matrix
	b.WriteString("## Role x Module Capability Matrix\n\n")
	modules := cat.Modules
	if len(modules) == 0 || len(roles) == 0 {
		b.WriteString("_No module capabilities discovered._\n\n")
	} else {
		b.WriteString("| Module |")
		for _, role := range roles {
			fmt.Fprintf(&b, " `%s` |", role)
		}
		b.WriteString("\n| --- |")
		for range roles {
			b.WriteString(" --- |")
		}
		b.WriteString("\n")

		// Map (module, role) -> sorted workflow IDs
		cellIDs := map[string]map[string][]string{}
		for _, w := range cat.Workflows {
			mod := w.Module
			if mod == "" {
				continue
			}
			if cellIDs[mod] == nil {
				cellIDs[mod] = map[string][]string{}
			}
			for _, role := range w.Roles {
				if role == "" {
					continue
				}
				if !slices.Contains(cellIDs[mod][role], w.ID) {
					cellIDs[mod][role] = append(cellIDs[mod][role], w.ID)
				}
			}
		}

		for _, mod := range modules {
			fmt.Fprintf(&b, "| `%s` |", mod)
			for _, role := range roles {
				ids := cellIDs[mod][role]
				sort.Strings(ids)
				if len(ids) == 0 {
					b.WriteString(" — |")
				} else {
					formatted := make([]string, len(ids))
					for i, id := range ids {
						formatted[i] = "`" + id + "`"
					}
					fmt.Fprintf(&b, " %s |", strings.Join(formatted, ", "))
				}
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	// 3. Cross-Role End-to-End Lifecycle Chains
	b.WriteString("## Cross-Role End-to-End Lifecycle Chains\n\n")
	chains := buildLifecycleChains(cat.Workflows)
	if len(chains) == 0 {
		b.WriteString("_No cross-role handoffs declared._\n\n")
	} else {
		for _, chain := range chains {
			fmt.Fprintf(&b, "- %s\n", chain)
		}
		b.WriteString("\n")
	}

	// 4. E2E Coverage & Parity Audit
	b.WriteString("## E2E Coverage & Parity Audit\n\n")
	var uncovered []Spec
	for _, w := range cat.Workflows {
		if w.E2ECoverage != CoverageFull {
			uncovered = append(uncovered, w)
		}
	}
	b.WriteString("### Uncovered Workflows\n\n")
	if len(uncovered) == 0 {
		b.WriteString("All discovered workflows have Full E2E coverage.\n\n")
	} else {
		b.WriteString("| ID | Roles | Coverage | Route | Source |\n")
		b.WriteString("| --- | --- | --- | --- | --- |\n")
		for _, w := range uncovered {
			cov := w.E2ECoverage
			if cov == "" {
				cov = CoverageNone
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | `%s` |\n",
				escapeTableCell(w.ID),
				escapeTableCell(strings.Join(w.Roles, ", ")),
				escapeTableCell(cov),
				formatRouteCell(w),
				escapeTableCell(formatSourceLoc(w.File, w.Line)),
			)
		}
		b.WriteString("\n")
	}

	b.WriteString("### RBAC & Parity Anomalies\n\n")
	if len(cat.Anomalies) == 0 && len(cat.Unannotated) == 0 {
		b.WriteString("No RBAC or parity anomalies detected.\n\n")
	} else {
		for _, a := range cat.Anomalies {
			fmt.Fprintf(&b, "- `%s` (`%s`): %s\n", a.Code, formatSourceLoc(a.File, a.Line), a.Message)
		}
		for _, u := range cat.Unannotated {
			fmt.Fprintf(&b, "- `%s` (`%s`): unannotated %s `%s %s`\n",
				CodeMissingSpec, formatSourceLoc(u.File, u.Line), u.Kind, u.Method, u.Path)
		}
		b.WriteString("\n")
	}

	return []byte(b.String())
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

func coveragePercent(full, total int) float64 {
	if total == 0 {
		return 100
	}
	return float64(full) * 100 / float64(total)
}

func formatRouteCell(w Spec) string {
	if w.Method != "" && w.Path != "" {
		return fmt.Sprintf("`%s %s`", escapeTableCell(w.Method), escapeTableCell(w.Path))
	}
	if w.Path != "" {
		return fmt.Sprintf("`%s`", escapeTableCell(w.Path))
	}
	return "—"
}

func formatRouteDetail(w Spec) string {
	if w.Method != "" && w.Path != "" {
		return fmt.Sprintf("`%s %s`", w.Method, w.Path)
	}
	if w.Path != "" {
		return fmt.Sprintf("`%s`", w.Path)
	}
	return "unspecified"
}

func formatEndpointMarkdown(ep Endpoint) string {
	var parts []string
	if ep.Method != "" && ep.Path != "" {
		parts = append(parts, fmt.Sprintf("`%s %s`", ep.Method, ep.Path))
	} else if ep.Path != "" {
		parts = append(parts, fmt.Sprintf("`%s`", ep.Path))
	}
	if ep.Symbol != "" {
		if len(parts) > 0 {
			parts = append(parts, fmt.Sprintf("(`%s`)", ep.Symbol))
		} else {
			parts = append(parts, fmt.Sprintf("`%s`", ep.Symbol))
		}
	}
	if ep.Step != "" {
		parts = append(parts, "— "+ep.Step)
	}
	loc := formatSourceLoc(ep.File, ep.Line)
	if loc == "" {
		loc = formatSourceLoc(ep.HandlerFile, ep.HandlerLine)
	}
	if loc != "" {
		parts = append(parts, fmt.Sprintf("(`%s`)", loc))
	}
	if len(parts) == 0 {
		return "connected view"
	}
	return strings.Join(parts, " ")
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

func escapeTableCell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", `\|`), "\n", " ")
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
