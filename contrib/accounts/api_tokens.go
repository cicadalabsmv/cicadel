package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
)

// APITokenInfo never contains the secret or its hash.
type APITokenInfo struct {
	ID         string     `json:"id"`
	UserID     int64      `json:"user_id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes" gorm:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

func newAPISecret() (string, error) {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return hex.EncodeToString(b[:]), nil
}
func newAPIID() (string, error) {
	var b [12]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return hex.EncodeToString(b[:]), nil
}

// CreateAPIToken returns its secret exactly once. The database stores SHA-256
// because this credential is 256 bits of random data, unlike a human password.
//
// scopes must be non-empty; nil or empty slices return an "invalid API token
// specification" error. For default api.Route handlers where Route.Scopes is
// empty and Route.Permission is set, the required scope defaults to
// []string{Route.Permission} (typically "<app>_<model>.view", ".add",
// ".change", or ".delete"). Wildcards such as "*" or "<prefix>.*" are also
// matched. In tests, accountstest.TokenFor grants permissions and mints a
// matching scoped token in one call.
func (s *Service) CreateAPIToken(ctx context.Context, userID int64, name string, scopes []string, expires *time.Time) (APITokenInfo, string, error) {
	var out APITokenInfo
	if userID < 1 || strings.TrimSpace(name) == "" || len(name) > 120 || len(scopes) == 0 {
		return out, "", errors.New("invalid API token specification")
	}
	for _, v := range scopes {
		if v == "" || len(v) > 120 || strings.ContainsAny(v, " \t\n") {
			return out, "", errors.New("invalid API token scope")
		}
	}
	if expires != nil && !expires.After(time.Now()) {
		return out, "", errors.New("API token expiry must be future")
	}
	scopesJSON, _ := json.Marshal(scopes)
	id, e := newAPIID()
	if e != nil {
		return out, "", e
	}
	secret, e := newAPISecret()
	if e != nil {
		return out, "", e
	}
	digest := sha256.Sum256([]byte(secret))
	out = APITokenInfo{ID: id, UserID: userID, Name: name, Scopes: append([]string(nil), scopes...), CreatedAt: time.Now().UTC(), ExpiresAt: expires}
	e = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		result := tx.Exec(`INSERT INTO accounts_api_tokens(id,user_id,name,scopes,secret_hash,created_at,expires_at) SELECT ?,id,?,?,?,?,? FROM accounts_users WHERE id=? AND active`, id, name, string(scopesJSON), digest[:], out.CreatedAt, expires, userID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCredentials
		}
		return APITokenCreated.Emit(ctx, APITokenEvent{ID: id, UserID: userID, Tx: tx})
	})
	if e != nil {
		return APITokenInfo{}, "", e
	}
	return out, "cat_" + id + "_" + secret, nil
}
func (s *Service) ListAPITokens(ctx context.Context, userID int64) ([]APITokenInfo, error) {
	var rows []struct {
		APITokenInfo
		ScopesJSON string `gorm:"column:scopes_json"`
	}
	e := s.options.DB.WithContext(ctx).Raw(`SELECT id,user_id,name,CAST(scopes AS TEXT) AS scopes_json,created_at,expires_at,last_used_at,revoked_at FROM accounts_api_tokens WHERE user_id=? ORDER BY created_at DESC`, userID).Scan(&rows).Error
	out := make([]APITokenInfo, 0, len(rows))
	for _, row := range rows {
		v := row.APITokenInfo
		if err := json.Unmarshal([]byte(row.ScopesJSON), &v.Scopes); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, e
}

// RevokeAPIToken revokes token id for actorID. The actor must own the token or
// be an active superuser; the staff flag alone grants no access to other
// users' tokens.
func (s *Service) RevokeAPIToken(ctx context.Context, actorID int64, id string) error {
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var actor User
		if e := tx.First(&actor, actorID).Error; e != nil {
			return e
		}
		if !actor.Active {
			return ErrForbidden
		}
		result := tx.Exec(`UPDATE accounts_api_tokens SET revoked_at=CURRENT_TIMESTAMP WHERE id=? AND revoked_at IS NULL AND (user_id=? OR ?)`, id, actorID, actor.Superuser)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return APITokenRevoked.Emit(ctx, APITokenEvent{ID: id, UserID: actorID, Tx: tx})
	})
}
func (s *Service) VerifyAPIToken(ctx context.Context, raw string) (User, APITokenInfo, error) {
	var u User
	var info APITokenInfo
	parts := strings.Split(raw, "_")
	if len(parts) != 3 || parts[0] != "cat" || len(parts[1]) != 24 || len(parts[2]) != 64 {
		return u, info, ErrCredentials
	}
	if _, e := hex.DecodeString(parts[1]); e != nil {
		return u, info, ErrCredentials
	}
	if _, e := hex.DecodeString(parts[2]); e != nil {
		return u, info, ErrCredentials
	}
	var row struct {
		APITokenInfo
		ScopesJSON string `gorm:"column:scopes_json"`
		SecretHash []byte
		Active     bool
		Username   string
		Email      string
		Staff      bool
		Superuser  bool
		NeedsTouch bool `gorm:"column:needs_touch"`
	}
	e := s.options.DB.WithContext(ctx).Raw(sessionSQL(s.options.DB, `SELECT t.id,t.user_id,t.name,CAST(t.scopes AS TEXT) AS scopes_json,t.created_at,t.expires_at,t.last_used_at,t.revoked_at,t.secret_hash,u.active,u.username,u.email,u.staff,u.superuser,(t.last_used_at IS NULL OR t.last_used_at<now()-interval '1 hour') AS needs_touch FROM accounts_api_tokens t JOIN accounts_users u ON u.id=t.user_id WHERE t.id=?`), parts[1]).Scan(&row).Error
	if e != nil {
		return u, info, e
	}
	if row.ID == "" {
		return u, info, ErrCredentials
	}
	hash := sha256.Sum256([]byte(parts[2]))
	valid := subtle.ConstantTimeCompare(hash[:], row.SecretHash) == 1
	if !valid {
		return u, info, ErrCredentials
	}
	if row.RevokedAt != nil {
		_ = APITokenUsedAfterRevocation.Emit(ctx, APITokenEvent{ID: row.ID, UserID: row.UserID})
		return u, info, ErrCredentials
	}
	if !row.Active || row.ExpiresAt != nil && !row.ExpiresAt.After(time.Now()) {
		return u, info, ErrCredentials
	}
	if e = json.Unmarshal([]byte(row.ScopesJSON), &row.Scopes); e != nil {
		return u, info, e
	}
	u = User{ID: row.UserID, Username: row.Username, Email: row.Email, Active: row.Active, Staff: row.Staff, Superuser: row.Superuser}
	info = row.APITokenInfo
	if row.NeedsTouch {
		// Rate-limited write: one last-used update per token per hour at most.
		_ = s.options.DB.WithContext(ctx).Exec(sessionSQL(s.options.DB, `UPDATE accounts_api_tokens SET last_used_at=now() WHERE id=? AND (last_used_at IS NULL OR last_used_at<now()-interval '1 hour')`), info.ID).Error
	}
	return u, info, nil
}

// cachedPermissionContext returns a request-scoped permission checker and a
// context enricher that share a single permissionCache and attach the resolved
// accounts.User to the request context for UserFromContext and CurrentUser.
func cachedPermissionContext(s *Service, u User) (func(context.Context, string) (bool, error), func(context.Context) context.Context) {
	cache := &permissionCache{users: map[int64]permissionSnapshot{}}
	perm := func(ctx context.Context, p string) (bool, error) {
		if ctx.Value(permissionCacheKey{}) == nil {
			ctx = context.WithValue(ctx, permissionCacheKey{}, cache)
		}
		return u.HasPerm(ctx, s, p)
	}
	enrich := func(ctx context.Context) context.Context {
		ctx = context.WithValue(ctx, userKey{}, u)
		if ctx.Value(permissionCacheKey{}) == nil {
			ctx = context.WithValue(ctx, permissionCacheKey{}, cache)
		}
		return ctx
	}
	return perm, enrich
}

// APIBearer accepts account sessions and long-lived API tokens under Bearer.
// Once authentication and route-level authorization succeed, it populates
// accounts.UserFromContext and accounts.CurrentUser on the request context so
// bridged views.Resource hooks work identically on browser and API routes.
func (s *Service) APIBearer() api.Authenticator {
	return api.Authenticator{Scheme: "Bearer", Challenge: `Bearer realm="api"`, Authenticate: func(r *http.Request) (*api.Identity, error) {
		header := r.Header.Get("Authorization")
		if header == "" {
			return nil, nil
		}
		raw, ok := strings.CutPrefix(header, "Bearer ")
		if !ok || raw == "" {
			return nil, ErrCredentials
		}
		var u User
		var info APITokenInfo
		var e error
		if strings.HasPrefix(raw, "cat_") {
			u, info, e = s.VerifyAPIToken(r.Context(), raw)
		} else {
			u, e = s.Current(r.Context(), raw)
		}
		if e != nil {
			return nil, e
		}
		var scopes []string
		tokenID := ""
		if info.ID != "" {
			scopes = info.Scopes
			tokenID = info.ID
		}
		perm, enrich := cachedPermissionContext(s, u)
		return &api.Identity{User: u.ID, Token: tokenID, Scopes: scopes, Permission: perm, Context: enrich}, nil
	}}
}

// APICookie accepts only loaded browser sessions. Install Sessions.LoadAndSave
// outside the API router; CSRF runs only when this authenticator succeeds.
// Once authentication and route-level authorization succeed, it populates
// accounts.UserFromContext and accounts.CurrentUser on the request context.
func (b *Browser) APICookie() api.Authenticator {
	return api.Authenticator{Scheme: "Cookie", Authenticate: func(r *http.Request) (*api.Identity, error) {
		if r.Header.Get("Authorization") != "" {
			return nil, nil
		}
		raw := b.sessions.GetString(r.Context(), browserTokenKey)
		if raw == "" {
			return nil, nil
		}
		u, e := b.service.Current(r.Context(), raw)
		if e != nil {
			return nil, e
		}
		perm, enrich := cachedPermissionContext(b.service, u)
		return &api.Identity{User: u.ID, Permission: perm, Context: enrich}, nil
	}, Protect: b.sessions.CSRF}
}

var _ = fmt.Sprint

// APIObjectPolicy adapts an AUTH-04 object policy to api.Resource. The caller
// still supplies a query-level ObjectScope for lists.
func APIObjectPolicy[M any](s *Service, policy ObjectPolicy[M]) func(*http.Request, *M, string) (bool, error) {
	return func(r *http.Request, object *M, permission string) (bool, error) {
		identity, ok := api.FromContext(r.Context())
		if !ok {
			return false, nil
		}
		if s == nil || identity.User == 0 || permission == "" {
			return false, nil
		}
		user, hasUser := UserFromContext(r.Context())
		if !hasUser || user.ID != identity.User {
			user = User{ID: identity.User, Active: true}
		}
		if identity.Permission != nil {
			allowed, err := identity.Permission(r.Context(), permission)
			if err != nil || !allowed {
				return false, err
			}
			if object == nil {
				return true, nil
			}
			if policy == nil {
				return false, nil
			}
			return policy.Allows(r.Context(), user, permission, object)
		}
		return AuthorizeObject(r.Context(), s, user, permission, object, policy)
	}
}
