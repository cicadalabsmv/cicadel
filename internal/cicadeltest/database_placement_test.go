package cicadeltest

import (
	"github.com/cicadalabsmv/cicadel"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type aliasParent struct{ ID int }
type aliasChild struct {
	ID       int
	ParentID int
	Parent   aliasParent `gorm:"foreignKey:ParentID"`
}

func TestDatabasePlacement(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	s.Databases = map[string]settings.DatabaseAlias{"archive": {URL: "postgres://localhost/archive", MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}}
	parent := cicadel.App{Name: "parents", DatabaseAlias: "archive", Models: []cicadel.Model{cicadel.ModelOf[aliasParent]("parent", "alias_parents")}}
	child := cicadel.App{Name: "children", Models: []cicadel.Model{cicadel.ModelOf[aliasChild]("child", "alias_children")}}
	if _, err := cicadel.New(s, []cicadel.App{parent}); err != nil {
		t.Fatal(err)
	}
	if _, err := cicadel.New(s, []cicadel.App{{Name: "bad", DatabaseAlias: "unknown"}}); err == nil || !strings.Contains(err.Error(), "undeclared") {
		t.Fatalf("unknown alias: %v", err)
	}
	if _, err := cicadel.New(s, []cicadel.App{parent, child}); err == nil || !strings.Contains(err.Error(), "crosses database") {
		t.Fatalf("cross alias relation: %v", err)
	}
	duplicate := cicadel.App{Name: "duplicate", Models: []cicadel.Model{cicadel.ModelOf[aliasParent]("parent", "alias_parents")}}
	if _, err := cicadel.New(s, []cicadel.App{parent, duplicate}); err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("duplicate table: %v", err)
	}
}
