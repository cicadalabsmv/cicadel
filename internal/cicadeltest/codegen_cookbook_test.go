package cicadeltest_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type cookbookProject struct {
	ID        int64     `gorm:"primaryKey"`
	Name      string    `gorm:"type:varchar(120);not null"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (cookbookProject) TableName() string { return "cookbook_projects" }

type cookbookTask struct {
	ID        int64     `gorm:"primaryKey"`
	OwnerID   int64     `gorm:"not null"`
	ProjectID *int64    `gorm:"type:bigint"`
	Title     string    `gorm:"type:varchar(160);not null"`
	Status    string    `gorm:"type:varchar(32);not null;default:'open'"`
	DueDate   time.Time `gorm:""`
	Version   int64     `gorm:"not null;default:1"`
}

func (cookbookTask) TableName() string { return "cookbook_tasks" }

type cookbookTaskInput struct {
	Title  *string `json:"title"`
	Status *string `json:"status"`
}

type cookbookTaskOutput struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// TestCodegenCookbookPatternsCompile verifies that all canonical core-module
// patterns documented in docs/codegen-cookbook.md compile and pass offline
// configuration validation against the real exported Cicadel APIs.
func TestCodegenCookbookPatternsCompile(t *testing.T) {
	t.Parallel()

	db, err := database.Offline()
	if err != nil {
		t.Fatalf("database.Offline: %v", err)
	}

	statusChoices := []forms.Choice{
		{Value: "open", Label: "Open"},
		{Value: "done", Label: "Done"},
	}

	projectScope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	userID := func(*http.Request) int64 { return 1 }

	// Section 1: views.NewResource with RelatedConfig (no KeyField, valid OrderBy),
	// date field formatting "2006-01-02", forms.Choice, PolicyOwner, Seed, BeforeSave, Actions.
	res, err := views.NewResource(views.ResourceConfig[cookbookTask]{
		DB:           db,
		Shell:        kit.ShellConfig{Brand: "Cookbook", BrandHref: "/"},
		CSRFToken:    func(context.Context) string { return "csrf-token" },
		Prefix:       "/tasks",
		Namespace:    "tasks",
		Title:        "Tasks",
		Singular:     "Task",
		VersionField: "Version",
		DefaultOrder: "-ID",
		LoginURL:     "/accounts/login",
		IsAuthenticated: func(*http.Request) bool {
			return true
		},
		Scope: func(_ *http.Request, q *gorm.DB) *gorm.DB {
			return q.Where("owner_id = ?", 1)
		},
		Policy: views.PolicyOwner(userID, func(task *cookbookTask) int64 { return task.OwnerID }),
		Seed: func(*http.Request) cookbookTask {
			return cookbookTask{OwnerID: 1, Status: "open"}
		},
		BeforeSave: func(_ context.Context, _ *gorm.DB, task *cookbookTask) error {
			task.Title = strings.TrimSpace(task.Title)
			return nil
		},
		Fields: []views.Field{
			{Name: "Title", Required: true, MaxRunes: 160, InList: true, Searchable: true, Sortable: true},
			{Name: "Status", Required: true, InList: true, Filterable: true, Choices: statusChoices},
			{
				Name:     "DueDate",
				Label:    "Due Date",
				Widget:   "date",
				InList:   true,
				InDetail: true,
				Format: func(v any) string {
					if ts, ok := v.(time.Time); ok && !ts.IsZero() {
						return ts.UTC().Format("2006-01-02")
					}
					return ""
				},
			},
			{
				Name:   "ProjectID",
				Label:  "Project",
				InList: true,
				Related: views.RelatedFor(views.RelatedConfig[cookbookProject]{
					Scope:   projectScope,
					Label:   func(p *cookbookProject) string { return p.Name },
					OrderBy: "Name",
				}),
			},
		},
		Actions: []views.Action[cookbookTask]{{
			Name:    "archive",
			Label:   "Archive",
			Tone:    kit.ToneWarning,
			Confirm: "Archive this task?",
			Flash:   "Task archived.",
			Run: func(_ context.Context, tx *gorm.DB, task *cookbookTask) error {
				task.Status = "archived"
				return tx.Omit(clause.Associations).Save(task).Error
			},
		}},
	})
	if err != nil {
		t.Fatalf("views.NewResource: %v", err)
	}
	if len(res.Routes()) == 0 {
		t.Fatal("expected compiled resource routes")
	}

	// Verify "-CreatedAt" is also accepted by RelatedConfig.OrderBy.
	if _, err := views.NewRelated(views.RelatedConfig[cookbookProject]{
		Scope:   projectScope,
		OrderBy: "-CreatedAt",
	}); err != nil {
		t.Fatalf("views.NewRelated(-CreatedAt): %v", err)
	}

	// Section 2: api.RegisterWebResource + api.RequestError.
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(api.Authenticator{
		Scheme: "Bearer",
		Authenticate: func(*http.Request) (*api.Identity, error) {
			return nil, nil
		},
	}); err != nil {
		t.Fatalf("SetAuthenticators: %v", err)
	}
	if err := api.RegisterWebResource(reg, res, api.ResourceBridge[cookbookTask, cookbookTaskInput, cookbookTaskOutput]{
		Prefix:           "/api/v1/",
		Name:             "tasks",
		PermissionPrefix: "tasks_task",
		Projection: api.Projection[cookbookTask, cookbookTaskOutput]{
			Map: func(task cookbookTask) cookbookTaskOutput {
				return cookbookTaskOutput{ID: task.ID, Title: task.Title, Status: task.Status}
			},
		},
		Apply: func(task *cookbookTask, in cookbookTaskInput, partial bool) error {
			if !partial || in.Title != nil {
				if in.Title == nil || strings.TrimSpace(*in.Title) == "" {
					return &api.RequestError{
						Status:  http.StatusUnprocessableEntity,
						Code:    "validation_error",
						Message: "Validation failed",
						Fields:  map[string]string{"title": "Title is required."},
					}
				}
				task.Title = *in.Title
			}
			return nil
		},
		Seed: func(*http.Request, *cookbookTask) error { return nil },
		BeforeSave: func(context.Context, *gorm.DB, *http.Request, *cookbookTask, bool) error {
			return nil
		},
	}); err != nil {
		t.Fatalf("api.RegisterWebResource: %v", err)
	}

	// Section 3: admin.FromResource / admin.ResourceBridge with AdminScope and DeleteSelected.
	if _, err := admin.FromResource(res, admin.ResourceBridge[cookbookTask]{
		Slug:            "tasks",
		PermissionModel: "tasks_task",
		Actions:         []admin.BulkAction[cookbookTask]{admin.DeleteSelected[cookbookTask]()},
		AdminScope: func(_ *http.Request, q *gorm.DB) *gorm.DB {
			return q
		},
	}); err != nil {
		t.Fatalf("admin.FromResource: %v", err)
	}

	// Section 5: ui/kit StatGrid, Card, AppShell props & slots.
	stats := kit.StatGrid.Call(kit.StatGridProps{
		Columns: 3,
		Items: []kit.StatItem{
			{Label: "Open Tasks", Value: "12", Delta: "+3", Tone: kit.ToneBrand},
			{Label: "Completed", Value: "48", Tone: kit.ToneSuccess},
			{Label: "Overdue", Value: "1", Tone: kit.ToneDanger},
		},
	}, ui.NoSlots{})
	card := kit.Card.Call(kit.CardProps{
		Title:    "Overview",
		Subtitle: "Current sprint",
		Compact:  false,
	}, kit.CardSlots{
		Children: ui.Fragment(stats),
	})
	page := kit.AppShell.Call(kit.AppShellProps{
		Title:     "Dashboard",
		Shell:     kit.ShellConfig{Brand: "Cookbook", BrandHref: "/"},
		CSRFToken: "csrf-token",
		Messages:  []flash.Message{{Level: flash.Success, Text: "Ready"}},
		Layout:    "topbar",
	}, kit.AppShellSlots{
		Children: ui.Fragment(card),
	})
	if ui.Fragment(page).Empty() {
		t.Fatal("expected non-empty AppShell content")
	}

	// Section 7: apptest.CRUDSpec, AssertSiteSmoke, Response.BodyString compile checks.
	var spec apptest.CRUDSpec = apptest.CRUDSpec{
		BasePath:            "/tasks/",
		AnonClient:          nil,
		UnauthorizedClient:  nil,
		Client:              nil,
		CreateForm:          url.Values{"title": {"Ship v1"}, "status": {"open"}},
		UpdateForm:          url.Values{"title": {"Ship v1.1"}, "status": {"open"}},
		InvalidForm:         url.Values{"title": {""}, "status": {"open"}},
		ExpectCreatedText:   "Ship v1",
		ExpectUpdatedText:   "Ship v1.1",
		CheckOptimisticLock: true,
		MaxQueries:          15,
	}
	_ = spec
	var _ func(testing.TB, apptest.CRUDSpec) = apptest.AssertCRUD
	var _ func(testing.TB, *apptest.Client, ...string) = apptest.AssertSiteSmoke
	resp := &apptest.Response{Body: []byte("Tasks")}
	if resp.BodyString() != "Tasks" {
		t.Fatalf("BodyString = %q, want Tasks", resp.BodyString())
	}
}

// TestCodegenCookbookMarkdownGuards prevents known drifted field names from
// returning to docs/codegen-cookbook.md.
func TestCodegenCookbookMarkdownGuards(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "codegen-cookbook.md"))
	if err != nil {
		t.Fatalf("read docs/codegen-cookbook.md: %v", err)
	}
	text := string(data)
	for _, forbidden := range []string{
		"KeyField:",
		`OrderBy:  "name asc"`,
		`OrderBy: "name asc"`,
		"u.IsSuperuser",
		"App:               h.App",
		"AuthClient",
		"ForbiddenClient",
		"AssertSiteSmoke(t, h.Client,",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("docs/codegen-cookbook.md contains drifted API snippet %q", forbidden)
		}
	}
	for _, required := range []string{
		"views.NewResource",
		"api.RegisterWebResource",
		"admin.RegisterResource",
		"accounts.UserFromContext",
		"u.Superuser",
		"CheckOptimisticLock",
		"BodyString()",
		"accountstest.CookieLogin",
		"accountstest.Login",
		"accountstest.TokenFor",
	} {
		if !strings.Contains(text, required) {
			t.Errorf("docs/codegen-cookbook.md missing expected symbol %q", required)
		}
	}
}
