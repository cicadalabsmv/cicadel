package staticsite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"golang.org/x/net/html"
	"gorm.io/gorm"
)

type renderRouteKey struct{}

var dbObserverSeq atomic.Uint64

// Build runs Layer 1 route planning, engages read-only DB enforcement, renders
// all planned routes concurrently into a staging directory with Layer 2 runtime
// traps, collects static assets, writes error pages / redirects / host files,
// runs Layer 3 HTML and link auditing, and atomically publishes OutputDir on a
// clean build. On failure, OutputDir is never corrupted.
func (s *Site) Build(ctx context.Context) (*Report, error) {
	return s.execute(ctx, false)
}

// Check runs Layer 1 route planning, dry-run Layer 2 rendering into a temporary
// directory, and Layer 3 HTML/link auditing without modifying OutputDir.
func (s *Site) Check(ctx context.Context) (*Report, error) {
	return s.execute(ctx, true)
}

func (s *Site) execute(ctx context.Context, dryRun bool) (*Report, error) {
	if s == nil || s.app == nil {
		return nil, errors.New("staticsite: application is required")
	}
	if err := s.app.Start(ctx); err != nil {
		return nil, fmt.Errorf("staticsite: start application: %w", err)
	}

	// Engage Layer 2 read-only DB guard and write observer before planning
	// so ParamProviders and route handlers are both strictly read-only.
	var dbWrites *dbWriteTracker
	if s.cfg.DB != nil {
		roCleanup, roErr := database.ReadOnlyGuard(s.cfg.DB)
		if roErr != nil {
			return nil, fmt.Errorf("staticsite: engage read-only DB guard: %w", roErr)
		}
		defer func() { _ = roCleanup() }()

		var obsCleanup func()
		var obsErr error
		dbWrites, obsCleanup, obsErr = attachDBWriteTracker(s.cfg.DB)
		if obsErr != nil {
			return nil, fmt.Errorf("staticsite: attach DB write observer: %w", obsErr)
		}
		defer obsCleanup()
	}

	plan, layer1Diags, err := s.Plan(ctx)
	if err != nil {
		return nil, err
	}

	report := &Report{
		OutputDir:   s.cfg.OutputDir,
		BaseURL:     s.cfg.BaseURL,
		Diagnostics: append([]Diagnostic(nil), layer1Diags...),
	}

	// Prepare staging directory.
	var stageDir string
	if dryRun {
		stageDir, err = os.MkdirTemp("", "cicadel-staticsite-check-*")
		if err != nil {
			return nil, fmt.Errorf("staticsite: create temp dir: %w", err)
		}
		defer func() { _ = os.RemoveAll(stageDir) }()
	} else {
		absOut, absErr := filepath.Abs(s.cfg.OutputDir)
		if absErr != nil {
			return nil, fmt.Errorf("staticsite: resolve output dir: %w", absErr)
		}
		parent := filepath.Dir(absOut)
		if mkErr := os.MkdirAll(parent, 0o755); mkErr != nil {
			return nil, fmt.Errorf("staticsite: create output parent: %w", mkErr)
		}
		stageDir, err = os.MkdirTemp(parent, ".staticsite-stage-*")
		if err != nil {
			return nil, fmt.Errorf("staticsite: create staging dir: %w", err)
		}
		defer func() {
			if stageDir != "" {
				_ = os.RemoveAll(stageDir)
			}
		}()
	}

	host, useHTTPS := s.requestHostAndScheme()
	bp := s.cfg.BasePath()

	// Render planned routes concurrently.
	var (
		mu          sync.Mutex
		files       []string
		layer2Diags []Diagnostic
	)

	sem := make(chan struct{}, s.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, pr := range plan.Routes {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(pr PlannedRoute) {
			defer wg.Done()
			defer func() { <-sem }()

			body, contentType, diags := s.renderOne(ctx, pr.RouteName, pr.URLPath, http.StatusOK, host, useHTTPS, dbWrites)
			if len(diags) > 0 {
				mu.Lock()
				layer2Diags = append(layer2Diags, diags...)
				mu.Unlock()
			}
			if hasDiagnosticErrors(diags) {
				return
			}
			if bp != "" && isHTMLContentType(contentType, pr.OutputPath) {
				body = rewriteHTMLBasePath(body, bp)
			}
			if writeErr := writeStageFile(stageDir, pr.OutputPath, body); writeErr != nil {
				mu.Lock()
				layer2Diags = append(layer2Diags, Diagnostic{
					Layer:    LayerRuntime,
					Severity: SeverityError,
					Code:     CodeRouteUnsafePath,
					Route:    pr.RouteName,
					File:     pr.OutputPath,
					Reason:   writeErr.Error(),
				})
				mu.Unlock()
				return
			}
			mu.Lock()
			files = append(files, pr.OutputPath)
			mu.Unlock()
		}(pr)
	}
	wg.Wait()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}

	// Capture any unattributed DB write attempts (e.g. handler did not propagate r.Context()).
	if dbWrites != nil {
		for _, unattributed := range dbWrites.drainUnattributed() {
			layer2Diags = append(layer2Diags, Diagnostic{
				Layer:    LayerRuntime,
				Severity: SeverityError,
				Code:     CodeRuntimeDBWrite,
				Reason:   fmt.Sprintf("database write attempted during static rendering (%s)", unattributed),
				FixHint:  "Static render handlers must be strictly read-only. Remove database mutations or mark the route urls.NoStatic.",
			})
		}
	}

	report.Pages = len(files)
	report.Diagnostics = append(report.Diagnostics, layer2Diags...)

	// Render custom error pages (e.g. 404.html).
	errorPageCount := 0
	for _, ep := range s.cfg.ErrorPages {
		expectedStatus := ep.Status
		if expectedStatus == 0 {
			expectedStatus = http.StatusNotFound
		}
		outPath := strings.TrimPrefix(ep.OutputPath, "/")
		if outPath == "" {
			var pathErr error
			outPath, pathErr = OutputPathForRoute(ep.SourcePath)
			if pathErr != nil {
				report.Diagnostics = append(report.Diagnostics, Diagnostic{
					Layer:    LayerRoute,
					Severity: SeverityError,
					Code:     CodeRouteUnsafePath,
					Route:    ep.SourcePath,
					Reason:   pathErr.Error(),
				})
				continue
			}
		}
		body, contentType, diags := s.renderOne(ctx, "error_page:"+ep.SourcePath, ep.SourcePath, expectedStatus, host, useHTTPS, dbWrites)
		report.Diagnostics = append(report.Diagnostics, diags...)
		if hasDiagnosticErrors(diags) {
			continue
		}
		if bp != "" && isHTMLContentType(contentType, outPath) {
			body = rewriteHTMLBasePath(body, bp)
		}
		if writeErr := writeStageFile(stageDir, outPath, body); writeErr != nil {
			return nil, fmt.Errorf("staticsite: write error page %q: %w", outPath, writeErr)
		}
		files = append(files, outPath)
		errorPageCount++
	}
	report.ErrorPages = errorPageCount

	// Collect app.Static() assets.
	assetCount := 0
	if s.cfg.CollectAppStatic && s.app.Static() != nil && !s.app.Static().Empty() && s.app.Static().Local() {
		staticSubdir := strings.Trim(s.app.Static().Base(), "/")
		dest := filepath.Join(stageDir, filepath.FromSlash(staticSubdir))
		n, collectErr := s.app.Static().CollectWithOptions(ctx, dest, static.CollectOptions{})
		if collectErr != nil {
			return nil, fmt.Errorf("staticsite: collect app static assets: %w", collectErr)
		}
		assetCount += n
		_ = filepath.WalkDir(dest, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if rel, relErr := filepath.Rel(stageDir, p); relErr == nil {
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
	}

	// Copy explicit AssetDirs verbatim.
	for _, ad := range s.cfg.AssetDirs {
		if strings.TrimSpace(ad.Dir) == "" {
			continue
		}
		n, copied, copyErr := copyAssetDir(ad.Dir, stageDir, ad.Prefix)
		if copyErr != nil {
			return nil, fmt.Errorf("staticsite: copy asset dir %q: %w", ad.Dir, copyErr)
		}
		assetCount += n
		files = append(files, copied...)
	}
	report.Assets = assetCount

	// Write redirects (_redirects and/or HTML meta-refresh pages).
	redirectCount := 0
	var redirectFroms []string
	if len(s.cfg.Redirects) > 0 {
		for _, r := range s.cfg.Redirects {
			redirectFroms = append(redirectFroms, r.From)
		}
		if s.cfg.WriteRedirectsFile {
			var buf strings.Builder
			for _, r := range s.cfg.Redirects {
				status := r.Status
				if status == 0 {
					status = http.StatusMovedPermanently
				}
				from := prefixBasePath(r.From, bp)
				to := prefixBasePath(r.To, bp)
				fmt.Fprintf(&buf, "%s %s %d\n", from, to, status)
			}
			if writeErr := writeStageFile(stageDir, "_redirects", []byte(buf.String())); writeErr != nil {
				return nil, fmt.Errorf("staticsite: write _redirects: %w", writeErr)
			}
			files = append(files, "_redirects")
		}
		if s.cfg.WriteHTMLRedirects {
			for _, r := range s.cfg.Redirects {
				if strings.Contains(r.From, "*") {
					continue
				}
				outPath, pathErr := OutputPathForRoute(r.From)
				if pathErr != nil {
					continue
				}
				// Never overwrite a rendered route.
				if _, statErr := os.Stat(filepath.Join(stageDir, filepath.FromSlash(outPath))); statErr == nil {
					continue
				}
				to := prefixBasePath(r.To, bp)
				doc := renderHTMLRedirect(to)
				if writeErr := writeStageFile(stageDir, outPath, []byte(doc)); writeErr != nil {
					return nil, fmt.Errorf("staticsite: write HTML redirect %q: %w", outPath, writeErr)
				}
				files = append(files, outPath)
			}
		}
		redirectCount = len(s.cfg.Redirects)
	}
	report.Redirects = redirectCount

	// Host convenience files (.nojekyll, CNAME).
	if s.cfg.NoJekyll {
		if writeErr := writeStageFile(stageDir, ".nojekyll", nil); writeErr != nil {
			return nil, fmt.Errorf("staticsite: write .nojekyll: %w", writeErr)
		}
		files = append(files, ".nojekyll")
	}
	if cname := strings.TrimSpace(s.cfg.CNAME); cname != "" {
		if writeErr := writeStageFile(stageDir, "CNAME", []byte(cname+"\n")); writeErr != nil {
			return nil, fmt.Errorf("staticsite: write CNAME: %w", writeErr)
		}
		files = append(files, "CNAME")
	}

	// Layer 3: post-render HTML & link audit.
	if !s.cfg.SkipHTMLAudit {
		auditDiags, auditErr := AuditDir(stageDir, AuditOptions{
			BaseURL:            s.cfg.BaseURL,
			BasePath:           bp,
			AllowExternalForms: s.cfg.AllowExternalForms,
			SkipLinkCheck:      s.cfg.SkipLinkCheck,
			CheckFragments:     s.cfg.CheckFragments,
			ExcludedPaths:      plan.ExcludedPaths,
			ExcludedPrefixes:   plan.ExcludedPrefixes,
			RedirectFroms:      redirectFroms,
		})
		if auditErr != nil {
			return nil, auditErr
		}
		report.Diagnostics = append(report.Diagnostics, auditDiags...)
	}

	slices.Sort(files)
	report.Files = slices.Compact(files)
	sortDiagnostics(report.Diagnostics)
	report.OK = !report.HasErrors()

	if !report.OK {
		return report, fmt.Errorf("staticsite: build failed with %d error(s)", len(report.Errors()))
	}

	if !dryRun {
		if err := publishStageDir(stageDir, s.cfg.OutputDir); err != nil {
			return report, fmt.Errorf("staticsite: publish %q: %w", s.cfg.OutputDir, err)
		}
		stageDir = "" // published; do not delete in defer
	}

	return report, nil
}

func (s *Site) requestHostAndScheme() (string, bool) {
	if h := baseHost(s.cfg.BaseURL); h != "" {
		return h, baseIsHTTPS(s.cfg.BaseURL)
	}
	useHTTPS := s.app.Settings.SecureRedirect && !s.app.Settings.Debug
	for _, h := range s.app.Settings.AllowedHosts {
		h = strings.TrimSpace(h)
		if h != "" && h != "*" && !strings.HasPrefix(h, ".") && !strings.Contains(h, "*") {
			return h, useHTTPS
		}
	}
	return "localhost", useHTTPS
}

type trapWriter struct {
	*httptest.ResponseRecorder
	panicMu  sync.Mutex
	panicVal any
	panicked bool
}

// ReportPanic satisfies the optional panic observer hook in cicadel's limits middleware.
func (tw *trapWriter) ReportPanic(v any) {
	tw.panicMu.Lock()
	tw.panicked = true
	tw.panicVal = v
	tw.panicMu.Unlock()
}

func (s *Site) renderOne(
	ctx context.Context,
	routeLabel string,
	urlPath string,
	expectedStatus int,
	host string,
	useHTTPS bool,
	dbWrites *dbWriteTracker,
) ([]byte, string, []Diagnostic) {
	reqCtx := context.WithValue(ctx, renderRouteKey{}, routeLabel)
	req := httptest.NewRequest(http.MethodGet, urlPath, nil).WithContext(reqCtx)
	req.Host = host
	if useHTTPS {
		req = security.MarkHTTPS(req)
	}

	tw := &trapWriter{ResponseRecorder: httptest.NewRecorder()}
	var directPanic any
	var directPanicked bool
	func() {
		defer func() {
			if v := recover(); v != nil {
				directPanicked = true
				directPanic = v
			}
		}()
		s.app.ServeHTTP(tw, req)
	}()

	var diags []Diagnostic
	tw.panicMu.Lock()
	panicked := directPanicked || tw.panicked
	panicVal := directPanic
	if !directPanicked && tw.panicked {
		panicVal = tw.panicVal
	}
	tw.panicMu.Unlock()

	if panicked {
		diags = append(diags, Diagnostic{
			Layer:    LayerRuntime,
			Severity: SeverityError,
			Code:     CodeRuntimePanic,
			Route:    routeLabel,
			Reason:   fmt.Sprintf("handler panicked while rendering %s: %v", urlPath, panicVal),
			FixHint:  "Fix the panic in the route handler before static export.",
		})
	}

	// Check attributed DB writes for this route.
	if dbWrites != nil {
		for _, op := range dbWrites.drainRoute(routeLabel) {
			diags = append(diags, Diagnostic{
				Layer:    LayerRuntime,
				Severity: SeverityError,
				Code:     CodeRuntimeDBWrite,
				Route:    routeLabel,
				Reason:   fmt.Sprintf("handler attempted a database write while rendering %s (%s)", urlPath, op),
				FixHint:  "Static render handlers must be read-only. Remove database writes or mark the route urls.NoStatic.",
			})
		}
	}

	resp := tw.Result()
	defer func() { _ = resp.Body.Close() }()

	// Trap: Set-Cookie header.
	if len(resp.Header.Values("Set-Cookie")) > 0 {
		diags = append(diags, Diagnostic{
			Layer:    LayerRuntime,
			Severity: SeverityError,
			Code:     CodeRuntimeSetCookie,
			Route:    routeLabel,
			Reason:   fmt.Sprintf("rendering %s emitted a Set-Cookie response header", urlPath),
			FixHint:  "Avoid session or CSRF cookies on statically exported routes; exclude dynamic routes with urls.NoStatic.",
		})
	}

	// Trap: Dynamic Vary header (Cookie, Authorization, HX-Request).
	for _, v := range resp.Header.Values("Vary") {
		for token := range strings.SplitSeq(v, ",") {
			norm := strings.ToLower(strings.TrimSpace(token))
			if norm == "cookie" || norm == "authorization" || norm == "hx-request" {
				diags = append(diags, Diagnostic{
					Layer:    LayerRuntime,
					Severity: SeverityError,
					Code:     CodeRuntimeDynamicVary,
					Route:    routeLabel,
					Reason:   fmt.Sprintf("rendering %s returned Vary: %s", urlPath, strings.TrimSpace(token)),
					FixHint:  "Remove per-user or HTMX-varying response behavior on static routes, or mark the route urls.NoStatic.",
				})
			}
		}
	}

	// Trap: Cache-Control: no-store.
	if !s.cfg.AllowNoStore {
		for _, cc := range resp.Header.Values("Cache-Control") {
			for directive := range strings.SplitSeq(cc, ",") {
				if strings.EqualFold(strings.TrimSpace(directive), "no-store") {
					diags = append(diags, Diagnostic{
						Layer:    LayerRuntime,
						Severity: SeverityError,
						Code:     CodeRuntimeNoStore,
						Route:    routeLabel,
						Reason:   fmt.Sprintf("rendering %s returned Cache-Control: no-store", urlPath),
						FixHint:  "Remove no-store for cacheable static output, set Config.AllowNoStore=true if intentional, or exclude the route.",
					})
				}
			}
		}
	}

	// Trap: Query-driven redirect location.
	if loc := resp.Header.Get("Location"); loc != "" && strings.Contains(loc, "?") {
		diags = append(diags, Diagnostic{
			Layer:    LayerRuntime,
			Severity: SeverityError,
			Code:     CodeRuntimeQueryInspect,
			Route:    routeLabel,
			Reason:   fmt.Sprintf("rendering %s redirected to query-parameterized location %q", urlPath, loc),
			FixHint:  "Static routes cannot rely on dynamic login or query redirects; mark dynamic routes urls.NoStatic.",
		})
	}

	// Trap: Unexpected status code.
	if !panicked && resp.StatusCode != expectedStatus {
		reason := fmt.Sprintf("rendering %s returned HTTP %d (expected %d)", urlPath, resp.StatusCode, expectedStatus)
		if loc := resp.Header.Get("Location"); loc != "" {
			reason += fmt.Sprintf(" -> Location: %s", loc)
		}
		diags = append(diags, Diagnostic{
			Layer:    LayerRuntime,
			Severity: SeverityError,
			Code:     CodeRuntimeUnexpectedStatus,
			Route:    routeLabel,
			Reason:   reason,
			FixHint:  "Ensure static routes return 200 OK (or configure ErrorPages / Redirects), and exclude auth-gated or dynamic routes.",
		})
	}

	body, _ := io.ReadAll(resp.Body)
	return body, resp.Header.Get("Content-Type"), diags
}

type dbWriteTracker struct {
	mu           sync.Mutex
	byRoute      map[string][]string
	unattributed []string
}

func (t *dbWriteTracker) record(ctx context.Context, op string) {
	route, _ := ctx.Value(renderRouteKey{}).(string)
	t.mu.Lock()
	defer t.mu.Unlock()
	if route != "" {
		t.byRoute[route] = append(t.byRoute[route], op)
	} else {
		t.unattributed = append(t.unattributed, op)
	}
}

func (t *dbWriteTracker) drainRoute(route string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	ops := t.byRoute[route]
	delete(t.byRoute, route)
	return ops
}

func (t *dbWriteTracker) drainUnattributed() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	ops := t.unattributed
	t.unattributed = nil
	return ops
}

func attachDBWriteTracker(db *gorm.DB) (*dbWriteTracker, func(), error) {
	tracker := &dbWriteTracker{byRoute: make(map[string][]string)}
	id := dbObserverSeq.Add(1)
	cbCreate := fmt.Sprintf("cicadel:staticsite:%d:create", id)
	cbUpdate := fmt.Sprintf("cicadel:staticsite:%d:update", id)
	cbDelete := fmt.Sprintf("cicadel:staticsite:%d:delete", id)
	cbRaw := fmt.Sprintf("cicadel:staticsite:%d:raw", id)

	observe := func(op string) func(*gorm.DB) {
		return func(tx *gorm.DB) {
			if errors.Is(tx.Error, database.ErrReadOnly) {
				ctx := context.Background()
				if tx.Statement != nil && tx.Statement.Context != nil {
					ctx = tx.Statement.Context
				}
				tracker.record(ctx, op)
			}
		}
	}

	if err := db.Callback().Create().After("*").Register(cbCreate, observe("INSERT")); err != nil {
		return nil, nil, err
	}
	if err := db.Callback().Update().After("*").Register(cbUpdate, observe("UPDATE")); err != nil {
		_ = db.Callback().Create().Remove(cbCreate)
		return nil, nil, err
	}
	if err := db.Callback().Delete().After("*").Register(cbDelete, observe("DELETE")); err != nil {
		_ = db.Callback().Create().Remove(cbCreate)
		_ = db.Callback().Update().Remove(cbUpdate)
		return nil, nil, err
	}
	if err := db.Callback().Raw().After("*").Register(cbRaw, observe("RAW WRITE")); err != nil {
		_ = db.Callback().Create().Remove(cbCreate)
		_ = db.Callback().Update().Remove(cbUpdate)
		_ = db.Callback().Delete().Remove(cbDelete)
		return nil, nil, err
	}

	cleanup := func() {
		_ = db.Callback().Raw().Remove(cbRaw)
		_ = db.Callback().Delete().Remove(cbDelete)
		_ = db.Callback().Update().Remove(cbUpdate)
		_ = db.Callback().Create().Remove(cbCreate)
	}
	return tracker, cleanup, nil
}

func isHTMLContentType(ct, outputPath string) bool {
	if strings.Contains(strings.ToLower(ct), "text/html") {
		return true
	}
	return ct == "" && strings.EqualFold(filepath.Ext(outputPath), ".html")
}

// rewriteHTMLBasePath prefixes root-relative internal HTML URL attributes with
// basePath (for example "/repo") without touching external URLs, protocol-relative
// URLs, inline scripts, or already-prefixed paths.
func rewriteHTMLBasePath(src []byte, basePath string) []byte {
	if basePath == "" {
		return src
	}
	z := html.NewTokenizer(bytes.NewReader(src))
	var out bytes.Buffer
	out.Grow(len(src) + 128)
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			out.Write(z.Raw())
			continue
		}
		tok := z.Token()
		changed := false
		for i := range tok.Attr {
			key := strings.ToLower(tok.Attr[i].Key)
			switch key {
			case "href", "src", "action", "poster":
				rewritten := prefixBasePath(tok.Attr[i].Val, basePath)
				if rewritten != tok.Attr[i].Val {
					tok.Attr[i].Val = rewritten
					changed = true
				}
			case "srcset":
				rewritten := rewriteSrcsetBasePath(tok.Attr[i].Val, basePath)
				if rewritten != tok.Attr[i].Val {
					tok.Attr[i].Val = rewritten
					changed = true
				}
			}
		}
		if !changed {
			out.Write(z.Raw())
		} else {
			out.WriteString(tok.String())
		}
	}
	return out.Bytes()
}

