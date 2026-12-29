package site

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	stdhtml "html"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type handlers struct {
	db        *gorm.DB
	staticDir string
	renderer  ui.Renderer
}

func newHandlers(db *gorm.DB, staticDir string) *handlers {
	return &handlers{
		db:        db,
		staticDir: staticDir,
		renderer:  ui.Renderer{MaxBytes: 8 << 20},
	}
}

func (h *handlers) loadVersions(ctx context.Context) ([]DocVersion, error) {
	var versions []DocVersion
	err := h.db.WithContext(ctx).Order("position ASC, name ASC").Find(&versions).Error
	return versions, err
}

func (h *handlers) buildShell(ctx context.Context, version, audience, currentURL, currentGroup, currentSource string) (ShellProps, error) {
	if version == "" {
		version = "dev"
	}
	if audience == "" {
		audience = "application"
	}

	versions, err := h.loadVersions(ctx)
	if err != nil {
		return ShellProps{}, err
	}

	sourceTargets := map[string]string{}
	if currentSource != "" {
		var matches []DocPage
		if err := h.db.WithContext(ctx).
			Select("version, url_path").
			Where("source = ?", currentSource).
			Find(&matches).Error; err != nil {
			return ShellProps{}, err
		}
		for _, m := range matches {
			sourceTargets[m.Version] = m.URLPath
		}
	}

	var verOpts []VersionOption
	for _, v := range versions {
		lbl := "v" + v.Name
		if v.Name == "dev" {
			lbl = "dev"
		}
		target := "/en/" + v.Name + "/"
		if u, ok := sourceTargets[v.Name]; ok && u != "" {
			target = u
		}
		verOpts = append(verOpts, VersionOption{
			Name:     v.Name,
			Label:    lbl,
			URL:      target,
			Selected: v.Name == version,
		})
	}

	var groups []NavGroup
	if err := h.db.WithContext(ctx).
		Where("version = ?", version).
		Order("position ASC").
		Find(&groups).Error; err != nil {
		return ShellProps{}, err
	}
	var pages []DocPage
	if err := h.db.WithContext(ctx).
		Select("group_slug, title, url_path, group_position").
		Where("version = ?", version).
		Order("position ASC").
		Find(&pages).Error; err != nil {
		return ShellProps{}, err
	}

	pagesByGroup := make(map[string][]NavPageView, len(groups))
	for _, pg := range pages {
		pagesByGroup[pg.GroupSlug] = append(pagesByGroup[pg.GroupSlug], NavPageView{
			Title:   pg.Title,
			URL:     pg.URLPath,
			Current: pg.URLPath == currentURL,
		})
	}

	navViews := make([]NavGroupView, 0, len(groups))
	for _, g := range groups {
		isCurrentGroup := currentGroup != "" && currentGroup == g.Title
		open := isCurrentGroup || (g.Audience != "framework" && audience != "framework")
		navViews = append(navViews, NavGroupView{
			Slug:     g.Slug,
			Title:    g.Title,
			Audience: g.Audience,
			Open:     open,
			Pages:    pagesByGroup[g.Slug],
		})
	}

	llmPrefix := "/en/" + version + "/"
	if audience == "framework" {
		llmPrefix += "framework/"
	}

	return ShellProps{
		Version:      version,
		Audience:     audience,
		RelPermalink: currentURL,
		CanonicalURL: siteBaseURL + currentURL,
		LLMPrefix:    llmPrefix,
		Versions:     verOpts,
		NavGroups:    navViews,
	}, nil
}

func (h *handlers) renderShell(w http.ResponseWriter, r *http.Request, status int, shell ShellProps, body ui.Content) {
	if err := h.renderer.HTML(r.Context(), w, status, ui.Fragment(shellPage(shell, body))); err != nil {
		if !ui.Committed(err) {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		}
	}
}

func (h *handlers) getSetting(ctx context.Context, key string) (string, error) {
	var row SiteSetting
	if err := h.db.WithContext(ctx).Where("key = ?", key).First(&row).Error; err != nil {
		return "", err
	}
	return row.Value, nil
}

