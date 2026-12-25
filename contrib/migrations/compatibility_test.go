package migrations

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPostgresFormatTwoUpgradeFromAppliedPrefix(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	pool.SetMaxOpenConns(1)
	if _, err := pool.Exec("DROP SCHEMA IF EXISTS ym_compat_v2 CASCADE; CREATE SCHEMA ym_compat_v2; SET search_path TO ym_compat_v2"); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec("SET search_path TO public; DROP SCHEMA ym_compat_v2 CASCADE")
	d := Definition{Name: "compat", Directory: t.TempDir(), Models: []any{changeV2{}}}
	originals := map[string][]byte{}
	entries, err := os.ReadDir("testdata/v2")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join("testdata/v2", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		originals[entry.Name()] = data
		if err := os.WriteFile(filepath.Join(d.Directory, entry.Name()), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	goose, err := legacyMigrator(pool, d.Name, os.DirFS(d.Directory))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := goose.UpTo(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_change(code) VALUES('old')"); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(d, Options{Check: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "UPDATE ym_changed SET text='new';", "UPDATE ym_changed SET text='old';", Options{Name: "data"}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Adopt(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := pool.QueryRow("SELECT text FROM ym_changed").Scan(&value); err != nil || value != "new" {
		t.Fatal(value, err)
	}
	for name, want := range originals {
		got, err := os.ReadFile(filepath.Join(d.Directory, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("rewrote old generated SQL", name, err)
		}
	}
}
