package model

import (
	"time"

	"github.com/guregu/null"
)

type AdminAudit struct {
	ID        uint64    `gorm:"column:id;type:bigint unsigned;primaryKey;autoIncrement"`
	CreatedAt time.Time `gorm:"column:created_at;type:datetime(6);not null"`
	Subject   string    `gorm:"column:subject;type:varchar(255);not null"`
	Action    string    `gorm:"column:action;type:varchar(32);not null"`
	// Keep the target ID even if the original record is later removed.
	SourceID null.Int `gorm:"column:source_id;type:bigint"`
	EventID  null.Int `gorm:"column:event_id;type:bigint"`
	Details  string   `gorm:"column:details;type:mediumtext;not null"`
}
