package cicadeltest

import (
	"context"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type db12Owner struct {
	ID int64 `gorm:"primaryKey"`
}

func (db12Owner) TableName() string { return "db12_registered" }

type db12OtherOwner struct {
	ID int64 `gorm:"primaryKey"`
}

func (db12OtherOwner) TableName() string { return "db12_registered" }

type db12NonOwner struct {
	ID int64 `gorm:"primaryKey"`
}

func (db12NonOwner) TableName() string { return "db12_registered" }

func TestDB12ApplicationTableOwnership(t *testing.T) {
	owner := cicadel.App{Name: "db12owner", Models: []cicadel.Model{cicadel.ModelOf[db12Owner]("owner", "db12_registered")}}
	other := cicadel.App{Name: "db12other", Models: []cicadel.Model{cicadel.ModelOf[db12OtherOwner]("other", "db12_registered")}}
	s := settings.Defaults()
	s.Debug = true
	if _, err := cicadel.New(s, []cicadel.App{owner, other}); err == nil || !strings.Contains(err.Error(), "db12owner:owner") || !strings.Contains(err.Error(), "db12other:other") {
		t.Fatalf("ownership diagnostic: %v", err)
	}
	// The proxy has no Model declaration and can still be used by application code.
	proxy := cicadel.App{Name: "db12proxy", Commands: map[string]cicadel.Command{"use-proxy": func(context.Context, []string) error {
		_ = db12NonOwner{}
		return nil
	}}}
	if _, err := cicadel.ModelRegistry([]cicadel.App{owner, proxy}); err != nil {
		t.Fatal(err)
	}
	if _, err := cicadel.New(s, []cicadel.App{owner, proxy}); err != nil {
		t.Fatalf("proxy app registration: %v", err)
	}
}
