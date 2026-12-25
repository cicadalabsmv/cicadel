package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGeneratedCommitHooks uses post-commit hooks from a freshly generated
// module against real PostgreSQL: a model form's AfterSave schedules a
// welcome email with database.OnCommit, which is sent after commit and never
// for a rolled-back save or savepoint.
func TestGeneratedCommitHooks(t *testing.T) {
	parallelProject(t)
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	dest := filepath.Join(t.TempDir(), "consumer")
	if err := Project(dest, "example.com/hookconsumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, "project/commit_hooks_test.go"), commitHooksConsumerTest)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}, {"test", "-race", "-count=1", "-run", "TestWelcomeEmail", "./project"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "CICADEL_TEST_DATABASE_URL": dsn, "CICADEL_TEST_REQUIRE_INTEGRATION": "1", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

const commitHooksConsumerTest = `package project
import (
 "context"
 "errors"
 "net/url"
 "testing"
 "github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
 "github.com/cicadalabsmv/cicadel/pkg/database"
 model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
 "github.com/cicadalabsmv/cicadel/pkg/mail"
 "gorm.io/gorm"
)
type Member struct { ID int64; Email string }
func TestWelcomeEmail(t *testing.T) {
 db := postgres.New(t).DB
 if err := db.Exec("CREATE TABLE members (id BIGSERIAL PRIMARY KEY, email TEXT NOT NULL UNIQUE)").Error; err != nil { t.Fatal(err) }
 outbox := &mail.Capture{}
 sender := mail.Sender{Transport: outbox}
 form, err := model.New[Member](db, model.Config[Member]{
  Fields: []model.Field{{Name: "Email", Required: true}},
  AfterSave: func(ctx context.Context, tx *gorm.DB, m *Member) error {
   to := m.Email
   return database.OnCommit(tx, func(ctx context.Context) error {
    return sender.Send(ctx, mail.Message{From: "team@example.com", To: []string{to}, Subject: "Welcome", Text: "Hello"})
   })
  },
 })
 if err != nil { t.Fatal(err) }
 ctx := context.Background()
 if _, err := form.Bind(url.Values{"email": {"ada@example.com"}}).Create(ctx, Member{}); err != nil { t.Fatal(err) }
 // A duplicate violates the unique constraint: the save rolls back, no email.
 if _, err := form.Bind(url.Values{"email": {"ada@example.com"}}).Create(ctx, Member{}); err == nil { t.Fatal("duplicate saved") }
 // Inside an outer transaction the email waits for the outer commit.
 stop := errors.New("cancel signup batch")
 err = database.Atomic(ctx, db, func(tx *gorm.DB) error {
  batch, err := form.InTransaction(tx)
  if err != nil { return err }
  if _, err := batch.Bind(url.Values{"email": {"grace@example.com"}}).Create(ctx, Member{}); err != nil { return err }
  if n := len(outbox.Messages()); n != 1 { t.Errorf("email sent before commit: %d", n) }
  return stop
 })
 if !errors.Is(err, stop) { t.Fatal(err) }
 got := outbox.Messages()
 if len(got) != 1 || got[0].To[0] != "ada@example.com" {
  t.Fatalf("emails after commit and rollbacks: %+v", got)
 }
 var count int64
 db.Model(&Member{}).Count(&count)
 if count != 1 { t.Fatalf("members: %d", count) }
 if err := database.OnCommit(db, func(context.Context) error { return nil }); !errors.Is(err, database.ErrNoTransaction) {
  t.Fatalf("outside a transaction: %v", err)
 }
}
`
