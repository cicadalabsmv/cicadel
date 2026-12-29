package project

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/examples/articles/apps/articles"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"gorm.io/gorm"
)

func buildArticlesProject(ctx context.Context, _ ...string) (management.Manager, func(), error) {
	return Build(ctx, io.Discard)
}

func requireChrome(t *testing.T) {
	t.Helper()
	if _, err := e2e.FindChrome(""); err != nil {
		t.Skipf("skipping browser E2E test: Chrome unavailable (%v); install with: cicadel e2e install", err)
	}
}

func seedUser(t *testing.T, db *gorm.DB, persona e2e.Persona) articles.User {
	t.Helper()
	hash, err := security.HashPassword(persona.Password)
	if err != nil {
		t.Fatalf("hash password for %s: %v", persona.Email, err)
	}
	u := articles.User{
		Username:     persona.Email,
		PasswordHash: hash,
	}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create user %s: %v", persona.Email, err)
	}
	return u
}

func TestArticlesEditorWorkflows(t *testing.T) {
	requireChrome(t)

	primary, _ := e2e.DefaultTenants()
	editorPersona := primary.Personas["admin"]
	peerPersona := primary.Personas["member"]

	suite := e2e.NewSuite(t, e2e.Options{
		BuildFunc: buildArticlesProject,
		LoginPath: "/login",
		Personas: map[string]e2e.Persona{
			"editor": editorPersona,
		},
	})

	seedUser(t, suite.Project().DB, editorPersona)
	seedUser(t, suite.Project().DB, peerPersona)

	initialTitle := e2e.UniqueRecord(t, "Launch Notes")
	initialBody := "Cicadel ships deterministic workflow specs and pure-Go browser E2E verification."
	updatedTitle := initialTitle + " (Revised)"
	updatedBody := "Updated edition with verified cross-role publishing and SQLite/PostgreSQL parity."

	// EDITOR-01: Open New Article Composer.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "EDITOR-01",
		Role:           "editor",
		Title:          "Open New Article Composer",
		Story:          "As an editor, I want to open the new article composer so that I can draft a story with CSRF protection.",
		Module:         "articles",
		SpecFile:       "apps/articles/urls.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	suite.WithRoleContext("editor", func(p *e2e.Page) {
		p.Step("Verify signed-in articles index")
		if err := p.Kit().ExpectHeading("Articles"); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(250 * time.Millisecond)

		p.Step("Open new article composer")
		if err := p.ByRole("link", "Write an article").Click(); err != nil {
			t.Fatal(err)
		}
		if err := p.WaitForURL("/articles/new"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading("Edit article"); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		if err := p.ByLabel("Title").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		if err := p.ByLabel("Body").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		p.Beat(250 * time.Millisecond)
	})

	// EDITOR-02: Publish New Article.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "EDITOR-02",
		Role:           "editor",
		Title:          "Publish New Article",
		Story:          "As an editor, I want to publish a new article with validated title and body so that public readers can discover and read it.",
		Module:         "articles",
		SpecFile:       "apps/articles/urls.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	var articlePath string
	suite.WithRoleContext("editor", func(p *e2e.Page) {
		p.Step("Navigate to new article form")
		p.Goto("/articles/new")
		if err := p.Kit().ExpectHeading("Edit article"); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(200 * time.Millisecond)

		p.Step("Draft and publish new article")
		if err := p.Kit().FillForm(map[string]string{
			"Title": initialTitle,
			"Body":  initialBody,
		}); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)
		if err := p.Kit().SubmitForm("Save"); err != nil {
			t.Fatal(err)
		}
		if err := p.WaitForURL("/articles/"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading(initialTitle); err != nil {
			t.Fatal(err)
		}
		if err := p.ByText(initialBody).ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)

		parsed, err := url.Parse(p.URL())
		if err != nil {
			t.Fatalf("parse article URL %q: %v", p.URL(), err)
		}
		articlePath = parsed.Path
		p.Beat(250 * time.Millisecond)
	})
	if articlePath == "" || articlePath == "/articles/new" {
		t.Fatalf("expected published article path, got %q", articlePath)
	}

	// EDITOR-03: Open Owned Article Editor (+ verify non-owner editor is denied HTTP 403).
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "EDITOR-03",
		Role:           "editor",
		Title:          "Open Owned Article Editor",
		Story:          "As an editor, I want to open the edit form for my own article so that I can revise published content.",
		Module:         "articles",
		SpecFile:       "apps/articles/urls.go",
		LifecycleChain: "article-revision-lifecycle",
	})
	suite.WithRoleContext("editor", func(p *e2e.Page) {
		p.Step("Open owned article detail")
		p.Goto(articlePath)
		if err := p.Kit().ExpectHeading(initialTitle); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(200 * time.Millisecond)

		p.Step("Open article editor for owned story")
		if err := p.ByRole("link", "Edit").Click(); err != nil {
			t.Fatal(err)
		}
		if err := p.WaitForURL(articlePath + "/edit"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading("Edit article"); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(250 * time.Millisecond)
	})

	// Negative RBAC boundary: another authenticated editor cannot edit Maya's article (HTTP 403).
	peerSuite := e2e.NewSuite(t, e2e.Options{
		Handler:     suite.Project().App,
		LoginPath:   "/login",
		VideoOutDir: t.TempDir(),
		Personas: map[string]e2e.Persona{
			"peer": peerPersona,
		},
	})
	peerPage := peerSuite.LoginAs("peer")
	e2e.AssertRoleDeniedRoute(t, peerPage, articlePath+"/edit")
	if got := peerPage.Status(); got != 403 {
		t.Fatalf("expected non-owner editor GET %s/edit to return 403, got %d", articlePath, got)
	}

	// EDITOR-04: Update Owned Article.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "EDITOR-04",
		Role:           "editor",
		Title:          "Update Owned Article",
		Story:          "As an editor, I want to save edits to my own article so that public readers see the latest version.",
		Module:         "articles",
		SpecFile:       "apps/articles/urls.go",
		LifecycleChain: "article-revision-lifecycle",
	})
	suite.WithRoleContext("editor", func(p *e2e.Page) {
		p.Step("Open owned article edit form")
		p.Goto(articlePath + "/edit")
		if err := p.Kit().ExpectHeading("Edit article"); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(200 * time.Millisecond)

		p.Step("Save revised title and body")
		if err := p.Kit().FillForm(map[string]string{
			"Title": updatedTitle,
			"Body":  updatedBody,
		}); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)
		if err := p.Kit().SubmitForm("Save"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading(updatedTitle); err != nil {
			t.Fatal(err)
		}
		if err := p.ByText(updatedBody).ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(250 * time.Millisecond)
	})

	// EDITOR-05: Sign Out Editor Session.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "EDITOR-05",
		Role:           "editor",
		Title:          "Sign Out Editor Session",
		Story:          "As an editor, I want to sign out and destroy my browser session so that subsequent requests revert to anonymous public access.",
		Module:         "articles",
		SpecFile:       "apps/articles/views.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	suite.WithRoleContext("editor", func(p *e2e.Page) {
		p.Step("View signed-in index with Sign out control")
		p.Goto("/")
		if err := p.ByRole("link", "Write an article").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(200 * time.Millisecond)

		p.Step("Submit CSRF-protected Sign out")
		if err := p.ByRole("button", "Sign out").Click(); err != nil {
			t.Fatal(err)
		}
		if err := p.ByRole("link", "Sign in").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)

		p.Step("Verify destroyed session is denied editor composer")
		e2e.AssertRoleDeniedRoute(t, p, "/articles/new")
		if got := p.Status(); got != 401 {
			t.Fatalf("expected signed-out GET /articles/new to return 401, got %d", got)
		}
		p.Beat(200 * time.Millisecond)
	})
}

