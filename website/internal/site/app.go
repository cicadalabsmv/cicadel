package site

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/staticsite"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

// Options configures how the documentation site application is assembled.
type Options struct {
	// RepoRoot is the root of the Cicadel Git repository (defaults to parent of WebsiteDir).
	RepoRoot string
	// WebsiteDir is the website/ directory containing versions.json, data/, and static/.
	WebsiteDir string
	// OutputDir is the default static build destination (defaults to <WebsiteDir>/public).
	OutputDir string
	// DatabaseURL overrides the SQLite database path (defaults to <WebsiteDir>/.cicadel-site.db
	// or DATABASE_URL if set).
	DatabaseURL string
	// UseTempDB creates an isolated temporary SQLite database removed on Close.
	UseTempDB bool
}

// Instance holds the running Cicadel application, static exporter, management
// runner, and database handle.
type Instance struct {
	App        *cicadel.Application
	StaticSite *staticsite.Site
	Manager    *management.Manager
	DB         *gorm.DB
	closeFn    func() error
}

// Close releases the database connection and any temporary resources.
func (i *Instance) Close() error {
	if i == nil || i.closeFn == nil {
		return nil
	}
	return i.closeFn()
}

// ResolvePaths determines websiteDir and repoRoot from opts, environment
// variables, and current working directory.
func ResolvePaths(opts Options) (repoRoot, websiteDir string, err error) {
	websiteDir = strings.TrimSpace(opts.WebsiteDir)
	if websiteDir == "" {
		websiteDir = strings.TrimSpace(os.Getenv("CICADEL_WEBSITE_DIR"))
	}
	repoRoot = strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		repoRoot = strings.TrimSpace(os.Getenv("CICADEL_WEBSITE_REPO_ROOT"))
	}

	if websiteDir == "" {
		if repoRoot != "" {
			websiteDir = filepath.Join(repoRoot, "website")
		} else {
			cwd, wdErr := os.Getwd()
			if wdErr != nil {
				return "", "", wdErr
			}
			if _, statErr := os.Stat(filepath.Join(cwd, "versions.json")); statErr == nil {
				websiteDir = cwd
			} else if _, statErr := os.Stat(filepath.Join(cwd, "website", "versions.json")); statErr == nil {
				websiteDir = filepath.Join(cwd, "website")
			} else {
				websiteDir = cwd
			}
		}
	}
	websiteDir, err = filepath.Abs(websiteDir)
	if err != nil {
		return "", "", err
	}
	if repoRoot == "" {
		repoRoot = filepath.Dir(websiteDir)
	}
	repoRoot, err = filepath.Abs(repoRoot)
	if err != nil {
		return "", "", err
	}
	return repoRoot, websiteDir, nil
}

// Build opens the SQLite database, applies recorded contrib/migrations, ingests
// all versioned docs and assets, and builds the Cicadel Application, static
// site exporter, and management Manager.
func Build(ctx context.Context, opts Options) (*Instance, error) {
	repoRoot, websiteDir, err := ResolvePaths(opts)
	if err != nil {
		return nil, fmt.Errorf("site: resolve paths: %w", err)
	}
	outDir := strings.TrimSpace(opts.OutputDir)
	if outDir == "" {
		outDir = filepath.Join(websiteDir, "public")
	}
	staticDir := filepath.Join(websiteDir, "static")

	var tempDir string
	dsn := strings.TrimSpace(opts.DatabaseURL)
	if dsn == "" && !opts.UseTempDB {
		dsn = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	}
	if dsn == "" {
		if opts.UseTempDB {
			tempDir, err = os.MkdirTemp("", "cicadel-website-db-*")
			if err != nil {
				return nil, fmt.Errorf("site: create temp db dir: %w", err)
			}
			dsn = "sqlite://" + filepath.Join(tempDir, "site.db")
		} else {
			dsn = "sqlite://" + filepath.Join(websiteDir, ".cicadel-site.db")
		}
	}

	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = dsn
	s.AllowedHosts = []string{"cicadel.dev", "localhost", "127.0.0.1"}

	db, err := database.Open(ctx, s)
	if err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, fmt.Errorf("site: open database: %w", err)
	}
	cleanup := func() error {
		closeErr := database.Close(db)
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return closeErr
	}

	if err := ApplyMigrations(ctx, db); err != nil {
		_ = cleanup()
		return nil, err
	}
	if err := Ingest(ctx, db, repoRoot, websiteDir); err != nil {
		_ = cleanup()
		return nil, err
	}

	h := newHandlers(db, staticDir)
	routes := buildRoutes(h)

	migFS, err := MigrationsFS()
	if err != nil {
		_ = cleanup()
		return nil, err
	}

	docsApp := cicadel.App{
		Name:       "docs",
		Routes:     routes,
		Migrations: migFS,
		Models: []cicadel.Model{
			cicadel.ModelOf[DocVersion]("doc_version", "site_doc_versions"),
			cicadel.ModelOf[NavGroup]("nav_group", "site_nav_groups"),
			cicadel.ModelOf[DocPage]("doc_page", "site_doc_pages"),
			cicadel.ModelOf[DocSource]("doc_source", "site_doc_sources"),
			cicadel.ModelOf[DiagramAsset]("diagram_asset", "site_diagram_assets"),
			cicadel.ModelOf[BenchmarkRow]("benchmark_row", "site_benchmark_rows"),
			cicadel.ModelOf[SiteSetting]("site_setting", "site_settings"),
		},
	}

	cfg := staticsite.DefaultConfig()
	cfg.OutputDir = outDir
	cfg.BaseURL = siteBaseURL + "/"
	cfg.DB = db
	cfg.CollectAppStatic = false
	cfg.AllowNoStore = false
	cfg.RequireLoginNotRequired = true
	cfg.CheckFragments = true
	cfg.AssetDirs = []staticsite.AssetDir{{Dir: staticDir}}
	cfg.ErrorPages = []staticsite.ErrorPage{{
		Status:     404,
		SourcePath: "/404.html",
		OutputPath: "404.html",
	}}
	cfg.Params = buildParamProviders(db)

	staticExporter := staticsite.New(nil, cfg)

	app, err := cicadel.New(s, []cicadel.App{docsApp, staticExporter.App()})
	if err != nil {
		_ = cleanup()
		return nil, fmt.Errorf("site: create application: %w", err)
	}
	staticExporter.SetApp(app)

	mgr := &management.Manager{
		App: app,
		DB:  db,
	}

	return &Instance{
		App:        app,
		StaticSite: staticExporter,
		Manager:    mgr,
		DB:         db,
		closeFn: func() error {
			_ = app.Close(context.Background())
			return cleanup()
		},
	}, nil
}