func prefixBasePath(raw, basePath string) string {
	if basePath == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return raw
	}
	if raw == basePath || strings.HasPrefix(raw, basePath+"/") || strings.HasPrefix(raw, basePath+"?") || strings.HasPrefix(raw, basePath+"#") {
		return raw
	}
	return basePath + raw
}

func rewriteSrcsetBasePath(srcset, basePath string) string {
	parts := strings.Split(srcset, ",")
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		fields[0] = prefixBasePath(fields[0], basePath)
		parts[i] = strings.Join(fields, " ")
	}
	return strings.Join(parts, ", ")
}

func renderHTMLRedirect(target string) string {
	esc := stdhtml.EscapeString(target)
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Redirecting…</title>
<link rel="canonical" href="%s">
<meta http-equiv="refresh" content="0; url=%s">
</head>
<body>
<p>Redirecting to <a href="%s">%s</a>.</p>
</body>
</html>
`, esc, esc, esc, esc)
}

func writeStageFile(stageDir, relSlash string, data []byte) error {
	target := filepath.Join(stageDir, filepath.FromSlash(relSlash))
	if !withinDir(stageDir, target) {
		return fmt.Errorf("output path %q escapes staging directory", relSlash)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o644)
}

func copyAssetDir(srcDir, stageDir, prefix string) (int, []string, error) {
	info, err := os.Stat(srcDir)
	if err != nil {
		return 0, nil, err
	}
	if !info.IsDir() {
		return 0, nil, fmt.Errorf("%q is not a directory", srcDir)
	}
	cleanPrefix := strings.Trim(prefix, "/")
	var count int
	var files []string
	err = filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p != srcDir && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, relErr := filepath.Rel(srcDir, p)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if cleanPrefix != "" {
			relSlash = cleanPrefix + "/" + relSlash
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		if writeErr := writeStageFile(stageDir, relSlash, data); writeErr != nil {
			return writeErr
		}
		count++
		files = append(files, relSlash)
		return nil
	})
	return count, files, err
}

func publishStageDir(stageDir, outDir string) error {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	if err := os.Chmod(stageDir, 0o755); err != nil {
		return err
	}
	var backup string
	if _, statErr := os.Stat(absOut); statErr == nil {
		backupDir, tmpErr := os.MkdirTemp(filepath.Dir(absOut), ".staticsite-prev-*")
		if tmpErr != nil {
			return tmpErr
		}
		_ = os.Remove(backupDir)
		if renErr := os.Rename(absOut, backupDir); renErr != nil {
			return renErr
		}
		backup = backupDir
	}
	if err := os.Rename(stageDir, absOut); err != nil {
		if backup != "" {
			_ = os.Rename(backup, absOut)
		}
		return err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return nil
}
