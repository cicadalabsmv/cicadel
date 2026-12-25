package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/mail"
)

func TestLoggingRoutesLevelsFiltersAndRedaction(t *testing.T) {
	var all, errors bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelDebug)
	system, err := NewLogging(Config{Handlers: map[string]HandlerConfig{"all": {Output: &all, Level: level}, "errors": {Output: &errors, Level: slog.LevelError}}, Root: LoggerConfig{Level: level, Handlers: []string{"all"}}, Loggers: map[string]LoggerConfig{"application": {Handlers: []string{"errors"}}, "private": {Handlers: []string{"errors"}, StopPropagation: true}}})
	if err != nil {
		t.Fatal(err)
	}
	logger := system.Logger("application.accounts").With("password", "do-not-log").WithGroup("form")
	logger.Debug("debug", "token", "also-private", "details", slog.GroupValue(slog.String("secret", "nested-private")))
	logger.Error("failure", "password_hash", "private-hash")
	if strings.Contains(all.String(), "do-not-log") || strings.Contains(all.String(), "nested-private") || strings.Contains(errors.String(), "private-hash") || !strings.Contains(all.String(), "[REDACTED]") {
		t.Fatal(all.String(), errors.String())
	}
	if strings.Count(all.String(), "\n") != 2 || strings.Count(errors.String(), "\n") != 1 {
		t.Fatal(all.String(), errors.String())
	}
	old := all.Len()
	system.Logger("private.worker").Error("isolated")
	if all.Len() != old {
		t.Fatal("stop propagation ignored")
	}
	level.Set(slog.LevelError)
	logger.Debug("disabled")
	if all.Len() != old {
		t.Fatal("runtime level ignored")
	}
	var filtered bytes.Buffer
	filterCalls := 0
	config := Config{Handlers: map[string]HandlerConfig{"capture": {Output: &filtered, Filters: []Filter{func(_ context.Context, r slog.Record) bool { filterCalls++; return r.Message != "suppress" }}}}, Root: LoggerConfig{Handlers: []string{"capture"}}}
	configured, err := NewLogging(config)
	if err != nil {
		t.Fatal(err)
	}
	config.Root.Handlers[0] = "unknown"
	configured.Logger("app").Info("suppress")
	configured.Logger("app").Info("keep")
	if filterCalls != 2 || strings.Contains(filtered.String(), "suppress") || !strings.Contains(filtered.String(), "keep") {
		t.Fatal(filtered.String(), filterCalls)
	}
	if _, err := NewLogging(Config{Root: LoggerConfig{Handlers: []string{"missing"}}}); err == nil {
		t.Fatal("unknown handler accepted")
	}
}
func TestSimpleLoggerDefaultsAndNestedCredentials(t *testing.T) {
	var output bytes.Buffer
	logger, err := NewLogger(Logging{Output: &output})
	if err != nil {
		t.Fatal(err)
	}
	logger.WithGroup("credentials").With("username", "sensitive").Info("event", "value", "private")
	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["credentials"] != "[REDACTED]" {
		t.Fatal(output.String())
	}
}
func TestRequestFailureLoggingAndInterfaces(t *testing.T) {
	var output bytes.Buffer
	logger, _ := NewLogger(Logging{Output: &output})
	var event Event
	handler := Middleware(logger, func(_ context.Context, e Event) { event = e })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Fatal("flusher lost")
		}
		Logger(r.Context(), logger).Info("application event")
		panic("secret panic value")
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/reset?token=private", nil))
	if rec.Code != 500 || !event.Panicked || event.Status != 500 {
		t.Fatal(rec.Code, event)
	}
	if strings.Contains(output.String(), "secret panic value") || strings.Contains(output.String(), "token=private") || !strings.Contains(output.String(), "stack") || !strings.Contains(output.String(), event.RequestID) {
		t.Fatal(output.String())
	}
}
func TestRotatingFileAndEmailAlerts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "application.log")
	writer, err := OpenRotatingFile(path, 8, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"first\n", "second\n", "third\n"} {
		if _, err := io.WriteString(writer, line); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path + ".1")
	if string(data) != "second\n" {
		t.Fatal(string(data))
	}
	if _, err := writer.Write(nil); err == nil {
		t.Fatal("closed log write accepted")
	}
	capture := new(mail.Capture)
	handler, err := NewEmailHandler(mail.Sender{Transport: capture}, "errors@example.com", []string{"admin@example.com"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(handler)
	logger.Error("failure", "token", "private")
	logger.Error("suppressed")
	messages := capture.Messages()
	if len(messages) != 1 || strings.Contains(messages[0].Text, "private") {
		t.Fatal(messages)
	}
}
func TestLoggingConcurrentHandlers(t *testing.T) {
	file, err := OpenRotatingFile(filepath.Join(t.TempDir(), "concurrent.log"), 1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	logger, err := NewLogger(Logging{Output: file})
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for j := 0; j < 30; j++ {
				logger.Info("event", "n", j)
			}
		}()
	}
	group.Wait()
}

