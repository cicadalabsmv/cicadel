package accounts

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// eventDB returns a pool confined to a fresh schema holding the accounts
// tables plus an audit table that event handlers write through Tx.
func eventDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PostgreSQL required")
	}
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	adminPool, _ := admin.DB()
	schema := "accounts_events_" + strings.ToLower(token())
	if err = admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(postgres.Open(dsn+"&search_path="+schema), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	t.Cleanup(func() {
		pool.Close()
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		adminPool.Close()
	})
	if err = db.Exec(schemaSQL(t) + ";CREATE TABLE audit (id BIGSERIAL PRIMARY KEY, entry TEXT NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

type journal struct {
	mu      sync.Mutex
	entries []string
}

func (j *journal) add(entry string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = append(j.entries, entry)
}
func (j *journal) list() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return strings.Join(j.entries, ",")
}

func TestServiceEmitsAccountEvents(t *testing.T) {
	db := eventDB(t)
	var recovery string
	s, err := New(Options{DB: db, Cost: 10, DeliverRecovery: func(_ context.Context, _ User, raw string) error { recovery = raw; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	var seen journal
	var afterCommit []string
	audit := func(tx *gorm.DB, entry string) error {
		seen.add(entry)
		return tx.Exec("INSERT INTO audit(entry) VALUES (?)", entry).Error
	}
	refuse := map[string]bool{}
	app := cicadel.App{Name: "audit", DependsOn: []string{"accounts"}, Subscriptions: []events.Subscription{
		UserCreated.Handle(func(ctx context.Context, e UserCreation) error {
			if refuse[e.User.Username] {
				return errors.New("profile quota reached")
			}
			name := e.User.Username
			if err := database.OnCommit(e.Tx, func(context.Context) error { afterCommit = append(afterCommit, "welcome:"+name); return nil }); err != nil {
				return err
			}
			return audit(e.Tx, "created:"+name)
		}),
		LoggedIn.Handle(func(_ context.Context, e Login) error {
			if refuse["login:"+e.User.Username] {
				return errors.New("sign-in window closed")
			}
			return audit(e.Tx, "login:"+e.User.Username)
		}),
		LoginFailed.Handle(func(_ context.Context, e LoginFailure) error { seen.add("failed:" + e.Username); return nil }),
		LoggedOut.Handle(func(_ context.Context, e Logout) error { return audit(e.Tx, "logout") }),
		PasswordChanged.Handle(func(_ context.Context, e PasswordChange) error {
			if e.Reset {
				return audit(e.Tx, "reset")
			}
			return audit(e.Tx, "changed")
		}),
		PasswordReset.Handle(func(_ context.Context, e PasswordChange) error { return audit(e.Tx, "reset-specific") }),
	}}
	application := newEventHost(t, s, app)
	ctx := application.Context(context.Background())

	u, err := s.Create(ctx, "ada", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.Login(ctx, "ada", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, "ada", "wrong-password!"); !errors.Is(err, ErrCredentials) {
		t.Fatal(err)
	}
	if err := s.Logout(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(ctx, raw); err != nil { // already gone: no event
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, u.ID, "initial-password", "changed-password"); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestRecovery(ctx, "ada"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetPassword(ctx, recovery, "changed-password"); err != nil {
		t.Fatal(err)
	}
	if got := seen.list(); got != "created:ada,login:ada,failed:ada,logout,changed,reset,reset-specific" {
		t.Fatalf("events: %s", got)
	}
	if strings.Join(afterCommit, ",") != "welcome:ada" {
		t.Fatalf("after-commit work: %v", afterCommit)
	}

	// A handler error rolls back the account change and the handler's writes.
	refuse["grace"] = true
	if _, err := s.Create(ctx, "grace", "initial-password"); err == nil || !strings.Contains(err.Error(), "profile quota reached") {
		t.Fatalf("refused creation: %v", err)
	}
	var users int64
	db.Model(&User{}).Where("username = ?", "grace").Count(&users)
	if users != 0 || len(afterCommit) != 1 {
		t.Fatalf("rolled-back creation kept user=%d or ran after-commit work %v", users, afterCommit)
	}
	refuse["login:ada"] = true
	if _, err := s.Login(ctx, "ada", "changed-password"); err == nil {
		t.Fatal("login allowed despite handler refusal")
	}
	var sessions int64
	db.Table("accounts_sessions").Count(&sessions)
	if sessions != 0 {
		t.Fatalf("refused login left %d sessions", sessions)
	}
	var audited []string
	db.Table("audit").Order("id").Pluck("entry", &audited)
	if strings.Join(audited, ",") != "created:ada,login:ada,logout,changed,reset,reset-specific" {
		t.Fatalf("audit rows: %v", audited)
	}

	// Without the application's context the service works and emits nothing.
	before := seen.list()
	if _, err := s.Create(context.Background(), "linus", "initial-password"); err != nil {
		t.Fatal(err)
	}
	if seen.list() != before {
		t.Fatal("emitted without a dispatcher")
	}
}

func newEventHost(t *testing.T, s *Service, subscriber cicadel.App) *cicadel.Application {
	t.Helper()
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{subscriber, s.App()})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// schemaSQL returns the up SQL of every recorded accounts migration, in order.
func schemaSQL(t *testing.T) string {
	t.Helper()
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatal("no accounts migrations", err)
	}
	var out []string
	for _, name := range files {
		data, err := migrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Split(strings.Split(string(data), "-- +goose Up")[1], "-- +goose Down")[0])
	}
	return strings.Join(out, "\n")
}
