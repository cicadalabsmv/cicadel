package fixtures_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/fixtures"
)

func TestFindResolvesAppOwnedFixtures(t *testing.T) {
	file := func(data string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(data)} }
	apps := []cicadel.App{
		{Name: "library", Fixtures: fstest.MapFS{"demo.json": file("[1]"), "authors.json": file("[2]"), "notes.txt": file("x")}},
		{Name: "empty"},
		{Name: "shop", Fixtures: fstest.MapFS{"demo.json": file("[3]")}},
	}
	for name, want := range map[string]string{"authors": "library/authors.json", "authors.json": "library/authors.json", "library/demo": "library/demo.json", "shop/demo.json": "shop/demo.json"} {
		fixture, err := fixtures.Find(apps, name)
		if err != nil || fixture.Name != want {
			t.Errorf("%s: got %q, %v; want %s", name, fixture.Name, err, want)
		}
	}
	for name, want := range map[string]string{
		"demo":            "ambiguous; qualify it as APP/demo",
		"notes.txt":       "no fixture named",
		"empty/demo":      "no fixture named",
		"missing":         "no fixture named",
		"library/../demo": "no fixture named",
		"/demo":           "no fixture named",
	} {
		if _, err := fixtures.Find(apps, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", name, err, want)
		}
	}
}
