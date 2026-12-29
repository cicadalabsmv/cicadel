package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
	"github.com/cicadalabsmv/cicadel/internal/docscli"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

// ToolDefinition describes an MCP tool and its JSON Schema input contract.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolContent represents a single content block returned by tools/call.
type ToolContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// CallToolResult is the MCP tools/call response payload.
type CallToolResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolHandler func(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError)

type toolEntry struct {
	def     ToolDefinition
	handler toolHandler
}

var appNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func (s *Server) registerTools() {
	entries := []toolEntry{
		{
			def: ToolDefinition{
				Name:        "cicadel_describe",
				Description: "Return a secret-redacted JSON project manifest (apps, routes, models, migrations, API summary, settings keys, and commands) by running manage.go describe --json.",
				InputSchema: objectSchema(map[string]any{
					"skip_db": boolProp("Describe the project without opening PostgreSQL."),
				}, nil),
			},
			handler: s.callDescribe,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_routes",
				Description: "List registered HTTP routes (method, path, name, owning app, parameters) as JSON by running manage.go routes --json.",
				InputSchema: objectSchema(map[string]any{
					"app":     stringProp("Optional owning app name to filter routes."),
					"skip_db": boolProp("Inspect routes without opening PostgreSQL."),
				}, nil),
			},
			handler: s.callRoutes,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_models",
				Description: "Inspect registered GORM models as JSON (or compare read-only against PostgreSQL with live=true) by running manage.go models --json.",
				InputSchema: objectSchema(map[string]any{
					"live": boolProp("Compare registered models against the live PostgreSQL schema (read-only)."),
					"app":  stringProp("Optional owning app name to filter models."),
				}, nil),
			},
			handler: s.callModels,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_check",
				Description: "Run read-only Cicadel configuration and system checks as JSON by running manage.go check --json.",
				InputSchema: objectSchema(map[string]any{
					"deploy":  boolProp("Include deployment readiness checks."),
					"skip_db": boolProp("Skip database checks and run configuration checks without PostgreSQL."),
				}, nil),
			},
			handler: s.callCheck,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_ui_list",
				Description: "List exported ui.Definition[Props, Slots] components, their Props fields, and their Slots names in the project and configured Tailwind packages.",
				InputSchema: objectSchema(map[string]any{}, nil),
			},
			handler: s.callUIList,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_docs",
				Description: "Look up offline version-pinned Cicadel documentation and skills (list topics, get a topic, or search headings and content).",
				InputSchema: objectSchema(map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"list", "get", "search"},
						"description": "Documentation lookup action to perform.",
					},
					"topic": stringProp("Topic slug or path (required when action is 'get')."),
					"query": stringProp("Search query (required when action is 'search')."),
				}, []string{"action"}),
			},
			handler: s.callDocs,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_verify",
				Description: "Run Cicadel's closed-loop verification pipeline (UI check/build, go vet, migration drift, system checks, go test) and return structured JSON diagnostics. Read-only (check_only=true) unless server was started with --allow-mutate.",
				InputSchema: objectSchema(map[string]any{
					"fast":       boolProp("Skip running Go tests."),
					"deploy":     boolProp("Include deployment checks."),
					"skip_db":    boolProp("Skip database checks."),
					"test":       stringProp("Optional Go package pattern for targeted tests (for example ./apps/items/...)."),
					"check_only": boolProp("Verify UI freshness without writing generated files (must be true unless server started with --allow-mutate)."),
				}, nil),
			},
			handler: s.callVerify,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_generate",
				Description: "Run Cicadel's deterministic AST-driven code generators (crud, component, page) and return a structured JSON GenerateReport. Always runs with dry_run=true unless server was started with --allow-mutate.",
				InputSchema: objectSchema(map[string]any{
					"kind": map[string]any{
						"type":        "string",
						"enum":        []string{"crud", "component", "page"},
						"description": "Generator kind to run.",
					},
					"target":    stringProp("Generator target in <app>:<Name> format (for example 'tasks:Task' or 'tasks:StatusPill')."),
					"dry_run":   boolProp("Preview planned files and edit guide without writing to disk (must be true unless server started with --allow-mutate)."),
					"force":     boolProp("Overwrite existing generated files when writing."),
					"views":     boolProp("For kind='crud': generate views_<snake>.go (default true)."),
					"templates": boolProp("For kind='crud': generate pages_<snake>.templ and compiled *_templ.go (default true)."),
					"admin":     boolProp("For kind='crud': generate admin_<snake>.go."),
					"api":       boolProp("For kind='crud': generate api_<snake>.go."),
					"tests":     boolProp("For kind='crud': generate <snake>_crud_test.go (default true)."),
					"actions": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "For kind='crud': optional custom POST action names (for example ['publish', 'archive']).",
					},
					"prefix":         stringProp("For kind='crud': optional base URL prefix override (default /<plural_snake>)."),
					"props":          stringProp("For kind='component': comma-separated Name:type props (for example 'Title:string,Count:int')."),
					"slots":          stringProp("For kind='component': comma-separated PascalCase slot names (for example 'Header,Children')."),
					"component_kind": stringProp("For kind='component': layout style (default, card, table, form, modal, or page)."),
					"shell":          stringProp("For kind='page': ui/kit shell layout (app, auth, or marketing; default app)."),
					"route":          stringProp("For kind='page': HTTP route path (default /<app>/<snake>)."),
				}, []string{"kind", "target"}),
			},
			handler: s.callGenerate,
		},
		{
			def: ToolDefinition{
				Name:        "cicadel_workflows",
				Description: "Inspect discovered user-facing workflows, role coverage, RBAC/parity anomalies, generated Markdown catalog freshness, and optional recorded E2E video manifest summary (read-only).",
				InputSchema: objectSchema(map[string]any{
					"strict":    boolProp("Treat unannotated routes, missing E2E coverage, missing docs, and RBAC/parity anomalies as errors."),
					"video_dir": stringProp("Optional project-relative directory containing recorded E2E videos and manifest.json (defaults to 'videos')."),
				}, nil),
			},
			handler: s.callWorkflows,
		},
	}

	entries = append(entries, s.devTools()...)
	entries = append(entries, s.browserTools()...)
	s.tools = make(map[string]toolEntry, len(entries))
	s.toolList = make([]ToolDefinition, 0, len(entries))
	for _, entry := range entries {
		s.tools[entry.def.Name] = entry
		s.toolList = append(s.toolList, entry.def)
	}
}

