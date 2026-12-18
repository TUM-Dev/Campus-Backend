package admin

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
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

type ratingAuditDetails struct {
	Kind    string            `json:"kind"`
	Ratings []ratingAuditItem `json:"ratings"`
}

func recordRatingModeration(tx *gorm.DB, subject, action, kind string, items []ratingAuditItem) error {
	for i := range items {
		if utf8.RuneCountInString(items[i].Comment) > auditCommentLimit {
			items[i].Comment = string([]rune(items[i].Comment)[:auditCommentLimit]) + "…"
		}
	}
	details, err := json.Marshal(ratingAuditDetails{Kind: kind, Ratings: items})
	if err != nil {
		return err
	}
	return tx.Create(&model.AdminAudit{Subject: subject, Action: "rating." + action, Details: string(details)}).Error
}

func ratingAuditView(entry model.AdminAudit) auditEntry {
	view := auditEntry{AdminAudit: entry, Target: "Ratings"}
	switch entry.Action {
	case "rating.hide":
		view.ActionLabel, view.Kind = "Ratings hidden", "hidden"
	case "rating.restore":
		view.ActionLabel, view.Kind = "Ratings restored", "restored"
	}
	var details ratingAuditDetails
	err := json.Unmarshal([]byte(entry.Details), &details)
	kind, known := ratingKinds[details.Kind]
	if err != nil || !known || view.ActionLabel == "" || len(details.Ratings) == 0 || entry.SourceID.Valid || entry.EventID.Valid {
		log.WithField("audit_id", entry.ID).Error("invalid rating moderation details")
		view.InvalidDetails = true
		return view
	}
	noun := kind.Plural
	if len(details.Ratings) == 1 {
		noun = kind.Plural[:len(kind.Plural)-1]
	}
	view.Title = fmt.Sprintf("%d %s", len(details.Ratings), noun)
	view.Target = kind.Label + "s"
	view.Ratings = details.Ratings
	return view
}
