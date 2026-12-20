package model

import (
	"time"

	"github.com/guregu/null"
)

type AdminUser struct {
	ID                     uint64    `gorm:"column:id;type:bigint unsigned;primaryKey;autoIncrement"`
	Subject                string    `gorm:"column:subject;type:varchar(255) COLLATE utf8mb4_bin;not null;uniqueIndex"`
	DisplayName            string    `gorm:"column:display_name;type:varchar(255);not null;default:''"`
	Email                  string    `gorm:"column:email;type:varchar(255);not null;default:''"`
	NotifyModerationDigest bool      `gorm:"column:notify_moderation_digest;type:boolean;not null;default:true"`
	AddedBy                string    `gorm:"column:added_by;type:varchar(255);not null;default:''"`
	CreatedAt              time.Time `gorm:"column:created_at;type:datetime(6);not null"`
	LastLoginAt            null.Time `gorm:"column:last_login_at;type:datetime(6)"`
}
