package admin

import (
	"fmt"
	"unicode/utf8"

	"github.com/guregu/null"
)

// The audit keeps a copy of each moderated rating so the history stays
// readable even if the rating is later edited or deleted by its author.
const auditCommentLimit = 500

type ratingAuditItem struct {
	ID         int64       `json:"id"`
	Place      string      `json:"place"`
	Points     int32       `json:"points"`
	Comment    string      `json:"comment"`
	DeviceHash null.String `json:"device_hash"`
	// Reports keeps the reasons of user reports cleared by a restore.
	Reports []string `json:"reports,omitempty" gorm:"-"`
}

// ratingModeration records the ratings of one kind that a moderator hid or
// restored together.
type ratingModeration struct {
	Kind    string            `json:"kind"`
	Ratings []ratingAuditItem `json:"ratings"`
}

var ratingChanges = &auditKind[ratingModeration]{Key: "rating", Plural: "Ratings", Target: "Ratings"}

var (
	ratingsHidden   = ratingChanges.action("rating.hide", "Ratings hidden", "hidden")
	ratingsRestored = ratingChanges.action("rating.restore", "Ratings restored", "restored")
)

// newRatingModeration copies the moderated ratings of a kind, shortening long comments.
func newRatingModeration(kind string, ratings []ratingAuditItem) ratingModeration {
	moderation := ratingModeration{Kind: kind, Ratings: make([]ratingAuditItem, len(ratings))}
	for i, rating := range ratings {
		if utf8.RuneCountInString(rating.Comment) > auditCommentLimit {
			rating.Comment = string([]rune(rating.Comment)[:auditCommentLimit]) + "…"
		}
		moderation.Ratings[i] = rating
	}
	return moderation
}

func (moderation ratingModeration) describe(view *auditEntry) bool {
	kind, known := ratingKinds[moderation.Kind]
	if !known || len(moderation.Ratings) == 0 {
		return false
	}
	noun := kind.Plural
	if len(moderation.Ratings) == 1 {
		noun = kind.Plural[:len(kind.Plural)-1]
	}
	view.Title = fmt.Sprintf("%d %s", len(moderation.Ratings), noun)
	view.Target = kind.Label + "s"
	view.Ratings = moderation.Ratings
	return true
}
