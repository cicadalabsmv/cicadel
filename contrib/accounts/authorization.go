package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

// PermissionSpec is the app-owned custom permission declaration.
type PermissionSpec = cicadel.Permission

// SyncApplicationPermissions records default and custom permissions for every
// installed app. App model names are namespaced as app_model.
func (s *Service) SyncApplicationPermissions(ctx context.Context, app *cicadel.Application, custom map[string][]PermissionSpec) error {
	if app == nil {
		return errors.New("accounts: application required to sync permissions")
	}
	models := map[string][]string{}
	declared := map[string][]PermissionSpec{}
	for source, items := range custom {
		declared[source] = append([]PermissionSpec(nil), items...)
	}
	for _, installed := range app.InstalledApps() {
		models[installed.Name] = nil
		declared[installed.Name] = append(declared[installed.Name], installed.Permissions...)
	}
	for _, model := range app.Models() {
		models[model.App] = append(models[model.App], model.App+"_"+model.Name)
	}
	for source, names := range models {
		if err := s.SyncPermissions(ctx, source, names, declared[source]); err != nil {
			return err
		}
	}
	var recorded []string
	if err := s.options.DB.WithContext(ctx).Raw("SELECT DISTINCT source FROM accounts_permission_catalog").Scan(&recorded).Error; err != nil {
		return err
	}
	for _, source := range recorded {
		if _, installed := models[source]; !installed {
			if err := s.SyncPermissions(ctx, source, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// SyncPermissions records the current models and custom actions of one app.
// Standard actions are always installed. Removing a model removes its catalog
// entries and grants for that app. Run after recorded migrations.
func (s *Service) SyncPermissions(ctx context.Context, source string, models []string, custom []PermissionSpec) error {
	if source == "" || strings.ContainsAny(source, " \t\n") {
		return errors.New("accounts: invalid permission source")
	}
	wanted := map[string]PermissionSpec{}
	for _, model := range models {
		for _, action := range []string{"add", "change", "delete", "view"} {
			p := PermissionSpec{Model: model, Action: action}
			wanted[p.Name()] = p
		}
	}
	for _, p := range custom {
		wanted[p.Name()] = p
	}
	for _, p := range wanted {
		if validatePermission(p.Name()) != nil || p.Model == "" || p.Action == "" || strings.Contains(p.Action, ".") || strings.Contains(p.Model, ".") {
			return errors.New("accounts: invalid permission specification")
		}
	}
	names := slices.Sorted(maps.Keys(wanted))
	return s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var previous []string
		if err := tx.Raw(lockedSelect(tx, "SELECT permission FROM accounts_permission_catalog WHERE source=? ORDER BY permission"), source).Scan(&previous).Error; err != nil {
			return err
		}
		if tx.Dialector.Name() == "sqlite" {
			for _, name := range names {
				p := wanted[name]
				result := tx.Exec(`INSERT INTO accounts_permission_catalog(permission,source,model,action) VALUES(?,?,?,?)
 ON CONFLICT(permission) DO UPDATE SET model=excluded.model,action=excluded.action WHERE accounts_permission_catalog.source=excluded.source`, name, source, p.Model, p.Action)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return errors.New("accounts: permission belongs to another app")
				}
			}
		} else if len(names) > 0 {
			// Validation above guarantees exactly one dot per model.action.
			result := tx.Exec(`INSERT INTO accounts_permission_catalog(permission,source,model,action)
 SELECT name, ?, split_part(name,'.',1), split_part(name,'.',2) FROM unnest(?::text[]) AS p(name)
 ON CONFLICT(permission) DO UPDATE SET model=EXCLUDED.model,action=EXCLUDED.action
 WHERE accounts_permission_catalog.source=EXCLUDED.source`, source, pq.Array(names))
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != int64(len(names)) {
				return errors.New("accounts: permission belongs to another app")
			}
		}
		for _, name := range previous {
			if _, keep := wanted[name]; keep {
				continue
			}
			var ids []int64
			if err := tx.Raw(lockedSelect(tx, `SELECT id FROM accounts_users WHERE id IN (
 SELECT user_id FROM accounts_user_permissions WHERE permission=?
 UNION SELECT m.user_id FROM accounts_memberships m JOIN accounts_permissions p ON p.group_id=m.group_id WHERE p.permission=?) ORDER BY id`), name, name).Scan(&ids).Error; err != nil {
				return err
			}
			if err := deleteSessions(tx, `user_id IN (
 SELECT user_id FROM accounts_user_permissions WHERE permission=?
 UNION SELECT m.user_id FROM accounts_memberships m JOIN accounts_permissions p ON p.group_id=m.group_id WHERE p.permission=?)`, name, name); err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM accounts_permissions WHERE permission=?", name).Error; err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM accounts_user_permissions WHERE permission=?", name).Error; err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM accounts_permission_catalog WHERE source=? AND permission=?", source, name).Error; err != nil {
				return err
			}
			if err := recordGrantChange(ctx, GrantChange{Kind: "catalog_delete", Permission: name, Tx: tx}); err != nil {
				return err
			}
		}
		return nil
	})
}

