package accountstest_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestCreateAndLoginStaffHelpers(t *testing.T) {
	t.Parallel()
	fixture := apptest.NewDatabase(t)
	service, err := accounts.New(accounts.Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := browser.HTMLApp(accounts.Pages{})
	if err != nil {
		t.Fatal(err)
	}

	notes := cicadel.App{
		Name:       "notes",
		Middleware: []cicadel.Middleware{sessions.LoadAndSave, browser.Middleware},
		Routes: []urls.Route{
			urls.Path("GET", "/notes/", "notes:list", browser.PermissionRequired("/accounts/login", "notes_note.view")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, _ := accounts.UserFromContext(r.Context())
				_, _ = io.WriteString(w, "notes:"+u.Username)
			})).ServeHTTP),
			urls.Path("GET", "/staff/", "notes:staff", browser.UserPassesTest("/accounts/login", func(u accounts.User) bool { return u.Staff })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, _ := accounts.UserFromContext(r.Context())
				_, _ = io.WriteString(w, "staff:"+u.Username)
			})).ServeHTTP),
			urls.Path("GET", "/super/", "notes:super", browser.UserPassesTest("/accounts/login", func(u accounts.User) bool { return u.Superuser })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, _ := accounts.UserFromContext(r.Context())
				_, _ = io.WriteString(w, "super:"+u.Username)
			})).ServeHTTP),
		},
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{auth, notes})
	if err := (management.Manager{App: app, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := service.SyncPermissions(t.Context(), "notes", []string{"notes_note"}, nil); err != nil {
		t.Fatal(err)
	}

	// Regular user without permission gets 403 on /notes/ and /staff/.
	plainClient := apptest.NewClient(app)
	plainUser := accountstest.CreateAndLogin(t, plainClient, service, "plain@example.com", "strong-password-1")
	if plainUser.Staff || plainUser.Superuser {
		t.Fatalf("unexpected staff/superuser flags on plain user: %+v", plainUser)
	}
	plainClient.Get(t, "/notes/").Status(t, http.StatusForbidden)
	plainClient.Get(t, "/staff/").Status(t, http.StatusSeeOther)

	// User created with permission can read /notes/, still cannot access /staff/.
	readerClient := apptest.NewClient(app)
	accountstest.CreateAndLogin(t, readerClient, service, "reader@example.com", "strong-password-2", "notes_note.view")
	readerClient.Get(t, "/notes/").Status(t, http.StatusOK).Contains(t, "notes:reader@example.com")
	readerClient.Get(t, "/staff/").Status(t, http.StatusSeeOther)

	// Staff user can access /staff/ and optional granted perms, but not /super/.
	staffClient := apptest.NewClient(app)
	staffUser := accountstest.LoginStaff(t, staffClient, service, "staff@example.com", "strong-password-3", "notes_note.view")
	if !staffUser.Staff || staffUser.Superuser {
		t.Fatalf("unexpected flags on staff user: %+v", staffUser)
	}
	staffClient.Get(t, "/staff/").Status(t, http.StatusOK).Contains(t, "staff:staff@example.com")
	staffClient.Get(t, "/notes/").Status(t, http.StatusOK).Contains(t, "notes:staff@example.com")
	staffClient.Get(t, "/super/").Status(t, http.StatusSeeOther)

	// Superuser has both Staff and Superuser and passes all checks.
	superClient := apptest.NewClient(app)
	superUser := accountstest.LoginSuperuser(t, superClient, service, "super@example.com", "strong-password-4")
	if !superUser.Staff || !superUser.Superuser {
		t.Fatalf("unexpected flags on superuser: %+v", superUser)
	}
	superClient.Get(t, "/staff/").Status(t, http.StatusOK).Contains(t, "staff:super@example.com")
	superClient.Get(t, "/super/").Status(t, http.StatusOK).Contains(t, "super:super@example.com")
	superClient.Get(t, "/notes/").Status(t, http.StatusOK).Contains(t, "notes:super@example.com")
}

func TestNewServiceFastTestProfile(t *testing.T) {
	if security.UseFastTestPasswordHashing() {
		t.Fatal("fast test password hashing must be disabled before NewService")
	}
	t.Run("creates fast argon2id users and logs in", func(t *testing.T) {
		fixture := apptest.NewDatabase(t)
		svc := accountstest.NewService(t, fixture.DB)
		if !security.UseFastTestPasswordHashing() {
			t.Fatal("NewService must activate fast test password hashing")
		}
		sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
		browser, err := svc.Browser(sessions)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := browser.HTMLApp(accounts.Pages{})
		if err != nil {
			t.Fatal(err)
		}
		app := apptest.New(t, apptest.Settings(), []cicadel.App{auth})
		if err := (management.Manager{App: app, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
			t.Fatal(err)
		}

		user, err := svc.CreateUser(t.Context(), accounts.UserInput{
			Username: "FastUser@Example.COM",
			Email:    "FastUser@Example.COM",
			Password: "strong-password-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if user.Username != "fastuser@example.com" {
			t.Fatalf("expected case-insensitive username normalization, got %q", user.Username)
		}
		if !strings.HasPrefix(user.PasswordHash, "$argon2id$v=19$m=64,t=1,p=1$") {
			t.Fatalf("NewService hash = %q, want fast argon2id m=64,t=1,p=1", user.PasswordHash)
		}

		client := apptest.NewClient(app)
		accountstest.CookieLogin(t, client, "FASTUSER@example.com", "strong-password-1")
		client.Get(t, "/accounts").Status(t, http.StatusOK)
	})
	if security.UseFastTestPasswordHashing() {
		t.Fatal("fast test password hashing must be restored after NewService cleanup")
	}
}