func (h *handlers) Root(w http.ResponseWriter, r *http.Request) {
	shell, err := h.buildShell(r.Context(), "dev", "application", "/", "", "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shell.Title = "Cicadel documentation"
	shell.BodyClass = "is-section"
	body := sectionBody(SectionProps{
		Version:   "dev",
		Title:     "Cicadel documentation",
		IntroHTML: `<p><a href="/en/dev/">Open development documentation</a>.</p>`,
		Cards:     []CardLink{{Title: "Documentation versions", URL: "/en/"}},
	})
	h.renderShell(w, r, http.StatusOK, shell, ui.Fragment(body))
}

func (h *handlers) EnIndex(w http.ResponseWriter, r *http.Request) {
	versions, err := h.loadVersions(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shell, err := h.buildShell(r.Context(), "dev", "application", "/en/", "", "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shell.Title = "Documentation versions"
	shell.BodyClass = "is-section"
	cards := make([]CardLink, 0, len(versions))
	for _, v := range versions {
		lbl := "Cicadel v" + v.Name + " documentation"
		if v.Name == "dev" {
			lbl = "Cicadel dev documentation"
		}
		cards = append(cards, CardLink{
			Title: lbl,
			URL:   "/en/" + v.Name + "/",
		})
	}
	body := sectionBody(SectionProps{
		Version: "dev",
		Title:   "Documentation versions",
		Cards:   cards,
	})
	h.renderShell(w, r, http.StatusOK, shell, ui.Fragment(body))
}

func (h *handlers) VersionOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	version := urls.Param(r, "version")
	var ver DocVersion
	if err := h.db.WithContext(ctx).Where("name = ?", version).First(&ver).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	rawCicada, err := h.getSetting(ctx, "cicada_json")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var cicada cicadaJSON
	if err := json.Unmarshal([]byte(rawCicada), &cicada); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	rawBlocks, err := h.getSetting(ctx, "showcase_blocks_json")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var blocks map[string]string
	if err := json.Unmarshal([]byte(rawBlocks), &blocks); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var benchRows []BenchmarkRow
	if err := h.db.WithContext(ctx).Order("position ASC").Find(&benchRows).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var peakRPS, djangoRPS float64
	if len(benchRows) > 0 {
		peakRPS = benchRows[0].RPS
	}
	for _, b := range benchRows {
		if b.Name == "Vanilla Django" {
			djangoRPS = b.RPS
			break
		}
	}
	benchViews := make([]BenchmarkRowView, 0, len(benchRows))
	for _, b := range benchRows {
		mult := "1.0"
		if djangoRPS > 0 && b.Name == "Cicadel" {
			mult = fmt.Sprintf("%.1f", b.RPS/djangoRPS)
		}
		size := 0.0
		if peakRPS > 0 {
			size = b.RPS / peakRPS
		}
		benchViews = append(benchViews, BenchmarkRowView{
			Name:        b.Name,
			Config:      b.Config,
			Highlighted: b.Name == "Cicadel",
			Multiplier:  mult,
			Size:        size,
			RPSLabel:    formatIntComma(b.RPS),
			P95Label:    fmt.Sprintf("%.2f", b.P95),
		})
	}

	steps := []ShowcaseStepView{
		{ID: "structure", Number: "01", Name: "Structure & migrations", Selected: true, TabIndex: "0", CodeHTML: blocks["model"]},
		{ID: "jobs", Number: "02", Name: "Background jobs", Selected: false, TabIndex: "-1", CodeHTML: blocks["job"]},
		{ID: "ui", Number: "03", Name: "Reactive UI", Selected: false, TabIndex: "-1", CodeHTML: blocks["component"]},
		{ID: "testing", Number: "04", Name: "Built-in testing", Selected: false, TabIndex: "-1", CodeHTML: blocks["test"]},
	}

	rel := "/en/" + version + "/"
	shell, err := h.buildShell(ctx, version, "application", rel, "", "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shell.Title = "Cicadel documentation"
	shell.BodyClass = "is-home"
	shell.IsOverview = true
	shell.HasMarkdownAlt = true

	workflowsURL := "/en/" + version + "/topics/testing/"
	var workflowsCount int64
	if err := h.db.WithContext(ctx).
		Model(&DocPage{}).
		Where("version = ? AND group_slug = ? AND slug = ?", version, "topics", "workflows-and-e2e").
		Count(&workflowsCount).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hasWorkflowsGuide := workflowsCount > 0
	if hasWorkflowsGuide {
		workflowsURL = "/en/" + version + "/topics/workflows-and-e2e/"
	}

	home := homeBody(HomeProps{
		Version:           version,
		WorkflowsURL:      workflowsURL,
		HasWorkflowsGuide: hasWorkflowsGuide,
		CicadaCols:        cicada.Cols,
		CicadaArt:         cicada.Art,
		CicadaShell:       cicada.Shell,
		ShowcaseSteps:     steps,
		MigrationBlock:    blocks["migration"],
		Benchmarks:        benchViews,
	})
	h.renderShell(w, r, http.StatusOK, shell, ui.Fragment(home))
}

func (h *handlers) GroupList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	version := urls.Param(r, "version")
	groupSlug := urls.Param(r, "group")

	var group NavGroup
	if err := h.db.WithContext(ctx).Where("version = ? AND slug = ?", version, groupSlug).First(&group).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var pages []DocPage
	if err := h.db.WithContext(ctx).
		Select("title, url_path").
		Where("version = ? AND group_slug = ?", version, groupSlug).
		Order("group_position ASC").
		Find(&pages).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	cards := make([]CardLink, 0, len(pages))
	for _, p := range pages {
		cards = append(cards, CardLink{Title: p.Title, URL: p.URLPath})
	}

	rel := "/en/" + version + "/" + groupSlug + "/"
	shell, err := h.buildShell(ctx, version, group.Audience, rel, group.Title, "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shell.Title = group.Title
	shell.BodyClass = "is-section"
	shell.HasMarkdownAlt = true

	introHTML := ""
	if strings.TrimSpace(group.Description) != "" {
		introHTML = "<p>" + stdhtml.EscapeString(group.Description) + "</p>"
	}
	body := sectionBody(SectionProps{
		Version:   version,
		Title:     group.Title,
		IntroHTML: introHTML,
		Cards:     cards,
	})
	h.renderShell(w, r, http.StatusOK, shell, ui.Fragment(body))
}

func (h *handlers) GuidePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	version := urls.Param(r, "version")
	groupSlug := urls.Param(r, "group")
	slug := urls.Param(r, "slug")

	var page DocPage
	if err := h.db.WithContext(ctx).
		Where("version = ? AND group_slug = ? AND slug = ?", version, groupSlug, slug).
		First(&page).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Flatten this audience's pages in navigation order for prev/next pager.
	var audiencePages []DocPage
	if err := h.db.WithContext(ctx).
		Select("title, url_path").
		Where("version = ? AND audience = ?", version, page.Audience).
		Order("position ASC").
		Find(&audiencePages).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var prevLink, nextLink *PagerLink
	for i, ap := range audiencePages {
		if ap.URLPath == page.URLPath {
			if i > 0 {
				prevLink = &PagerLink{Title: audiencePages[i-1].Title, URL: audiencePages[i-1].URLPath}
			}
			if i+1 < len(audiencePages) {
				nextLink = &PagerLink{Title: audiencePages[i+1].Title, URL: audiencePages[i+1].URLPath}
			}
			break
		}
	}

	shell, err := h.buildShell(ctx, version, page.Audience, page.URLPath, page.GroupTitle, page.Source)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shell.Title = page.Title
	shell.BodyClass = "is-page"
	shell.HasMarkdownAlt = true

	body := guideBody(GuideProps{
		Version:      version,
		GroupTitle:   page.GroupTitle,
		Title:        page.Title,
		RelPermalink: page.URLPath,
		Source:       page.Source,
		SourceRef:    page.SourceRef,
		BodyHTML:     page.BodyHTML,
		TOCHTML:      page.TOCHTML,
		Prev:         prevLink,
		Next:         nextLink,
	})
	h.renderShell(w, r, http.StatusOK, shell, ui.Fragment(body))
}

func (h *handlers) NotFoundPage(w http.ResponseWriter, r *http.Request) {
	shell, err := h.buildShell(r.Context(), "dev", "application", "/404.html", "", "")
	if err != nil {
		http.Error(w, "404 page not found", http.StatusNotFound)
		return
	}
	shell.Title = "404 Page not found"
	shell.BodyClass = "is-section"
	h.renderShell(w, r, http.StatusNotFound, shell, ui.Fragment(notFoundBody()))
}

// NotFoundOrStatic serves files from website/static/ when running live in
// development (go run . runserver), falling back to the styled 404 page.
func (h *handlers) NotFoundOrStatic(w http.ResponseWriter, r *http.Request) {
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && h.staticDir != "" {
		cleaned := path.Clean("/" + r.URL.Path)
		rel := strings.TrimPrefix(cleaned, "/")
		if rel != "" && !strings.Contains(rel, "..") && !strings.HasPrefix(path.Base(rel), ".") {
			candidate := filepath.Join(h.staticDir, filepath.FromSlash(rel))
			if absDir, err := filepath.Abs(h.staticDir); err == nil {
				if absCand, err := filepath.Abs(candidate); err == nil {
					if relCheck, err := filepath.Rel(absDir, absCand); err == nil && relCheck != ".." && !strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
						if info, statErr := os.Stat(absCand); statErr == nil && info.Mode().IsRegular() {
							if ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(absCand))); ct != "" {
								w.Header().Set("Content-Type", ct)
							}
							w.Header().Set("X-Content-Type-Options", "nosniff")
							http.ServeFile(w, r, absCand)
							return
						}
					}
				}
			}
		}
	}
	h.NotFoundPage(w, r)
}