func objectSchema(props map[string]any, required []string) map[string]any {
	schema := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func boolProp(desc string) map[string]any {
	return map[string]any{
		"type":        "boolean",
		"description": desc,
	}
}

func stringProp(desc string) map[string]any {
	return map[string]any{
		"type":        "string",
		"description": desc,
	}
}

func (s *Server) callDescribe(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		SkipDB bool `json:"skip_db"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}
	cmdArgs := []string{"describe", "--json"}
	if args.SkipDB {
		cmdArgs = append(cmdArgs, "--skip-db")
	}
	stdout, stderr, err := s.runManage(ctx, cmdArgs...)
	if err != nil {
		return s.errorResult(formatCmdError("cicadel_describe", stdout, stderr, err)), nil
	}
	return s.textResult(strings.TrimSpace(stdout)), nil
}

func (s *Server) callRoutes(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		App    string `json:"app"`
		SkipDB bool   `json:"skip_db"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}
	if args.App != "" {
		if err := validateAppName(args.App); err != nil {
			return s.errorResult(fmt.Sprintf("cicadel_routes: %v", err)), nil
		}
	}
	cmdArgs := []string{"routes", "--json"}
	if args.App != "" {
		cmdArgs = append(cmdArgs, "--app="+args.App)
	}
	if args.SkipDB {
		cmdArgs = append(cmdArgs, "--skip-db")
	}
	stdout, stderr, err := s.runManage(ctx, cmdArgs...)
	if err != nil {
		return s.errorResult(formatCmdError("cicadel_routes", stdout, stderr, err)), nil
	}
	return s.textResult(strings.TrimSpace(stdout)), nil
}

