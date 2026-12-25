package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestAUTH04GeneratedPermissionSync(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "application")
	if err := Project(destination, "example.com/auth04"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(destination, "project", "accounts.go")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := "func CustomPermissions() map[string][]accounts.PermissionSpec { return nil }"
	newValue := `func CustomPermissions() map[string][]accounts.PermissionSpec { return map[string][]accounts.PermissionSpec{"project": {{Model:"project_note",Action:"publish"}}} }`
	if !strings.Contains(string(data), old) {
		t.Fatal("starter has no custom permission declaration")
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, newValue, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	commands := [][]string{
		{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")},
		{"mod", "tidy"}, {"run", "manage.go", "migrate"}, {"run", "manage.go", "syncpermissions"},
	}
	for _, args := range commands {
		command := exec.CommandContext(t.Context(), "go", args...)
		command.Dir = destination
		command.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": fixture.URL, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "127.0.0.1"})
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	run := func(args ...string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), "go", args...)
		command.Dir = destination
		command.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": fixture.URL, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "127.0.0.1", "CICADEL_USER_PASSWORD": "strong-password-123"})
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	run("run", "manage.go", "createuser", "auth04@example.test")
	run("run", "manage.go", "group-create", "editors")
	var userID, groupID int64
	if err := fixture.DB.Raw("SELECT id FROM accounts_users WHERE username='auth04@example.test'").Scan(&userID).Error; err != nil || userID == 0 {
		t.Fatal(userID, err)
	}
	if err := fixture.DB.Raw("SELECT id FROM accounts_groups WHERE name='editors'").Scan(&groupID).Error; err != nil || groupID == 0 {
		t.Fatal(groupID, err)
	}
	run("run", "manage.go", "group-add-member", strconv.FormatInt(groupID, 10), strconv.FormatInt(userID, 10))
	run("run", "manage.go", "group-grant", strconv.FormatInt(groupID, 10), "project_note.publish")
	run("run", "manage.go", "user-grant", strconv.FormatInt(userID, 10), "project_note.view")
	var count int64
	if err := fixture.DB.Raw("SELECT count(*) FROM accounts_permission_catalog WHERE permission=?", "project_note.publish").Scan(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if err := fixture.DB.Raw("SELECT count(*) FROM accounts_user_permissions WHERE user_id=? AND permission='project_note.view'", userID).Scan(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
