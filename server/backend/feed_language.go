package backend

import (
	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// The zero enum value is German. Only an absent preference means all feeds.
func feedLanguage(preference *pb.Language) (string, error) {
	if preference == nil {
		return "", nil
	}
	switch *preference {
	case pb.Language_German:
		return model.FeedGerman, nil
	case pb.Language_English:
		return model.FeedEnglish, nil
	default:
		return "", status.Error(codes.InvalidArgument, "unsupported language")
	}
}

// Select a feed before applying dates, pagination or visibility. An empty page
// in the preferred edition must not cause items from another edition to appear.
// NULL groups never match, so standalone feeds remain visible in either language.
func preferredFeedIDs(db *gorm.DB, language string, sourceID int32) *gorm.DB {
	feeds := db.Table("news_sources AS feed").Select("feed.source").
		Where("feed.archived = ?", false).
		Where(`NOT EXISTS (
            SELECT 1 FROM news_sources AS preferred
            WHERE preferred.feed_group = feed.feed_group
              AND preferred.events_only = feed.events_only
              AND preferred.language = ?
              AND preferred.archived = false
              AND preferred.source <> feed.source
        )`, language)
	if sourceID != 0 {
		// Clients may have saved either edition's original source ID.
		feeds = feeds.Where(`(feed.source = ? OR feed.feed_group = (
            SELECT selected.feed_group FROM news_sources AS selected
            WHERE selected.source = ? AND selected.events_only = feed.events_only
        ))`, sourceID, sourceID)
	}
	return feeds
}
