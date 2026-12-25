package accounts_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type cookbookAccountTask struct {
	ID      int64  `gorm:"primaryKey"`
	OwnerID int64  `gorm:"not null"`
	Title   string `gorm:"type:varchar(160);not null"`
	Version int64  `gorm:"not null;default:1"`
}

func (cookbookAccountTask) TableName() string { return "cookbook_account_tasks" }

type cookbookAccountTaskIn struct {
	Title string `json:"title"`
}

type cookbookAccountTaskOut struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// TestCodegenCookbookAccountsPatternsCompile verifies the contrib/accounts and
// accountstest patterns documented in docs/codegen-cookbook.md compile against the
// real exported APIs.
func TestCodegenCookbookAccountsPatternsCompile(t *testing.T) {
	t.Parallel()

	db, err := database.Offline()
	if err != nil {
		t.Fatalf("database.Offline: %v", err)
	}

	res, err := views.NewResource(views.ResourceConfig[cookbookAccountTask]{
		DB:           db,
		CSRFToken:    func(context.Context) string { return "csrf-tok" },
		Prefix:       "/tasks",
		Namespace:    "tasks",
		VersionField: "Version",
		LoginURL:     "/accounts/login",
		IsAuthenticated: func(r *http.Request) bool {
			return accounts.CurrentUser(r.Context()).IsAuthenticated()
		},
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			u, ok := accounts.UserFromContext(r.Context())
			if !ok || u.ID <= 0 {
				return nil
			}
			return q.Where("owner_id = ?", u.ID)
		},
		Policy: views.PolicyOwner(
			func(r *http.Request) int64 {
				if u, ok := accounts.UserFromContext(r.Context()); ok {
					return u.ID
				}
				return 0
			},
			func(task *cookbookAccountTask) int64 { return task.OwnerID },
		),
		Seed: func(r *http.Request) cookbookAccountTask {
			u, _ := accounts.UserFromContext(r.Context())
			return cookbookAccountTask{OwnerID: u.ID}
		},
		Fields: []views.Field{
			{Name: "Title", Required: true, InList: true, Searchable: true, Sortable: true},
		},
	})
	if err != nil {
		t.Fatalf("views.NewResource: %v", err)
	}

	// Admin bridge using u.Superuser.
	if _, err := admin.FromResource(res, admin.ResourceBridge[cookbookAccountTask]{
		Slug:            "tasks",
		PermissionModel: "tasks_task",
		Actions:         []admin.BulkAction[cookbookAccountTask]{admin.DeleteSelected[cookbookAccountTask]()},
		AdminScope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			u, ok := accounts.UserFromContext(r.Context())
			if !ok || u.ID <= 0 {
				return nil
			}
			if u.Superuser {
				return q
			}
			return q.Where("owner_id = ?", u.ID)
		},
	}); err != nil {
		t.Fatalf("admin.FromResource: %v", err)
	}

	// API bridge.
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(api.Authenticator{
		Scheme:       "Bearer",
		Authenticate: func(*http.Request) (*api.Identity, error) { return nil, nil },
	}); err != nil {
		t.Fatalf("SetAuthenticators: %v", err)
	}
	if err := api.RegisterWebResource(reg, res, api.ResourceBridge[cookbookAccountTask, cookbookAccountTaskIn, cookbookAccountTaskOut]{
		Prefix:           "/api/v1/",
		Name:             "tasks",
		PermissionPrefix: "tasks_task",
		Projection: api.Projection[cookbookAccountTask, cookbookAccountTaskOut]{
			Map: func(task cookbookAccountTask) cookbookAccountTaskOut {
				return cookbookAccountTaskOut{ID: task.ID, Title: task.Title}
			},
		},
		Apply: func(task *cookbookAccountTask, in cookbookAccountTaskIn, _ bool) error {
			task.Title = in.Title
			return nil
		},
	}); err != nil {
		t.Fatalf("api.RegisterWebResource: %v", err)
	}

	// Compile-check accountstest and accounts signatures referenced in docs/codegen-cookbook.md.
	var (
		_ func(testing.TB, *gorm.DB, ...accounts.Options) *accounts.Service                             = accountstest.NewService
		_ func(testing.TB, *accounts.Service, *accounts.User, ...string) http.Header                    = accountstest.TokenFor
		_ func(testing.TB, *apptest.Client, string, string)                                             = accountstest.CookieLogin
		_ func(testing.TB, *http.Client, string, string, string)                                        = accountstest.Login
		_ func(testing.TB, *apptest.Client, *accounts.Service, string, string, ...string) accounts.User = accountstest.CreateAndLogin
		_ func(*accounts.Service) api.Authenticator                                                     = (*accounts.Service).APIBearer
		_ func(*accounts.Browser) api.Authenticator                                                     = (*accounts.Browser).APICookie
		_ func(*accounts.Service, context.Context, accounts.UserInput) (accounts.User, error)           = (*accounts.Service).CreateUser
		_                                                                                               = url.Values{}
	)
}