type permissionSnapshot struct {
	Active, Superuser bool
	grantsLoaded      bool
	Permissions       map[string]bool
	// Sources are the apps that own the granted permissions, from the
	// permission catalog.
	Sources map[string]bool
}
type permissionCache struct {
	mu    sync.Mutex
	users map[int64]permissionSnapshot
}
type permissionCacheKey struct{}

func withPermissionCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, permissionCacheKey{}, &permissionCache{users: map[int64]permissionSnapshot{}})
}

// EffectivePermissions loads direct and group grants in one PostgreSQL query.
// Middleware caches the result for the lifetime of one request.
func (s *Service) EffectivePermissions(ctx context.Context, id int64) (map[string]bool, error) {
	state, err := s.permissionState(ctx, id, true)
	if err != nil {
		return nil, err
	}
	if !state.Active {
		return map[string]bool{}, nil
	}
	return maps.Clone(state.Permissions), nil
}

func (s *Service) permissionState(ctx context.Context, id int64, includeSuperuserGrants bool) (permissionSnapshot, error) {
	cache, _ := ctx.Value(permissionCacheKey{}).(*permissionCache)
	if cache != nil {
		cache.mu.Lock()
		if state, ok := cache.users[id]; ok && (!includeSuperuserGrants || state.grantsLoaded) {
			cache.mu.Unlock()
			return state, nil
		}
		defer cache.mu.Unlock()
	}
	var row struct {
		Active, Superuser bool
		Permissions       string
		Sources           string
	}
	// Short-circuit grant and catalog subqueries inside PostgreSQL when the user
	// is inactive or an active superuser (unless EffectivePermissions explicitly
	// requested superuser grant rows).
	query := `SELECT u.active, u.superuser,
CASE WHEN u.active AND (? OR NOT u.superuser) THEN COALESCE((
 SELECT json_agg(DISTINCT permission)::text FROM (
  SELECT permission FROM accounts_user_permissions WHERE user_id = u.id
  UNION ALL
  SELECT p.permission FROM accounts_permissions p JOIN accounts_memberships m ON m.group_id = p.group_id WHERE m.user_id = u.id
 ) g
), '[]') ELSE '[]' END AS permissions,
CASE WHEN u.active AND (? OR NOT u.superuser) THEN COALESCE((
 SELECT json_agg(DISTINCT c.source)::text FROM accounts_permission_catalog c WHERE c.permission IN (
  SELECT permission FROM accounts_user_permissions WHERE user_id = u.id
  UNION ALL
  SELECT p.permission FROM accounts_permissions p JOIN accounts_memberships m ON m.group_id = p.group_id WHERE m.user_id = u.id
 )
), '[]') ELSE '[]' END AS sources
FROM accounts_users u WHERE u.id = ?`
	if s.options.DB.Dialector.Name() == "sqlite" {
		query = strings.NewReplacer("json_agg(", "json_group_array(", "::text", "").Replace(query)
	}
	err := s.options.DB.WithContext(ctx).Raw(query, includeSuperuserGrants, includeSuperuserGrants, id).Scan(&row).Error
	if err != nil {
		return permissionSnapshot{}, err
	}
	state := permissionSnapshot{
		Active:       row.Active,
		Superuser:    row.Superuser,
		grantsLoaded: !row.Active || !row.Superuser || includeSuperuserGrants,
		Permissions:  map[string]bool{},
		Sources:      map[string]bool{},
	}
	for _, list := range []struct {
		raw  string
		into map[string]bool
	}{{row.Permissions, state.Permissions}, {row.Sources, state.Sources}} {
		if list.raw == "" || list.raw == "[]" {
			continue
		}
		var names []string
		if err := json.Unmarshal([]byte(list.raw), &names); err != nil {
			return permissionSnapshot{}, err
		}
		for _, name := range names {
			list.into[name] = true
		}
	}
	if cache != nil {
		cache.users[id] = state
	}
	return state, nil
}

