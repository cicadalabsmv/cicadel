package api

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	out, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(out), runErr
}

func TestOpenAPICommandWriteAndCheck(t *testing.T) {
	g := sampleOpenAPI(t)
	command := g.OpenAPICommand(OpenAPIOptions{Title: "Example", Version: "v1"})
	path := filepath.Join(t.TempDir(), "docs", "openapi.json")
	out, err := captureStdout(t, func() error {
		return command(context.Background(), []string{path})
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "wrote " + path + "\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	if err := command(context.Background(), []string{path, "--check"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := command(context.Background(), []string{path, "--check"}); err == nil || !strings.Contains(err.Error(), "first difference at line 1") {
		t.Fatal(err)
	}
	if err := command(context.Background(), []string{"--bad"}); err == nil {
		t.Fatal("accepted invalid flag")
	}
	if err := command(context.Background(), []string{"--check", "--stdout"}); err == nil {
		t.Fatal("accepted --check with --stdout")
	}
}

func TestOpenAPICommandQuietAndStdout(t *testing.T) {
	g := sampleOpenAPI(t)
	command := g.OpenAPICommand(OpenAPIOptions{Title: "Example", Version: "v1"})
	dir := t.TempDir()

	for _, flag := range []string{"--quiet", "-q"} {
		path := filepath.Join(dir, "quiet-"+strings.TrimLeft(flag, "-")+".json")
		out, err := captureStdout(t, func() error {
			return command(context.Background(), []string{flag, path})
		})
		if err != nil {
			t.Fatalf("%s: %v", flag, err)
		}
		if out != "" {
			t.Fatalf("%s: expected empty stdout, got %q", flag, out)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s: expected file to be written: %v", flag, err)
		}
	}

	for _, args := range [][]string{{"-"}, {"--stdout"}} {
		out, err := captureStdout(t, func() error {
			return command(context.Background(), args)
		})
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if strings.Contains(out, "wrote ") {
			t.Fatalf("%v: stdout should contain only JSON, got %q", args, out)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%v: invalid JSON: %v", args, err)
		}
		if doc["openapi"] != "3.1.0" {
			t.Fatalf("%v: openapi = %v, want 3.1.0", args, doc["openapi"])
		}
	}
}
