package model

import (
	"time"

	"github.com/guregu/null"
)

// ClubMember allowlists an individual SAML subject for a club workspace.
type ClubMember struct {
	ID          uint64      `gorm:"column:id;type:bigint unsigned;primaryKey;autoIncrement"`
	ClubID      uint64      `gorm:"column:club_id;type:bigint unsigned;not null;uniqueIndex:uni_club_member_subject,priority:1"`
	Club        ClubAccount `gorm:"foreignKey:ClubID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	Subject     string      `gorm:"column:subject;type:varchar(255) COLLATE utf8mb4_bin;not null;index;uniqueIndex:uni_club_member_subject,priority:2"`
	DisplayName string      `gorm:"column:display_name;type:varchar(255);not null;default:''"`
	AddedBy     string      `gorm:"column:added_by;type:varchar(255);not null;default:''"`
	CreatedAt   time.Time   `gorm:"column:created_at;type:datetime(6);not null"`
	LastLoginAt null.Time   `gorm:"column:last_login_at;type:datetime(6)"`
}