func TestArticlesPublicWorkflows(t *testing.T) {
	requireChrome(t)

	primary, _ := e2e.DefaultTenants()
	editorPersona := primary.Personas["admin"]

	suite := e2e.NewSuite(t, e2e.Options{
		BuildFunc: buildArticlesProject,
		LoginPath: "/login",
		Personas: map[string]e2e.Persona{
			"editor": editorPersona,
		},
	})

	author := seedUser(t, suite.Project().DB, editorPersona)
	publishedTitle := e2e.UniqueRecord(t, "Public Dispatch")
	publishedBody := "Verified public story handed off from editor publishing."
	seeded := articles.Article{
		Title:    publishedTitle,
		Body:     publishedBody,
		AuthorID: author.ID,
	}
	if err := suite.Project().DB.Omit("Author").Create(&seeded).Error; err != nil {
		t.Fatalf("seed article: %v", err)
	}

	// PUBLIC-01: Browse Published Articles (+ verify anonymous denial on /articles/new).
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "PUBLIC-01",
		Role:           "public",
		Title:          "Browse Published Articles",
		Story:          "As a public reader, I want to browse the published articles index so that I can discover stories to read.",
		Module:         "articles",
		SpecFile:       "apps/articles/views.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	suite.WithRoleContext("public", func(p *e2e.Page) {
		p.Step("Open public articles index")
		p.Goto("/")
		if err := p.Kit().ExpectHeading("Articles"); err != nil {
			t.Fatal(err)
		}
		if err := p.ByRole("link", "Sign in").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		if err := p.ByRole("link", publishedTitle).ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		p.Beat(250 * time.Millisecond)

		p.Step("Verify anonymous reader is denied article composer")
		e2e.AssertRoleDeniedRoute(t, p, "/articles/new")
		if got := p.Status(); got != 401 {
			t.Fatalf("expected anonymous GET /articles/new to return 401, got %d", got)
		}
		p.Beat(200 * time.Millisecond)
	})

	// PUBLIC-02: Read Article Detail (+ verify anonymous denial on /articles/{id}/edit).
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "PUBLIC-02",
		Role:           "public",
		Title:          "Read Article Detail",
		Story:          "As a public reader, I want to read an article detail page with author attribution so that I can read published content safely.",
		Module:         "articles",
		SpecFile:       "apps/articles/views.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	suite.WithRoleContext("public", func(p *e2e.Page) {
		p.Step("Select published article from index")
		p.Goto("/")
		if err := p.ByRole("link", publishedTitle).Click(); err != nil {
			t.Fatal(err)
		}
		if err := p.WaitForURL("/articles/"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading(publishedTitle); err != nil {
			t.Fatal(err)
		}
		if err := p.ByText(publishedBody).ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		if err := p.ByText(author.Username).ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		if err := p.ByRole("link", "Edit").ExpectCount(0); err != nil {
			t.Fatal(err)
		}
		p.Beat(250 * time.Millisecond)

		parsed, err := url.Parse(p.URL())
		if err != nil {
			t.Fatalf("parse detail URL %q: %v", p.URL(), err)
		}
		p.Step("Verify anonymous reader is denied article edit route")
		e2e.AssertRoleDeniedRoute(t, p, parsed.Path+"/edit")
		if got := p.Status(); got != 401 {
			t.Fatalf("expected anonymous GET %s/edit to return 401, got %d", parsed.Path, got)
		}
		p.Beat(200 * time.Millisecond)
	})

	// PUBLIC-03: Fetch Articles JSON Feed.
	suite.Workflow(e2e.WorkflowMeta{
		ID:       "PUBLIC-03",
		Role:     "public",
		Title:    "Fetch Articles JSON Feed",
		Story:    "As a public reader, I want to fetch the articles JSON feed so that external clients can list published titles without exposing credentials.",
		Module:   "articles",
		SpecFile: "apps/articles/views.go",
	})
	suite.WithRoleContext("public", func(p *e2e.Page) {
		p.Step("Fetch public JSON articles feed")
		p.Goto("/api/articles")
		if err := p.ByText(publishedTitle).ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		html := p.HTML()
		if strings.Contains(html, "PasswordHash") || strings.Contains(html, "password_hash") {
			t.Fatalf("public API feed leaked password hash field")
		}
		p.Beat(250 * time.Millisecond)
	})

	// PUBLIC-04: Open Editor Sign-In Page.
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "PUBLIC-04",
		Role:           "public",
		Title:          "Open Editor Sign-In Page",
		Story:          "As a public visitor, I want to open the editor sign-in page so that I can authenticate with my author credentials.",
		Module:         "articles",
		SpecFile:       "apps/articles/urls.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	suite.WithRoleContext("public", func(p *e2e.Page) {
		p.Step("Navigate from index to sign-in page")
		p.Goto("/")
		if err := p.ByRole("link", "Sign in").Click(); err != nil {
			t.Fatal(err)
		}
		if err := p.WaitForURL("/login"); err != nil {
			t.Fatal(err)
		}
		if err := p.Kit().ExpectHeading("Sign in"); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		if err := p.ByLabel("Username").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		if err := p.ByLabel("Password").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		p.Beat(250 * time.Millisecond)
	})

	// PUBLIC-05: Submit Editor Credentials (handoff to authenticated editor session).
	suite.Workflow(e2e.WorkflowMeta{
		ID:             "PUBLIC-05",
		Role:           "public",
		Title:          "Submit Editor Credentials",
		Story:          "As a public visitor, I want to submit my username and password with CSRF protection so that I can start an authenticated editor session.",
		Module:         "articles",
		SpecFile:       "apps/articles/urls.go",
		LifecycleChain: "article-publishing-lifecycle",
	})
	suite.WithRoleContext("public", func(p *e2e.Page) {
		p.Step("Open sign-in form and submit credentials")
		p.Goto("/login")
		if err := p.Kit().FillForm(map[string]string{
			"Username": editorPersona.Email,
			"Password": editorPersona.Password,
		}); err != nil {
			t.Fatal(err)
		}
		p.Beat(200 * time.Millisecond)
		if err := p.Kit().SubmitForm("Sign in"); err != nil {
			t.Fatal(err)
		}

		p.Step("Verify handoff into authenticated editor session")
		if err := p.ByRole("link", "Write an article").ExpectVisible(); err != nil {
			t.Fatal(err)
		}
		e2e.AssertPrivateNoStore(t, p)
		p.Beat(250 * time.Millisecond)
	})
}