func (s *Server) callModels(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		Live bool   `json:"live"`
		App  string `json:"app"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}
	if args.App != "" {
		if err := validateAppName(args.App); err != nil {
			return s.errorResult(fmt.Sprintf("cicadel_models: %v", err)), nil
		}
	}
	cmdArgs := []string{"models", "--json"}
	if args.Live {
		cmdArgs = append(cmdArgs, "--live")
	}
	if args.App != "" {
		cmdArgs = append(cmdArgs, args.App)
	}
	stdout, stderr, err := s.runManage(ctx, cmdArgs...)
	if err != nil {
		return s.errorResult(formatCmdError("cicadel_models", stdout, stderr, err)), nil
	}
	return s.textResult(strings.TrimSpace(stdout)), nil
}

func (s *Server) callCheck(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		Deploy bool `json:"deploy"`
		SkipDB bool `json:"skip_db"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}
	cmdArgs := []string{"check", "--json"}
	if args.Deploy {
		cmdArgs = append(cmdArgs, "--deploy")
	}
	if args.SkipDB {
		cmdArgs = append(cmdArgs, "--skip-db")
	}
	stdout, stderr, err := s.runManage(ctx, cmdArgs...)
	trimmed := strings.TrimSpace(stdout)
	if trimmed != "" && json.Valid([]byte(trimmed)) {
		if trimmed == "null" {
			trimmed = "[]"
		}
		return s.textResult(trimmed), nil
	}
	if err != nil {
		return s.errorResult(formatCmdError("cicadel_check", stdout, stderr, err)), nil
	}
	return s.textResult("[]"), nil
}

func (s *Server) callUIList(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct{}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}
	components, err := uic.List(ctx, s.dir)
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_ui_list: %v", err)), nil
	}
	if components == nil {
		components = []uic.ComponentInfo{}
	}
	encoded, err := json.MarshalIndent(components, "", "  ")
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_ui_list: %v", err)), nil
	}
	return s.textResult(string(encoded)), nil
}

func (s *Server) callDocs(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		Action string `json:"action"`
		Topic  string `json:"topic"`
		Query  string `json:"query"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}
	var cliArgs []string
	switch args.Action {
	case "list":
		if args.Topic != "" || args.Query != "" {
			return s.errorResult("cicadel_docs: action 'list' does not accept 'topic' or 'query'"), nil
		}
		cliArgs = []string{"--list", "--json"}
	case "get":
		if args.Query != "" {
			return s.errorResult("cicadel_docs: action 'get' does not accept 'query'"), nil
		}
		if err := validateDocTopic(args.Topic); err != nil {
			return s.errorResult(fmt.Sprintf("cicadel_docs: %v", err)), nil
		}
		cliArgs = []string{"--json", args.Topic}
	case "search":
		if args.Topic != "" {
			return s.errorResult("cicadel_docs: action 'search' does not accept 'topic'"), nil
		}
		if err := validateDocQuery(args.Query); err != nil {
			return s.errorResult(fmt.Sprintf("cicadel_docs: %v", err)), nil
		}
		cliArgs = []string{"--search=" + args.Query, "--json"}
	default:
		return s.errorResult("cicadel_docs: action must be one of 'list', 'get', or 'search'"), nil
	}

	var buf bytes.Buffer
	err := docscli.RunWithOptions(ctx, cliArgs, &buf, docscli.Options{WorkDir: s.dir})
	if err != nil {
		if body := strings.TrimSpace(buf.String()); body != "" && json.Valid([]byte(body)) {
			return s.errorResult(body), nil
		}
		return s.errorResult(fmt.Sprintf("cicadel_docs: %v", err)), nil
	}
	return s.textResult(strings.TrimSpace(buf.String())), nil
}

func (s *Server) callVerify(ctx context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		Fast      bool   `json:"fast"`
		Deploy    bool   `json:"deploy"`
		SkipDB    bool   `json:"skip_db"`
		Test      string `json:"test"`
		CheckOnly *bool  `json:"check_only"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}

	checkOnly := !s.allowMutate
	if !s.allowMutate {
		if args.CheckOnly != nil && !*args.CheckOnly {
			return s.errorResult("cicadel_verify: mutating verification (check_only=false) is disabled in read-only mode; restart with --allow-mutate or use check_only=true"), nil
		}
		checkOnly = true
	} else if args.CheckOnly != nil {
		checkOnly = *args.CheckOnly
	}

	var tests []string
	if args.Test != "" {
		if err := validateGoPackagePattern(args.Test); err != nil {
			return s.errorResult(fmt.Sprintf("cicadel_verify: %v", err)), nil
		}
		tests = []string{args.Test}
	}

	report, err := verify.Run(ctx, verify.Options{
		Dir:       s.dir,
		Fast:      args.Fast,
		CheckOnly: checkOnly,
		Deploy:    args.Deploy,
		SkipDB:    args.SkipDB,
		Tests:     tests,
	})
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_verify: %v", err)), nil
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_verify: %v", err)), nil
	}
	return s.textResult(string(encoded)), nil
}

