package security_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

// countingStore counts commits so nested middleware can be shown to save once.
type countingStore struct {
	*memstore.MemStore
	commits atomic.Int32
}

func (s *countingStore) Commit(token string, b []byte, expiry time.Time) error {
	s.commits.Add(1)
	return s.MemStore.Commit(token, b, expiry)
}

func TestNestedLoadAndSaveCommitsOnce(t *testing.T) {
	store := &countingStore{MemStore: memstore.New()}
	sessions := security.NewSessions(store, false)
	write := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions.Put(r.Context(), "seen", true)
		w.WriteHeader(http.StatusNoContent)
	})
	handler := sessions.LoadAndSave(sessions.LoadAndSave(write))
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest("GET", "/", nil))
	if got := len(res.Result().Cookies()); got != 1 {
		t.Fatalf("Set-Cookie headers = %d, want 1: %v", got, res.Header().Values("Set-Cookie"))
	}
	if got := store.commits.Load(); got != 1 {
		t.Fatalf("commits = %d, want 1", got)
	}
	if got := len(res.Header().Values("Vary")); got != 1 {
		t.Fatalf("Vary headers = %d, want 1", got)
	}

	// The inner middleware still loads the session when it is the only one, and
	// a later request sees the saved value through the nested pair.
	cookie := res.Result().Cookies()[0]
	read := httptest.NewRequest("GET", "/", nil)
	read.AddCookie(cookie)
	var seen bool
	sessions.LoadAndSave(sessions.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = sessions.GetBool(r.Context(), "seen")
	}))).ServeHTTP(httptest.NewRecorder(), read)
	if !seen {
		t.Fatal("nested middleware lost the saved session")
	}

	// Another Sessions value is independent: its middleware still loads its own.
	other := security.NewSessions(memstore.New(), false)
	other.Cookie.Name = "other_session"
	var loaded bool
	sessions.LoadAndSave(other.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other.Put(r.Context(), "x", 1)
		loaded = sessions.Exists(r.Context(), "seen") == false
	}))).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if !loaded {
		t.Fatal("independent session manager was not loaded")
	}
}
