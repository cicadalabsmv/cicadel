package main

// These types represent successive authored model revisions for an executable
// tutorial. A real app edits its models while retaining the generated SQL files.
type Account struct {
	ID   int64
	Name string
}

func (Account) TableName() string { return "workflow_accounts" }

type NoteInitial struct {
	ID        int64
	AccountID int64
	Account   Account `gorm:"constraint:OnDelete:CASCADE"`
	Body      *string
}

func (NoteInitial) TableName() string { return "workflow_notes" }

type NoteRenamed struct {
	ID        int64
	AccountID int64
	Account   Account `gorm:"constraint:OnDelete:CASCADE"`
	Text      *string
}

func (NoteRenamed) TableName() string { return "workflow_notes" }

type NoteConverted struct {
	ID        int64
	AccountID int64
	Account   Account `gorm:"constraint:OnDelete:CASCADE"`
	Text      int64   `gorm:"not null;default:0"`
}

func (NoteConverted) TableName() string { return "workflow_notes" }

type NoteIndexed struct {
	ID        int64
	AccountID int64
	Account   Account `gorm:"constraint:OnDelete:CASCADE"`
	Text      int64   `gorm:"not null;default:0;uniqueIndex:workflow_unique_text"`
}

func (NoteIndexed) TableName() string { return "workflow_notes" }
