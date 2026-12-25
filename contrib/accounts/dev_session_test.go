package accounts

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestDevSessionGuards(t *testing.T) {
	t.Setenv("CICADEL_BROWSER_SESSION_STORE", "")
	for _, v := range []struct {
		debug, redirect bool
		address, env    string
	}{
		{false, false, "127.0.0.1:8000", "1"}, {true, false, "127.0.0.1:8000", ""}, {true, false, "127.0.0.1:8000", "true"},
		{true, true, "127.0.0.1:8000", "1"}, {true, false, "0.0.0.0:8000", "1"}, {true, false, "example.org:80", "1"}, {true, false, "", "1"},
	} {
		t.Setenv("CICADEL_DEV_AUTH", v.env)
		var out bytes.Buffer
		command := new(Browser).DevSessionCommand(settings.Settings{Debug: v.debug, SecureRedirect: v.redirect, Address: v.address}, &out)
		if err := command(t.Context(), []string{"--user", "user@example.com"}); err == nil || out.Len() != 0 {
			t.Fatal(v)
		}
	}
}
func TestDevSessionCookie(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	user, err := svc.CreateUser(t.Context(), UserInput{Username: "demo", Email: "demo@example.com", Password: "strong-password"})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), false)
	b, err := svc.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CICADEL_DEV_AUTH", "1")
	t.Setenv("CICADEL_BROWSER_SESSION_STORE", "")
	var out bytes.Buffer
	command := b.DevSessionCommand(settings.Settings{Debug: true, Address: "[::1]:8000"}, &out)
	if err = command(t.Context(), []string{"--user", user.Email, "--ttl", "1m"}); err != nil {
		t.Fatal(err)
	}
	var c http.Cookie
	if err = json.Unmarshal(out.Bytes(), &c); err != nil || !c.HttpOnly || time.Until(c.Expires) > time.Minute {
		t.Fatal("invalid dev cookie", err)
	}
	ctx, err := sessions.Load(t.Context(), c.Value)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Current(ctx, sessions.GetString(ctx, browserTokenKey))
	if err != nil || got.ID != user.ID {
		t.Fatal(err)
	}
}
