package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"gorm.io/gorm"
)

func TestBatchStatements(t *testing.T) {
	db := eventDB(t)
	if err := db.Exec(`
 INSERT INTO accounts_users(username,password_hash) SELECT 'user'||i, '' FROM generate_series(1,5000) i;
 INSERT INTO accounts_groups(name) SELECT 'group'||i FROM generate_series(1,200) i;
 INSERT INTO accounts_memberships(group_id,user_id) SELECT 1,id FROM accounts_users;
 INSERT INTO accounts_sessions(token,user_id,expires) SELECT 'session'||id,id,now()+interval '1 day' FROM accounts_users;
 `).Error; err != nil {
		t.Fatal(err)
	}
	rec := &perfQueryRecorder{Interface: db.Logger}
	measured := db.Session(&gorm.Session{Logger: rec})
	s, err := New(Options{DB: measured, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), "POST", "/", nil)
	var groups, perms, models []string
	for i := 1; i <= 200; i++ {
		groups = append(groups, strconv.Itoa(i))
		perms = append(perms, fmt.Sprintf("reports.view%03d", i))
		if i <= 50 {
			models = append(models, fmt.Sprintf("m%d", i))
		}
	}
	u := &User{ID: 1}
	g := &Group{ID: 1}
	run := func(name string, want int32, fn func() error) {
		t.Helper()
		rec.total.Store(0)
		start := time.Now()
		if err := fn(); err != nil {
			t.Fatal(err)
		}
		got := rec.total.Load()
		t.Logf("%s: %d statements in %s", name, got, time.Since(start))
		if got != want {
			t.Errorf("%s: want %d statements", name, want)
		}
	}
	run("group permissions", 7, func() error {
		return measured.Transaction(func(tx *gorm.DB) error {
			return groupPermissionsInline(nil).Save(r, tx, g, url.Values{"permissions": perms})
		})
	})
	run("memberships", 7, func() error {
		return measured.Transaction(func(tx *gorm.DB) error {
			return userGroupsInline().Save(r, tx, u, url.Values{"groups": groups})
		})
	})
	run("user permissions", 6, func() error {
		return measured.Transaction(func(tx *gorm.DB) error {
			return userPermissionsInline(nil).Save(r, tx, u, url.Values{"permissions": perms})
		})
	})
	run("catalog", 2, func() error { return s.SyncPermissions(t.Context(), "reports", models, nil) })
	run("deactivate", 9, func() error {
		return measured.Transaction(func(tx *gorm.DB) error {
			var users []*User
			if err := tx.Raw("SELECT id FROM accounts_users WHERE id<=50 ORDER BY id FOR UPDATE").Scan(&users).Error; err != nil {
				return err
			}
			return s.deactivateUsers(r, tx, users)
		})
	})
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_permissions WHERE group_id=1", 200)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_memberships WHERE user_id=1", 200)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_user_permissions WHERE user_id=1", 200)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_sessions", 0)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_users WHERE NOT active", 50)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_grant_audit WHERE added", 3)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_permission_catalog WHERE source='reports' AND permission=model||'.'||action", 200)
	// A conflict anywhere in a batch must roll back all of its new entries.
	err = s.SyncPermissions(t.Context(), "another", []string{"fresh", "m1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "belongs to another app") {
		t.Fatalf("catalog collision: %v", err)
	}
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_permission_catalog WHERE source='another'", 0)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_permission_catalog WHERE source='reports'", 200)
}

func assertBatchCount(t *testing.T, db *gorm.DB, query string, want int) {
	t.Helper()
	var count int
	if err := db.Raw(query).Scan(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("%s: got %d, want %d", query, count, want)
	}
}

