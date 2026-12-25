package models

//cicadel:model
type Note struct {
	ID       int64 `gorm:"primaryKey"`
	AuthorID int64
	Author   Author `gorm:"constraint:OnDelete:CASCADE"`
	Body     string
}

func (Note) TableName() string { return "demo_notes" }

// Models is explicit registration, independent of file names and directory scanning.
func Models() []any { return []any{&Author{}, &Note{}} }
