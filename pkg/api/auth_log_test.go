package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthorizedLogs403ReasonAtDebug(t *testing.T) {
	t.Run("missing_permission", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(prev) })

		auth := []Authenticator{{
			Scheme: "bearer",
			Authenticate: func(*http.Request) (*Identity, error) {
				return &Identity{
					User:   42,
					Token:  "tok_1",
					Scopes: []string{"todos_todo.add"},
					Permission: func(context.Context, string) (bool, error) {
						return false, nil
					},
				}, nil
			},
		}}
		h := authorized(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), Route{Permission: "todos_todo.add"}, auth)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json body %q: %v", rec.Body.String(), err)
		}
		if body["code"] != "forbidden" || body["message"] != "Access denied" {
			t.Fatalf("unexpected error body: %v", body)
		}
		if strings.Contains(rec.Body.String(), "missing_permission") || strings.Contains(rec.Body.String(), "todos_todo.add") {
			t.Fatalf("response body leaked internal details: %s", rec.Body.String())
		}

		var entry map[string]any
		if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
			t.Fatalf("invalid slog json %q: %v", buf.String(), err)
		}
		if entry["reason"] != "missing_permission" {
			t.Fatalf("slog reason = %v, want missing_permission (log: %s)", entry["reason"], buf.String())
		}
		if entry["permission"] != "todos_todo.add" {
			t.Fatalf("slog permission = %v, want todos_todo.add", entry["permission"])
		}
	})

	t.Run("missing_scope", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(prev) })

		auth := []Authenticator{{
			Scheme: "bearer",
			Authenticate: func(*http.Request) (*Identity, error) {
				return &Identity{
					User:   42,
					Token:  "tok_2",
					Scopes: []string{"todos_todo.view"},
					Permission: func(context.Context, string) (bool, error) {
						return true, nil
					},
				}, nil
			},
		}}
		h := authorized(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), Route{Permission: "todos_todo.add"}, auth)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json body %q: %v", rec.Body.String(), err)
		}
		if body["code"] != "forbidden" || body["message"] != "Access denied" {
			t.Fatalf("unexpected error body: %v", body)
		}
		if strings.Contains(rec.Body.String(), "missing_scope") || strings.Contains(rec.Body.String(), "todos_todo.add") {
			t.Fatalf("response body leaked internal details: %s", rec.Body.String())
		}

		var entry map[string]any
		if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
			t.Fatalf("invalid slog json %q: %v", buf.String(), err)
		}
		if entry["reason"] != "missing_scope" {
			t.Fatalf("slog reason = %v, want missing_scope (log: %s)", entry["reason"], buf.String())
		}
		if entry["permission"] != "todos_todo.add" {
			t.Fatalf("slog permission = %v, want todos_todo.add", entry["permission"])
		}
		if entry["required_scopes"] == nil || entry["granted_scopes"] == nil {
			t.Fatalf("expected required_scopes and granted_scopes in log: %s", buf.String())
		}
	})
}
