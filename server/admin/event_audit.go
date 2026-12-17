package admin

import (
	"cmp"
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
	ID int64 `json:"id"`
	// Keep original fields at the top level so historical audit JSON still decodes.
	model.EventText
	English   model.EventText `json:"english"`
	StartDate string          `json:"start_date"`
	StartTime string          `json:"start_time"`
	EndDate   string          `json:"end_date"`
	EndTime   string          `json:"end_time"`
	Published bool            `json:"published"`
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
		view.Kind = "added"
		view.Created = true
	case "event.update":
		view.ActionLabel = "Event edited"
		view.Kind = "edited"
	case "event.hide":
		view.ActionLabel = "Imported event hidden"
		view.Kind = "hidden"
	case "event.restore":
		view.ActionLabel = "Imported event restored"
		view.Kind = "restored"
	}
	var details eventAuditDetails
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil || entry.SourceID.Valid ||
		view.ActionLabel == "" || details.After.ID != entry.EventID.Int64 || (details.After.Title == "" && details.After.English.Title == "") {
		log.WithField("audit_id", entry.ID).Error("invalid event change details")
		view.InvalidDetails = true
		return view
	}
	before, after := details.Before, details.After
	view.Title = cmp.Or(after.Title, after.English.Title)
	visibility := func(published bool) string {
		if published {
			return "Published"
		}
		return "Unpublished"
	}
	view.addChanges([]auditChange{
		{"Publication", visibility(before.Published), visibility(after.Published)},
		{"Start date", before.StartDate, after.StartDate},
		{"Start time", before.StartTime, after.StartTime},
		{"End date", before.EndDate, after.EndDate},
		{"End time", before.EndTime, after.EndTime},
	})
	for _, text := range []struct {
		language      string
		before, after model.EventText
	}{
		{"DE", before.EventText, after.EventText},
		{"EN", before.English, after.English},
	} {
		if text.before == (model.EventText{}) && text.after == (model.EventText{}) {
			continue
		}
		suffix := " (" + text.language + ")"
		view.addChanges([]auditChange{
			{"Title" + suffix, text.before.Title, text.after.Title},
			{"Organizer" + suffix, text.before.Organizer, text.after.Organizer},
			{"Location" + suffix, text.before.Location, text.after.Location},
			{"Description" + suffix, text.before.Description, text.after.Description},
			{"Link" + suffix, text.before.Link, text.after.Link},
		})
	}
	return view
}