type searchIndexEntry struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Version string `json:"version"`
	Text    string `json:"text"`
}

func (h *handlers) SearchIndex(w http.ResponseWriter, r *http.Request) {
	var pages []DocPage
	if err := h.db.WithContext(r.Context()).
		Select("title, url_path, version, plain_text").
		Order("version ASC, position ASC").
		Find(&pages).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	entries := make([]searchIndexEntry, 0, len(pages))
	for _, p := range pages {
		entries = append(entries, searchIndexEntry{
			Title:   p.Title,
			URL:     p.URLPath,
			Version: p.Version,
			Text:    p.PlainText,
		})
	}
	writeBytes(w, http.StatusOK, "application/json; charset=utf-8", mustMarshalJSON(entries))
}

type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc string `xml:"loc"`
}

func (h *handlers) SitemapXML(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	versions, err := h.loadVersions(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var groups []NavGroup
	if err := h.db.WithContext(ctx).Select("version, slug").Order("version ASC, position ASC").Find(&groups).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var pages []DocPage
	if err := h.db.WithContext(ctx).Select("url_path").Order("version ASC, position ASC").Find(&pages).Error; err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	urlsList := []sitemapURL{
		{Loc: siteBaseURL + "/"},
		{Loc: siteBaseURL + "/en/"},
	}
	for _, v := range versions {
		urlsList = append(urlsList, sitemapURL{Loc: siteBaseURL + "/en/" + v.Name + "/"})
	}
	for _, g := range groups {
		urlsList = append(urlsList, sitemapURL{Loc: siteBaseURL + "/en/" + g.Version + "/" + g.Slug + "/"})
	}
	for _, p := range pages {
		urlsList = append(urlsList, sitemapURL{Loc: siteBaseURL + p.URLPath})
	}

	payload := sitemapURLSet{
		Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  urlsList,
	}
	raw, err := xml.Marshal(payload)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := append([]byte(xml.Header), raw...)
	out = append(out, '\n')
	writeBytes(w, http.StatusOK, "application/xml; charset=utf-8", out)
}

func (h *handlers) RootLLMsTxt(w http.ResponseWriter, r *http.Request) {
	v, err := h.getSetting(r.Context(), "root_llms_txt")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeBytes(w, http.StatusOK, "text/plain; charset=utf-8", []byte(v))
}

func (h *handlers) RootLLMsFullTxt(w http.ResponseWriter, r *http.Request) {
	v, err := h.getSetting(r.Context(), "root_llms_full_txt")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeBytes(w, http.StatusOK, "text/plain; charset=utf-8", []byte(v))
}

func (h *handlers) VersionOverviewMD(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "text/markdown; charset=utf-8", []byte(ver.OverviewMD))
}

