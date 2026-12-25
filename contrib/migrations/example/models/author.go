package models

//cicadel:model
type Author struct {
	ID   int64  `gorm:"primaryKey"`
	Name string `gorm:"size:120;uniqueIndex"`
}

func (Author) TableName() string { return "demo_authors" }
