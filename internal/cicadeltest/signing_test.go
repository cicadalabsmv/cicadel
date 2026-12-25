package cicadeltest

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// signingApp issues an email-confirmation link and verifies it on a later
// request, the way an application uses signed tokens.
func signingApp() []cicadel.App {
	issue := func(w http.ResponseWriter, r *http.Request) {
		s, err := signing.For(r.Context(), "project.confirm-email")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		token, err := s.Sign([]byte(r.URL.Query().Get("email")))
		if err != nil {
			http.Error(w, "sign", 500)
			return
		}
		_, _ = io.WriteString(w, "/confirm?token="+token)
	}
	confirm := func(w http.ResponseWriter, r *http.Request) {
		s, err := signing.For(r.Context(), "project.confirm-email")
		if err != nil {
			http.Error(w, "no key", 500)
			return
		}
		email, err := s.Verify(r.URL.Query().Get("token"), 48*time.Hour)
		switch {
		case errors.Is(err, signing.ErrExpired):
			http.Error(w, "expired", 410)
		case err != nil:
			http.Error(w, "invalid", 400)
		default:
			_, _ = io.WriteString(w, "confirmed "+string(email))
		}
	}
	return []cicadel.App{{Name: "project", Routes: []urls.Route{urls.Path("GET", "/issue", "issue", issue), urls.Path("GET", "/confirm", "confirm", confirm)}}}
}

func link(t *testing.T, app *cicadel.Application, email string) string {
	t.Helper()
	body := apptest.NewClient(app).Get(t, "/issue?email="+url.QueryEscape(email)).Status(t, 200).Body
	return string(body)
}

func TestSigningThroughRequests(t *testing.T) {
	t.Parallel()
	app := apptest.New(t, apptest.Settings(), signingApp())
	client := apptest.NewClient(app)
	confirmation := link(t, app, "ada@example.com")
	client.Get(t, confirmation).Status(t, 200).Contains(t, "confirmed ada@example.com")
	client.Get(t, confirmation+"x").Status(t, 400)

	// Application.Signer uses the same keys, so commands and background work
	// can verify tokens issued by handlers, and vice versa.
	s, err := app.Signer("project.confirm-email")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(confirmation, "/confirm?token=")
	if email, err := s.Verify(token, time.Hour); err != nil || string(email) != "ada@example.com" {
		t.Fatal(email, err)
	}
	expired, _ := s.WithClock(func() time.Time { return time.Now().Add(-49 * time.Hour) }).Sign([]byte("old@example.com"))
	client.Get(t, "/confirm?token="+expired).Status(t, 410)
	other, _ := app.Signer("project.reset-password")
	forged, _ := other.Sign([]byte("ada@example.com"))
	client.Get(t, "/confirm?token="+forged).Status(t, 400)
}

func TestSigningKeyRotationAcrossDeployments(t *testing.T) {
	t.Parallel()
	oldKey, newKey := signing.GenerateKey(), signing.GenerateKey()
	before := apptest.Settings()
	before.SecretKey = oldKey
	issued := link(t, apptest.New(t, before, signingApp()), "grace@example.com")

	// Deploy a new key with the old one as a fallback: old links still work.
	rotated := apptest.Settings()
	rotated.SecretKey, rotated.SecretKeyFallbacks = newKey, []string{oldKey}
	rotatedApp := apptest.New(t, rotated, signingApp())
	apptest.NewClient(rotatedApp).Get(t, issued).Status(t, 200).Contains(t, "confirmed grace@example.com")
	fresh := link(t, rotatedApp, "new@example.com")

	// After the longest token lifetime, drop the fallback: old links stop
	// working and links issued with the new key keep working.
	retired := apptest.Settings()
	retired.SecretKey = newKey
	client := apptest.NewClient(apptest.New(t, retired, signingApp()))
	client.Get(t, issued).Status(t, 400)
	client.Get(t, fresh).Status(t, 200)
}

func TestSigningWithoutKey(t *testing.T) {
	t.Parallel()
	s := apptest.Settings()
	s.SecretKey = ""
	app := apptest.New(t, s, signingApp())
	if _, err := app.Signer("p"); !errors.Is(err, signing.ErrNoKey) {
		t.Fatal(err)
	}
	apptest.NewClient(app).Get(t, "/issue?email=a").Status(t, 500).Contains(t, "CICADEL_SECRET_KEY")
}

func TestSigningSettingsValidation(t *testing.T) {
	t.Parallel()
	key, fallback := signing.GenerateKey(), signing.GenerateKey()
	env := map[string]string{"CICADEL_DEBUG": "true", "CICADEL_SECRET_KEY": key, "CICADEL_SECRET_KEY_FALLBACKS": " " + fallback + " ,, "}
	s, err := settings.LoadWith(settings.Defaults(), func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil || s.SecretKey != key || len(s.SecretKeyFallbacks) != 1 || s.SecretKeyFallbacks[0] != fallback {
		t.Fatal(err)
	}
	for name, change := range map[string]map[string]string{
		"short key":        {"CICADEL_SECRET_KEY": "too-short"},
		"short fallback":   {"CICADEL_SECRET_KEY_FALLBACKS": "too-short"},
		"fallback, no key": {"CICADEL_SECRET_KEY": ""},
		"duplicate":        {"CICADEL_SECRET_KEY_FALLBACKS": key},
	} {
		values := map[string]string{}
		for k, v := range env {
			values[k] = v
		}
		for k, v := range change {
			values[k] = v
		}
		_, err := settings.LoadWith(settings.Defaults(), func(k string) (string, bool) { v, ok := values[k]; return v, ok })
		if err == nil {
			t.Errorf("%s accepted", name)
		} else if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "too-short") {
			t.Errorf("%s error reveals a key: %v", name, err)
		}
	}
	bad := apptest.Settings()
	bad.SecretKey = "short"
	if _, err := cicadel.New(bad, nil); err == nil {
		t.Fatal("application accepted a short secret key")
	}
	// The application owns a copy of the fallback keys.
	s = apptest.Settings()
	s.SecretKeyFallbacks = []string{fallback}
	app, err := cicadel.New(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.SecretKeyFallbacks[0] = key
	if app.Settings.SecretKeyFallbacks[0] != fallback {
		t.Fatal("application shares fallback storage with the caller")
	}
}