func (h *handlers) VersionLLMsTxt(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "text/plain; charset=utf-8", []byte(ver.AppLLMsTxt))
}

func (h *handlers) VersionLLMsFullTxt(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "text/plain; charset=utf-8", []byte(ver.AppLLMsFullTxt))
}

func (h *handlers) VersionLLMsManifest(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "application/json; charset=utf-8", []byte(ver.AppLLMsManifestJSON))
}

func (h *handlers) VersionFwLLMsTxt(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "text/plain; charset=utf-8", []byte(ver.FwLLMsTxt))
}

func (h *handlers) VersionFwLLMsFullTxt(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "text/plain; charset=utf-8", []byte(ver.FwLLMsFullTxt))
}

func (h *handlers) VersionFwLLMsManifest(w http.ResponseWriter, r *http.Request) {
	ver, ok := h.mustVersion(w, r)
	if !ok {
		return
	}
	writeBytes(w, http.StatusOK, "application/json; charset=utf-8", []byte(ver.FwLLMsManifestJSON))
}

func (h *handlers) GroupMD(w http.ResponseWriter, r *http.Request) {
	version := urls.Param(r, "version")
	groupSlug := urls.Param(r, "group")
	var group NavGroup
	if err := h.db.WithContext(r.Context()).Where("version = ? AND slug = ?", version, groupSlug).First(&group).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeBytes(w, http.StatusOK, "text/markdown; charset=utf-8", []byte(group.SectionMD))
}

