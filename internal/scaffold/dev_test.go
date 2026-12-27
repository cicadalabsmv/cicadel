package scaffold

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/internal/devserver"
)

func TestGeneratedComponentReload(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "project")
	if err := Project(dest, "example.com/reload"); err != nil {
		t.Fatal(err)
	}
	// Mark "/" public in this reload fixture so anonymous HTTP polling observes home.templ directly.
	urlsPath := filepath.Join(dest, "project", "urls.go")
	urlsSource, err := os.ReadFile(urlsPath)
	if err != nil {
		t.Fatal(err)
	}
	urlsUpdated := strings.Replace(string(urlsSource), `urls.Path("GET", "/", "home",`, `urls.LoginNotRequired(urls.Path("GET", "/", "home",`, 1)
	urlsUpdated = strings.Replace(urlsUpdated, `response.Error(w, 500)
			}
		}),`, `response.Error(w, 500)
			}
		})),`, 1)
	if urlsUpdated == string(urlsSource) {
		t.Fatalf("failed to mark home route public in reload fixture:\n%s", urlsSource)
	}
	if err := os.WriteFile(urlsPath, []byte(urlsUpdated), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}} {
		command := exec.Command("go", args...)
		command.Dir = dest
		command.Env = append(os.Environ(), "GOWORK=off")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s %v", args, output, err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	t.Setenv("CICADEL_ADDRESS", address)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_ALLOWED_HOSTS", "127.0.0.1")
	t.Setenv("DATABASE_URL", postgres.New(t).URL)
	t.Setenv("GOWORK", "off")
	// Keep logs outside the watched source tree.
	output, err := os.CreateTemp(t.TempDir(), "dev.log")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- devserver.Run(ctx, devserver.Options{Dir: dest, Interval: 30 * time.Millisecond, ShutdownTimeout: 2 * time.Second, Output: output})
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("reload did not stop")
		}
	}()
	client := &http.Client{Timeout: time.Second}
	awaitPage := func(text string) {
		t.Helper()
		timer := time.NewTimer(40 * time.Second)
		defer timer.Stop()
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		for {
			response, err := client.Get("http://" + address)
			if err == nil {
				data, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode == 200 && strings.Contains(string(data), text) {
					return
				}
			}
			select {
			case <-timer.C:
				data, _ := os.ReadFile(output.Name())
				t.Fatalf("waiting for %q: %s", text, data)
			case <-ticker.C:
			}
		}
	}
	awaitPage("Application started.")
	path := filepath.Join(dest, "project", "home.templ")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.ReplaceAll(string(source), "Application started.", "Application reloaded.")
	if updated == string(source) {
		t.Fatal("reload fixture text missing")
	}
	if err = os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	awaitPage("Application reloaded.")
	cancel()
	// Checks are read-only; generation was performed by the development supervisor.
	command := exec.Command("go", "tool", "cicadel", "ui", "check", "--json")
	command.Dir = dest
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated outputs stale: %s %v", data, err)
	}
}
