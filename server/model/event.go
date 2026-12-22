package model

import (
	"cmp"
	"time"

	"github.com/guregu/null"
)

// Event can be published independently of a feed. Only imported events have a
// source, so feed refreshes cannot overwrite manual events sharing the same link.
// Latitude and Longitude pin the venue on a map: both are set, or neither.
type Event struct {
	ID            int64        `gorm:"column:id;type:bigint;primaryKey;autoIncrement"`
	Title         string       `gorm:"column:title;type:text;not null"`
	TitleEN       null.String  `gorm:"column:title_en;type:text"`
	Description   string       `gorm:"column:description;type:text;not null"`
	DescriptionEN null.String  `gorm:"column:description_en;type:text"`
	StartsAt      time.Time    `gorm:"column:starts_at;type:datetime;not null;index:idx_events_published_start,priority:2"`
	EndsAt        null.Time    `gorm:"column:ends_at;type:datetime"`
	DateOnly      bool         `gorm:"column:date_only;type:boolean;not null;default:false"`
	Location      null.String  `gorm:"column:location;type:text"`
	LocationEN    null.String  `gorm:"column:location_en;type:text"`
	Organizer     null.String  `gorm:"column:organizer;type:text"`
	OrganizerEN   null.String  `gorm:"column:organizer_en;type:text"`
	Latitude      null.Float   `gorm:"column:latitude;type:double"`
	Longitude     null.Float   `gorm:"column:longitude;type:double"`
	Published     bool         `gorm:"column:published;type:boolean;not null;default:false;index:idx_events_published_start,priority:1"`
	SourceID      null.Int     `gorm:"column:source_id;type:bigint;uniqueIndex:uni_events_source_link,priority:1"`
	Source        *NewsSource  `gorm:"foreignKey:SourceID;references:Source;constraint:OnUpdate:CASCADE,OnDelete:RESTRICT"`
	ClubID        null.Int     `gorm:"column:club_id;type:bigint unsigned;index"`
	Club          *ClubAccount `gorm:"foreignKey:ClubID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	Link          null.String  `gorm:"column:link;type:varchar(512) COLLATE utf8mb4_bin;uniqueIndex:uni_events_source_link,priority:2"`
	LinkEN        null.String  `gorm:"column:link_en;type:varchar(512)"`
	FileID        null.Int     `gorm:"column:file;type:bigint;index:idx_events_file"`
	File          *File        `gorm:"foreignKey:FileID;references:File;constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
	Created       time.Time    `gorm:"column:created;type:timestamp;not null;default:current_timestamp()"`
}

// EventText contains the fields that can vary between language versions.
type EventText struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Location    string `json:"location"`
	Organizer   string `json:"organizer"`
	Link        string `json:"link"`
}

// Texts returns the raw values for editing, without filling missing fields.
func (e Event) Texts() (german, english EventText) {
	german = EventText{Title: e.Title, Description: e.Description, Location: e.Location.String, Organizer: e.Organizer.String, Link: e.Link.String}
	english = EventText{Title: e.TitleEN.String, Description: e.DescriptionEN.String, Location: e.LocationEN.String, Organizer: e.OrganizerEN.String, Link: e.LinkEN.String}
	return german, english
}

// WithFallback resolves each field independently for the API and previews.
func (text EventText) WithFallback(other EventText) EventText {
	return EventText{
		Title:       cmp.Or(text.Title, other.Title),
		Description: cmp.Or(text.Description, other.Description),
		Location:    cmp.Or(text.Location, other.Location),
		Organizer:   cmp.Or(text.Organizer, other.Organizer),
		Link:        cmp.Or(text.Link, other.Link),
	}
}