func (s *Server) callGenerate(_ context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		Kind          string   `json:"kind"`
		Target        string   `json:"target"`
		DryRun        *bool    `json:"dry_run"`
		Force         bool     `json:"force"`
		Views         *bool    `json:"views"`
		Templates     *bool    `json:"templates"`
		Admin         bool     `json:"admin"`
		API           bool     `json:"api"`
		Tests         *bool    `json:"tests"`
		Actions       []string `json:"actions"`
		Prefix        string   `json:"prefix"`
		Props         string   `json:"props"`
		Slots         string   `json:"slots"`
		ComponentKind string   `json:"component_kind"`
		Shell         string   `json:"shell"`
		Route         string   `json:"route"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}

	dryRun := !s.allowMutate
	if !s.allowMutate {
		if args.DryRun != nil && !*args.DryRun {
			return s.errorResult("cicadel_generate: mutating generation (dry_run=false) is disabled in read-only mode; restart with --allow-mutate or use dry_run=true"), nil
		}
		dryRun = true
	} else if args.DryRun != nil {
		dryRun = *args.DryRun
	}

	if strings.TrimSpace(args.Target) == "" {
		return s.errorResult("cicadel_generate: target is required in <app>:<Name> format"), nil
	}

	var (
		report codegen.GenerateReport
		err    error
	)
	switch args.Kind {
	case "crud":
		if args.Props != "" || args.Slots != "" || args.ComponentKind != "" || args.Shell != "" || args.Route != "" {
			return s.errorResult("cicadel_generate: props, slots, component_kind, shell, and route are not valid for kind='crud'"), nil
		}
		opts := codegen.DefaultCRUDOptions(args.Target)
		opts.ProjectRoot = s.dir
		opts.DryRun = dryRun
		opts.Force = args.Force
		opts.Admin = args.Admin
		opts.API = args.API
		opts.Actions = args.Actions
		opts.Prefix = args.Prefix
		if args.Views != nil {
			opts.Views = *args.Views
		}
		if args.Templates != nil {
			opts.Templates = *args.Templates
		}
		if args.Tests != nil {
			opts.Tests = *args.Tests
		}
		report, err = codegen.GenerateCRUD(opts)
	case "component":
		if args.Views != nil || args.Templates != nil || args.Admin || args.API || args.Tests != nil || len(args.Actions) > 0 || args.Prefix != "" || args.Shell != "" || args.Route != "" {
			return s.errorResult("cicadel_generate: crud and page options are not valid for kind='component'"), nil
		}
		report, err = codegen.GenerateComponent(codegen.ComponentOptions{
			ProjectRoot: s.dir,
			Target:      args.Target,
			PropsSpec:   args.Props,
			SlotsSpec:   args.Slots,
			Kind:        args.ComponentKind,
			DryRun:      dryRun,
			Force:       args.Force,
		})
	case "page":
		if args.Views != nil || args.Templates != nil || args.Admin || args.API || args.Tests != nil || len(args.Actions) > 0 || args.Prefix != "" || args.Props != "" || args.Slots != "" || args.ComponentKind != "" {
			return s.errorResult("cicadel_generate: crud and component options are not valid for kind='page'"), nil
		}
		report, err = codegen.GeneratePage(codegen.PageOptions{
			ProjectRoot: s.dir,
			Target:      args.Target,
			Shell:       args.Shell,
			Route:       args.Route,
			DryRun:      dryRun,
			Force:       args.Force,
		})
	default:
		return s.errorResult("cicadel_generate: kind must be one of 'crud', 'component', or 'page'"), nil
	}

	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_generate: %v", err)), nil
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_generate: %v", err)), nil
	}
	return s.textResult(string(encoded)), nil
}

type workflowVideosSummary struct {
	VideoDir      string                `json:"video_dir"`
	ManifestPath  string                `json:"manifest_path"`
	GeneratedAt   string                `json:"generated_at,omitempty"`
	TotalReels    int                   `json:"total_reels"`
	TotalChapters int                   `json:"total_chapters"`
	Reels         []workflowReelSummary `json:"reels"`
}

type workflowReelSummary struct {
	Role       string                   `json:"role"`
	Viewport   string                   `json:"viewport"`
	VideoPath  string                   `json:"video_path"`
	PosterPath string                   `json:"poster_path,omitempty"`
	DurationMS int64                    `json:"duration_ms"`
	Chapters   []workflowChapterSummary `json:"chapters"`
}

type workflowChapterSummary struct {
	WorkflowID string `json:"workflow_id"`
	Title      string `json:"title"`
	Role       string `json:"role"`
	Module     string `json:"module,omitempty"`
	StartMS    int64  `json:"start_ms"`
	EndMS      int64  `json:"end_ms"`
	DurationMS int64  `json:"duration_ms"`
	Steps      int    `json:"steps,omitempty"`
}

func (s *Server) callWorkflows(_ context.Context, rawArgs json.RawMessage) (CallToolResult, *rpcError) {
	var args struct {
		Strict   bool   `json:"strict"`
		VideoDir string `json:"video_dir"`
	}
	if rpcErr := decodeToolArgs(rawArgs, &args); rpcErr != nil {
		return CallToolResult{}, rpcErr
	}

	videoDirRel := args.VideoDir
	if videoDirRel == "" {
		videoDirRel = "videos"
	}
	absVideoDir, cleanRelVideoDir, err := resolveContainedSubdir(s.dir, videoDirRel)
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_workflows: %v", err)), nil
	}

	report, err := workflows.Check(workflows.CheckOptions{
		Dir:       s.dir,
		Strict:    args.Strict,
		CheckDocs: true,
	})
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_workflows: %v", err)), nil
	}

	var videosSummary *workflowVideosSummary
	manifestPath := filepath.Join(absVideoDir, "manifest.json")
	if info, statErr := os.Lstat(manifestPath); statErr == nil && !info.IsDir() {
		if err := ensurePathContained(s.dir, manifestPath); err != nil {
			return s.errorResult(fmt.Sprintf("cicadel_workflows: %v", err)), nil
		}
		raw, readErr := os.ReadFile(manifestPath)
		if readErr != nil {
			return s.errorResult(fmt.Sprintf("cicadel_workflows: read manifest: %v", readErr)), nil
		}
		var m video.Manifest
		if unmarshalErr := json.Unmarshal(raw, &m); unmarshalErr != nil {
			return s.errorResult(fmt.Sprintf("cicadel_workflows: invalid video manifest %s: %v", filepath.ToSlash(filepath.Join(cleanRelVideoDir, "manifest.json")), unmarshalErr)), nil
		}
		videosSummary = summarizeVideoManifest(cleanRelVideoDir, m)
	}

	payload := struct {
		OK       bool                       `json:"ok"`
		Strict   bool                       `json:"strict"`
		Summary  workflows.CheckSummary     `json:"summary"`
		Findings []workflows.Finding        `json:"findings"`
		Backfill *workflows.BackfillSummary `json:"backfill,omitempty"`
		Catalog  *workflows.Catalog         `json:"catalog,omitempty"`
		Videos   *workflowVideosSummary     `json:"videos,omitempty"`
	}{
		OK:       report.OK,
		Strict:   report.Strict,
		Summary:  report.Summary,
		Findings: report.Findings,
		Backfill: report.Backfill,
		Catalog:  report.Catalog,
		Videos:   videosSummary,
	}

	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return s.errorResult(fmt.Sprintf("cicadel_workflows: %v", err)), nil
	}
	return s.textResult(string(encoded)), nil
}

func summarizeVideoManifest(videoDirRel string, m video.Manifest) *workflowVideosSummary {
	summary := &workflowVideosSummary{
		VideoDir:     filepath.ToSlash(videoDirRel),
		ManifestPath: filepath.ToSlash(filepath.Join(videoDirRel, "manifest.json")),
		TotalReels:   len(m.Reels),
		Reels:        make([]workflowReelSummary, 0, len(m.Reels)),
	}
	if !m.GeneratedAt.IsZero() {
		summary.GeneratedAt = m.GeneratedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	for _, r := range m.Reels {
		chapters := make([]workflowChapterSummary, 0, len(r.Chapters))
		for _, ch := range r.Chapters {
			chapters = append(chapters, workflowChapterSummary{
				WorkflowID: ch.WorkflowID,
				Title:      ch.Title,
				Role:       ch.Role,
				Module:     ch.Module,
				StartMS:    ch.StartMS,
				EndMS:      ch.EndMS,
				DurationMS: ch.DurationMS,
				Steps:      len(ch.Steps),
			})
		}
		summary.TotalChapters += len(chapters)
		summary.Reels = append(summary.Reels, workflowReelSummary{
			Role:       r.Role,
			Viewport:   r.Viewport,
			VideoPath:  r.VideoPath,
			PosterPath: r.PosterPath,
			DurationMS: r.DurationMS,
			Chapters:   chapters,
		})
	}
	return summary
}

func resolveContainedSubdir(baseDir, rawRel string) (string, string, error) {
	trimmed := strings.TrimSpace(rawRel)
	if trimmed == "" || trimmed != rawRel {
		return "", "", fmt.Errorf("invalid video_dir %q: must be non-empty without surrounding whitespace", rawRel)
	}
	if strings.HasPrefix(rawRel, "-") {
		return "", "", fmt.Errorf("invalid video_dir %q: must not start with '-'", rawRel)
	}
	if strings.HasPrefix(rawRel, "/") || strings.Contains(rawRel, "\\") || filepath.IsAbs(rawRel) {
		return "", "", fmt.Errorf("invalid video_dir %q: absolute paths are not allowed", rawRel)
	}
	for _, r := range rawRel {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("invalid video_dir %q: control characters are not allowed", rawRel)
		}
	}
	for _, seg := range strings.Split(rawRel, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("invalid video_dir %q: path traversal is not allowed", rawRel)
		}
	}

	cleanRel := filepath.Clean(filepath.FromSlash(rawRel))
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || filepath.IsAbs(cleanRel) {
		return "", "", fmt.Errorf("invalid video_dir %q: path traversal is not allowed", rawRel)
	}

	absTarget := filepath.Join(baseDir, cleanRel)
	rel, err := filepath.Rel(baseDir, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("invalid video_dir %q: path escapes project directory", rawRel)
	}
	if err := ensurePathContained(baseDir, absTarget); err != nil {
		return "", "", err
	}
	return absTarget, filepath.ToSlash(cleanRel), nil
}

func ensurePathContained(baseDir, targetPath string) error {
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		realBase = filepath.Clean(baseDir)
	}
	// Walk up from targetPath until an existing path is found, then evaluate symlinks.
	probe := filepath.Clean(targetPath)
	for {
		if _, err := os.Lstat(probe); err == nil {
			realProbe, evalErr := filepath.EvalSymlinks(probe)
			if evalErr != nil {
				return fmt.Errorf("invalid path %q: %w", targetPath, evalErr)
			}
			rel, relErr := filepath.Rel(realBase, realProbe)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("path escapes project directory")
			}
			return nil
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return nil
		}
		probe = parent
	}
}

func (s *Server) runManage(ctx context.Context, args ...string) (string, string, error) {
	if !fileExists(filepath.Join(s.dir, "manage.go")) {
		return "", "", fmt.Errorf("manage.go not found in %s", s.dir)
	}
	cmdArgs := append([]string{"run", "manage.go"}, args...)
	cmd := exec.CommandContext(ctx, "go", cmdArgs...)
	cmd.Dir = s.dir
	if !fileExists(filepath.Join(s.dir, "go.work")) {
		cmd.Env = append(os.Environ(), "GOWORK=off")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func formatCmdError(tool, stdout, stderr string, err error) string {
	parts := []string{fmt.Sprintf("%s: %v", tool, err)}
	if s := strings.TrimSpace(stderr); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(stdout); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n")
}

func (s *Server) textResult(text string) CallToolResult {
	return CallToolResult{
		Content: []ToolContent{{
			Type: "text",
			Text: s.scrubText(text),
		}},
	}
}

func (s *Server) errorResult(msg string) CallToolResult {
	return CallToolResult{
		Content: []ToolContent{{
			Type: "text",
			Text: s.scrubText(msg),
		}},
		IsError: true,
	}
}

func (s *Server) scrubText(text string) string {
	clean := verify.NewSecretScrubber(s.dir)
	if s.devServer != nil {
		clean = clean.WithValues(s.devServer.Token)
	}
	// Scrubbing serialized JSON as prose can consume a closing quote and
	// every subsequent field on the same line. Clean the decoded strings.
	if json.Valid([]byte(text)) {
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil {
			safe := diagnostics.ScrubReport(v, clean.Scrub)
			if data, err := json.MarshalIndent(safe, "", "  "); err == nil {
				return string(data)
			}
		}
	}
	return clean.Scrub(text)
}

func decodeToolArgs(raw json.RawMessage, dst any) *rpcError {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return &rpcError{Code: errCodeInvalidParams, Message: "invalid tool arguments: " + err.Error()}
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return &rpcError{Code: errCodeInvalidParams, Message: "invalid tool arguments: trailing content"}
	}
	return nil
}

func validateAppName(name string) error {
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid app name %q: must not start with '-'", name)
	}
	if !appNamePattern.MatchString(name) {
		return fmt.Errorf("invalid app name %q: must match %s", name, appNamePattern.String())
	}
	return nil
}

func validateDocTopic(topic string) error {
	trimmed := strings.TrimSpace(topic)
	if trimmed == "" || trimmed != topic {
		return fmt.Errorf("invalid topic %q: must be non-empty without surrounding whitespace", topic)
	}
	if strings.HasPrefix(topic, "-") {
		return fmt.Errorf("invalid topic %q: must not start with '-'", topic)
	}
	if strings.HasPrefix(topic, "/") || strings.Contains(topic, "\\") || strings.Contains(topic, "..") {
		return fmt.Errorf("invalid topic %q: path traversal is not allowed", topic)
	}
	if hasControlOrSpace(topic) {
		return fmt.Errorf("invalid topic %q: control characters or whitespace are not allowed", topic)
	}
	return nil
}

func validateDocQuery(query string) error {
	if strings.TrimSpace(query) == "" {
		return fmt.Errorf("query must not be empty")
	}
	for _, r := range query {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("query must not contain control characters")
		}
	}
	return nil
}

func validateGoPackagePattern(pattern string) error {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" || trimmed != pattern {
		return fmt.Errorf("invalid test package pattern %q", pattern)
	}
	if strings.HasPrefix(pattern, "-") {
		return fmt.Errorf("invalid test package pattern %q: must not start with '-'", pattern)
	}
	if strings.HasPrefix(pattern, "/") || filepath.IsAbs(pattern) || strings.Contains(pattern, "\\") {
		return fmt.Errorf("invalid test package pattern %q: absolute paths are not allowed", pattern)
	}
	if hasControlOrSpace(pattern) || strings.ContainsAny(pattern, ";&|$`()<>") {
		return fmt.Errorf("invalid test package pattern %q: disallowed characters", pattern)
	}
	for _, seg := range strings.Split(pattern, "/") {
		if seg == ".." {
			return fmt.Errorf("invalid test package pattern %q: path traversal is not allowed", pattern)
		}
	}
	return nil
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
