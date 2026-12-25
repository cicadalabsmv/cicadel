package scaffold

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

// TestGeneratedSigning uses signed tokens from a freshly generated module:
// keys come from CICADEL_SECRET_KEY through the project's own settings, a
// handler issues and verifies a typed token, and a rotated key keeps the old
// token valid through the fallback.
func TestGeneratedSigning(t *testing.T) {
	parallelProject(t)
	dest := filepath.Join(t.TempDir(), "consumer")
	if err := Project(dest, "example.com/signconsumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, "project/signing_test.go"), signingConsumerTest)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	oldKey, newKey := signing.GenerateKey(), signing.GenerateKey()
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}, {"test", "-race", "-count=1", "-run", "TestSignedInvite", "./project"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_SECRET_KEY": newKey, "CICADEL_SECRET_KEY_FALLBACKS": oldKey, "OLD_SECRET_KEY": oldKey})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

const signingConsumerTest = `package project
import (
 "errors"
 "io"
 "net/http"
 "net/url"
 "os"
 "strings"
 "testing"
 "time"
 "github.com/cicadalabsmv/cicadel"
 "github.com/cicadalabsmv/cicadel/pkg/apptest"
 "github.com/cicadalabsmv/cicadel/pkg/signing"
 "github.com/cicadalabsmv/cicadel/pkg/urls"
 projectsettings "example.com/signconsumer/project/settings"
)

type invite struct {
 Email string ` + "`json:\"email\"`" + `
 Team int64 ` + "`json:\"team\"`" + `
}

func inviteApp() cicadel.App {
 return cicadel.App{Name: "invites", Routes: []urls.Route{
  urls.Path("GET", "/invite", "invite", func(w http.ResponseWriter, r *http.Request) {
   s, err := signing.For(r.Context(), "invites.accept")
   if err != nil { http.Error(w, "no key", 500); return }
   token, err := signing.SignJSON(s, invite{Email: r.URL.Query().Get("email"), Team: 7})
   if err != nil { http.Error(w, "sign", 500); return }
   io.WriteString(w, token)
  }),
  urls.Path("GET", "/accept", "accept", func(w http.ResponseWriter, r *http.Request) {
   s, err := signing.For(r.Context(), "invites.accept")
   if err != nil { http.Error(w, "no key", 500); return }
   inv, err := signing.VerifyJSON[invite](s, r.URL.Query().Get("token"), 7*24*time.Hour)
   if errors.Is(err, signing.ErrExpired) { http.Error(w, "expired", 410); return }
   if err != nil { http.Error(w, "invalid", 400); return }
   io.WriteString(w, "joined team "+inv.Email)
  }),
 }}
}

func TestSignedInvite(t *testing.T) {
 s, err := projectsettings.Load()
 if err != nil { t.Fatal(err) }
 if s.SecretKey == "" || len(s.SecretKeyFallbacks) != 1 { t.Fatal("secret keys were not loaded from the environment") }
 s.AllowedHosts = []string{"testserver"}
 app := apptest.New(t, s, []cicadel.App{inviteApp()})
 client := apptest.NewClient(app)
 token := string(client.Get(t, "/invite?email="+url.QueryEscape("lin@example.com")).Status(t, 200).Body)
 client.Get(t, "/accept?token="+token).Status(t, 200).Contains(t, "joined team lin@example.com")
 client.Get(t, "/accept?token="+strings.Replace(token, ".", ".1", 1)).Status(t, 400)

 // A token signed before the rotation verifies through the fallback key.
 previous := s
 previous.SecretKey, previous.SecretKeyFallbacks = os.Getenv("OLD_SECRET_KEY"), nil
 old, err := apptest.New(t, previous, []cicadel.App{inviteApp()}).Signer("invites.accept")
 if err != nil { t.Fatal(err) }
 oldToken, err := signing.SignJSON(old, invite{Email: "old@example.com", Team: 7})
 if err != nil { t.Fatal(err) }
 client.Get(t, "/accept?token="+oldToken).Status(t, 200).Contains(t, "old@example.com")

 expired, err := signing.SignJSON(old.WithClock(func() time.Time { return time.Now().Add(-8 * 24 * time.Hour) }), invite{Email: "late@example.com"})
 if err != nil { t.Fatal(err) }
 client.Get(t, "/accept?token="+expired).Status(t, 410)
}
`
