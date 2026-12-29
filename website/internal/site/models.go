package site

import "github.com/cicadalabsmv/cicadel/contrib/migrations"

// DocVersion stores one documentation version (dev or an immutable release SHA)
// together with its precomputed overview Markdown and LLM export artifacts.
type DocVersion struct {
	ID                  int64  `gorm:"primaryKey"`
	Name                string `gorm:"uniqueIndex;not null"`
	Ref                 string `gorm:"not null"`
	Position            int    `gorm:"not null"`
	OverviewMD          string `gorm:"column:overview_md;not null"`
	AppLLMsTxt          string `gorm:"column:app_llms_txt;not null"`
	AppLLMsFullTxt      string `gorm:"column:app_llms_full_txt;not null"`
	AppLLMsManifestJSON string `gorm:"column:app_llms_manifest_json;not null"`
	FwLLMsTxt           string `gorm:"column:fw_llms_txt;not null"`
	FwLLMsFullTxt       string `gorm:"column:fw_llms_full_txt;not null"`
	FwLLMsManifestJSON  string `gorm:"column:fw_llms_manifest_json;not null"`
}

func (DocVersion) TableName() string { return "site_doc_versions" }

// NavGroup stores one sidebar navigation group for a documentation version.
type NavGroup struct {
	ID          int64  `gorm:"primaryKey"`
	Version     string `gorm:"index;not null"`
	Slug        string `gorm:"not null"`
	Title       string `gorm:"not null"`
	Description string `gorm:"not null"`
	Audience    string `gorm:"not null"`
	Position    int    `gorm:"not null"`
	SectionMD   string `gorm:"column:section_md;not null"`
}

func (NavGroup) TableName() string { return "site_nav_groups" }

// DocPage stores one rendered documentation guide page within a version and group.
type DocPage struct {
	ID            int64  `gorm:"primaryKey"`
	Version       string `gorm:"index;not null"`
	GroupSlug     string `gorm:"not null"`
	GroupTitle    string `gorm:"not null"`
	Slug          string `gorm:"not null"`
	Title         string `gorm:"not null"`
	Source        string `gorm:"not null"`
	SourceRef     string `gorm:"not null"`
	Audience      string `gorm:"not null"`
	Position      int    `gorm:"not null"`
	GroupPosition int    `gorm:"not null"`
	URLPath       string `gorm:"column:url_path;not null"`
	BodyHTML      string `gorm:"column:body_html;not null"`
	TOCHTML       string `gorm:"column:toc_html;not null"`
	PlainText     string `gorm:"column:plain_text;not null"`
	ExportMD      string `gorm:"column:export_md;not null"`
}

func (DocPage) TableName() string { return "site_doc_pages" }

// DocSource stores a supplemental non-navigation Markdown document served at
// /en/{version}/sources/{source_path}.
type DocSource struct {
	ID         int64  `gorm:"primaryKey"`
	Version    string `gorm:"index;not null"`
	SourcePath string `gorm:"not null"`
	Title      string `gorm:"not null"`
	Audience   string `gorm:"not null"`
	ExportMD   string `gorm:"column:export_md;not null"`
}

func (DocSource) TableName() string { return "site_doc_sources" }

// DiagramAsset stores an inline SVG diagram from docs/diagrams/*.svg.
type DiagramAsset struct {
	ID      int64  `gorm:"primaryKey"`
	Version string `gorm:"index;not null"`
	Name    string `gorm:"not null"`
	SVG     string `gorm:"column:svg;not null"`
}

func (DiagramAsset) TableName() string { return "site_diagram_assets" }

// BenchmarkRow stores one row from website/data/benchmarks.json.
type BenchmarkRow struct {
	ID         int64   `gorm:"primaryKey"`
	Position   int     `gorm:"not null"`
	Name       string  `gorm:"not null"`
	Config     string  `gorm:"not null"`
	RPS        float64 `gorm:"column:rps;not null"`
	P95        float64 `gorm:"column:p95;not null"`
	PreKneeP50 float64 `gorm:"column:pre_knee_p50"`
	PreKneeP99 float64 `gorm:"column:pre_knee_p99"`
}

func (BenchmarkRow) TableName() string { return "site_benchmark_rows" }

