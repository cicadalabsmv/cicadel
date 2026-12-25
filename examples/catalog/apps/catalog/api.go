package catalog

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"gorm.io/gorm"
)

type ProductInput struct {
	Name       string `json:"name" api:"required,min=2,max=200"`
	PriceCents int64  `json:"price_cents" api:"min=0"`
	CategoryID int64  `json:"category_id" api:"required,min=1"`
}
type ProductOutput struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	PriceCents int64  `json:"price_cents"`
	CategoryID int64  `json:"category_id"`
}

type productPolicy struct{}

func (productPolicy) Allows(_ context.Context, _ accounts.User, _ string, p *Product) (bool, error) {
	return p.PriceCents <= 1000000, nil
}

// APIRegistry is shared by the routed API, served document and check command.
func APIRegistry(db *gorm.DB, service *accounts.Service) (*api.Registry, error) {
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(service.APIBearer()); err != nil {
		return nil, err
	}
	backend, err := cache.NewMemoryBackend(1000, 128)
	if err != nil {
		return nil, err
	}
	caches, err := cache.NewRegistry(map[string]cache.Alias{"catalog-api": {Backend: backend, Namespace: "catalog-api", Version: "1"}})
	if err != nil {
		return nil, err
	}
	counter, err := caches.Lookup("catalog-api")
	if err != nil {
		return nil, err
	}
	throttle, err := api.NewThrottle(ratelimit.Config{Cache: counter, Name: "products", Limit: 60, Window: time.Minute}, api.ThrottleToken, api.ContextIdentity{})
	if err != nil {
		return nil, err
	}
	resource := api.Resource[Product, ProductInput, ProductOutput]{
		DB: db, Scope: func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Projection: api.Projection[Product, ProductOutput]{Map: func(p Product) ProductOutput { return ProductOutput{p.ID, p.Name, p.PriceCents, p.CategoryID} }},
		Apply: func(p *Product, in ProductInput, partial bool) error {
			if !partial || in.Name != "" {
				p.Name = in.Name
			}
			if !partial || in.PriceCents != 0 {
				p.PriceCents = in.PriceCents
			}
			if !partial || in.CategoryID != 0 {
				p.CategoryID = in.CategoryID
			}
			return nil
		},
		Prefix: "/api/v1/", Name: "products", Permission: "catalog_product.view",
		Permissions:  map[string]string{"create": "catalog_product.add", "put": "catalog_product.change", "patch": "catalog_product.change", "delete": "catalog_product.delete"},
		ObjectPolicy: accounts.APIObjectPolicy(service, productPolicy{}), ObjectScope: func(_ *http.Request, q *gorm.DB) *gorm.DB { return q.Where("price_cents <= ?", 1000000) },
		List: api.ListOptions{Filters: map[string]string{"category_id": "category_id"}, Ordering: map[string]string{"name": "name", "price": "price_cents"}, PageSize: 20, MaxPageSize: 100, CursorKey: []byte(os.Getenv("CICADEL_CATALOG_CURSOR_KEY"))}, Throttle: throttle,
	}
	if err := api.RegisterResource(reg, resource); err != nil {
		return nil, err
	}
	return reg, nil
}
