package accounts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/static"
)

func TestArgon2idOnlyUnknownUserWork(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	argon, err := Argon2idHasher(0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s, err := New(Options{DB: f.DB, PreferredHasher: "argon2id", Hashers: []PasswordHasher{countingHasher{argon, &calls}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.dummyHashes) != 1 || !argon.Recognizes(s.dummyHashes[0]) || cap(s.passwordSlots) != min(runtime.GOMAXPROCS(0), 4) {
		t.Fatal("unexpected dummy hashes or default concurrency")
	}
	if _, err := s.Create(t.Context(), "alice", ownerPassword); err != nil {
		t.Fatal(err)
	}
	// Even the actual dummy password cannot authenticate an unknown user.
	for i, username := range []string{"alice", "missing"} {
		if _, err := s.Authenticate(t.Context(), username, "cicadel-dummy-password"); !errors.Is(err, ErrCredentials) || calls != i+1 {
			t.Fatalf("%s: %d verifications, error %v", username, calls, err)
		}
	}
	if _, err := s.Authenticate(t.Context(), "alice", ownerPassword); err != nil || calls != 3 {
		t.Fatalf("valid login: %d verifications, error %v", calls, err)
	}
}

type blockingHasher struct {
	importedHasher
	started chan struct{}
	resume  chan struct{}
}

func (h blockingHasher) block() {
	h.started <- struct{}{}
	<-h.resume
}

func (h blockingHasher) Hash(p string) (string, error) {
	h.block()
	return h.importedHasher.Hash(p)
}

func (h blockingHasher) Verify(hash, p string) bool {
	h.block()
	return h.importedHasher.Verify(hash, p)
}

func TestPasswordBurstSharesSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit, burst = 3, 48
		h := blockingHasher{started: make(chan struct{}, burst), resume: make(chan struct{})}
		s := &Service{options: Options{Hashers: []PasswordHasher{h}}, dummyHashes: []string{"imported$dummy"}, passwordSlots: make(chan struct{}, limit)}
		copy, err := s.WithAuthenticationMethods(s.PasswordMethod())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := range burst {
			wg.Go(func() {
				switch i % 3 {
				case 0:
					if _, err := copy.hash(t.Context(), ownerPassword); err != nil {
						t.Error(err)
					}
				case 1:
					if _, err := s.verify(t.Context(), "imported$"+ownerPassword, ownerPassword); err != nil {
						t.Error(err)
					}
				case 2:
					if _, err := copy.verify(t.Context(), "", ownerPassword); !errors.Is(err, ErrCredentials) {
						t.Errorf("unknown user: %v", err)
					}
				}
			})
		}
		// Every goroutine is now blocked either in the hasher or in admission.
		synctest.Wait()
		if got := len(h.started); got != limit {
			t.Errorf("started %d of %d concurrent operations, want %d", got, burst, limit)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.verify(ctx, "", ownerPassword); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiting for slot: %v", err)
		}
		close(h.resume)
		wg.Wait()
		if len(h.started) != burst || len(s.passwordSlots) != 0 {
			t.Fatalf("started %d operations, %d slots still held", len(h.started), len(s.passwordSlots))
		}
	})
}

type failingHasher struct{ importedHasher }

func (failingHasher) Hash(string) (string, error) { return "", errors.New("hash failed") }
func (failingHasher) Verify(string, string) bool  { panic("verify failed") }

func TestPasswordSlotsReleased(t *testing.T) {
	s := &Service{options: Options{Hashers: []PasswordHasher{failingHasher{}}}, passwordSlots: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.hashPassword(ctx, ownerPassword); !errors.Is(err, context.Canceled) || len(s.passwordSlots) != 0 {
		t.Fatalf("canceled with a free slot: %v", err)
	}
	if _, err := s.hashPassword(t.Context(), ownerPassword); err == nil || len(s.passwordSlots) != 0 {
		t.Fatal("hash failure leaked a slot or failed to return an error")
	}
	defer func() {
		if recover() != "verify failed" || len(s.passwordSlots) != 0 {
			t.Fatal("verification panic leaked a slot or did not propagate")
		}
	}()
	s.verify(t.Context(), "imported$secret", ownerPassword)
}

func TestPasswordAdmissionHTTP(t *testing.T) {
	base, _, db := newRegistrationService(t)
	opts := base.options
	opts.MaxConcurrentPasswordChecks = 1
	opts.Hashers = []PasswordHasher{importedHasher{}}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cap(s.passwordSlots) != 1 {
		t.Fatal("explicit concurrency limit ignored")
	}
	if _, err := s.Create(t.Context(), "alice", ownerPassword); err != nil {
		t.Fatal(err)
	}
	if err := s.acquirePasswordSlot(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer s.releasePasswordSlot()
	for _, tc := range []struct{ action, body string }{
		{"login", `{"username":"alice","password":"owner-password-1"}`},
		{"login", `{"username":"missing","password":"owner-password-1"}`},
		{"register", `{"email":"new@example.com","password":"owner-password-1"}`},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/accounts/"+tc.action, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.action(tc.action)(w, r)
		cancel()
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" || w.Body.String() != "Password service unavailable\n" {
			t.Errorf("%s: %d %v %q", tc.action, w.Code, w.Header(), w.Body)
		}
	}
	manifest, err := static.NewManifest("/static/", []static.Source{{App: "accounts", Files: Descriptor().Static}})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), false)
	browser, err := s.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(static.WithManifest(t.Context(), manifest), 100*time.Millisecond)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/accounts/login", strings.NewReader("username=alice&password=owner-password-1"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	sessions.LoadAndSave(browser.page(Pages{}, "/accounts", "login")).ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Errorf("browser login: %d %v %q", w.Code, w.Header(), w.Body)
	}
	var count int64
	if err := db.Table("accounts_sessions").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("sessions after canceled login: %d, %v", count, err)
	}
}

func TestRegistrationDeliveryTimeoutStaysPrivate(t *testing.T) {
	s, _, _ := newRegistrationService(t)
	s.options.DeliverVerification = func(context.Context, User, string) error { return context.DeadlineExceeded }
	r := httptest.NewRequest(http.MethodPost, "/accounts/register", strings.NewReader(`{"email":"new@example.com","password":"owner-password-1"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.action("register")(w, r)
	if w.Code != http.StatusNoContent || w.Header().Get("Retry-After") != "" {
		t.Errorf("registration revealed a delivery timeout: %d %v", w.Code, w.Header())
	}
}
