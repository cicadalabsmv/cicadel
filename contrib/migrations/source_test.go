package migrations

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func TestEmbeddedHistoryIsReadOnly(t *testing.T) {
	d := definition(t)
	generated, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	source := fstest.MapFS{filepath.Base(generated.Path): &fstest.MapFile{Data: []byte(generated.SQL)}}
	embedded := Definition{Name: d.Name, Source: source, Models: d.Models}
	c, err := Load(embedded)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Ordered()) != 1 {
		t.Fatal("missing embedded migration")
	}
	if _, err := Generate(embedded, Options{}); err == nil {
		t.Fatal("generated into embedded history")
	}
	if err := os.Remove(generated.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(embedded); err != nil {
		t.Fatal("filesystem catalog depended on source checkout", err)
	}
}
