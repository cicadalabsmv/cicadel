package migrations

import (
	"strings"
	"testing"
)

type db01RequiredSetNullParent struct {
	ID int64 `gorm:"primaryKey"`
}

func (db01RequiredSetNullParent) TableName() string { return "db01_validation_parents" }

type db01RequiredSetNullChild struct {
	ID       int64                     `gorm:"primaryKey"`
	ParentID int64                     `gorm:"not null"`
	Parent   db01RequiredSetNullParent `gorm:"foreignKey:ParentID;constraint:OnDelete:SET NULL"`
}

func (db01RequiredSetNullChild) TableName() string { return "db01_validation_children" }

type db01OptionalSetNullChild struct {
	ID       int64 `gorm:"primaryKey"`
	ParentID *int64
	Parent   *db01RequiredSetNullParent `gorm:"foreignKey:ParentID;constraint:OnDelete:SET NULL"`
}

func (db01OptionalSetNullChild) TableName() string { return "db01_validation_children" }

type db01RequiredSetDefaultChild struct {
	ID       int64                     `gorm:"primaryKey"`
	ParentID int64                     `gorm:"not null"`
	Parent   db01RequiredSetNullParent `gorm:"foreignKey:ParentID;constraint:OnDelete:SET DEFAULT"`
}

func (db01RequiredSetDefaultChild) TableName() string { return "db01_validation_children" }

func TestModelDeletionActionValidation(t *testing.T) {
	_, err := Snapshot([]any{db01RequiredSetNullParent{}, db01RequiredSetNullChild{}}, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot SET NULL on required column parent_id") {
		t.Fatalf("required SET NULL relation: %v", err)
	}
	_, err = Snapshot([]any{db01RequiredSetNullParent{}, db01RequiredSetDefaultChild{}}, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot SET DEFAULT on required column parent_id without a default") {
		t.Fatalf("required SET DEFAULT relation: %v", err)
	}
	state, err := Snapshot([]any{db01RequiredSetNullParent{}, db01OptionalSetNullChild{}}, nil)
	if err != nil {
		t.Fatalf("nullable SET NULL relation: %v", err)
	}
	if len(tableNamed(t, state, "db01_validation_children").ForeignKeys) != 1 {
		t.Fatalf("missing nullable relationship: %+v", state)
	}
}
