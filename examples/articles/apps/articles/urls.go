package articles

import (
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

func (v *Views) URLs() []urls.Route {
	return []urls.Route{
		urls.LoginNotRequired(urls.Path("GET", "/", "articles:list", v.List)),
		urls.LoginNotRequired(urls.Path("GET", "/articles/{id}", "articles:detail", v.Detail)),
		urls.LoginNotRequired(urls.Path("GET", "/api/articles", "articles:api", v.API)),
		urls.LoginNotRequired(urls.WithWorkflow(
			urls.Path("GET", "/login", "login", v.Login),
			workflows.Spec{
				ID:      "PUBLIC-04",
				Roles:   []string{"public"},
				Title:   "Open Editor Sign-In Page",
				Story:   "As a public visitor, I want to open the editor sign-in page so that I can authenticate with my author credentials.",
				Cadence: "daily",
				NegativeBoundaries: []string{
					"Sign-in form always includes a per-session CSRF token and Cache-Control: private, no-store",
				},
				Handoffs: []workflows.Handoff{
					{
						FromRole:     "public",
						ToRole:       "public",
						ToWorkflowID: "PUBLIC-05",
						Description:  "Visitor submits username and password credentials to start an editor session",
					},
				},
			},
		)),
		urls.LoginNotRequired(urls.WithWorkflow(
			urls.Path("POST", "/login", "login:submit", v.Login),
			workflows.Spec{
				ID:      "PUBLIC-05",
				Roles:   []string{"public"},
				Title:   "Submit Editor Credentials",
				Story:   "As a public visitor, I want to submit my username and password with CSRF protection so that I can start an authenticated editor session.",
				Cadence: "daily",
				NegativeBoundaries: []string{
					"Requests without a valid CSRF token are rejected with HTTP 403",
					"Invalid username or password returns HTTP 422 without leaking account existence",
				},
				Handoffs: []workflows.Handoff{
					{
						FromRole:     "public",
						ToRole:       "editor",
						ToWorkflowID: "EDITOR-01",
						Description:  "Authenticated session unlocks the editor article composer",
					},
				},
			},
		)),
		urls.Path("POST", "/logout", "logout", v.Logout),
		urls.WithWorkflow(
			urls.Path("GET", "/articles/new", "articles:new", v.Edit),
			workflows.Spec{
				ID:          "EDITOR-01",
				Roles:       []string{"editor"},
				Title:       "Open New Article Composer",
				Story:       "As an editor, I want to open the new article composer so that I can draft a story with CSRF protection.",
				Cadence:     "daily",
				AuthSummary: "authenticated editor session (Cache-Control: private, no-store)",
				NegativeBoundaries: []string{
					"Anonymous requests to GET /articles/new are rejected with HTTP 401",
				},
				Handoffs: []workflows.Handoff{
					{
						FromRole:     "editor",
						ToRole:       "editor",
						ToWorkflowID: "EDITOR-02",
						Description:  "Editor submits drafted title and body to publish the article",
					},
				},
			},
		),
		urls.WithWorkflow(
			urls.Path("POST", "/articles/new", "articles:create", v.Edit),
			workflows.Spec{
				ID:          "EDITOR-02",
				Roles:       []string{"editor"},
				Title:       "Publish New Article",
				Story:       "As an editor, I want to publish a new article with validated title and body so that public readers can discover and read it.",
				Cadence:     "daily",
				AuthSummary: "authenticated editor session + CSRF token (Cache-Control: private, no-store)",
				NegativeBoundaries: []string{
					"Anonymous requests to POST /articles/new are rejected with HTTP 401",
					"Requests without a valid CSRF token are rejected with HTTP 403",
					"Empty title or body fails validation with HTTP 422",
				},
				Handoffs: []workflows.Handoff{
					{
						FromRole:     "editor",
						ToRole:       "public",
						ToWorkflowID: "PUBLIC-01",
						Description:  "Published article appears immediately in the public articles index",
					},
				},
			},
		),
		urls.WithWorkflow(
			urls.Path("GET", "/articles/{id}/edit", "articles:edit", v.Edit),
			workflows.Spec{
				ID:          "EDITOR-03",
				Roles:       []string{"editor"},
				Title:       "Open Owned Article Editor",
				Story:       "As an editor, I want to open the edit form for my own article so that I can revise published content.",
				Cadence:     "weekly",
				AuthSummary: "authenticated article owner only (Cache-Control: private, no-store)",
				NegativeBoundaries: []string{
					"Anonymous requests return HTTP 401",
					"Another editor attempting to open an article they do not own receives HTTP 403",
				},
				Handoffs: []workflows.Handoff{
					{
						FromRole:     "editor",
						ToRole:       "editor",
						ToWorkflowID: "EDITOR-04",
						Description:  "Editor submits revised title and body to save changes",
					},
				},
			},
		),
		urls.WithWorkflow(
			urls.Path("POST", "/articles/{id}/edit", "articles:update", v.Edit),
			workflows.Spec{
				ID:          "EDITOR-04",
				Roles:       []string{"editor"},
				Title:       "Update Owned Article",
				Story:       "As an editor, I want to save edits to my own article so that public readers see the latest version.",
				Cadence:     "weekly",
				AuthSummary: "authenticated article owner + CSRF token (Cache-Control: private, no-store)",
				NegativeBoundaries: []string{
					"Anonymous requests return HTTP 401",
					"Non-owner editors receive HTTP 403",
					"Requests without a valid CSRF token are rejected with HTTP 403",
				},
				Handoffs: []workflows.Handoff{
					{
						FromRole:     "editor",
						ToRole:       "public",
						ToWorkflowID: "PUBLIC-02",
						Description:  "Updated article content is immediately readable on the public detail page",
					},
				},
			},
		),
	}
}
