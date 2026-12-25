package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func TestCLIGenerateCommands(t *testing.T) {
	if err := run([]string{"generate", "help"}); err != nil {
		t.Fatalf("generate help: %v", err)
	}
	if err := run([]string{"generate"}); management.ExitCode(err) != 2 {
		t.Fatalf("generate no args exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := run([]string{"generate", "unknown", "books:Book"}); management.ExitCode(err) != 2 {
		t.Fatalf("generate unknown exit code = %d (%v), want 2", management.ExitCode(err), err)
	}

	dir := t.TempDir()
	appDir := filepath.Join(dir, "apps", "books")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "models.go"), []byte("package books\ntype Book struct { ID int64; Title string `gorm:\"size:120;not null\"` }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	captureJSON := func(args ...string) codegen.GenerateReport {
		t.Helper()
		origStdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		runErr := run(args)
		_ = w.Close()
		os.Stdout = origStdout
		if runErr != nil {
			t.Fatalf("%v: %v", args, runErr)
		}
		var rep codegen.GenerateReport
		if err := json.NewDecoder(r).Decode(&rep); err != nil {
			t.Fatalf("decode %v: %v", args, err)
		}
		_ = r.Close()
		return rep
	}

	crudRep := captureJSON("generate", "crud", "books:Book", "--dir", dir, "--admin", "--api", "--actions", "publish", "--dry-run", "--json")
	if crudRep.Generator != "crud" || !crudRep.DryRun || len(crudRep.Files) == 0 {
		t.Fatalf("unexpected CLI crud report: %+v", crudRep)
	}

	compRep := captureJSON("generate", "component", "books:BookCard", "--dir", dir, "--props", "Title:string,Count:int", "--slots", "Header,Children", "--kind", "card", "--dry-run", "--json")
	if compRep.Generator != "component" || !compRep.DryRun || len(compRep.Files) != 4 {
		t.Fatalf("unexpected CLI component report: %+v", compRep)
	}

	pageRep := captureJSON("generate", "page", "books:Dashboard", "--dir", dir, "--shell", "app", "--route", "/books/dashboard", "--dry-run", "--json")
	if pageRep.Generator != "page" || !pageRep.DryRun || len(pageRep.Files) != 4 {
		t.Fatalf("unexpected CLI page report: %+v", pageRep)
	}
}
