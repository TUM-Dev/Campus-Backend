package model

import (
	"time"

	"github.com/guregu/null"
)

const (
	ModerationKindEventCreate = "event_create"
	ModerationKindEventUpdate = "event_update"
	ModerationKindFeedCreate  = "feed_create"
	ModerationKindFeedUpdate  = "feed_update"

	ModerationStatusDraft     = "draft"
	ModerationStatusPending   = "pending"
	ModerationStatusApproved  = "approved"
	ModerationStatusRejected  = "rejected"
	ModerationStatusWithdrawn = "withdrawn"
)

// ModerationRequest holds club-submitted drafts and proposals awaiting or past admin review.
type ModerationRequest struct {
	ID             uint64      `gorm:"column:id;type:bigint unsigned;primaryKey;autoIncrement"`
	ClubID         uint64      `gorm:"column:club_id;type:bigint unsigned;not null;index"`
	Club           ClubAccount `gorm:"foreignKey:ClubID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	Kind           string      `gorm:"column:kind;type:enum('event_create','event_update','feed_create','feed_update');not null"`
	Status         string      `gorm:"column:status;type:enum('draft','pending','approved','rejected','withdrawn');not null;index:idx_moderation_status_notified,priority:1"`
	TargetEventID  null.Int    `gorm:"column:target_event_id;type:bigint;index"`
	TargetEvent    *Event      `gorm:"foreignKey:TargetEventID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	TargetSourceID null.Int    `gorm:"column:target_source_id;type:bigint;index"`
	TargetSource   *NewsSource `gorm:"foreignKey:TargetSourceID;references:Source;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	TargetRevision string      `gorm:"column:target_revision;type:varchar(64);not null;default:''"`
	Payload        string      `gorm:"column:payload;type:mediumtext;not null"`
	SubmittedBy    string      `gorm:"column:submitted_by;type:varchar(255);not null;default:''"`
	SubmittedAt    null.Time   `gorm:"column:submitted_at;type:datetime(6)"`
	ReviewedBy     string      `gorm:"column:reviewed_by;type:varchar(255);not null;default:''"`
	ReviewedAt     null.Time   `gorm:"column:reviewed_at;type:datetime(6)"`
	ReviewNote     string      `gorm:"column:review_note;type:text;not null"`
	NotifiedAt     null.Time   `gorm:"column:notified_at;type:datetime(6);index:idx_moderation_status_notified,priority:2"`
	CreatedAt      time.Time   `gorm:"column:created_at;type:datetime(6);not null"`
	UpdatedAt      time.Time   `gorm:"column:updated_at;type:datetime(6);not null"`
}
