package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

// demoApp is a realistic Cicadel-style multi-role, multi-tenant server-rendered
// web app used to verify live headless Chrome CDP isolation, semantic locators,
// UIKit drivers, security assertions, screencast capture, and ffmpeg compositing.
type demoApp struct {
	mu       sync.Mutex
	projects []string
	sessions map[string]e2e.Persona
}

func newDemoApp(personas map[string]e2e.Persona) *demoApp {
	return &demoApp{
		projects: []string{"Q3 Launch Plan"},
		sessions: make(map[string]e2e.Persona),
	}
}

func (a *demoApp) Handler(personas map[string]e2e.Persona) http.Handler {
	byEmail := make(map[string]e2e.Persona, len(personas))
	for _, p := range personas {
		byEmail[strings.ToLower(p.Email)] = p
	}

	mux := http.NewServeMux()

	currentUser := func(r *http.Request) (e2e.Persona, bool) {
		c, err := r.Cookie("cicadel_session")
		if err != nil || c.Value == "" {
			return e2e.Persona{}, false
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		p, ok := a.sessions[c.Value]
		return p, ok
	}

	mux.HandleFunc("/accounts/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
			pass := r.FormValue("password")
			p, ok := byEmail[email]
			if !ok || p.Password != pass {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `<!DOCTYPE html><html><body><main><div role="alert">Invalid credentials</div></main></body></html>`)
				return
			}
			tok := fmt.Sprintf("sess-%s-%s", p.TenantSlug, p.Role)
			a.mu.Lock()
			a.sessions[tok] = p
			a.mu.Unlock()
			http.SetCookie(w, &http.Cookie{
				Name:     "cicadel_session",
				Value:    tok,
				Path:     "/",
				HttpOnly: true,
			})
			http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Sign In</title>
<style>body{margin:0;font-family:system-ui,sans-serif;background:#f8fafc;color:#0f172a;padding:32px;}</style>
</head><body>
<main>
  <h1>Sign In</h1>
  <form method="post" action="/accounts/login">
    <input type="hidden" name="csrf_token" value="demo-csrf-token">
    <label for="email">Email</label>
    <input id="email" type="email" name="email" required>
    <label for="password">Password</label>
    <input id="password" type="password" name="password" required>
    <button type="submit">Sign In</button>
  </form>
</main>
</body></html>`)
	})

	renderShell := func(w http.ResponseWriter, p e2e.Persona, title, flashMsg, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-store")
		flashHTML := ""
		if flashMsg != "" {
			flashHTML = fmt.Sprintf(`<ul aria-label="Notifications"><li role="status" data-level="success"><span>%s</span></li></ul>`, html.EscapeString(flashMsg))
		}
		fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>%s</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; font-family: system-ui, sans-serif; background: #f8fafc; color: #0f172a; }
  header { background: #0f172a; color: #f8fafc; padding: 12px 20px; display: flex; align-items: center; justify-content: space-between; }
  header a { color: #e2e8f0; text-decoration: none; margin-right: 14px; }
  .desktop-nav { display: flex; gap: 12px; }
  .mobile-menu { display: none; }
  @media (max-width: 640px) {
    .desktop-nav { display: none; }
    .mobile-menu { display: block; }
  }
  main { max-width: 960px; margin: 24px auto; padding: 0 20px; }
  table { width: 100%%; border-collapse: collapse; background: white; margin-top: 16px; }
  th, td { padding: 10px 12px; border: 1px solid #e2e8f0; text-align: left; }
  button { padding: 8px 14px; background: #4f46e5; color: white; border: 0; border-radius: 6px; cursor: pointer; }
  input { padding: 8px; border: 1px solid #cbd5e1; border-radius: 6px; }
</style>
</head><body>
<header role="banner">
  <span data-testid="user-badge">%s (%s)</span>
  <nav class="desktop-nav" aria-label="Primary navigation">
    <a href="/dashboard">Dashboard</a>
    <a href="/projects/new">New Project</a>
    <a href="/admin/settings">Admin Settings</a>
  </nav>
  <details class="mobile-menu">
    <summary aria-label="Toggle navigation">Menu</summary>
    <nav aria-label="Mobile navigation">
      <a href="/dashboard">Dashboard</a>
      <a href="/projects/new">New Project</a>
      <a href="/admin/settings">Admin Settings</a>
    </nav>
  </details>
</header>
<main>
  %s
  %s
</main>
</body></html>`, html.EscapeString(title), html.EscapeString(p.DisplayName), html.EscapeString(p.Role), flashHTML, body)
	}

	mux.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		p, ok := currentUser(r)
		if !ok {
			http.Redirect(w, r, "/accounts/login?next=/dashboard", http.StatusSeeOther)
			return
		}
		a.mu.Lock()
		rows := make([]string, len(a.projects))
		for i, name := range a.projects {
			rows[i] = fmt.Sprintf(`<tr><td>%s</td><td>Active</td></tr>`, html.EscapeString(name))
		}
		a.mu.Unlock()
		flashMsg := r.URL.Query().Get("flash")
		body := fmt.Sprintf(`
<h1>Workspace Dashboard</h1>
<p>Signed in as %s</p>
<div style="margin:12px 0;">
  <button type="button" onclick="document.getElementById('confirm-archive').showModal()">Archive Workspace</button>
</div>
<dialog id="confirm-archive">
  <h2>Confirm Archive</h2>
  <p>Are you sure you want to archive?</p>
  <button type="button" onclick="document.getElementById('confirm-archive').close(); document.getElementById('archive-msg').textContent='Archive confirmed';">Confirm</button>
</dialog>
<div id="archive-msg" role="status"></div>
<table><thead><tr><th>Project</th><th>Status</th></tr></thead><tbody>%s</tbody></table>
`, html.EscapeString(p.Email), strings.Join(rows, ""))
		renderShell(w, p, "Dashboard", flashMsg, body)
	})

	mux.HandleFunc("/projects/new", func(w http.ResponseWriter, r *http.Request) {
		p, ok := currentUser(r)
		if !ok {
			http.Redirect(w, r, "/accounts/login?next=/projects/new", http.StatusSeeOther)
			return
		}
		body := `
<h1>Create Project</h1>
<form method="post" action="/projects">
  <input type="hidden" name="csrf_token" value="demo-csrf-token">
  <div>
    <label for="proj-name">Project Name</label>
    <input id="proj-name" type="text" name="name" placeholder="Enter project name" required>
  </div>
  <div style="margin-top:12px;">
    <button type="submit">Create Project</button>
  </div>
</form>`
		renderShell(w, p, "New Project", "", body)
	})

	mux.HandleFunc("/projects", func(w http.ResponseWriter, r *http.Request) {
		_, ok := currentUser(r)
		if !ok {
			http.Redirect(w, r, "/accounts/login", http.StatusSeeOther)
			return
		}
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		name := strings.TrimSpace(r.FormValue("name"))
		if name != "" {
			a.mu.Lock()
			a.projects = append(a.projects, name)
			a.mu.Unlock()
		}
		http.Redirect(w, r, "/dashboard?flash=Project+created", http.StatusSeeOther)
	})

	mux.HandleFunc("/admin/settings", func(w http.ResponseWriter, r *http.Request) {
		p, ok := currentUser(r)
		if !ok {
			http.Redirect(w, r, "/accounts/login?next=/admin/settings", http.StatusSeeOther)
			return
		}
		if p.Role != "admin" {
			w.Header().Set("Cache-Control", "private, no-store")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<!DOCTYPE html><html><body><main><h1>403 Forbidden</h1><div role="alert">Admin access required</div></main></body></html>`)
			return
		}
		renderShell(w, p, "Admin Settings", "", `<h1>Admin Settings</h1><p>Organization controls active.</p>`)
	})

	mux.HandleFunc("/tenants/northstar/secret", func(w http.ResponseWriter, r *http.Request) {
		p, ok := currentUser(r)
		if !ok {
			http.Redirect(w, r, "/accounts/login", http.StatusSeeOther)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if p.TenantSlug != "northstar-studio" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<!DOCTYPE html><html><body><main><h1>Not Found</h1></main></body></html>`)
			return
		}
		renderShell(w, p, "Northstar Secret", "", `<h1>Northstar Secret</h1><p>CONFIDENTIAL-NORTHSTAR-PAYLOAD</p>`)
	})

	return mux
}

