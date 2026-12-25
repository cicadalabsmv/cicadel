package uic

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListRepoComponents(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	components, err := List(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ComponentInfo{}
	for _, c := range components {
		byName[c.Name] = c
	}
	page, ok := byName["layout:page"]
	if !ok {
		t.Fatalf("missing layout:page in %+v", components)
	}
	if page.Package != "github.com/cicadalabsmv/cicadel/pkg/ui/layout" || page.Symbol != "Page" || page.File != "pkg/ui/layout/layout.go" || page.Line == 0 {
		t.Fatalf("unexpected layout:page metadata: %+v", page)
	}
	if len(page.Props) == 0 || page.Props[0].Name != "Title" || page.Props[0].Type != "string" {
		t.Fatalf("unexpected layout:page props: %+v", page.Props)
	}
	if len(page.Slots) != 4 || page.Slots[0] != "Children" {
		t.Fatalf("unexpected layout:page slots: %+v", page.Slots)
	}
	field, ok := byName["form:field"]
	if !ok {
		t.Fatalf("missing form:field in %+v", components)
	}
	if len(field.Slots) != 0 {
		t.Fatalf("expected empty slots for form:field, got %+v", field.Slots)
	}
}

func TestListExternalPackageAndRunCommand(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goMod := "module example.com/compinspect\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.6.0\n\nreplace github.com/cicadalabsmv/cicadel => " + root + "\n"
	writeFile(t, filepath.Join(dir, "go.mod"), goMod)
	writeFile(t, filepath.Join(dir, "ui.css.json"), `{"version":"v4.3.3","input":"input.css","output":"app.css","packages":["github.com/cicadalabsmv/cicadel/pkg/ui/layout"]}`)
	writeFile(t, filepath.Join(dir, "components", "card.go"), `package components

import (
	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

const cardName = "cards:card"

type CardProps struct {
	Heading string
	Count   int
}

type CardSlots struct {
	Body ui.Content
}

var Card = ui.Definition[CardProps, CardSlots]{
	Name:   cardName,
	Source: "components/card.templ",
	Body:   func(CardProps, CardSlots) templ.Component { return templ.NopComponent },
}
`)
	t.Setenv("GOWORK", "off")
	t.Chdir(dir)

	var out bytes.Buffer
	if err := Run(t.Context(), []string{"list", "--json"}, &out); err != nil {
		t.Fatalf("ui list --json: %v", err)
	}
	var got []ComponentInfo
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode ui list: %v\n%s", err, out.String())
	}
	if len(got) != 2 {
		t.Fatalf("got %d components, want 2 (cards:card + layout:page): %+v", len(got), got)
	}
	if got[0].Name != "cards:card" || got[0].File != "components/card.go" || len(got[0].Props) != 2 || len(got[0].Slots) != 1 || got[0].Slots[0] != "Body" {
		t.Fatalf("unexpected local component: %+v", got[0])
	}
	if got[1].Name != "layout:page" || got[1].Package != "github.com/cicadalabsmv/cicadel/pkg/ui/layout" {
		t.Fatalf("unexpected css package component: %+v", got[1])
	}

	out.Reset()
	if err := Run(t.Context(), []string{"list"}, &out); err != nil {
		t.Fatalf("ui list text: %v", err)
	}
	if !strings.Contains(out.String(), "cards:card (components/card.go:") || !strings.Contains(out.String(), "Heading string, Count int") || !strings.Contains(out.String(), "slots: Body") {
		t.Fatalf("unexpected ui list text:\n%s", out.String())
	}

	// Empty project returns empty array.
	empty := t.TempDir()
	writeFile(t, filepath.Join(empty, "go.mod"), "module example.com/empty\n\ngo 1.26.12\n")
	writeFile(t, filepath.Join(empty, "main.go"), "package main\nfunc main() {}\n")
	if err := os.Chdir(empty); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Run(t.Context(), []string{"list", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("empty ui list --json = %q, want []", out.String())
	}
}