// SiteSetting stores highlighted showcase snippets and root LLM exports
// so request handlers remain purely DB-backed.
type SiteSetting struct {
	ID    int64  `gorm:"primaryKey"`
	Key   string `gorm:"uniqueIndex;not null"`
	Value string `gorm:"not null"`
}

func (SiteSetting) TableName() string { return "site_settings" }

// MigrationState defines the canonical recorded schema for the website app.
func MigrationState() migrations.State {
	return migrations.State{
		Tables: []migrations.Table{
			{
				Name: "site_doc_versions",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "name", Type: "text", NotNull: true},
					{Name: "ref", Type: "text", NotNull: true},
					{Name: "position", Type: "int32", NotNull: true},
					{Name: "overview_md", Type: "text", NotNull: true},
					{Name: "app_llms_txt", Type: "text", NotNull: true},
					{Name: "app_llms_full_txt", Type: "text", NotNull: true},
					{Name: "app_llms_manifest_json", Type: "text", NotNull: true},
					{Name: "fw_llms_txt", Type: "text", NotNull: true},
					{Name: "fw_llms_full_txt", Type: "text", NotNull: true},
					{Name: "fw_llms_manifest_json", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "site_doc_versions_name_uidx", Unique: true, Columns: []string{"name"}},
				},
			},
			{
				Name: "site_nav_groups",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "version", Type: "text", NotNull: true},
					{Name: "slug", Type: "text", NotNull: true},
					{Name: "title", Type: "text", NotNull: true},
					{Name: "description", Type: "text", NotNull: true},
					{Name: "audience", Type: "text", NotNull: true},
					{Name: "position", Type: "int32", NotNull: true},
					{Name: "section_md", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "site_nav_groups_ver_slug_uidx", Unique: true, Columns: []string{"version", "slug"}},
				},
			},
			{
				Name: "site_doc_pages",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "version", Type: "text", NotNull: true},
					{Name: "group_slug", Type: "text", NotNull: true},
					{Name: "group_title", Type: "text", NotNull: true},
					{Name: "slug", Type: "text", NotNull: true},
					{Name: "title", Type: "text", NotNull: true},
					{Name: "source", Type: "text", NotNull: true},
					{Name: "source_ref", Type: "text", NotNull: true},
					{Name: "audience", Type: "text", NotNull: true},
					{Name: "position", Type: "int32", NotNull: true},
					{Name: "group_position", Type: "int32", NotNull: true},
					{Name: "url_path", Type: "text", NotNull: true},
					{Name: "body_html", Type: "text", NotNull: true},
					{Name: "toc_html", Type: "text", NotNull: true},
					{Name: "plain_text", Type: "text", NotNull: true},
					{Name: "export_md", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "site_doc_pages_ver_group_slug_uidx", Unique: true, Columns: []string{"version", "group_slug", "slug"}},
					{Name: "site_doc_pages_source_idx", Columns: []string{"source", "version"}},
				},
			},
			{
				Name: "site_doc_sources",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "version", Type: "text", NotNull: true},
					{Name: "source_path", Type: "text", NotNull: true},
					{Name: "title", Type: "text", NotNull: true},
					{Name: "audience", Type: "text", NotNull: true},
					{Name: "export_md", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "site_doc_sources_ver_path_uidx", Unique: true, Columns: []string{"version", "source_path"}},
				},
			},
			{
				Name: "site_diagram_assets",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "version", Type: "text", NotNull: true},
					{Name: "name", Type: "text", NotNull: true},
					{Name: "svg", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "site_diagram_assets_ver_name_uidx", Unique: true, Columns: []string{"version", "name"}},
				},
			},
			{
				Name: "site_benchmark_rows",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "position", Type: "int32", NotNull: true},
					{Name: "name", Type: "text", NotNull: true},
					{Name: "config", Type: "text", NotNull: true},
					{Name: "rps", Type: "float64", NotNull: true},
					{Name: "p95", Type: "float64", NotNull: true},
					{Name: "pre_knee_p50", Type: "float64"},
					{Name: "pre_knee_p99", Type: "float64"},
				},
			},
			{
				Name: "site_settings",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "key", Type: "text", NotNull: true},
					{Name: "value", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "site_settings_key_uidx", Unique: true, Columns: []string{"key"}},
				},
			},
		},
	}
}
