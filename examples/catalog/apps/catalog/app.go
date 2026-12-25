package catalog

import (
	"embed"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
	"io/fs"
	"net/http"
	"strconv"
)

//go:embed all:migrations
var migrations embed.FS

// New demonstrates resource roles rather than the articles app's author ownership.
// The password hash is configuration; production should integrate its user store.
func New(db *gorm.DB, s *security.Sessions, passwordHash string, services ...*accounts.Service) (cicadel.App, error) {
	var service *accounts.Service
	if len(services) > 0 {
		service = services[0]
	} else {
		var err error
		service, err = accounts.New(accounts.Options{DB: db, Cost: 10})
		if err != nil {
			return cicadel.App{}, err
		}
	}
	authorize := func(r *http.Request, action admin.Action) bool {
		username, password, ok := r.BasicAuth()
		if !ok || !security.CheckPassword(passwordHash, password) {
			return false
		}
		if username == "manager" {
			return true
		}
		return username == "editor" && action != admin.Delete
	}
	scope := func(r *http.Request, db *gorm.DB) *gorm.DB { return db }
	categories, e := admin.Routes(admin.Config[Category]{DB: db, Slug: "categories", Fields: []admin.Field{{Name: "Name", Label: "Name", Required: true, MaxLength: 100}}, Authorize: func(r *http.Request, a admin.Action, _ *Category) bool { return authorize(r, a) }, Scope: scope, CSRFToken: s.CSRFToken})
	if e != nil {
		return cicadel.App{}, e
	}
	products, e := admin.Routes(admin.Config[Product]{DB: db, Slug: "products", Fields: []admin.Field{{Name: "Name", Label: "Name", Required: true, MaxLength: 200}, {Name: "PriceCents", Label: "Price (cents)", Required: true}, {Name: "CategoryID", Label: "Category ID", Required: true}}, Authorize: func(r *http.Request, a admin.Action, p *Product) bool {
		if !authorize(r, a) {
			return false
		}
		return p == nil || p.PriceCents >= 0
	}, Scope: scope, CSRFToken: s.CSRFToken,
		// List behavior: search by name or related category name, filter by category, sortable columns and bulk delete.
		Search: []string{"Name", "Category.Name"}, Ordering: []string{"Name", "PriceCents"}, DefaultOrder: "Name", PerPage: 25,
		Filters: []admin.Filter{{Name: "CategoryID", Label: "Category", Choices: func(r *http.Request) ([]forms.Choice, error) {
			var categories []Category
			if err := db.WithContext(r.Context()).Order("name").Limit(200).Find(&categories).Error; err != nil {
				return nil, err
			}
			choices := make([]forms.Choice, len(categories))
			for i, c := range categories {
				choices[i] = forms.Choice{Value: strconv.FormatInt(c.ID, 10), Label: c.Name}
			}
			return choices, nil
		}}},
		Actions: []admin.BulkAction[Product]{admin.DeleteSelected[Product]()}})
	if e != nil {
		return cicadel.App{}, e
	}
	routes := append(categories, products...)
	registry, e := APIRegistry(db, service)
	if e != nil {
		return cicadel.App{}, e
	}
	routes = append(routes, registry.AppRoutes()...)
	document, e := registry.OpenAPIHandler(api.OpenAPIOptions{Title: "Catalog API", Version: "v1", Prefix: "/api/v1/"})
	if e != nil {
		return cicadel.App{}, e
	}
	routes = append(routes, urls.Path("GET", "/api/v1/openapi.json", "catalog:openapi", document.ServeHTTP))
	routes = append(routes, urls.Path("GET", "/", "catalog:list", func(w http.ResponseWriter, r *http.Request) {
		page, e := api.Pagination(r)
		if e != nil {
			_ = api.Fail(w, 400, "invalid_page", e.Error(), nil)
			return
		}
		var products []Product
		if e = db.WithContext(r.Context()).Preload("Category").Order("id").Limit(page.Limit).Offset(page.Offset).Find(&products).Error; e != nil {
			response.Error(w, 500)
			return
		}
		if products == nil {
			products = []Product{}
		}
		_ = response.JSON(w, 200, api.List[Product]{Results: products, Page: page})
	}))
	source, e := fs.Sub(migrations, "migrations")
	return cicadel.App{Name: "catalog", Routes: routes, Migrations: source}, e
}
