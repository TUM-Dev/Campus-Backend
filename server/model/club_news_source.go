package model

// ClubNewsSource links a news source to at most one club workspace.
type ClubNewsSource struct {
	ClubID   uint64      `gorm:"column:club_id;type:bigint unsigned;primaryKey"`
	Club     ClubAccount `gorm:"foreignKey:ClubID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	SourceID int64       `gorm:"column:source_id;type:bigint;primaryKey;uniqueIndex"`
	Source   NewsSource  `gorm:"foreignKey:SourceID;references:Source;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
}
