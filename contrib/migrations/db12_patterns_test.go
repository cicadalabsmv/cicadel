package migrations

import (
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"gorm.io/gorm"
)

type DB12Audit struct {
	CreatedAt time.Time
	AuditCode string `gorm:"column:reference_code"`
}

func TestDB12SharedKeyPostgres(t *testing.T) {
	p := postgres.New(t)
	state, err := Snapshot([]any{db12Parent{}, db12Child{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := Diff(State{}, state)
	if err != nil {
		t.Fatal(err)
	}
	up, _, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.DB.Exec(up).Error; err != nil {
		t.Fatal(err)
	}
	err = p.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&db12Parent{ID: 8, Name: "base"}).Error; err != nil {
			return err
		}
		return tx.Create(&db12Child{ParentID: 8, Detail: "child"}).Error
	})
	if err != nil {
		t.Fatal(err)
	}
	var got db12Child
	if err := p.DB.Preload("Parent").First(&got, "parent_id = ?", 8).Error; err != nil || got.Parent.Name != "base" {
		t.Fatalf("read: %+v %v", got, err)
	}
	if err := p.DB.Model(&got).Update("detail", "updated").Error; err != nil {
		t.Fatal(err)
	}
	if err := p.DB.Delete(&db12Parent{}, 8).Error; err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := p.DB.Model(&db12Child{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("cascade: %d %v", n, err)
	}
}

type db12Embedded struct {
	ID        int64 `gorm:"primaryKey"`
	DB12Audit `gorm:"embedded;embeddedPrefix:base_"`
	Name      string
}

func (db12Embedded) TableName() string { return "db12_embedded" }

type db12Parent struct {
	ID   int64 `gorm:"primaryKey;autoIncrement:false"`
	Name string
}

func (db12Parent) TableName() string { return "db12_parent" }

type db12Child struct {
	ParentID int64      `gorm:"primaryKey;autoIncrement:false"`
	Parent   db12Parent `gorm:"foreignKey:ParentID;references:ID;constraint:OnDelete:CASCADE"`
	Detail   string
}

func (db12Child) TableName() string { return "db12_child" }

type db12Proxy struct {
	ID   int64 `gorm:"primaryKey"`
	Name string
}

func (db12Proxy) TableName() string { return "db12_parent" }
func (p db12Proxy) Display() string { return "proxy: " + p.Name }
func db12Named(name string) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB { return db.Where("name = ?", name) }
}

type db12PolymorphicNote struct {
	ID        int64
	OwnerID   int64
	OwnerType string
}
type db12PolymorphicOwner struct {
	ID    int64
	Notes []db12PolymorphicNote `gorm:"polymorphic:Owner"`
}

func (db12PolymorphicOwner) TableName() string { return "db12_poly_owner" }

func TestDB12PolymorphicRejected(t *testing.T) {
	if _, err := Snapshot([]any{db12PolymorphicOwner{}, db12PolymorphicNote{}}, nil); err == nil || !strings.Contains(err.Error(), "polymorphic relationships are unsupported") {
		t.Fatalf("expected migration diagnostic: %v", err)
	}
}

func TestDB12ModelPatterns(t *testing.T) {
	state, err := Snapshot([]any{db12Embedded{}, db12Parent{}, db12Child{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	embedded := tableNamed(t, state, "db12_embedded")
	for _, col := range []string{"base_created_at", "base_reference_code"} {
		found := false
		for _, field := range embedded.Columns {
			if field.Name == col {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing embedded column %s: %+v", col, embedded)
		}
	}
	child := tableNamed(t, state, "db12_child")
	if len(child.ForeignKeys) != 1 || child.ForeignKeys[0].Column != "parent_id" || child.ForeignKeys[0].OnDelete != "CASCADE" {
		t.Fatalf("shared primary-key relation: %+v", child.ForeignKeys)
	}
	if _, err := Snapshot([]any{db12Parent{}, db12Proxy{}}, nil); err == nil || !strings.Contains(err.Error(), "name collision") {
		t.Fatalf("duplicate table owners: %v", err)
	}
}

func TestDB12ProxyPostgres(t *testing.T) {
	p := postgres.New(t)
	if err := p.DB.Exec(`CREATE TABLE db12_parent (id bigint PRIMARY KEY, name text NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := p.DB.Create(&db12Parent{ID: 9, Name: "first"}).Error; err != nil {
		t.Fatal(err)
	}
	var proxy db12Proxy
	if err := p.DB.Scopes(db12Named("first")).First(&proxy).Error; err != nil || proxy.Display() != "proxy: first" {
		t.Fatalf("proxy read: %+v %v", proxy, err)
	}
	if err := p.DB.Model(&proxy).Update("name", "second").Error; err != nil {
		t.Fatal(err)
	}
	var owner db12Parent
	if err := p.DB.First(&owner, 9).Error; err != nil || owner.Name != "second" {
		t.Fatalf("owner read: %+v %v", owner, err)
	}
}
