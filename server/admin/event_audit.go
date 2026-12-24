package admin

import (
	"cmp"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
)

// Store only the editable fields and publication state in history. Calendar
// values use Berlin wall time, as displayed in the editor. The JSON field
// names are stored, so keep them.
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
	// The fields below are omitted when empty, which keeps the revision hash
	// of events stored before they existed.
	Latitude  null.Float `json:"latitude,omitzero"`
	Longitude null.Float `json:"longitude,omitzero"`
	// ImageFocus is the crop focus, from 0 to 1000.
	Image       string `json:"image,omitempty"`
	ImageFocus  string `json:"image_focus,omitempty"`
	ImageAuthor string `json:"image_author,omitempty"`
	pinText     string

	Infoscreen *infoscreenInput `json:"infoscreen,omitempty"`
}

// eventChange records an event before and after a change. Entries written
// before English texts existed lack the english field.
type eventChange struct {
	Before eventInput `json:"before"`
	After  eventInput `json:"after"`
}

var eventChanges = &auditKind[eventChange]{
	Key: "event", Plural: "Events",
	Item:   &auditItem{Column: auditEventID, Name: "event", Label: "Event #%d", EditorURL: "/events/%d"},
	ItemID: func(change eventChange) int64 { return change.After.ID },
}

// Manual events are added and edited in the editor. Imported events can only
// be hidden and restored.
var (
	eventCreated  = eventChanges.action("event.create", "Event added", "added").withEditorLink()
	eventUpdated  = eventChanges.action("event.update", "Event edited", "edited").withEditorLink()
	eventHidden   = eventChanges.action("event.hide", "Imported event hidden", "hidden")
	eventRestored = eventChanges.action("event.restore", "Imported event restored", "restored")

	eventNewsSpreadPublished = eventChanges.action("event.newsspread", "Event sent to Infoscreens", "published to Infoscreens").withEditorLink()
)

func (change eventChange) describe(view *auditEntry) bool {
	before, after := change.Before, change.After
	view.Title = cmp.Or(after.Title, after.English.Title)
	if view.Title == "" {
		return false
	}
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
		{"Map pin", before.Pin(), after.Pin()},
		{"Image", before.Image, after.Image},
		{"Image crop", before.ImageFocus, after.ImageFocus},
		{"Image credit", before.ImageAuthor, after.ImageAuthor},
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
	if after.Infoscreen != nil && after.Infoscreen.Enabled {
		dates := ""
		if after.Infoscreen.ShowFrom != "" || after.Infoscreen.ShowUntil != "" {
			dates = after.Infoscreen.ShowFrom + " – " + after.Infoscreen.ShowUntil
		}
		view.addChanges([]auditChange{
			{"Infoscreen campuses", "", after.Infoscreen.CampusesLabel()},
			{"Infoscreen template", "", after.Infoscreen.TemplateLabel()},
			{"Infoscreen dates", "", dates},
			{"Infoscreen copyright", "", after.Infoscreen.Copyright},
			{"Infoscreen link", "", after.Infoscreen.Link},
		})
	}
	return true
}
