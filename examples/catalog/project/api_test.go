package project

import (
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/examples/catalog/apps/catalog"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"io"
	"os"
	"testing"
)

func TestCatalogAPI(t *testing.T) {
	fixture := postgres.New(t)
	t.Setenv("DATABASE_URL", fixture.URL)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	hash, err := security.HashPassword("catalog test passphrase")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CICADEL_CATALOG_PASSWORD_HASH", hash)
	t.Setenv("CICADEL_CATALOG_CURSOR_KEY", "catalog-example-test-cursor-key-32-bytes")
	manager, close, err := Build(t.Context(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(close)
	if err := manager.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.App.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.App.Close(t.Context()) })
	service, err := accounts.New(accounts.Options{DB: manager.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	user, err := service.Create(t.Context(), "api@example.test", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SyncPermissions(t.Context(), "catalog", []string{"catalog_product"}, nil); err != nil {
		t.Fatal(err)
	}
	accountstest.Grant(t, service, user.ID, "catalog_product.view", "catalog_product.add", "catalog_product.change", "catalog_product.delete")
	if err := manager.DB.Exec("INSERT INTO catalog_categories(name) VALUES (?)", "Books").Error; err != nil {
		t.Fatal(err)
	}
	token := accountstest.ScopedToken(t, service, user.ID, "catalog_product.view", "catalog_product.add", "catalog_product.change", "catalog_product.delete")
	client := apptest.NewClient(manager.App)
	doc, err := os.ReadFile("../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	created := apptest.JSONRequest[catalog.ProductOutput](t, client, "POST", "/api/v1/products/", catalog.ProductInput{Name: "First", PriceCents: 100, CategoryID: 1}, token)
	created.Status(t, 201).OpenAPISchema(t, doc, "POST", "/api/v1/products/")
	apptest.JSONRequest[catalog.ProductOutput](t, client, "POST", "/api/v1/products/", catalog.ProductInput{Name: "Another", PriceCents: 150, CategoryID: 1}, token).Status(t, 201)
	path := created.HTTP.Header.Get("Location")
	if path == "" || created.Value.ID == 0 {
		t.Fatal(created.Value, path)
	}
	list := apptest.JSONRequest[map[string]any](t, client, "GET", "/api/v1/products/?category_id=1&cursor=&size=1", nil, token)
	list.Status(t, 200).OpenAPISchema(t, doc, "GET", "/api/v1/products/")
	viewOnly := accountstest.ScopedToken(t, service, user.ID, "catalog_product.view")
	apptest.JSONRequest[catalog.ProductOutput](t, client, "PUT", path, catalog.ProductInput{Name: "Denied", CategoryID: 1}, viewOnly).Status(t, 403)
	if err := manager.DB.Exec("INSERT INTO catalog_products(name,price_cents,category_id) VALUES ('Private',1000001,1)").Error; err != nil {
		t.Fatal(err)
	}
	apptest.JSONRequest[catalog.ProductOutput](t, client, "GET", "/api/v1/products/3/", nil, token).Status(t, 404)
	if products := apptest.WalkCursors[catalog.ProductOutput](t, client, "/api/v1/products/?category_id=1&size=1", token); len(products) != 2 {
		t.Fatal(products)
	}
	updated := apptest.JSONRequest[catalog.ProductOutput](t, client, "PUT", path, catalog.ProductInput{Name: "Second", PriceCents: 200, CategoryID: 1}, token)
	updated.Status(t, 200)
	patched := apptest.JSONRequest[catalog.ProductOutput](t, client, "PATCH", path, map[string]any{"name": "Third"}, token)
	patched.Status(t, 200)
	apptest.JSONRequest[any](t, client, "DELETE", path, nil, token).Status(t, 204)
	limited := false
	for i := 0; i < 61; i++ {
		res := client.Request(t, "GET", "/api/v1/products/", nil, token)
		if res.HTTP.StatusCode == 429 {
			if res.HTTP.Header.Get("Retry-After") == "" {
				t.Fatal("missing Retry-After")
			}
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("throttle did not reject excess requests")
	}
	if err := manager.Run(t.Context(), []string{"openapi", "../docs/openapi.json", "--check"}); err != nil {
		t.Fatal(err)
	}
}
