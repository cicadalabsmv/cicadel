package devserver

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type events struct {
	mu      sync.Mutex
	data    bytes.Buffer
	changed chan struct{}
}

func (e *events) Write(p []byte) (int, error) {
	e.mu.Lock()
	n, _ := e.data.Write(p)
	e.mu.Unlock()
	select {
	case e.changed <- struct{}{}:
	default:
	}
	return n, nil
}

func (e *events) wait(t *testing.T, text string) {
	t.Helper()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		e.mu.Lock()
		found := strings.Contains(e.data.String(), text)
		e.mu.Unlock()
		if found {
			return
		}
		select {
		case <-e.changed:
		case <-timer.C:
			t.Fatalf("timed out waiting for %q", text)
		}
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFingerprintChangesAndBoundaries(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "asset.txt")
	write(t, path, "a")
	h := newTreeHasher()
	one, err := h.changes(root)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, "b")
	two, _ := h.changes(root)
	if len(one) != 1 || len(two) != 1 || two[0] != "asset.txt" {
		t.Fatal("same-size edit missed")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	three, _ := h.changes(root)
	if len(three) != 1 || three[0] != "asset.txt" {
		t.Fatal("delete missed")
	}
	for _, name := range []string{"docs", ".git", "bin", "node_modules", "nested"} {
		if err = os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if name == "nested" {
			write(t, filepath.Join(root, name, "go.mod"), "module example.com/nested")
		}
		write(t, filepath.Join(root, name, "asset"), "ignored")
	}
	write(t, filepath.Join(root, "README.md"), "ignored")
	write(t, filepath.Join(root, "foo_test.go"), "ignored")
	four, _ := h.changes(root)
	if len(four) > 0 {
		t.Fatal("ignored sources changed fingerprint")
	}
	if err = os.Symlink(t.TempDir(), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err = h.changes(root); err == nil {
		t.Fatal("silently ignored symlink")
	}
}

func TestProcessHelper(t *testing.T) {
	if os.Getenv("CICADEL_DEV_PROCESS_HELPER") != "1" {
		return
	}
	signal.Ignore(os.Interrupt)
	fmt.Println("helper ready")
	for {
		time.Sleep(time.Hour)
	}
}

func TestShutdownEscalatesAndReaps(t *testing.T) {
	out := &events{changed: make(chan struct{}, 1)}
	command := exec.Command(os.Args[0], "-test.run=^TestProcessHelper$")
	command.Env = append(os.Environ(), "CICADEL_DEV_PROCESS_HELPER=1")
	command.Stdout = out
	command.Stderr = out
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	c := &child{cmd: command, done: make(chan struct{})}
	go c.wait()
	defer command.Process.Kill()
	out.wait(t, "helper ready")
	if err := c.stop(20 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if command.ProcessState == nil || command.ProcessState.Success() {
		t.Fatal("unresponsive child was not killed and reaped")
	}
}

func TestPortConflictReturnsFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module example.com/conflict\n\ngo 1.26.12\n")
	write(t, filepath.Join(root, "manage.go"), "package main")
	t.Setenv("CICADEL_ADDRESS", listener.Addr().String())
	err = Run(context.Background(), Options{Dir: root, Interval: time.Second, ShutdownTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Fatal(err)
	}
	if _, err := listen("0.0.0.0:0"); err == nil {
		t.Fatal("accepted non-loopback address")
	}
}
