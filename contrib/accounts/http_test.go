package accounts

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

func TestHTTPRejectsInvalidInput(t *testing.T) {
	s := &Service{}
	for _, body := range []string{`{`, `{"unexpected":true}`, `{} {}`, strings.Repeat("x", 9000)} {
		r := httptest.NewRequest("POST", "/accounts/login", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.action("login")(w, r)
		if w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/accounts/login", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	s.action("login")(w, r)
	if w.Code != 415 {
		t.Fatal(w.Code)
	}
	r = httptest.NewRequest("POST", "/accounts/logout", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w = httptest.NewRecorder()
	s.action("logout")(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestCVERecovery(t *testing.T) {
	t.Run("CVE-2024-45231", func(t *testing.T) {
		var deliveries int
		s, err := New(Options{DB: apptest.MigratedDB(t, Descriptor()), Cost: 10, DeliverRecovery: func(_ context.Context, u User, token string) error {
			deliveries++
			if u.Username != "alice" || u.Email != "alice@example.test" || token == "" || strings.Contains(token, "other.test") {
				t.Error("unexpected delivery recipient or token")
			}
			return errors.New("test delivery unavailable")
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateUser(t.Context(), UserInput{Username: "alice", Email: "alice@example.test", Password: "strong-password-1"}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"alice", "unknown"} {
			r := httptest.NewRequest("POST", "https://other.test/accounts/request-recovery", strings.NewReader(`{"username":"`+name+`","email":"other@example.test"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Forwarded-Host", "other.test")
			w := httptest.NewRecorder()
			s.action("request-recovery")(w, r)
			if w.Code != 204 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("recovery for %s: %d %s", name, w.Code, w.Body)
			}
		}
		if deliveries != 1 {
			t.Fatalf("deliveries = %d", deliveries)
		}
	})
	t.Run("CVE-2021-33571", func(t *testing.T) {
		if _, err := webOrigin("http://127.00.00.01", false); err == nil {
			t.Fatal("ambiguous loopback origin accepted")
		}
	})
}
