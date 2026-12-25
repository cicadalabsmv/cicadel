package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// API token management uses account bearer sessions, never an API token itself.
func (s *Service) APITokenRoutes(prefix string) []urls.Route {
	base := strings.TrimSuffix(prefix, "/") + "/api-tokens"
	return []urls.Route{urls.Path("GET", base, "accounts:api-tokens", s.apiTokens), urls.Path("POST", base, "accounts:create-api-token", s.apiTokens), urls.Path("DELETE", base+"/{id}", "accounts:revoke-api-token", s.apiTokenDelete)}
}
func (s *Service) tokenManager(w http.ResponseWriter, r *http.Request) (User, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.HasPrefix(raw, "cat_") {
		http.Error(w, "Unauthorized", 401)
		return User{}, false
	}
	// Listing is read-only; creating or revoking a token is refused for an
	// impersonation session.
	resolve := s.ownSession
	if r.Method == http.MethodGet {
		resolve = s.Current
	}
	u, e := resolve(r.Context(), raw)
	if errors.Is(e, ErrForbidden) {
		http.Error(w, "Forbidden", 403)
		return User{}, false
	}
	if e != nil {
		http.Error(w, "Unauthorized", 401)
		return User{}, false
	}
	return u, true
}
func (s *Service) apiTokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := s.tokenManager(w, r)
	if !ok {
		return
	}
	if r.Method == "GET" {
		rows, e := s.ListAPITokens(r.Context(), u.ID)
		if e != nil {
			http.Error(w, "Unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
		return
	}
	var in struct {
		Name      string     `json:"name"`
		Scopes    []string   `json:"scopes"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid request", 400)
		return
	}
	info, secret, e := s.CreateAPIToken(r.Context(), u.ID, in.Name, in.Scopes, in.ExpiresAt)
	if e != nil {
		http.Error(w, "Invalid token", 422)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(struct {
		APITokenInfo
		Secret string `json:"secret"`
	}{info, secret})
}
func (s *Service) apiTokenDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := s.tokenManager(w, r)
	if !ok {
		return
	}
	if e := s.RevokeAPIToken(r.Context(), u.ID, r.PathValue("id")); e != nil {
		http.Error(w, "Not found", 404)
		return
	}
	w.WriteHeader(204)
}
func (s *Service) apiTokenCommand(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: accounts:api-token create USER_ID NAME SCOPE[,SCOPE...] [EXPIRY_RFC3339] | list USER_ID | revoke ACTOR_ID TOKEN_ID")
	}
	parse := func(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }
	switch args[0] {
	case "create":
		if len(args) < 4 || len(args) > 5 {
			return errors.New("create requires USER_ID NAME SCOPES [EXPIRY]")
		}
		id, e := parse(args[1])
		if e != nil {
			return e
		}
		var expiry *time.Time
		if len(args) == 5 {
			v, e := time.Parse(time.RFC3339, args[4])
			if e != nil {
				return e
			}
			expiry = &v
		}
		info, secret, e := s.CreateAPIToken(ctx, id, args[2], strings.Split(args[3], ","), expiry)
		if e != nil {
			return e
		}
		_, _ = fmt.Fprintf(os.Stdout, "%s %s\n", info.ID, secret)
		return nil
	case "list":
		if len(args) != 2 {
			return errors.New("list requires USER_ID")
		}
		id, e := parse(args[1])
		if e != nil {
			return e
		}
		rows, e := s.ListAPITokens(ctx, id)
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(rows)
	case "revoke":
		if len(args) != 3 {
			return errors.New("revoke requires ACTOR_ID TOKEN_ID")
		}
		id, e := parse(args[1])
		if e != nil {
			return e
		}
		return s.RevokeAPIToken(ctx, id, args[2])
	}
	return errors.New("unknown api-token action")
}

var _ cicadel.Command = (*Service)(nil).apiTokenCommand
