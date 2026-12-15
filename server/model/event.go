package model

import (
	"time"

	"github.com/guregu/null"
)

// Event can be published independently of a feed. Only imported events have a
// source, so feed refreshes cannot overwrite manual events sharing the same link.
type Event struct {
	ID          int64       `gorm:"column:id;type:bigint;primaryKey;autoIncrement"`
	Title       string      `gorm:"column:title;type:text;not null"`
	Description string      `gorm:"column:description;type:text;not null"`
	StartsAt    time.Time   `gorm:"column:starts_at;type:datetime;not null;index:idx_events_published_start,priority:2"`
	EndsAt      null.Time   `gorm:"column:ends_at;type:datetime"`
	DateOnly    bool        `gorm:"column:date_only;type:boolean;not null;default:false"`
	Location    null.String `gorm:"column:location;type:text"`
	Organizer   null.String `gorm:"column:organizer;type:text"`
	Published   bool        `gorm:"column:published;type:boolean;not null;default:false;index:idx_events_published_start,priority:1"`
	SourceID    null.Int    `gorm:"column:source_id;type:bigint;uniqueIndex:uni_events_source_link,priority:1"`
	Source      *NewsSource `gorm:"foreignKey:SourceID;references:Source;constraint:OnUpdate:CASCADE,OnDelete:RESTRICT"`
	Link        null.String `gorm:"column:link;type:varchar(512) COLLATE utf8mb4_bin;uniqueIndex:uni_events_source_link,priority:2"`
	FileID      null.Int    `gorm:"column:file;type:bigint;index:idx_events_file"`
	File        *File       `gorm:"foreignKey:FileID;references:File;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	Created     time.Time   `gorm:"column:created;type:timestamp;not null;default:current_timestamp()"`
}
