package management_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type mig03Account struct{ ID int64 }

func (mig03Account) TableName() string { return "mig03_accounts" }

type mig03Post struct {
	ID        int64
	AccountID int64
	Account   mig03Account
	Accounts  []mig03Account `gorm:"many2many:mig03_post_accounts"`
}

func (mig03Post) TableName() string { return "mig03_posts" }

func TestMakemigrationsInfersEmbeddedAppDependency(t *testing.T) {
	root := t.TempDir()
	account := migrations.Definition{Name: "accounts", Directory: filepath.Join(root, "accounts"), Models: []any{mig03Account{}}}
	if _, err := migrations.Generate(account, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	postDir := filepath.Join(root, "posts")
	if err := os.MkdirAll(postDir, 0755); err != nil {
		t.Fatal(err)
	}
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{
		{Name: "accounts", Migrations: os.DirFS(account.Directory)},
		{Name: "posts", Models: []cicadel.Model{cicadel.ModelOf[mig03Post]("post", "mig03_posts")}, MigrationDirectory: postDir, Migrations: os.DirFS(postDir)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := management.Manager{App: app, Output: &out}
	if err := m.Run(context.Background(), []string{"makemigrations", "posts", "--name", "initial"}); err != nil {
		t.Fatal(err)
	}
	c, err := migrations.Load(migrations.Definition{Name: "accounts", Source: os.DirFS(account.Directory)}, migrations.Definition{Name: "posts", Source: os.DirFS(postDir)})
	if err != nil {
		t.Fatal(err)
	}
	ordered := c.Ordered()
	if len(ordered) != 2 || ordered[0].Ref.App != "accounts" || ordered[1].Ref.App != "posts" {
		t.Fatal(ordered)
	}
	if len(ordered[1].Dependencies) != 1 || ordered[1].Dependencies[0] != (migrations.Ref{App: "accounts", Version: 1}) {
		t.Fatal(ordered[1].Dependencies)
	}
	if !strings.Contains(ordered[1].Up, `REFERENCES "mig03_accounts"`) {
		t.Fatal(ordered[1].Up)
	}
	if !strings.Contains(ordered[1].Up, `CREATE TABLE "mig03_post_accounts"`) {
		t.Fatal(ordered[1].Up)
	}
	if _, err := c.Plan(nil, map[string]int64{"accounts": 0}); err == nil || !strings.Contains(err.Error(), "requires accounts:1") {
		t.Fatal(err)
	}
}

type mig03LeftStub struct{ ID int64 }

func (mig03LeftStub) TableName() string { return "mig03_left" }

type mig03RightStub struct{ ID int64 }

func (mig03RightStub) TableName() string { return "mig03_right" }

type mig03Left struct {
	ID      int64
	RightID *int64
	Right   *mig03RightStub
}

func (mig03Left) TableName() string { return "mig03_left" }

type mig03Right struct {
	ID     int64
	LeftID *int64
	Left   *mig03LeftStub
}

func (mig03Right) TableName() string { return "mig03_right" }

func TestMakemigrationsSplitsInferredCrossAppCycle(t *testing.T) {
	root := t.TempDir()
	leftDir, rightDir := filepath.Join(root, "left"), filepath.Join(root, "right")
	for _, dir := range []string{leftDir, rightDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{
		{Name: "left", Models: []cicadel.Model{cicadel.ModelOf[mig03Left]("left", "mig03_left")}, MigrationDirectory: leftDir, Migrations: os.DirFS(leftDir)},
		{Name: "right", Models: []cicadel.Model{cicadel.ModelOf[mig03Right]("right", "mig03_right")}, MigrationDirectory: rightDir, Migrations: os.DirFS(rightDir)},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := management.Manager{App: app, Output: &bytes.Buffer{}}
	for _, name := range []string{"left", "right", "left"} {
		if err := m.Run(context.Background(), []string{"makemigrations", name, "--name", "relations"}); err != nil {
			t.Fatal(name, err)
		}
	}
	c, err := migrations.Load(migrations.Definition{Name: "left", Source: os.DirFS(leftDir)}, migrations.Definition{Name: "right", Source: os.DirFS(rightDir)})
	if err != nil {
		t.Fatal(err)
	}
	ordered := c.Ordered()
	if len(ordered) != 3 || ordered[0].Ref != (migrations.Ref{App: "left", Version: 1}) || ordered[1].Ref != (migrations.Ref{App: "right", Version: 1}) || ordered[2].Ref != (migrations.Ref{App: "left", Version: 2}) {
		t.Fatal(ordered)
	}
	if !strings.Contains(ordered[2].Up, `REFERENCES "mig03_right"`) {
		t.Fatal(ordered[2].Up)
	}
}

type mig03UserStub struct{ ID int64 }

func (mig03UserStub) TableName() string { return "accounts_users" }

type mig03Owned struct {
	ID     int64
	UserID int64
	User   mig03UserStub
}

func (mig03Owned) TableName() string { return "mig03_owned" }

func TestMakemigrationsDependsOnFirstPartyAccountHistory(t *testing.T) {
	dir := t.TempDir()
	source := os.DirFS("../../contrib/accounts/migrations")
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{
		{Name: "accounts", Migrations: source},
		{Name: "owned", Models: []cicadel.Model{cicadel.ModelOf[mig03Owned]("owned", "mig03_owned")}, MigrationDirectory: dir, Migrations: os.DirFS(dir)},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := management.Manager{App: app, Output: &bytes.Buffer{}}
	if err := m.Run(context.Background(), []string{"makemigrations", "owned", "--name", "initial"}); err != nil {
		t.Fatal(err)
	}
	c, err := migrations.Load(migrations.Definition{Name: "accounts", Source: source}, migrations.Definition{Name: "owned", Source: os.DirFS(dir)})
	if err != nil {
		t.Fatal(err)
	}
	ordered := c.Ordered()
	last := ordered[len(ordered)-1]
	if last.Ref != (migrations.Ref{App: "owned", Version: 1}) || len(last.Dependencies) != 1 || last.Dependencies[0].App != "accounts" {
		t.Fatal(last.Ref, last.Dependencies)
	}
}
