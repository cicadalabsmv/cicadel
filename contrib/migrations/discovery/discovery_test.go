package discovery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoveryBuildConstraintsAndExplicitModels(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/consumer\n\ngo 1.26.12\n")
	write("app/models.go", "package app\n//cicadel:model\ntype Account struct {ID int64}\ntype Helper struct {ID int64}\n")
	write("app/models/entry.go", "package models\n//cicadel:model\ntype Entry struct { ID int64 }\n")
	write("app/models/extra.go", "//go:build extra\n\npackage models\n//cicadel:model\ntype Extra struct { ID int64 }\n")
	write("app/models/entry_test.go", "package models\n//cicadel:model\ntype TestOnly struct { ID int64 }\n")
	c := Config{Directory: dir, Packages: []string{"./app/models", "./app"}}
	first, err := Generate(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Account", "Entry"} {
		if !strings.Contains(string(first), "."+name+"{}") {
			t.Fatal(string(first))
		}
	}
	for _, name := range []string{"Helper", "Extra", "TestOnly"} {
		if strings.Contains(string(first), name) {
			t.Fatal(string(first))
		}
	}
	c.Packages = []string{"./app", "./app/models"}
	second, err := Generate(context.Background(), c)
	if err != nil || string(first) != string(second) {
		t.Fatal("nondeterministic", err)
	}
	c.Tags = "extra"
	third, err := Generate(context.Background(), c)
	if err != nil || !strings.Contains(string(third), ".Extra{}") {
		t.Fatal(string(third), err)
	}
	write("app/bad.go", "package app\n//cicadel:model\ntype private struct{}\n")
	if _, err := Generate(context.Background(), c); err == nil {
		t.Fatal("accepted unexported model")
	}
}
func TestRejectEmptySelection(t *testing.T) {
	if _, err := Generate(context.Background(), Config{}); err == nil {
		t.Fatal("implicit discovery")
	}
}