func (h *handlers) GuideMD(w http.ResponseWriter, r *http.Request) {
	version := urls.Param(r, "version")
	groupSlug := urls.Param(r, "group")
	slug := urls.Param(r, "slug")
	if groupSlug == "sources" {
		h.serveSource(w, r, version, slug+"/index.md")
		return
	}
	var page DocPage
	if err := h.db.WithContext(r.Context()).
		Select("export_md").
		Where("version = ? AND group_slug = ? AND slug = ?", version, groupSlug, slug).
		First(&page).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeBytes(w, http.StatusOK, "text/markdown; charset=utf-8", []byte(page.ExportMD))
}

func (h *handlers) SourceFileMD(w http.ResponseWriter, r *http.Request) {
	version := urls.Param(r, "version")
	groupSlug := urls.Param(r, "group")
	file := urls.Param(r, "file")
	if groupSlug != "sources" || file == "" {
		h.NotFoundPage(w, r)
		return
	}
	h.serveSource(w, r, version, file)
}

func (h *handlers) SourceMD(w http.ResponseWriter, r *http.Request) {
	version := urls.Param(r, "version")
	groupSlug := urls.Param(r, "group")
	rest := urls.Param(r, "rest")
	if groupSlug != "sources" || rest == "" {
		h.NotFoundPage(w, r)
		return
	}
	h.serveSource(w, r, version, rest)
}

func (h *handlers) serveSource(w http.ResponseWriter, r *http.Request, version, sourcePath string) {
	var src DocSource
	if err := h.db.WithContext(r.Context()).
		Select("export_md").
		Where("version = ? AND source_path = ?", version, sourcePath).
		First(&src).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeBytes(w, http.StatusOK, "text/markdown; charset=utf-8", []byte(src.ExportMD))
}

func (h *handlers) mustVersion(w http.ResponseWriter, r *http.Request) (DocVersion, bool) {
	version := urls.Param(r, "version")
	var ver DocVersion
	if err := h.db.WithContext(r.Context()).Where("name = ?", version).First(&ver).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			h.NotFoundPage(w, r)
			return DocVersion{}, false
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return DocVersion{}, false
	}
	return ver, true
}

func writeBytes(w http.ResponseWriter, status int, contentType string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func mustMarshalJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("[]")
	}
	return b
}