func TestLiveChromeMultiRoleAndVideoPipeline(t *testing.T) {
	status := e2e.CheckEnvironment()
	if !status.ChromeAvailable {
		t.Skipf("skipping live Chrome E2E test: %s (%s)", status.ChromeError, status.ChromeInstallHint)
	}
	if !status.FFmpegAvailable {
		t.Skipf("skipping live ffmpeg video pipeline test: %s (%s)", status.FFmpegError, status.FFmpegInstallHint)
	}

	primary, mirror := e2e.DefaultTenants()
	personas := map[string]e2e.Persona{
		"admin":         primary.Personas["admin"],
		"member":        primary.Personas["member"],
		"tenantb_admin": mirror.Personas["admin"],
	}

	app := newDemoApp(personas)
	clipsDir := t.TempDir()
	outDir := t.TempDir()

	suite := e2e.NewSuite(t, e2e.Options{
		Handler:     app.Handler(personas),
		Personas:    personas,
		RecordVideo: true,
		VideoOutDir: clipsDir,
		Viewport:    e2e.ViewportDesktop,
	})

	// 1. Verify anonymous redirect security invariant.
	e2e.AssertAnonymousRedirects(t, suite.BaseURL(), "/dashboard", "/accounts/login")

	// 2. Admin workflow: create a project, verify flash + table row + dialog + admin settings.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "WF-ADMIN-01",
		Role:           "admin",
		Title:          "Create Project & Confirm Dialog",
		Story:          "As an admin, I want to create a project and confirm workspace actions so that work is tracked safely.",
		Module:         "projects",
		SpecFile:       "workflows/projects.yaml",
		LifecycleChain: "project-onboarding",
	})

	projectName := e2e.UniqueRecord(t, "Roadmap")
	suite.WithRoleContext("admin", func(p *e2e.Page) {
		e2e.AssertPrivateNoStore(t, p)

		// Verify isolated localStorage inside this BrowserContext.
		if err := p.Browser().Evaluate(context.Background(), `localStorage.setItem("role_marker", "admin")`, nil); err != nil {
			t.Fatalf("set admin localStorage: %v", err)
		}

		p.Step("Verify dashboard heading")
		if err := p.Kit().ExpectHeading("Workspace Dashboard"); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)

		p.Step("Navigate to New Project form")
		if err := p.Kit().NavClick("New Project"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading("Create Project"); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)

		p.Step("Fill and submit New Project form")
		if err := p.Kit().FillForm(map[string]string{
			"Project Name": projectName,
		}); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().SubmitForm("Create Project"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectFlash("Project created"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectTableRow(projectName); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)

		p.Step("Confirm archive modal dialog")
		if err := p.Kit().ConfirmAction("Archive Workspace", "Confirm"); err != nil {
			t.Fatal(err)
		}
		if err := p.ByText("Archive confirmed").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)
	})

	// 3. Member workflow in a separate isolated BrowserContext:
	//    verifies localStorage isolation, RBAC denial on /admin/settings, and shared persisted project row.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "WF-MEMBER-01",
		Role:           "member",
		Title:          "View Projects & Enforce RBAC",
		Story:          "As a member, I want to view workspace projects while being blocked from admin-only settings.",
		Module:         "projects",
		SpecFile:       "workflows/projects.yaml",
		LifecycleChain: "project-onboarding",
	})

	suite.WithRoleContext("member", func(p *e2e.Page) {
		// Verify zero cookie/localStorage leakage from admin's BrowserContext.
		var marker string
		if err := p.Browser().Evaluate(context.Background(), `localStorage.getItem("role_marker") || ""`, &marker); err != nil {
			t.Fatalf("read member localStorage: %v", err)
		}
		if marker != "" {
			t.Fatalf("BrowserContext isolation violation: member saw admin localStorage marker %q", marker)
		}

		p.Step("Verify member sees created project")
		if err := p.ByTestID("user-badge").ExpectText("Claire Okonkwo (member)"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectTableRow(projectName); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)

		p.Step("Verify member is denied admin settings")
		e2e.AssertRoleDeniedRoute(t, p, "/admin/settings")
		if err := p.Kit().ExpectAlert("Admin access required"); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)
	})

	// 4. Tenant B isolation check in a fresh BrowserContext.
	suite.Workflow(e2e.WorkflowMeta{
		ID:    "WF-TENANT-01",
		Role:  "tenantb_admin",
		Title: "Cross-Tenant Isolation Check",
		Story: "As a Tenant B admin, I must never see Tenant A records.",
	})
	suite.WithRoleContext("tenantb_admin", func(p *e2e.Page) {
		p.Step("Attempt cross-tenant route access")
		e2e.AssertTenantIsolated(t, p, "/tenants/northstar/secret", "CONFIDENTIAL-NORTHSTAR-PAYLOAD")
		p.Beat(150 * time.Millisecond)
	})

	// 5. Blank about:blank public context must NOT emit any clip.
	suite.WithRoleContext("public", func(p *e2e.Page) {
		// Intentionally never navigates.
	})

	// 6. Verify mobile viewport NavClick opens <details> drawer cleanly.
	mobileSuite := e2e.NewSuite(t, e2e.Options{
		Handler:     app.Handler(personas),
		Personas:    personas,
		RecordVideo: false,
		Viewport:    e2e.ViewportMobile,
	})
	mobileSuite.WithRoleContext("admin", func(p *e2e.Page) {
		if err := p.Kit().NavClick("Admin Settings"); err != nil {
			t.Fatalf("mobile NavClick failed: %v", err)
		}
		if err := p.Kit().ExpectHeading("Admin Settings"); err != nil {
			t.Fatalf("mobile Admin Settings heading failed: %v", err)
		}
	})

	// 6b. Inspect the raw admin clip metadata and verify animated frames differ over time.
	metaMatches, err := filepath.Glob(filepath.Join(clipsDir, "admin__*.meta.json"))
	if err != nil || len(metaMatches) == 0 {
		t.Fatalf("expected admin clip metadata in %s (err=%v)", clipsDir, err)
	}
	rawMetaBytes, err := os.ReadFile(metaMatches[0])
	if err != nil {
		t.Fatalf("read admin clip meta: %v", err)
	}
	var adminClipMeta video.ClipMeta
	if err := json.Unmarshal(rawMetaBytes, &adminClipMeta); err != nil {
		t.Fatalf("unmarshal admin clip meta: %v", err)
	}
	wantProfile := string(suite.Options().Video.Profile)
	wantFPS := suite.Options().Video.FPS
	wantCursor := suite.Options().Video.CursorEnabled()
	if adminClipMeta.CursorEnabled != wantCursor || adminClipMeta.Profile != wantProfile || adminClipMeta.FPS != wantFPS {
		t.Fatalf("unexpected admin clip metadata: profile=%q cursor=%v fps=%d (want profile=%q cursor=%v fps=%d)",
			adminClipMeta.Profile, adminClipMeta.CursorEnabled, adminClipMeta.FPS,
			wantProfile, wantCursor, wantFPS)
	}
	adminRawMP4 := filepath.Join(clipsDir, adminClipMeta.VideoFile)
	frameA := filepath.Join(t.TempDir(), "a.png")
	frameB := filepath.Join(t.TempDir(), "b.png")
	ctxExtract, cancelExtract := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelExtract()
	if err := exec.CommandContext(ctxExtract, status.FFmpegPath, "-y", "-ss", "0.25", "-i", adminRawMP4, "-frames:v", "1", frameA).Run(); err != nil {
		t.Fatalf("extract frameA from admin clip: %v", err)
	}
	if err := exec.CommandContext(ctxExtract, status.FFmpegPath, "-y", "-ss", "1.50", "-i", adminRawMP4, "-frames:v", "1", frameB).Run(); err != nil {
		t.Fatalf("extract frameB from admin clip: %v", err)
	}
	bytesA, errA := os.ReadFile(frameA)
	bytesB, errB := os.ReadFile(frameB)
	if errA != nil || errB != nil || len(bytesA) == 0 || len(bytesB) == 0 {
		t.Fatalf("failed reading extracted frames: errA=%v errB=%v", errA, errB)
	}
	if bytes.Equal(bytesA, bytesB) {
		t.Fatal("expected recorded admin clip frames at 0.25s and 1.50s to differ (animated cursor/interactions)")
	}

	// 7. Compose recorded clips into per-role chaptered MP4 reels, posters, manifest.json & gallery HTML!
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	manifest, err := video.Compose(ctx, video.ComposeOptions{
		ClipsDir:      clipsDir,
		OutDir:        outDir,
		KeepClips:     false,
		IntroDuration: 800 * time.Millisecond,
		FPS:           15,
	})
	if err != nil {
		t.Fatalf("video.Compose: %v", err)
	}

	reelsByRole := map[string]video.RoleReel{}
	for _, r := range manifest.Reels {
		reelsByRole[r.Role] = r
	}
	if _, hasPublic := reelsByRole["public"]; hasPublic {
		t.Fatal("blank about:blank public context should not produce a reel")
	}

	for _, role := range []string{"admin", "member", "lifecycle-chains"} {
		reel, ok := reelsByRole[role]
		if !ok {
			t.Fatalf("missing expected reel %q in manifest (got %+v)", role, manifest.Reels)
		}
		mp4Path := filepath.Join(outDir, reel.VideoPath)
		info, err := video.ProbeStreamInfo(ctx, status.FFprobePath, mp4Path)
		if err != nil {
			t.Fatalf("ffprobe %s: %v", reel.VideoPath, err)
		}
		if info.Codec != "h264" || info.PixFmt != "yuv420p" {
			t.Errorf("%s stream format = %s/%s, want h264/yuv420p", reel.VideoPath, info.Codec, info.PixFmt)
		}
		if len(info.Chapters) != len(reel.Chapters) || len(info.Chapters) == 0 {
			t.Errorf("%s embedded chapters = %d, manifest chapters = %d", reel.VideoPath, len(info.Chapters), len(reel.Chapters))
		}
		posterBytes, err := os.ReadFile(filepath.Join(outDir, reel.PosterPath))
		if err != nil {
			t.Fatalf("read reel poster %s: %v", reel.PosterPath, err)
		}
		if _, err := png.Decode(bytes.NewReader(posterBytes)); err != nil {
			t.Fatalf("invalid PNG reel poster %s: %v", reel.PosterPath, err)
		}
	}

	manifestPath := filepath.Join(outDir, "manifest.json")
	indexPath, err := video.GenerateGallery(manifestPath, outDir)
	if err != nil {
		t.Fatalf("video.GenerateGallery: %v", err)
	}
	galleryHTML, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	htmlStr := string(galleryHTML)
	if strings.Contains(htmlStr, "https://") || strings.Contains(htmlStr, "http://") {
		t.Error("gallery HTML must have zero external CDN links")
	}
	for _, want := range []string{
		"WF-ADMIN-01",
		"WF-MEMBER-01",
		`Create Project \u0026 Confirm Dialog`,
		"Verify dashboard heading",
	} {
		if !strings.Contains(htmlStr, want) {
			t.Errorf("gallery HTML missing %q", want)
		}
	}
}
