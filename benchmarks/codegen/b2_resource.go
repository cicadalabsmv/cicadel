package codegenbench

import (
	"context"
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

// B2Config configures the Multi-Tenant SaaS Tracker benchmark routes.
type B2Config struct {
	DB        *gorm.DB
	CSRFToken func(context.Context) string
	UserID    func(*http.Request) int64
	TenantID  func(*http.Request) int64
	Role      func(*http.Request) string
	LoginURL  string
}

// NewB2Resource registers tenant-scoped Project and Task resources using views.Resource[T] and ui/kit.
func NewB2Resource(cfg B2Config) ([]urls.Route, error) {
	shell := kit.ShellConfig{
		Brand:     "Tracker",
		BrandHref: "/tasks/",
		Nav: []kit.NavItem{
			{Label: "Tasks", Href: "/tasks/", Namespace: "saas_tasks"},
			{Label: "Projects", Href: "/projects/", Namespace: "saas_projects"},
		},
	}
	isAuth := func(r *http.Request) bool { return cfg.UserID(r) > 0 }
	isEditor := func(r *http.Request) bool { return cfg.Role(r) == "editor" }

	projects, err := views.NewResource(views.ResourceConfig[SaasProject]{
		DB:              cfg.DB,
		Shell:           shell,
		CSRFToken:       cfg.CSRFToken,
		Prefix:          "/projects",
		Namespace:       "saas_projects",
		Title:           "Projects",
		Singular:        "Project",
		VersionField:    "Version",
		Scope:           views.TenantScope[SaasProject](cfg.TenantID),
		Policy:          views.PolicyOwner[SaasProject](cfg.UserID, func(p *SaasProject) int64 { return p.OwnerID }),
		Authorize:       func(r *http.Request, _ views.Operation, _ *SaasProject) bool { return isEditor(r) },
		LoginURL:        cfg.LoginURL,
		IsAuthenticated: isAuth,
		DefaultOrder:    "-id",
		PerPage:         10,
		Seed: func(r *http.Request) SaasProject {
			return SaasProject{TenantID: cfg.TenantID(r), OwnerID: cfg.UserID(r)}
		},
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true, InList: true, InDetail: true},
			{Name: "Name", Label: "Name", Required: true, MaxRunes: 160, InList: true, InDetail: true, Searchable: true, Sortable: true},
			{Name: "Code", Label: "Code", Required: true, MaxRunes: 40, InList: true, InDetail: true, Searchable: true},
		},
	})
	if err != nil {
		return nil, err
	}

	statusChoices := []forms.Choice{
		{Value: "open", Label: "Open"},
		{Value: "in_progress", Label: "In Progress"},
		{Value: "done", Label: "Done"},
	}
	priorityChoices := []forms.Choice{
		{Value: "low", Label: "Low"},
		{Value: "normal", Label: "Normal"},
		{Value: "high", Label: "High"},
	}

	tasks, err := views.NewResource(views.ResourceConfig[SaasTask]{
		DB:              cfg.DB,
		Shell:           shell,
		CSRFToken:       cfg.CSRFToken,
		Prefix:          "/tasks",
		Namespace:       "saas_tasks",
		Title:           "Tasks",
		Singular:        "Task",
		VersionField:    "Version",
		Scope:           views.TenantScope[SaasTask](cfg.TenantID),
		Policy:          views.PolicyOwner[SaasTask](cfg.UserID, func(t *SaasTask) int64 { return t.OwnerID }),
		Authorize:       func(r *http.Request, _ views.Operation, _ *SaasTask) bool { return isEditor(r) },
		LoginURL:        cfg.LoginURL,
		IsAuthenticated: isAuth,
		DefaultOrder:    "-id",
		PerPage:         10,
		Seed: func(r *http.Request) SaasTask {
			return SaasTask{TenantID: cfg.TenantID(r), OwnerID: cfg.UserID(r), Status: "open", Priority: "normal"}
		},
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true, InList: true, InDetail: true},
			{Name: "Title", Label: "Title", Required: true, MaxRunes: 200, InList: true, InDetail: true, Searchable: true, Sortable: true},
			{
				Name:       "ProjectID",
				Input:      "project_id",
				Label:      "Project",
				Required:   true,
				InList:     true,
				InDetail:   true,
				Filterable: true,
				Related: views.RelatedFor(views.RelatedConfig[SaasProject]{
					Scope: views.TenantScope[SaasProject](cfg.TenantID),
					Label: func(p *SaasProject) string { return p.Name },
				}),
			},
			{
				Name:       "Status",
				Label:      "Status",
				Widget:     "select",
				Choices:    statusChoices,
				InList:     true,
				InDetail:   true,
				Filterable: true,
				Sortable:   true,
				Badge: func(v any) kit.Tone {
					if v == "done" {
						return kit.ToneSuccess
					}
					return kit.ToneBrand
				},
			},
			{Name: "Priority", Label: "Priority", Widget: "select", Choices: priorityChoices, InList: true, InDetail: true, Filterable: true},
			{Name: "Notes", Label: "Notes", Widget: "textarea", MaxRunes: 5000, InDetail: true, Searchable: true},
		},
		Actions: []views.Action[SaasTask]{{
			Name:    "complete",
			Label:   "Mark complete",
			Tone:    kit.ToneSuccess,
			Confirm: "Mark this task complete?",
			Flash:   "Task completed.",
			Run: func(_ context.Context, tx *gorm.DB, task *SaasTask) error {
				task.Status = "done"
				return tx.Save(task).Error
			},
		}},
	})
	if err != nil {
		return nil, err
	}

	return append(projects.Routes(), tasks.Routes()...), nil
}
