package main

import (
	"context"
	"fmt"
	"os"

	"github.com/cicadalabsmv/cicadel"
	migrations "github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/contrib/migrations/example/modelregistry"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string) error {
	// Local demonstration only. Production projects must load validated settings.
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = os.Getenv("DATABASE_URL")
	generator, err := migrations.New(migrations.Config{Apps: []migrations.Definition{{Name: "notes", Directory: "migrations", Models: modelregistry.Models()}}})
	if err != nil {
		return err
	}
	app, err := cicadel.New(s, []cicadel.App{{Name: "notes", Migrations: os.DirFS("migrations")}, generator})
	if err != nil {
		return err
	}
	manager := management.Manager{App: app, Output: os.Stdout}
	// Resolve offline commands BEFORE opening any database connection.
	if len(args) > 0 && app.IsBuildCommand(args[0]) {
		return manager.Run(ctx, args)
	}
	db, err := database.Open(ctx, s)
	if err != nil {
		return err
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	manager.DB = db
	return manager.Run(ctx, args)
}
