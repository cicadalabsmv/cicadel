package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

func TestNewTSX(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "apps", "shop"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"ui", "new", "shop:Card", "--tsx", "--slots", "Children"},
		{"generate", "component", "shop:Total", "--tsx", "--props", "Count:number,Active:boolean"},
	} {
		if err := run(append(args, "--dir", dir)); err != nil {
			t.Fatal(err)
		}
	}
	report, err := uic.GenerateReport(dir, true)
	if err != nil || report.UpToDate != 2 {
		t.Fatalf("%+v %v", report, err)
	}
}
