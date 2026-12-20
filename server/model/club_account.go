package model

import "time"

// ClubAccount is a durable student club workspace, decoupled from the scraped directory tables.
type ClubAccount struct {
	ID        uint64    `gorm:"column:id;type:bigint unsigned;primaryKey;autoIncrement"`
	Name      string    `gorm:"column:name;type:varchar(255);not null;uniqueIndex"`
	AddedBy   string    `gorm:"column:added_by;type:varchar(255);not null;default:''"`
	CreatedAt time.Time `gorm:"column:created_at;type:datetime(6);not null"`
}
