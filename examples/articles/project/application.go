package project

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/alexedwards/scs/postgresstore"
	"github.com/alexedwards/scs/v2"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/examples/articles/apps/articles"
	"github.com/cicadalabsmv/cicadel/examples/articles/project/settings"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func Build(ctx context.Context, out io.Writer) (management.Manager, func(), error) {
	s, e := settings.Load()
	if e != nil {
		return management.Manager{}, nil, e
	}
	db, e := database.Open(ctx, s)
	if e != nil {
		return management.Manager{}, nil, e
	}
	pool, _ := db.DB()
	var store scs.Store
	stopStore := func() {}
	if db.Dialector.Name() == "sqlite" {
		store = memstore.NewWithCleanupInterval(0)
	} else {
		ps := postgresstore.New(pool)
		store = ps
		stopStore = ps.StopCleanup
	}
	close := func() { stopStore(); pool.Close() }
	sessions := security.NewSessions(store, s.SecureCookies)
	articlesApp, e := articles.New(db, sessions)
	if e != nil {
		close()
		return management.Manager{}, nil, e
	}
	app, e := cicadel.New(s, []cicadel.App{RootURLs(db), articlesApp}, observability.Middleware(nil, nil), sessions.LoadAndSave, sessions.CSRF)
	if e != nil {
		close()
		return management.Manager{}, nil, e
	}
	manager := management.Manager{App: app, DB: db, Output: out, Commands: map[string]management.Command{}}
	manager.Commands["createuser"] = func(ctx context.Context, args []string) error {
		if len(args) != 1 {
			return fmt.Errorf("usage: createuser USERNAME (password from CICADEL_USER_PASSWORD)")
		}
		hash, e := security.HashPassword(os.Getenv("CICADEL_USER_PASSWORD"))
		if e != nil {
			return e
		}
		return db.WithContext(ctx).Create(&articles.User{Username: args[0], PasswordHash: hash}).Error
	}
	return manager, close, nil
}
