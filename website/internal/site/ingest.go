package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/cicadalabsmv/cicadel/contrib/staticsite/markdown"
	"gorm.io/gorm"
)

var (
	reVersionName = regexp.MustCompile(`^(?:dev|[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:-[a-zA-Z0-9.]+)?)$`)
	reGitSHA      = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

var (
	sourceFolders = []string{"docs", "contrib", "examples"}
	rootSources   = []string{"README.md", "CHANGELOG.md", "SECURITY.md", "website/README.md"}
)

type versionManifestEntry struct {
	Name string  `json:"name"`
	Ref  *string `json:"ref"`
}

type navGroupJSON struct {
	Slug        string        `json:"slug"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Audience    string        `json:"audience"`
	Pages       []navPageJSON `json:"pages"`
}

type navPageJSON struct {
	Source string `json:"source"`
	Title  string `json:"title"`
	Slug   string `json:"slug"`
}

type benchmarksJSON struct {
	Speed []struct {
		Name   string  `json:"name"`
		Config string  `json:"config"`
		RPS    float64 `json:"rps"`
		P95    float64 `json:"p95"`
	} `json:"speed"`
}

type cicadaJSON struct {
	Cols  int    `json:"cols"`
	Rows  int    `json:"rows"`
	Art   string `json:"art"`
	Shell string `json:"shell"`
}

type showcaseJSON struct {
	Model     string `json:"model"`
	Migration string `json:"migration"`
	Job       string `json:"job"`
	Component string `json:"component"`
	Test      string `json:"test"`
}

type llmManifestEntry struct {
	Source string `json:"source"`
	URL    string `json:"url"`
}

// Ingest reads all configured versions, navigation, Markdown guides,
// supplemental sources, SVG diagrams, benchmarks, Cicada ASCII art, and
// showcase snippets from repoRoot and websiteDir, then atomically replaces the
// site tables in db inside a single transaction.
func Ingest(ctx context.Context, db *gorm.DB, repoRoot, websiteDir string) error {
	rawVersions, err := os.ReadFile(filepath.Join(websiteDir, "versions.json"))
	if err != nil {
		return fmt.Errorf("ingest: read versions.json: %w", err)
	}
	var manifest []versionManifestEntry
	if err := json.Unmarshal(rawVersions, &manifest); err != nil {
		return fmt.Errorf("ingest: parse versions.json: %w", err)
	}
	if len(manifest) == 0 {
		return errors.New("ingest: versions.json must contain at least one version")
	}

	rawBench, err := os.ReadFile(filepath.Join(websiteDir, "data", "benchmarks.json"))
	if err != nil {
		return fmt.Errorf("ingest: read benchmarks.json: %w", err)
	}
	var bench benchmarksJSON
	if err := json.Unmarshal(rawBench, &bench); err != nil {
		return fmt.Errorf("ingest: parse benchmarks.json: %w", err)
	}

	rawCicada, err := os.ReadFile(filepath.Join(websiteDir, "data", "cicada.json"))
	if err != nil {
		return fmt.Errorf("ingest: read cicada.json: %w", err)
	}
	var cicada cicadaJSON
	if err := json.Unmarshal(rawCicada, &cicada); err != nil {
		return fmt.Errorf("ingest: parse cicada.json: %w", err)
	}

	rawShowcase, err := os.ReadFile(filepath.Join(websiteDir, "data", "showcase.json"))
	if err != nil {
		return fmt.Errorf("ingest: read showcase.json: %w", err)
	}
	var showcase showcaseJSON
	if err := json.Unmarshal(rawShowcase, &showcase); err != nil {
		return fmt.Errorf("ingest: parse showcase.json: %w", err)
	}

	// Pre-render the 5 Chroma-highlighted showcase blocks.
	showcaseBlocks := map[string]string{}
	for _, item := range []struct {
		key, file, lang, code string
	}{
		{"model", "apps/tasks/models.go", "go", showcase.Model},
		{"migration", "migrations/00001_initial.sql", "sql", showcase.Migration},
		{"job", "apps/tasks/jobs.go", "go", showcase.Job},
		{"component", "components_task_card.templ", "go", showcase.Component},
		{"test", "apps/tasks/app_test.go", "go", showcase.Test},
	} {
		rendered, hErr := highlightShowcaseBlock(item.file, item.lang, item.code)
		if hErr != nil {
			return fmt.Errorf("ingest: highlight showcase %s: %w", item.key, hErr)
		}
		showcaseBlocks[item.key] = rendered
	}
	showcaseBlocksJSON, err := json.Marshal(showcaseBlocks)
	if err != nil {
		return err
	}

	reader := &repoReader{
		repoRoot:   repoRoot,
		websiteDir: websiteDir,
		dirCache:   map[string]bool{},
	}

	// Validate versions and preload diagrams for all versions first so
	// fallback to "dev" diagrams works regardless of manifest order.
	diagramsByVersion := map[string]map[string]string{}
	var diagramRows []DiagramAsset
	for _, v := range manifest {
		if !reVersionName.MatchString(v.Name) {
			return fmt.Errorf("ingest: invalid version name %q", v.Name)
		}
		ref := ""
		if v.Ref != nil {
			ref = *v.Ref
		}
		if v.Name != "dev" && !reGitSHA.MatchString(ref) {
			return fmt.Errorf("ingest: release version %q requires immutable 40-character commit SHA", v.Name)
		}
		diags, dErr := reader.readDiagrams(ctx, ref)
		if dErr != nil {
			return fmt.Errorf("ingest: load diagrams for %s: %w", v.Name, dErr)
		}
		diagramsByVersion[v.Name] = diags
		names := make([]string, 0, len(diags))
		for n := range diags {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			diagramRows = append(diagramRows, DiagramAsset{
				Version: v.Name,
				Name:    n,
				SVG:     diags[n],
			})
		}
	}

	var (
		versionRows []DocVersion
		groupRows   []NavGroup
		pageRows    []DocPage
		sourceRows  []DocSource
		devLLMsTxt  string
		devLLMsFull string
	)

	for verPos, v := range manifest {
		name := v.Name
		ref := ""
		if v.Ref != nil {
			ref = *v.Ref
		}
		refOrMain := ref
		if refOrMain == "" {
			refOrMain = "main"
		}

		navRaw, err := reader.readFile(ctx, "website/data/navigation.json", ref)
		if err != nil {
			return fmt.Errorf("ingest: read navigation.json for %s: %w", name, err)
		}
		var nav []navGroupJSON
		if err := json.Unmarshal([]byte(navRaw), &nav); err != nil {
			return fmt.Errorf("ingest: parse navigation.json for %s: %w", name, err)
		}
		for gi := range nav {
			nav[gi].Slug = strings.ToLower(nav[gi].Slug)
			if nav[gi].Audience == "" {
				if nav[gi].Slug == "internals" {
					nav[gi].Audience = "framework"
				} else {
					nav[gi].Audience = "application"
				}
			}
			for pi := range nav[gi].Pages {
				nav[gi].Pages[pi].Slug = strings.ToLower(nav[gi].Pages[pi].Slug)
			}
		}

		prefix := "/en/" + name + "/"
		sources, err := reader.documentationSources(ctx, ref)
		if err != nil {
			return fmt.Errorf("ingest: discover sources for %s: %w", name, err)
		}
		sourceSet := make(map[string]bool, len(sources))
		for _, s := range sources {
			sourceSet[s] = true
		}

		routes := make(map[string]string)
		for _, g := range nav {
			for _, p := range g.Pages {
				routes[p.Source] = prefix + g.Slug + "/" + p.Slug + "/"
			}
		}
		mdRoutes := make(map[string]string, len(sources))
		htmlRoutes := make(map[string]string, len(sources))
		for _, s := range sources {
			if r, ok := routes[s]; ok {
				mdRoutes[s] = siteBaseURL + r + "index.md"
				htmlRoutes[s] = r
			} else {
				u := siteBaseURL + prefix + "sources/" + s
				mdRoutes[s] = u
				htmlRoutes[s] = u
			}
		}

		appSources := make(map[string]bool)
		for _, g := range nav {
			if g.Audience == "application" {
				for _, p := range g.Pages {
					appSources[p.Source] = true
				}
			}
		}
		if rawAppSrc, appErr := reader.readFile(ctx, "website/data/application-sources.json", ref); appErr == nil {
			var extraApp []string
			if err := json.Unmarshal([]byte(rawAppSrc), &extraApp); err != nil {
				return fmt.Errorf("ingest: parse application-sources.json for %s: %w", name, err)
			}
			for _, s := range extraApp {
				appSources[s] = true
			}
		}
		for s := range appSources {
			if !sourceSet[s] {
				return fmt.Errorf("ingest: application manifest for %s references missing documentation %q", name, s)
			}
		}

		isDir := func(p string) bool { return reader.isDirectory(ctx, p, ref) }
		versionText := func(src string) (string, error) {
			txt, rErr := reader.readFile(ctx, src, ref)
			if rErr != nil {
				return "", rErr
			}
			txt = strings.ReplaceAll(txt, "\r\n", "\n")
			return strings.ReplaceAll(txt, siteBaseURL+"/en/dev/", siteBaseURL+prefix), nil
		}

		titles := make(map[string]string, len(sources))
		exportedMD := make(map[string]string, len(sources))
		for _, s := range sources {
			txt, rErr := versionText(s)
			if rErr != nil {
				return fmt.Errorf("ingest: read %s for %s: %w", s, name, rErr)
			}
			if m := reHeadingLine.FindStringSubmatch(txt); len(m) == 2 {
				titles[s] = m[1]
			} else {
				titles[s] = s
			}
			mdText := rewriteLinks(txt, s, mdRoutes, ref, isDir, "source")
			exportedMD[s] = mdText
			if _, inNav := routes[s]; !inNav {
				aud := "framework"
				if appSources[s] {
					aud = "application"
				}
				sourceRows = append(sourceRows, DocSource{
					Version:    name,
					SourcePath: s,
					Title:      titles[s],
					Audience:   aud,
					ExportMD:   mdText,
				})
			}
		}

		overviewLines := []string{
			fmt.Sprintf("# Cicadel application documentation (%s)", name),
			"",
			"Build applications with Cicadel.",
			"",
		}

		globalPos := 0
		for gi, g := range nav {
			sectionLines := []string{"# " + g.Title, "", g.Description, ""}
			for pi, p := range g.Pages {
				txt, rErr := versionText(p.Source)
				if rErr != nil {
					return fmt.Errorf("ingest: read guide %s for %s: %w", p.Source, name, rErr)
				}
				bodyMD := reFirstH1.ReplaceAllString(txt, "")
				rewrittenBody := rewriteLinks(bodyMD, p.Source, htmlRoutes, ref, isDir, "keep")
				rendered, mdErr := renderGuideMarkdown(rewrittenBody, name, p.Source, diagramsByVersion)
				if mdErr != nil {
					return fmt.Errorf("ingest: render %s for %s: %w", p.Source, name, mdErr)
				}
				plain := markdown.PlainText(rewrittenBody)
				urlPath := prefix + g.Slug + "/" + p.Slug + "/"
				pageRows = append(pageRows, DocPage{
					Version:       name,
					GroupSlug:     g.Slug,
					GroupTitle:    g.Title,
					Slug:          p.Slug,
					Title:         p.Title,
					Source:        p.Source,
					SourceRef:     refOrMain,
					Audience:      g.Audience,
					Position:      globalPos,
					GroupPosition: pi,
					URLPath:       urlPath,
					BodyHTML:      rendered.HTML,
					TOCHTML:       rendered.TOCHTML,
					PlainText:     plain,
					ExportMD:      exportedMD[p.Source],
				})
				globalPos++
				sectionLines = append(sectionLines, fmt.Sprintf("- [%s](%s): Source: `%s`.", p.Title, mdRoutes[p.Source], p.Source))
			}

			sectionMD := strings.Join(sectionLines, "\n") + "\n"
			groupRows = append(groupRows, NavGroup{
				Version:     name,
				Slug:        g.Slug,
				Title:       g.Title,
				Description: g.Description,
				Audience:    g.Audience,
				Position:    gi,
				SectionMD:   sectionMD,
			})
			if g.Audience == "application" {
				overviewLines = append(overviewLines, "## "+g.Title, "")
				overviewLines = append(overviewLines, sectionLines[4:]...)
				overviewLines = append(overviewLines, "")
			}
		}

		overviewMD := strings.Join(overviewLines, "\n") + "\n"

		buildAudienceExports := func(audience string) (txt, full, manifestJSON string, err error) {
			var selected []string
			for _, s := range sources {
				if appSources[s] == (audience == "application") {
					selected = append(selected, s)
				}
			}
			outPrefix := prefix
			purpose := "Build applications using Cicadel. Start with the tutorial and fetch individual Markdown guides as needed."
			if audience == "framework" {
				outPrefix = prefix + "framework/"
				purpose = "Framework philosophy, implementation reports and contributor material. This is separate from the application-development guides."
			}
			verNote := fmt.Sprintf("Sources are frozen at `%s`.", ref)
			if name == "dev" {
				verNote = "Development APIs may change."
			}
			indexLines := []string{
				fmt.Sprintf("# Cicadel %s %s documentation", name, audience),
				"",
				"> " + purpose,
				"",
				fmt.Sprintf("Version: **%s**. %s", name, verNote),
				"",
				"## Full bundle",
				"",
				fmt.Sprintf("- [Complete %s documentation](%s%sllms-full.txt): All documents in this audience.", audience, siteBaseURL, outPrefix),
				"",
			}
			included := map[string]bool{}
			for _, g := range nav {
				if g.Audience != audience {
					continue
				}
				indexLines = append(indexLines, "## "+g.Title, "")
				for _, p := range g.Pages {
					indexLines = append(indexLines, fmt.Sprintf("- [%s](%s): Source: `%s`.", p.Title, mdRoutes[p.Source], p.Source))
					included[p.Source] = true
				}
				indexLines = append(indexLines, "")
			}
			var extra []string
			for _, s := range selected {
				if !included[s] {
					extra = append(extra, s)
				}
			}
			if len(extra) > 0 {
				indexLines = append(indexLines, "## Additional references", "")
				for _, s := range extra {
					indexLines = append(indexLines, fmt.Sprintf("- [%s](%s): Source: `%s`.", titles[s], mdRoutes[s], s))
				}
			}
			if audience == "application" {
				indexLines = append(indexLines, "", "## Separate framework material", "",
					fmt.Sprintf("- [Framework index](%s%sframework/llms.txt): Read only for framework design or contribution work.", siteBaseURL, prefix))
			} else {
				indexLines = append(indexLines, "", "## Application development", "",
					fmt.Sprintf("- [Application index](%s%sllms.txt): Guides for building applications using Cicadel.", siteBaseURL, prefix))
			}

			refLabel := ref
			if refLabel == "" {
				refLabel = "development checkout"
			}
			bundleLines := []string{
				fmt.Sprintf("# Cicadel %s: complete %s documentation", name, audience),
				"",
				purpose,
				"",
				fmt.Sprintf("Source: %s.", refLabel),
				"",
			}
			entries := make([]llmManifestEntry, 0, len(selected))
			for _, s := range selected {
				bundleLines = append(bundleLines,
					"---",
					"",
					fmt.Sprintf("Source: `%s`", s),
					fmt.Sprintf("Markdown: %s", mdRoutes[s]),
					"",
					exportedMD[s],
					"",
				)
				entries = append(entries, llmManifestEntry{Source: s, URL: mdRoutes[s]})
			}
			rawManifest, mErr := json.MarshalIndent(entries, "", "  ")
			if mErr != nil {
				return "", "", "", mErr
			}
			return strings.Join(indexLines, "\n") + "\n", strings.Join(bundleLines, "\n"), string(rawManifest) + "\n", nil
		}

		appTxt, appFull, appManifest, err := buildAudienceExports("application")
		if err != nil {
			return err
		}
		fwTxt, fwFull, fwManifest, err := buildAudienceExports("framework")
		if err != nil {
			return err
		}

		if name == "dev" {
			devLLMsTxt = appTxt
			devLLMsFull = appFull
		}

		versionRows = append(versionRows, DocVersion{
			Name:                name,
			Ref:                 ref,
			Position:            verPos,
			OverviewMD:          overviewMD,
			AppLLMsTxt:          appTxt,
			AppLLMsFullTxt:      appFull,
			AppLLMsManifestJSON: appManifest,
			FwLLMsTxt:           fwTxt,
			FwLLMsFullTxt:       fwFull,
			FwLLMsManifestJSON:  fwManifest,
		})
	}

	var verLinks []string
	for _, v := range manifest {
		verLinks = append(verLinks, fmt.Sprintf("- [%s](%s/en/%s/llms.txt): Documentation index for %s.", v.Name, siteBaseURL, v.Name, v.Name))
	}
	rootLLMsTxt := devLLMsTxt + "\n## Documentation versions\n\n" + strings.Join(verLinks, "\n") + "\n"

	benchRows := make([]BenchmarkRow, 0, len(bench.Speed))
	for i, r := range bench.Speed {
		benchRows = append(benchRows, BenchmarkRow{
			Position: i,
			Name:     r.Name,
			Config:   r.Config,
			RPS:      r.RPS,
			P95:      r.P95,
		})
	}

	settingsRows := []SiteSetting{
		{Key: "cicada_json", Value: string(rawCicada)},
		{Key: "showcase_blocks_json", Value: string(showcaseBlocksJSON)},
		{Key: "root_llms_txt", Value: rootLLMsTxt},
		{Key: "root_llms_full_txt", Value: devLLMsFull},
	}

	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tables := []string{
			"site_doc_pages",
			"site_doc_sources",
			"site_nav_groups",
			"site_diagram_assets",
			"site_benchmark_rows",
			"site_settings",
			"site_doc_versions",
		}
		for _, tbl := range tables {
			if err := tx.Exec("DELETE FROM " + tbl).Error; err != nil {
				return fmt.Errorf("ingest: clear %s: %w", tbl, err)
			}
		}
		if len(versionRows) > 0 {
			if err := tx.Create(&versionRows).Error; err != nil {
				return fmt.Errorf("ingest: insert versions: %w", err)
			}
		}
		if len(groupRows) > 0 {
			if err := tx.Create(&groupRows).Error; err != nil {
				return fmt.Errorf("ingest: insert nav groups: %w", err)
			}
		}
		if len(pageRows) > 0 {
			if err := tx.CreateInBatches(&pageRows, 50).Error; err != nil {
				return fmt.Errorf("ingest: insert pages: %w", err)
			}
		}
		if len(sourceRows) > 0 {
			if err := tx.CreateInBatches(&sourceRows, 50).Error; err != nil {
				return fmt.Errorf("ingest: insert sources: %w", err)
			}
		}
		if len(diagramRows) > 0 {
			if err := tx.Create(&diagramRows).Error; err != nil {
				return fmt.Errorf("ingest: insert diagrams: %w", err)
			}
		}
		if len(benchRows) > 0 {
			if err := tx.Create(&benchRows).Error; err != nil {
				return fmt.Errorf("ingest: insert benchmarks: %w", err)
			}
		}
		if len(settingsRows) > 0 {
			if err := tx.Create(&settingsRows).Error; err != nil {
				return fmt.Errorf("ingest: insert settings: %w", err)
			}
		}
		return nil
	})
}

type repoReader struct {
	repoRoot   string
	websiteDir string
	dirCache   map[string]bool
}

func (r *repoReader) readFile(ctx context.Context, relPath, ref string) (string, error) {
	if ref != "" {
		cmd := exec.CommandContext(ctx, "git", "show", ref+":"+relPath)
		cmd.Dir = r.repoRoot
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git show %s:%s: %w", ref, relPath, err)
		}
		return string(out), nil
	}
	full := filepath.Join(r.repoRoot, filepath.FromSlash(relPath))
	if strings.HasPrefix(relPath, "website/") && r.websiteDir != "" {
		candidate := filepath.Join(r.websiteDir, filepath.FromSlash(strings.TrimPrefix(relPath, "website/")))
		if _, err := os.Stat(candidate); err == nil {
			full = candidate
		}
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *repoReader) documentationSources(ctx context.Context, ref string) ([]string, error) {
	seen := map[string]bool{}
	isAllowed := func(p string) bool {
		if !strings.HasSuffix(p, ".md") {
			return false
		}
		for _, f := range sourceFolders {
			if strings.HasPrefix(p, f+"/") {
				return true
			}
		}
		for _, rs := range rootSources {
			if p == rs {
				return true
			}
		}
		return false
	}

	if ref != "" {
		cmd := exec.CommandContext(ctx, "git", "ls-tree", "-r", "--name-only", ref)
		cmd.Dir = r.repoRoot
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git ls-tree %s: %w", ref, err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			p := strings.TrimSpace(line)
			if isAllowed(p) {
				seen[p] = true
			}
		}
	} else {
		for _, folder := range sourceFolders {
			base := filepath.Join(r.repoRoot, folder)
			if _, err := os.Stat(base); err != nil {
				continue
			}
			err := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if d.IsDir() {
					return nil
				}
				if strings.HasSuffix(d.Name(), ".md") {
					rel, relErr := filepath.Rel(r.repoRoot, p)
					if relErr != nil {
						return relErr
					}
					slash := filepath.ToSlash(rel)
					if isAllowed(slash) {
						seen[slash] = true
					}
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		for _, rs := range rootSources {
			full := filepath.Join(r.repoRoot, filepath.FromSlash(rs))
			if strings.HasPrefix(rs, "website/") && r.websiteDir != "" {
				full = filepath.Join(r.websiteDir, filepath.FromSlash(strings.TrimPrefix(rs, "website/")))
			}
			if info, err := os.Stat(full); err == nil && !info.IsDir() {
				seen[rs] = true
			}
		}
	}

	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

func (r *repoReader) readDiagrams(ctx context.Context, ref string) (map[string]string, error) {
	result := map[string]string{}
	if ref != "" {
		cmd := exec.CommandContext(ctx, "git", "ls-tree", "-r", "--name-only", ref, "docs/diagrams")
		cmd.Dir = r.repoRoot
		out, err := cmd.Output()
		if err != nil {
			return result, nil
		}
		for _, line := range strings.Split(string(out), "\n") {
			p := strings.TrimSpace(line)
			if !strings.HasSuffix(p, ".svg") {
				continue
			}
			content, rErr := r.readFile(ctx, p, ref)
			if rErr != nil {
				return nil, rErr
			}
			name := strings.TrimSuffix(path.Base(p), ".svg")
			result[name] = content
		}
		return result, nil
	}

	matches, err := filepath.Glob(filepath.Join(r.repoRoot, "docs", "diagrams", "*.svg"))
	if err != nil {
		return nil, err
	}
	for _, m := range matches {
		b, rErr := os.ReadFile(m)
		if rErr != nil {
			return nil, rErr
		}
		name := strings.TrimSuffix(filepath.Base(m), ".svg")
		result[name] = string(b)
	}
	return result, nil
}

func (r *repoReader) isDirectory(ctx context.Context, relPath, ref string) bool {
	key := ref + ":" + relPath
	if v, ok := r.dirCache[key]; ok {
		return v
	}
	var isDir bool
	if ref != "" {
		cmd := exec.CommandContext(ctx, "git", "cat-file", "-t", ref+":"+relPath)
		cmd.Dir = r.repoRoot
		out, err := cmd.Output()
		isDir = err == nil && strings.TrimSpace(string(out)) == "tree"
	} else {
		info, err := os.Stat(filepath.Join(r.repoRoot, filepath.FromSlash(relPath)))
		isDir = err == nil && info.IsDir()
	}
	r.dirCache[key] = isDir
	return isDir
}
