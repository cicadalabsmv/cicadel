package models

// Note is authored Go code; GEN generates only queries.
type Note struct {
	ID   int64 `gorm:"primaryKey"`
	Body string
}

func (Note) TableName() string { return "cicadel_querygen_notes" }