func buildRoutes(h *handlers) []urls.Route {
	pub := func(pattern, name string, fn func(w http.ResponseWriter, r *http.Request)) urls.Route {
		return urls.LoginNotRequired(urls.Path("GET", pattern, name, http.HandlerFunc(fn)))
	}
	return []urls.Route{
		pub("/", "root", h.Root),
		pub("/en/", "en_index", h.EnIndex),
		pub("/404.html", "not_found_page", h.NotFoundPage),
		pub("/index.json", "search_index", h.SearchIndex),
		pub("/sitemap.xml", "sitemap_xml", h.SitemapXML),
		pub("/llms.txt", "root_llms_txt", h.RootLLMsTxt),
		pub("/llms-full.txt", "root_llms_full_txt", h.RootLLMsFullTxt),

		pub("/en/{version}/", "version_overview", h.VersionOverview),
		pub("/en/{version}/index.md", "version_overview_md", h.VersionOverviewMD),
		pub("/en/{version}/llms.txt", "version_llms_txt", h.VersionLLMsTxt),
		pub("/en/{version}/llms-full.txt", "version_llms_full_txt", h.VersionLLMsFullTxt),
		pub("/en/{version}/llms-manifest.json", "version_llms_manifest", h.VersionLLMsManifest),
		pub("/en/{version}/framework/llms.txt", "version_fw_llms_txt", h.VersionFwLLMsTxt),
		pub("/en/{version}/framework/llms-full.txt", "version_fw_llms_full_txt", h.VersionFwLLMsFullTxt),
		pub("/en/{version}/framework/llms-manifest.json", "version_fw_llms_manifest", h.VersionFwLLMsManifest),

		pub("/en/{version}/{group}/", "group_list", h.GroupList),
		pub("/en/{version}/{group}/index.md", "group_md", h.GroupMD),
		pub("/en/{version}/{group}/{file}", "source_md_root", h.SourceFileMD),
		pub("/en/{version}/{group}/{slug}/", "guide_page", h.GuidePage),
		pub("/en/{version}/{group}/{slug}/index.md", "guide_md", h.GuideMD),
		pub("/en/{version}/{group}/{rest...}", "source_md", h.SourceMD),

		urls.NotFound("/", "not_found", http.HandlerFunc(h.NotFoundOrStatic)),
	}
}

func buildParamProviders(db *gorm.DB) map[string]staticsite.ParamProvider {
	byVersion := staticsite.ParamsFromDB(
		db,
		func(q *gorm.DB) *gorm.DB { return q.Select("name").Order("position ASC, name ASC") },
		func(v DocVersion) map[string]string { return map[string]string{"version": v.Name} },
	)
	byGroup := staticsite.ParamsFromDB(
		db,
		func(q *gorm.DB) *gorm.DB { return q.Select("version, slug").Order("version ASC, position ASC") },
		func(g NavGroup) map[string]string { return map[string]string{"version": g.Version, "group": g.Slug} },
	)
	byGuide := staticsite.ParamsFromDB(
		db,
		func(q *gorm.DB) *gorm.DB {
			return q.Select("version, group_slug, slug").Order("version ASC, position ASC")
		},
		func(p DocPage) map[string]string {
			return map[string]string{"version": p.Version, "group": p.GroupSlug, "slug": p.Slug}
		},
	)
	bySourceRoot := staticsite.ParamsFromDB(
		db,
		func(q *gorm.DB) *gorm.DB {
			return q.Select("version, source_path").Order("version ASC, source_path ASC")
		},
		func(s DocSource) map[string]string {
			if strings.Contains(s.SourcePath, "/") {
				return nil
			}
			return map[string]string{"version": s.Version, "group": "sources", "file": s.SourcePath}
		},
	)
	bySource := staticsite.ParamsFromDB(
		db,
		func(q *gorm.DB) *gorm.DB {
			return q.Select("version, source_path").Order("version ASC, source_path ASC")
		},
		func(s DocSource) map[string]string {
			if !strings.Contains(s.SourcePath, "/") {
				return nil
			}
			return map[string]string{"version": s.Version, "group": "sources", "rest": s.SourcePath}
		},
	)

	return map[string]staticsite.ParamProvider{
		"version_overview":         byVersion,
		"version_overview_md":      byVersion,
		"version_llms_txt":         byVersion,
		"version_llms_full_txt":    byVersion,
		"version_llms_manifest":    byVersion,
		"version_fw_llms_txt":      byVersion,
		"version_fw_llms_full_txt": byVersion,
		"version_fw_llms_manifest": byVersion,
		"group_list":               byGroup,
		"group_md":                 byGroup,
		"source_md_root":           bySourceRoot,
		"guide_page":               byGuide,
		"guide_md":                 byGuide,
		"source_md":                bySource,
	}
}