func TestLoggerGroupsAndQueryPrivacy(t *testing.T) {
	var output bytes.Buffer
	logger, err := NewLogger(Logging{Output: &output})
	if err != nil {
		t.Fatal(err)
	}
	logger.WithGroup("request").With("id", "one").Info("event", "status", 200)
	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	group, ok := record["request"].(map[string]any)
	if !ok || group["id"] != "one" || group["status"] != float64(200) {
		t.Fatal(record)
	}
	output.Reset()
	queries := NewQueryLogger(logger, time.Millisecond)
	queries.Trace(t.Context(), time.Now().Add(-time.Second), func() (string, int64) { return "SELECT 'secret-value'", 3 }, nil)
	if strings.Contains(output.String(), "secret-value") || !strings.Contains(output.String(), "database query") {
		t.Fatal(output.String())
	}
}

type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) { return 0, os.ErrPermission }
func TestLoggingReportsOutputFailure(t *testing.T) {
	var observed error
	system, err := NewLogging(Config{Handlers: map[string]HandlerConfig{"broken": {Output: brokenOutput{}}}, Root: LoggerConfig{Handlers: []string{"broken"}}, OnError: func(_ context.Context, err error) { observed = err }})
	if err != nil {
		t.Fatal(err)
	}
	system.Logger("application").Error("failure")
	if observed == nil {
		t.Fatal("output failure was discarded")
	}
}

func TestStoppedPropagationStillInheritsLevel(t *testing.T) {
	var child, parent bytes.Buffer
	logs, err := NewLogging(Config{Handlers: map[string]HandlerConfig{"child": {Output: &child, Level: slog.LevelDebug}, "parent": {Output: &parent, Level: slog.LevelDebug}}, Root: LoggerConfig{Level: slog.LevelDebug, Handlers: []string{"parent"}}, Loggers: map[string]LoggerConfig{"child": {Handlers: []string{"child"}, StopPropagation: true}}})
	if err != nil {
		t.Fatal(err)
	}
	logs.Logger("child.worker").Debug("inherited debug level")
	if child.Len() == 0 || parent.Len() != 0 {
		t.Fatal(child.String(), parent.String())
	}
}

func TestQueryLoggerSkipsResultWhenDisabledAndFiltersParams(t *testing.T) {
	var out bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelInfo)
	logger, err := NewLogger(Logging{Output: &out, Level: level})
	if err != nil {
		t.Fatal(err)
	}
	q := NewQueryLogger(logger, 200*time.Millisecond)
	called := false
	q.Trace(t.Context(), time.Now(), func() (string, int64) {
		called = true
		return "SELECT 1", 1
	}, nil)
	if called {
		t.Fatal("result() was invoked even though DEBUG logging and QueryStats were disabled")
	}
	sql, vars := q.ParamsFilter(t.Context(), "SELECT * FROM users WHERE password = $1", "secret")
	if sql != "" || vars != nil {
		t.Fatalf("ParamsFilter = (%q, %v), want empty", sql, vars)
	}
}

func BenchmarkNewLogger(b *testing.B) {
	logger, _ := NewLogger(Logging{Output: io.Discard})
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		logger.LogAttrs(ctx, slog.LevelInfo, "request",
			slog.String("request_id", "0123456789abcdef0123456789abcdef"),
			slog.String("method", "GET"),
			slog.Int("status", 200),
			slog.Int64("bytes", 512),
			slog.Duration("duration", time.Millisecond),
		)
	}
}

func BenchmarkSystemLoggerDisabledDebug(b *testing.B) {
	sys, _ := NewLogging(Config{
		Handlers: map[string]HandlerConfig{"out": {Output: io.Discard, Level: slog.LevelInfo}},
		Root:     LoggerConfig{Level: slog.LevelInfo, Handlers: []string{"out"}},
		Loggers:  map[string]LoggerConfig{"app": {Handlers: []string{"out"}}},
	})
	logger := sys.Logger("app.http.requests")
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		logger.DebugContext(ctx, "ignored", "k", "v")
	}
}

func BenchmarkQueryLoggerTraceDisabled(b *testing.B) {
	level := new(slog.LevelVar)
	level.Set(slog.LevelInfo)
	logger, _ := NewLogger(Logging{Output: io.Discard, Level: level})
	q := NewQueryLogger(logger, 200*time.Millisecond)
	ctx := context.WithValue(context.Background(), requestIDKey{}, "req-123")
	begin := time.Now()
	cb := func() (string, int64) { return "SELECT 1", 1 }
	b.ResetTimer()
	for range b.N {
		q.Trace(ctx, begin, cb, nil)
	}
}
