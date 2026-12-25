package management

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestFindStaticAndCollectCompress(t *testing.T) {
	t.Parallel()
	s := settings.Defaults()
	s.Debug = true
	css := strings.Repeat("body { margin: 0; padding: 1rem; }\n", 20)
	app, err := cicadel.New(s, []cicadel.App{{
		Name: "notes",
		Static: fstest.MapFS{
			"css/notes.css": {Data: []byte(css)},
			"img/icon.png":  {Data: []byte("not-compressed-small")},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !IsOfflineCommand([]string{"findstatic", "notes.css"}) {
		t.Fatal("findstatic must be classified as an offline command")
	}

	var out bytes.Buffer
	m := Manager{App: app, Output: &out}

	if err := m.Run(context.Background(), []string{"findstatic", "notes.css"}); err != nil {
		t.Fatalf("findstatic: %v", err)
	}
	if !strings.Contains(out.String(), "notes/css/notes.css -> /static/notes/css/notes.") || !strings.Contains(out.String(), "bytes gz") {
		t.Fatalf("unexpected findstatic output: %s", out.String())
	}

	out.Reset()
	if err := m.Run(context.Background(), []string{"findstatic", "--json"}); err != nil {
		t.Fatalf("findstatic --json: %v", err)
	}
	var entries []findStaticEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("unmarshal findstatic json: %v\n%s", err, out.String())
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}

	if err := m.Run(context.Background(), []string{"findstatic", "does-not-exist.js"}); err == nil {
		t.Fatal("expected error when findstatic query matches nothing")
	}

	dir := t.TempDir()
	out.Reset()
	if err := m.Run(context.Background(), []string{"collectstatic", "--compress", dir}); err != nil {
		t.Fatalf("collectstatic --compress: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes", "css", "notes.css.gz")); err != nil {
		t.Fatalf("missing .gz sidecar from collectstatic --compress: %v", err)
	}
}
