package accounts

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestWorkflow(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PostgreSQL required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	schema := "accounts_test_" + strings.ToLower(token())
	if err = db.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DROP SCHEMA " + schema + " CASCADE")
	// All pool connections use this isolated schema.
	isolated, err := gorm.Open(postgres.Open(dsn+"&search_path="+schema), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := isolated.DB()
	defer pool.Close()
	db = isolated
	if err = db.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var recovery string
	s, err := New(Options{DB: db, Cost: 10, DeliverRecovery: func(_ context.Context, _ User, raw string) error { recovery = raw; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Create(ctx, "alice", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.Login(ctx, "alice", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Login(ctx, "alice", "incorrect"); err == nil {
		t.Fatal("accepted incorrect password")
	}
	group, err := s.CreateGroup(ctx, "editors")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AddMember(ctx, group, u.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Grant(ctx, group, "posts.change"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasPermission(ctx, u.ID, "posts.change"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := s.HasPermission(ctx, u.ID, "posts.delete"); ok {
		t.Fatal("implicit permission")
	}
	if err = s.RequestRecovery(ctx, "missing"); err != nil {
		t.Fatal(err)
	}
	if err = s.RequestRecovery(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.ResetPassword(ctx, recovery, "replacement-password") == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("recovery succeeded %d times", successes.Load())
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("session survived reset")
	}
	if err = s.ResetPassword(ctx, recovery, "another-password"); err == nil {
		t.Fatal("reused recovery")
	}
	upgraded, _ := New(Options{DB: db, Cost: 11})
	if _, err = upgraded.Authenticate(ctx, "alice", "replacement-password"); err != nil {
		t.Fatal(err)
	}
	db.First(&u, u.ID)
	cost, _ := bcrypt.Cost([]byte(u.PasswordHash))
	if cost != 11 {
		t.Fatal(cost)
	}
	raw, err = s.Login(ctx, "alice", "replacement-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ChangePassword(ctx, u.ID, "replacement-password", "changed-password"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("session survived change")
	}
	raw, err = s.Login(ctx, "alice", "changed-password")
	if err != nil {
		t.Fatal(err)
	}
	var originalExpiry time.Time
	if err = db.Raw("SELECT expires FROM accounts_sessions WHERE token=?", digest(raw)).Scan(&originalExpiry).Error; err != nil {
		t.Fatal(err)
	}
	rotated, err := s.Rotate(ctx, raw)
	if err != nil || rotated == raw {
		t.Fatal("rotate account token", err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("old token survived rotation")
	}
	if _, err = s.Current(ctx, rotated); err != nil {
		t.Fatal("rotated token invalid", err)
	}
	var rotatedExpiry time.Time
	if err = db.Raw("SELECT expires FROM accounts_sessions WHERE token=?", digest(rotated)).Scan(&rotatedExpiry).Error; err != nil || !rotatedExpiry.Equal(originalExpiry) {
		t.Fatal("rotation extended absolute expiry", originalExpiry, rotatedExpiry, err)
	}
	raw = rotated
	if err = s.Logout(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("session survived logout")
	}
	raw, err = s.Login(ctx, "alice", "changed-password")
	if err != nil {
		t.Fatal(err)
	}
	idle, _ := New(Options{DB: db, Cost: 10, IdleTimeout: time.Minute})
	if err = db.Exec("UPDATE accounts_sessions SET last_seen=now()-interval '2 minutes' WHERE token=?", digest(raw)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = idle.Current(ctx, raw); err == nil {
		t.Fatal("idle session accepted")
	}
	if err = idle.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	var idleCount int64
	if err = db.Table("accounts_sessions").Where("token=?", digest(raw)).Count(&idleCount).Error; err != nil || idleCount != 0 {
		t.Fatal("idle session survived cleanup", idleCount, err)
	}
	if err = s.Revoke(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("session survived revoke")
	}
	raw, err = s.Login(ctx, "alice", "changed-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("UPDATE accounts_sessions SET expires=now()-interval '1 second'").Error; err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("expired session accepted")
	}
	if err = s.RequestRecovery(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("UPDATE accounts_recovery SET expires=now()-interval '1 second'").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.ResetPassword(ctx, recovery, "expired-password"); err == nil {
		t.Fatal("expired recovery accepted")
	}
	if err = s.ChangePassword(ctx, u.ID, "wrong-password", "rejected-password"); err == nil {
		t.Fatal("incorrect old password accepted")
	}
	if _, err = s.Authenticate(ctx, "alice", "changed-password"); err != nil {
		t.Fatal("failed change altered password", err)
	}
	if err = s.SetActive(ctx, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Login(ctx, "alice", "changed-password"); err == nil {
		t.Fatal("disabled login")
	}
	if ok, _ := s.HasPermission(ctx, u.ID, "posts.change"); ok {
		t.Fatal("disabled permission")
	}
	custom, err := New(Options{DB: db, Cost: 10, Backend: func(context.Context, string, string) (int64, error) { return u.ID, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = custom.Authenticate(ctx, "ignored", "ignored"); err == nil {
		t.Fatal("custom backend bypassed disabled user")
	}
	if err = s.SetActive(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = custom.Authenticate(ctx, "ignored", "ignored"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("reenabling revived session")
	}
	if err = s.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err = db.Table("accounts_sessions").Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatal("expired sessions remain", remaining, err)
	}
}

func TestPasswordPolicy(t *testing.T) {
	s := &Service{options: Options{Cost: 10}}
	for _, password := range []string{"short", strings.Repeat("a", 73)} {
		if _, err := s.hash(context.Background(), password); err == nil {
			t.Fatal("invalid length accepted")
		}
	}
	s.options.Policy = func(context.Context, string) error { return ErrCredentials }
	if _, err := s.hash(context.Background(), "valid-length-password"); err == nil {
		t.Fatal("policy ignored")
	}
	if _, err := New(Options{}); err == nil {
		t.Fatal("missing database accepted")
	}
}
