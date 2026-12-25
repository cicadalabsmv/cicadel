package cicadeltest

import (
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"reflect"
	"strings"
	"testing"
)

type catalogBook struct{ ID int }
type catalogAuthor struct{ ID int }

func TestModelOwnership(t *testing.T) {
	good := cicadel.ModelOf[catalogBook]("book", "catalog_books")
	for _, tc := range []struct {
		name   string
		models []cicadel.Model
		want   string
	}{
		{"duplicate", []cicadel.Model{good, good}, "duplicate model"},
		{"table", []cicadel.Model{good, cicadel.ModelOf[catalogAuthor]("author", "catalog_books")}, "table catalog_books already owned"},
		{"type", []cicadel.Model{good, cicadel.ModelOf[catalogBook]("alias", "other")}, "Go type already owned"},
		{"pointer", []cicadel.Model{cicadel.ModelOf[*catalogBook]("book", "books")}, "named Go struct"},
		{"anonymous", []cicadel.Model{cicadel.ModelOf[struct{ ID int }]("book", "books")}, "named Go struct"},
		{"nil", []cicadel.Model{{Name: "book", Table: "books"}}, "named Go struct"},
		{"qualified", []cicadel.Model{cicadel.ModelOf[catalogBook]("book", "public.books")}, "invalid table"},
		{"long", []cicadel.Model{cicadel.ModelOf[catalogBook]("book", strings.Repeat("a", 64))}, "63 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cicadel.ModelRegistry([]cicadel.App{{Name: "catalog", Models: tc.models}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	_, err := cicadel.ModelRegistry([]cicadel.App{{Name: "one", Models: []cicadel.Model{good}}, {Name: "two", Models: []cicadel.Model{cicadel.ModelOf[catalogAuthor]("author", "catalog_books")}}})
	if err == nil {
		t.Fatal("cross-app table collision accepted")
	}
}

func TestApplicationModelsIsolation(t *testing.T) {
	input := []cicadel.App{{Name: "books", DependsOn: []string{"authors"}, Models: []cicadel.Model{cicadel.ModelOf[catalogBook]("book", "books")}, Permissions: []cicadel.Permission{{Model: "books_book", Action: "publish"}}}, {Name: "authors", Models: []cicadel.Model{cicadel.ModelOf[catalogAuthor]("author", "authors")}}}
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, input)
	if err != nil {
		t.Fatal(err)
	}
	input[0].Models[0].Table = "mutated"
	input[0].Permissions[0].Action = "mutated"
	app.Apps[0].Models[0].Table = "mutated"
	for i := range app.Apps {
		if app.Apps[i].Name == "books" {
			app.Apps[i].Permissions[0].Action = "mutated"
		}
	}
	copy := app.InstalledApps()
	copy[0].Models[0].Table = "mutated"
	for i := range copy {
		if copy[i].Name == "books" {
			copy[i].Permissions[0].Action = "mutated"
		}
	}
	for _, installed := range app.InstalledApps() {
		if installed.Name == "books" && installed.Permissions[0].Name() != "books_book.publish" {
			t.Fatal(installed.Permissions)
		}
	}
	models := app.Models()
	if len(models) != 2 || models[0].App != "authors" || models[1].Table != "books" || models[1].Type != reflect.TypeFor[catalogBook]() {
		t.Fatalf("catalog = %#v", models)
	}
	models[0].Table = "mutated"
	if app.Models()[0].Table != "authors" {
		t.Fatal("returned catalog aliases application")
	}
}
