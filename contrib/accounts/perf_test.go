package accounts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type perfQueryRecorder struct {
	logger.Interface
	total   atomic.Int32
	updates atomic.Int32
}

func (l *perfQueryRecorder) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	sql, _ := fc()
	l.total.Add(1)
	upper := strings.TrimSpace(strings.ToUpper(sql))
	if strings.HasPrefix(upper, "UPDATE ") {
		l.updates.Add(1)
	}
	l.Interface.Trace(ctx, begin, fc, err)
}

func TestPerf50CurrentAndAPITokenAvoidUnconditionalWrites(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s, err := New(Options{DB: f.DB, Cost: 10, IdleTimeout: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Create(ctx, "perf50", "strong-password-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.Login(ctx, "perf50", "strong-password-1")
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.CreateAPIToken(ctx, u.ID, "perf50-tok", []string{"notes.read"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// First VerifyAPIToken sets last_used_at (1 SELECT + 1 UPDATE).
	if _, _, err := s.VerifyAPIToken(ctx, secret); err != nil {
		t.Fatal(err)
	}

	rec := &perfQueryRecorder{Interface: f.DB.Logger}
	s.options.DB = f.DB.Session(&gorm.Session{Logger: rec})

	// Warm Service.Current should perform 1 SELECT and 0 UPDATEs.
	for range 5 {
		got, err := s.Current(ctx, raw)
		if err != nil || got.ID != u.ID {
			t.Fatalf("Current failed: %+v %v", got, err)
		}
	}
	if rec.total.Load() != 5 || rec.updates.Load() != 0 {
		t.Fatalf("warm Current ran %d queries (%d updates); want 5 queries, 0 updates", rec.total.Load(), rec.updates.Load())
	}

	// Warm VerifyAPIToken should perform 1 SELECT and 0 UPDATEs.
	rec.total.Store(0)
	rec.updates.Store(0)
	for range 5 {
		got, _, err := s.VerifyAPIToken(ctx, secret)
		if err != nil || got.ID != u.ID {
			t.Fatalf("VerifyAPIToken failed: %+v %v", got, err)
		}
	}
	if rec.total.Load() != 5 || rec.updates.Load() != 0 {
		t.Fatalf("warm VerifyAPIToken ran %d queries (%d updates); want 5 queries, 0 updates", rec.total.Load(), rec.updates.Load())
	}

	// Once last_seen ages past touchInterval (min(IdleTimeout/4, 1m) = 1m), Current updates once.
	if err := f.DB.Exec("UPDATE accounts_sessions SET last_seen=now()-interval '2 minutes' WHERE token=?", digest(raw)).Error; err != nil {
		t.Fatal(err)
	}
	rec.total.Store(0)
	rec.updates.Store(0)
	if _, err := s.Current(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if rec.updates.Load() != 1 {
		t.Fatalf("aged Current updates = %d, want 1", rec.updates.Load())
	}
	// Subsequent call is warm again: 0 updates.
	rec.updates.Store(0)
	if _, err := s.Current(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if rec.updates.Load() != 0 {
		t.Fatalf("refreshed Current updates = %d, want 0", rec.updates.Load())
	}
}

func TestPerf62HasPermsAndAPIBearerObjectPolicyQueryCount(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Create(ctx, "perf62", "strong-password-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, perm := range []string{"notes.view", "notes.change", "notes.publish"} {
		if err := s.GrantUser(ctx, u.ID, perm); err != nil {
			t.Fatal(err)
		}
	}
	_, secret, err := s.CreateAPIToken(ctx, u.ID, "perf62-tok", []string{"notes.view"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Warm last_used_at so VerifyAPIToken uses 1 SELECT.
	if _, _, err := s.VerifyAPIToken(ctx, secret); err != nil {
		t.Fatal(err)
	}

	rec := &perfQueryRecorder{Interface: f.DB.Logger}
	s.options.DB = f.DB.Session(&gorm.Session{Logger: rec})

	// Uncached HasPerms with 3 permissions must take 1 query (not K+1 = 4).
	ok, err := u.HasPerms(ctx, s, "notes.view", "notes.change", "notes.publish")
	if err != nil || !ok {
		t.Fatalf("HasPerms: ok=%v err=%v", ok, err)
	}
	if got := rec.total.Load(); got != 1 {
		t.Fatalf("uncached HasPerms(3 perms) ran %d queries, want 1", got)
	}

	// APIBearer + route Permission + multiple APIObjectPolicy checks must share 1 per-request permission query.
	rec.total.Store(0)
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(s.APIBearer()); err != nil {
		t.Fatal(err)
	}
	objPolicy := APIObjectPolicy[int](s, auth04Policy{allow: true})
	if err := reg.Action(api.Route{Name: "notes-get", Method: http.MethodGet, Path: "/api/notes/", Permission: "notes.view"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		obj := 42
		for range 5 {
			if ok, err := objPolicy(r, &obj, "notes.view"); err != nil || !ok {
				t.Errorf("object policy: ok=%v err=%v", ok, err)
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})); err != nil {
		t.Fatal(err)
	}
	h, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/notes/", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (%s)", rr.Code, rr.Body.String())
	}
	// 1 query for VerifyAPIToken + 1 query for permissionState = 2 total (not 1 + 6 = 7).
	if got := rec.total.Load(); got != 2 {
		t.Fatalf("APIBearer + route perm + 5 object policies ran %d queries, want 2", got)
	}
}
