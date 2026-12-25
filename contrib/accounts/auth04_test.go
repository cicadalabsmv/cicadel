package accounts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type authorizationQueryLogger struct {
	logger.Interface
	count *atomic.Int32
}

func (l authorizationQueryLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	l.count.Add(1)
	l.Interface.Trace(ctx, begin, fc, err)
}

type auth04Note struct{ ID int64 }

func TestAUTH04EffectivePermissionsAndRevocation(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	u, err := s.Create(ctx, "editor", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateGroup(ctx, "editors")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SyncPermissions(ctx, "notes", []string{"notes"}, []PermissionSpec{{Model: "notes", Action: "publish"}}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err = f.DB.Raw("SELECT count(*) FROM accounts_permission_catalog WHERE source='notes'").Scan(&count).Error; err != nil || count != 5 {
		t.Fatal(count, err)
	}
	if err = s.AddMember(ctx, group, u.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Grant(ctx, group, "notes.view"); err != nil {
		t.Fatal(err)
	}
	if err = s.GrantUser(ctx, u.ID, "notes.publish"); err != nil {
		t.Fatal(err)
	}
	var auditCount int64
	if err = f.DB.Raw("SELECT count(*) FROM accounts_grant_audit WHERE user_id=? AND permission='notes.publish' AND added", u.ID).Scan(&auditCount).Error; err != nil || auditCount != 1 {
		t.Fatal(auditCount, err)
	}
	if ok, err := u.HasPerms(ctx, s, "notes.view", "notes.publish"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := u.HasModulePerms(ctx, s, "notes"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	var queryCount atomic.Int32
	baseDB := s.options.DB
	s.options.DB = baseDB.Session(&gorm.Session{Logger: authorizationQueryLogger{Interface: baseDB.Logger, count: &queryCount}})
	requestCache := withPermissionCache(ctx)
	if ok, err := u.HasPerms(requestCache, s, "notes.view", "notes.publish"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := u.HasModulePerms(requestCache, s, "notes"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := queryCount.Load(); got != 1 {
		t.Fatalf("permission checks used %d round trips", got)
	}
	queryCount.Store(0)
	concurrentCache := withPermissionCache(ctx)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := u.HasPerm(concurrentCache, s, "notes.view")
			if err != nil {
				results <- err
			} else if !ok {
				results <- errors.New("concurrent permission denied")
			}
		}()
	}
	wg.Wait()
	close(results)
	for err := range results {
		t.Fatal(err)
	}
	if got := queryCount.Load(); got != 1 {
		t.Fatalf("concurrent checks used %d round trips", got)
	}
	s.options.DB = baseDB
	if ok, err := u.HasPerm(ctx, s, "notes.delete"); err != nil || ok {
		t.Fatal(ok, err)
	}
	raw, err := s.Login(ctx, "editor", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DenyUser(ctx, u.ID, "notes.publish"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx, raw); err == nil {
		t.Fatal("grant change did not revoke session")
	}
	if ok, err := u.HasPerm(ctx, s, "notes.publish"); err != nil || ok {
		t.Fatal(ok, err)
	}
	cached := withPermissionCache(ctx)
	if ok, err := u.HasPerm(cached, s, "notes.view"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = s.Deny(ctx, group, "notes.view"); err != nil {
		t.Fatal(err)
	}
	if ok, err := u.HasPerm(cached, s, "notes.view"); err != nil || !ok {
		t.Fatal("request snapshot changed", ok, err)
	}
	if ok, err := u.HasPerm(ctx, s, "notes.view"); err != nil || ok {
		t.Fatal(ok, err)
	}
	if err := s.GrantUser(ctx, u.ID, "notes.add"); err != nil {
		t.Fatal(err)
	}
	stale, err := s.Login(ctx, "editor", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SyncPermissions(ctx, "notes", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(ctx, stale); err == nil {
		t.Fatal("catalog removal preserved grant session")
	}
	if ok, err := u.HasPerm(ctx, s, "notes.add"); err != nil || ok {
		t.Fatal(ok, err)
	}
	if err = f.DB.Raw("SELECT count(*) FROM accounts_permission_catalog WHERE source='notes'").Scan(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err := s.SetSuperuser(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := u.HasPerm(ctx, s, "unknown.action"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.SetActive(ctx, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if ok, err := u.HasPerm(ctx, s, "unknown.action"); err != nil || ok {
		t.Fatal("inactive superuser passed", ok, err)
	}
}

func TestAUTH04RegisteredModelCatalog(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{{Name: "notes", Models: []cicadel.Model{cicadel.ModelOf[auth04Note]("note", "auth04_notes")}, Permissions: []cicadel.Permission{{Model: "notes_note", Action: "publish"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncApplicationPermissions(t.Context(), app, nil); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := f.DB.Raw("SELECT count(*) FROM accounts_permission_catalog WHERE source='notes'").Scan(&count).Error; err != nil || count != 5 {
		t.Fatal(count, err)
	}
	withoutModel, err := cicadel.New(apptest.Settings(), []cicadel.App{{Name: "notes"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncApplicationPermissions(t.Context(), withoutModel, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.DB.Raw("SELECT count(*) FROM accounts_permission_catalog WHERE source='notes'").Scan(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err := s.SyncApplicationPermissions(t.Context(), app, nil); err != nil {
		t.Fatal(err)
	}
	withoutApp, err := cicadel.New(apptest.Settings(), []cicadel.App{{Name: "project"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncApplicationPermissions(t.Context(), withoutApp, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.DB.Raw("SELECT count(*) FROM accounts_permission_catalog WHERE source='notes'").Scan(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestAUTH04GrantAuditRollsBackWithEvent(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Create(t.Context(), "actor", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App(), {Name: "deny", DependsOn: []string{"accounts"}, Subscriptions: []events.Subscription{GrantsChanged.Handle(func(context.Context, GrantChange) error { return errors.New("audit rejected") })}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrantUser(app.Context(t.Context()), u.ID, "notes.view"); err == nil {
		t.Fatal("grant event failure accepted")
	}
	var count int64
	if err := f.DB.Raw("SELECT count(*) FROM accounts_grant_audit").Scan(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if ok, err := u.HasPerm(t.Context(), s, "notes.view"); err != nil || ok {
		t.Fatal(ok, err)
	}
}

type auth04Policy struct{ allow bool }

func (p auth04Policy) Allows(_ context.Context, _ User, _ string, _ *int) (bool, error) {
	return p.allow, nil
}
func TestAUTH04ObjectPolicyAndGuard(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Create(t.Context(), "reader", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.GrantUser(t.Context(), u.ID, "notes.view"); err != nil {
		t.Fatal(err)
	}
	object := 1
	if ok, err := AuthorizeObject(t.Context(), s, u, "notes.view", &object, nil); err != nil || ok {
		t.Fatal(ok, err)
	}
	if ok, err := AuthorizeObject(t.Context(), s, u, "notes.view", &object, auth04Policy{true}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := AuthorizeObject(t.Context(), s, u, "notes.delete", &object, auth04Policy{true}); err != nil || ok {
		t.Fatal(ok, err)
	}
	requestWithUser := httptest.NewRequest("GET", "/admin/notes/1", nil)
	requestWithUser = requestWithUser.WithContext(context.WithValue(requestWithUser.Context(), userKey{}, u))
	if !AdminObjectAuthorize[int](s, "notes", auth04Policy{true})(requestWithUser, admin.View, &object) {
		t.Fatal("admin adapter denied allowed object")
	}
	if AdminObjectAuthorize[int](s, "notes", auth04Policy{false})(requestWithUser, admin.View, &object) {
		t.Fatal("admin adapter bypassed object policy")
	}
	b := &Browser{service: s}
	guard := b.PermissionRequired("/accounts/login", "notes.view")
	request := httptest.NewRequest("GET", "/notes", nil)
	recorder := httptest.NewRecorder()
	guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(recorder, request)
	if recorder.Code != 303 {
		t.Fatal(recorder.Code)
	}
	request = request.WithContext(context.WithValue(request.Context(), userKey{}, u))
	recorder = httptest.NewRecorder()
	guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(recorder, request)
	if recorder.Code != 204 {
		t.Fatal(recorder.Code)
	}
	guard = b.PermissionRequired("/accounts/login", "notes.delete")
	recorder = httptest.NewRecorder()
	guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(recorder, request)
	if recorder.Code != 403 {
		t.Fatal(recorder.Code)
	}
	if err := s.SetSuperuser(t.Context(), u.ID, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := AuthorizeObject(t.Context(), s, u, "notes.delete", &object, auth04Policy{false}); err != nil || ok {
		t.Fatal("superuser bypassed object policy", ok, err)
	}
}
