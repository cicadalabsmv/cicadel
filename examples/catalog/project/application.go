package project

import (
	"context"
	"fmt"
	"github.com/alexedwards/scs/postgresstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/examples/catalog/apps/catalog"
	"github.com/cicadalabsmv/cicadel/examples/catalog/project/settings"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func Build(ctx context.Context, out io.Writer) (management.Manager, func(), error) {
	s, e := settings.Load()
	if e != nil {
		return management.Manager{}, nil, e
	}
	hash := os.Getenv("CICADEL_CATALOG_PASSWORD_HASH")
	if hash == "" {
		return management.Manager{}, nil, fmt.Errorf("CICADEL_CATALOG_PASSWORD_HASH is required")
	}
	if len(os.Getenv("CICADEL_CATALOG_CURSOR_KEY")) < 32 {
		return management.Manager{}, nil, fmt.Errorf("CICADEL_CATALOG_CURSOR_KEY must have at least 32 bytes")
	}
	db, e := database.Open(ctx, s)
	if e != nil {
		return management.Manager{}, nil, e
	}
	pool, _ := db.DB()
	store := postgresstore.NewWithConfig(pool, postgresstore.Config{TableName: "catalog_sessions", CleanUpInterval: 5 * time.Minute})
	close := func() { store.StopCleanup(); pool.Close() }
	sessions := security.NewSessions(store, s.SecureCookies)
	service, e := accounts.New(accounts.Options{DB: db, Cost: 10})
	if e != nil {
		close()
		return management.Manager{}, nil, e
	}
	catalogApp, e := catalog.New(db, sessions, hash, service)
	if e != nil {
		close()
		return management.Manager{}, nil, e
	}
	apiAwareCSRF := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/v1/") {
				next.ServeHTTP(w, r)
				return
			}
			sessions.CSRF(next).ServeHTTP(w, r)
		})
	}
	app, e := cicadel.New(s, []cicadel.App{RootURLs(db), service.App(), catalogApp}, sessions.LoadAndSave, apiAwareCSRF)
	if e != nil {
		close()
		return management.Manager{}, nil, e
	}
	registry, e := catalog.APIRegistry(db, service)
	if e != nil {
		close()
		return management.Manager{}, nil, e
	}
	return management.Manager{App: app, DB: db, Output: out, Commands: map[string]management.Command{"openapi": registry.OpenAPICommand(api.OpenAPIOptions{Title: "Catalog API", Version: "v1", Prefix: "/api/v1/"})}}, close, nil
}