func TestBatchGrantsRollbackWithAudit(t *testing.T) {
	db := eventDB(t)
	if err := db.Exec(`
 INSERT INTO accounts_users(username,password_hash) VALUES ('member',''),('other','');
 INSERT INTO accounts_groups(name) VALUES ('one'),('two'),('three');
 INSERT INTO accounts_memberships(group_id,user_id) VALUES (1,1);
 INSERT INTO accounts_permissions(group_id,permission) VALUES (1,'prior');
 INSERT INTO accounts_user_permissions(user_id,permission) VALUES (1,'prior');
 INSERT INTO accounts_sessions(token,user_id,expires) VALUES ('one',1,now()),('two',2,now());
 `).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("reject grant")
	var observed GrantChange
	app := newEventHost(t, s, cicadel.App{Name: "observer", Subscriptions: []events.Subscription{
		GrantsChanged.Handle(func(_ context.Context, e GrantChange) error {
			observed = e
			assertBatchCount(t, e.Tx, "SELECT count(*) FROM accounts_grant_audit WHERE added AND actor_id=2", 1)
			assertBatchCount(t, e.Tx, "SELECT count(*) FROM accounts_sessions WHERE user_id=1", 0)
			assertBatchCount(t, e.Tx, "SELECT count(*) FROM accounts_sessions WHERE user_id=2", 1)
			return refused
		}),
	}})
	ctx := context.WithValue(app.Context(t.Context()), userKey{}, User{ID: 2, Active: true})
	r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
	perms := url.Values{"permissions": {"z", "a", "a"}}
	user := &User{ID: 1}
	for _, tc := range []struct {
		kind, detail string
		save         func(*gorm.DB) error
	}{
		{"group_set", "a,z", func(tx *gorm.DB) error { return groupPermissionsInline(nil).Save(r, tx, &Group{ID: 1}, perms) }},
		{"user_set", "a,z", func(tx *gorm.DB) error { return userPermissionsInline(nil).Save(r, tx, user, perms) }},
		{"membership_set", "[2 3]", func(tx *gorm.DB) error {
			return userGroupsInline().Save(r, tx, user, url.Values{"groups": {"3", "2", "2"}})
		}},
	} {
		if err := db.WithContext(ctx).Transaction(tc.save); !errors.Is(err, refused) {
			t.Fatalf("%s: %v", tc.kind, err)
		}
		if observed.Kind != tc.kind || observed.Permission != tc.detail || !observed.Added {
			t.Fatalf("%s: %+v", tc.kind, observed)
		}
		assertBatchCount(t, db, "SELECT count(*) FROM accounts_grant_audit", 0)
		assertBatchCount(t, db, "SELECT count(*) FROM accounts_sessions", 2)
		assertBatchCount(t, db, "SELECT count(*) FROM accounts_permissions WHERE permission='prior'", 1)
		assertBatchCount(t, db, "SELECT count(*) FROM accounts_user_permissions WHERE permission='prior'", 1)
		assertBatchCount(t, db, "SELECT count(*) FROM accounts_memberships WHERE group_id=1", 1)
	}
}

func TestBatchDeactivateRevocationAndEventOrder(t *testing.T) {
	db := eventDB(t)
	if err := db.Exec(`
 INSERT INTO accounts_users(username,password_hash,registration_expires) SELECT 'user'||i,'',now() FROM generate_series(1,4) i;
 INSERT INTO accounts_sessions(token,user_id,expires) SELECT 'session'||id,id,now() FROM accounts_users;
 INSERT INTO accounts_recovery(token,user_id,expires) SELECT 'recover'||id,id,now() FROM accounts_users;
 INSERT INTO accounts_verifications(token,user_id,purpose,expires) SELECT 'verify'||id,id,'register',now() FROM accounts_users;
 INSERT INTO accounts_api_tokens(id,user_id,name,scopes,secret_hash) SELECT 'token'||id,id,'token','[]','' FROM accounts_users;
 INSERT INTO accounts_impersonations(actor_id,actor_username,target_id,target_username,reason)
 VALUES (4,'four',3,'three','test'),(1,'one',4,'four','test'),(2,'two',3,'three','test');
 INSERT INTO accounts_sessions(token,user_id,expires,impersonation_id) SELECT 'imp'||id,target_id,now(),id FROM accounts_impersonations;
 `).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	var ended []int64
	refused := errors.New("reject end")
	fail := true
	app := newEventHost(t, s, cicadel.App{Name: "observer", Subscriptions: []events.Subscription{
		ImpersonationEnded.Handle(func(_ context.Context, e ImpersonationEvent) error {
			ended = append(ended, e.Impersonation.ID)
			if fail && len(ended) == 3 {
				return refused
			}
			return nil
		}),
	}})
	ctx := app.Context(t.Context())
	r := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
	rec := &perfQueryRecorder{Interface: db.Logger}
	run := func() error {
		rec.total.Store(0)
		ended = nil
		return db.WithContext(ctx).Session(&gorm.Session{Logger: rec}).Transaction(func(tx *gorm.DB) error {
			var users []*User
			if err := tx.Raw("SELECT id FROM accounts_users WHERE id<=3 ORDER BY id FOR UPDATE").Scan(&users).Error; err != nil {
				return err
			}
			return s.deactivateUsers(r, tx, users)
		})
	}
	if err := run(); !errors.Is(err, refused) {
		t.Fatalf("subscriber failure: %v", err)
	}
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_users WHERE active", 4)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_sessions", 7)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_impersonations WHERE ended IS NULL", 3)
	fail = false
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if got := rec.total.Load(); got != 10 {
		t.Fatalf("%d statements including impersonations, want 10", got)
	}
	if !slices.Equal(ended, []int64{2, 3, 1}) {
		t.Fatalf("ended in order %v", ended)
	}
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_impersonations WHERE ended IS NOT NULL", 3)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_users WHERE NOT active AND registration_expires IS NULL AND id<=3", 3)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_api_tokens WHERE user_id<=3 AND revoked_at IS NOT NULL", 3)
	assertBatchCount(t, db, "SELECT count(*) FROM accounts_api_tokens WHERE user_id=4 AND revoked_at IS NULL", 1)
	for _, table := range []string{"accounts_sessions", "accounts_recovery", "accounts_verifications"} {
		assertBatchCount(t, db, "SELECT count(*) FROM "+table, 1)
		assertBatchCount(t, db, "SELECT count(*) FROM "+table+" WHERE user_id=4", 1)
	}
}
