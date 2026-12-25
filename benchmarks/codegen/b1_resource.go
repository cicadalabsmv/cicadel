package codegenbench

import (
	"context"
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

// B1Config configures the Editorial / Blog Site benchmark routes.
type B1Config struct {
	DB        *gorm.DB
	CSRFToken func(context.Context) string
	UserID    func(*http.Request) int64
	LoginURL  string
}

// NewB1Resource registers Category and Post resources using views.Resource[T] and ui/kit.
func NewB1Resource(cfg B1Config) ([]urls.Route, error) {
	shell := kit.ShellConfig{
		Brand:     "Editorial",
		BrandHref: "/posts/",
		Nav: []kit.NavItem{
			{Label: "Posts", Href: "/posts/", Namespace: "blog_posts"},
			{Label: "Categories", Href: "/categories/", Namespace: "blog_categories"},
		},
	}
	isAuth := func(r *http.Request) bool { return cfg.UserID(r) > 0 }
	allRows := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }

	categories, err := views.NewResource(views.ResourceConfig[BlogCategory]{
		DB:              cfg.DB,
		Shell:           shell,
		CSRFToken:       cfg.CSRFToken,
		Prefix:          "/categories",
		Namespace:       "blog_categories",
		Title:           "Categories",
		Singular:        "Category",
		VersionField:    "Version",
		Scope:           allRows,
		Policy:          views.PolicyPublicReadAuthWrite[BlogCategory](func(r *http.Request, _ *BlogCategory) bool { return isAuth(r) }),
		LoginURL:        cfg.LoginURL,
		IsAuthenticated: isAuth,
		DefaultOrder:    "-id",
		PerPage:         10,
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true, InList: true, InDetail: true},
			{Name: "Name", Label: "Name", Required: true, MaxRunes: 120, InList: true, InDetail: true, Searchable: true, Sortable: true},
			{Name: "Slug", Label: "Slug", Required: true, MaxRunes: 120, InList: true, InDetail: true, Searchable: true},
		},
	})
	if err != nil {
		return nil, err
	}

	posts, err := views.NewResource(views.ResourceConfig[BlogPost]{
		DB:           cfg.DB,
		Shell:        shell,
		CSRFToken:    cfg.CSRFToken,
		Prefix:       "/posts",
		Namespace:    "blog_posts",
		Title:        "Posts",
		Singular:     "Post",
		VersionField: "Version",
		Scope:        allRows,
		Policy: views.PolicyPublicReadAuthWrite[BlogPost](func(r *http.Request, obj *BlogPost) bool {
			uid := cfg.UserID(r)
			return uid > 0 && (obj == nil || obj.AuthorID == uid)
		}),
		LoginURL:        cfg.LoginURL,
		IsAuthenticated: isAuth,
		DefaultOrder:    "-id",
		PerPage:         10,
		Seed:            func(r *http.Request) BlogPost { return BlogPost{AuthorID: cfg.UserID(r)} },
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true, InList: true, InDetail: true},
			{Name: "Title", Label: "Title", Required: true, MaxRunes: 200, InList: true, InDetail: true, Searchable: true, Sortable: true},
			{Name: "Slug", Label: "Slug", Required: true, MaxRunes: 200, InDetail: true, Searchable: true},
			{
				Name:       "CategoryID",
				Input:      "category_id",
				Label:      "Category",
				InList:     true,
				InDetail:   true,
				Filterable: true,
				Related:    views.RelatedFor(views.RelatedConfig[BlogCategory]{Scope: allRows, Label: func(c *BlogCategory) string { return c.Name }}),
			},
			{Name: "Body", Label: "Body", Widget: "textarea", Required: true, MaxRunes: 20000, InDetail: true, Searchable: true},
			{Name: "Published", Label: "Published", Widget: "checkbox", InList: true, InDetail: true, Filterable: true},
		},
	})
	if err != nil {
		return nil, err
	}

	return append(categories.Routes(), posts.Routes()...), nil
}