// HasPerm and HasPerms check exact permission names; inactive users fail and
// active superusers pass. The service is explicit so detached User values work.
func (u User) HasPerm(ctx context.Context, s *Service, permission string) (bool, error) {
	if s == nil || u.ID == 0 || permission == "" {
		return false, nil
	}
	state, err := s.permissionState(ctx, u.ID, false)
	return err == nil && state.Active && (state.Superuser || state.Permissions[permission]), err
}
func (u User) HasPerms(ctx context.Context, s *Service, permissions ...string) (bool, error) {
	if s == nil || u.ID == 0 {
		return false, nil
	}
	for _, permission := range permissions {
		if permission == "" {
			return false, nil
		}
	}
	state, err := s.permissionState(ctx, u.ID, false)
	if err != nil || !state.Active {
		return false, err
	}
	if state.Superuser {
		return true, nil
	}
	for _, permission := range permissions {
		if !state.Permissions[permission] {
			return false, nil
		}
	}
	return true, nil
}

// HasModulePerms reports whether the user holds any permission that the
// permission catalog records for app module, or any permission named
// "<module>.<action>". Run SyncPermissions so the catalog knows each app's
// permissions.
func (u User) HasModulePerms(ctx context.Context, s *Service, module string) (bool, error) {
	if s == nil || u.ID == 0 || module == "" {
		return false, nil
	}
	state, err := s.permissionState(ctx, u.ID, false)
	if err != nil || !state.Active {
		return false, err
	}
	if state.Superuser {
		return true, nil
	}
	// The permission catalog records which app owns each permission. A
	// "<app>_<model>" prefix is ambiguous because app names may contain
	// underscores (blog and blog_extra), so only the owning app or an exact
	// "<module>." prefix counts.
	if state.Sources[module] {
		return true, nil
	}
	for permission := range state.Permissions {
		if strings.HasPrefix(permission, module+".") {
			return true, nil
		}
	}
	return false, nil
}

// ObjectPolicy is the host's typed, explicit decision for an object. A nil
// policy denies object access. Model permission never bypasses this policy.
type ObjectPolicy[T any] interface {
	Allows(context.Context, User, string, *T) (bool, error)
}

func AuthorizeObject[T any](ctx context.Context, s *Service, u User, permission string, object *T, policy ObjectPolicy[T]) (bool, error) {
	ok, err := u.HasPerm(ctx, s, permission)
	if err != nil || !ok {
		return false, err
	}
	if object == nil {
		return true, nil
	}
	if policy == nil {
		return false, nil
	}
	return policy.Allows(ctx, u, permission, object)
}

// AdminObjectAuthorize adapts the host's typed policy to admin.Config.Authorize
// for both Site.Register and standalone CRUD routes. Site staff permission checks
// still run first. Scope must restrict list queries to visible objects.
func AdminObjectAuthorize[T any](s *Service, model string, policy ObjectPolicy[T]) func(*http.Request, admin.Action, *T) bool {
	return func(r *http.Request, action admin.Action, object *T) bool {
		permission := admin.Permission(model, action)
		user := CurrentUser(r.Context())
		allowed, err := user.HasPerm(r.Context(), s, permission)
		if err != nil {
			return false
		}
		if !allowed {
			canonical := string(action)
			switch action {
			case admin.List:
				canonical = "view"
			case admin.Create:
				canonical = "add"
			case admin.Update:
				canonical = "change"
			}
			permission = model + "." + canonical
		}
		allowed, err = AuthorizeObject(r.Context(), s, user, permission, object, policy)
		return err == nil && allowed
	}
}

// PermissionRequired redirects anonymous browser visitors to login and returns
// 403 for authenticated users lacking any listed permission.
func (b *Browser) PermissionRequired(loginURL string, permissions ...string) func(http.Handler) http.Handler {
	login := b.LoginRequired(loginURL)
	return func(next http.Handler) http.Handler {
		return login(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, err := CurrentUser(r.Context()).HasPerms(r.Context(), b.service, permissions...)
			if err != nil {
				http.Error(w, "Authorization unavailable", http.StatusServiceUnavailable)
				return
			}
			if !ok {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}
