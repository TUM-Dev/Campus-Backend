package admin

import (
	"encoding/json"
	"fmt"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// Store only the editable fields and publication state in history. Calendar
// values use Berlin wall time, as displayed in the editor.
type eventInput struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Organizer   string `json:"organizer"`
	Location    string `json:"location"`
	Link        string `json:"link"`
	StartDate   string `json:"start_date"`
	StartTime   string `json:"start_time"`
	EndDate     string `json:"end_date"`
	EndTime     string `json:"end_time"`
	Published   bool   `json:"published"`
}

type eventAuditDetails struct {
	Before eventInput `json:"before"`
	After  eventInput `json:"after"`
}

func recordEventChange(tx *gorm.DB, subject, action string, before, after eventInput) error {
	details, err := json.Marshal(eventAuditDetails{Before: before, After: after})
	if err != nil {
		return err
	}
	return tx.Create(&model.AdminAudit{
		Subject: subject, Action: action, EventID: null.IntFrom(after.ID), Details: string(details),
	}).Error
}

func eventAuditView(entry model.AdminAudit) auditEntry {
	view := auditEntry{AdminAudit: entry, Target: fmt.Sprintf("Event #%d", entry.EventID.Int64)}
	switch entry.Action {
	case "event.create":
		view.ActionLabel = "Event added"
		view.Created = true
	case "event.update":
		view.ActionLabel = "Event edited"
	case "event.hide":
		view.ActionLabel = "Imported event hidden"
	case "event.restore":
		view.ActionLabel = "Imported event restored"
	}
	var details eventAuditDetails
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil || entry.SourceID.Valid ||
		view.ActionLabel == "" || details.After.ID != entry.EventID.Int64 || details.After.Title == "" {
		log.WithField("audit_id", entry.ID).Error("invalid event change details")
		view.InvalidDetails = true
		return view
	}
	before, after := details.Before, details.After
	view.Title = after.Title
	visibility := func(published bool) string {
		if published {
			return "Published"
		}
		return "Unpublished"
	}
	view.addChanges([]auditChange{
		{"Title", before.Title, after.Title},
		{"Publication", visibility(before.Published), visibility(after.Published)},
		{"Start date", before.StartDate, after.StartDate},
		{"Start time", before.StartTime, after.StartTime},
		{"End date", before.EndDate, after.EndDate},
		{"End time", before.EndTime, after.EndTime},
		{"Organizer", before.Organizer, after.Organizer},
		{"Location", before.Location, after.Location},
		{"Description", before.Description, after.Description},
		{"Link", before.Link, after.Link},
	})
	return view
}
