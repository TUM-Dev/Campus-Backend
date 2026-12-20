package admin

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type eventEditorPage struct {
	page
	Input           eventInput
	Organizers      []string
	Preview         *eventView
	Revision, Error string
	Saved           bool
}

// Compare the editable snapshot under a row lock so an older browser tab
// cannot silently overwrite a newer edit or republish a withdrawn event.
func (input eventInput) revision() string {
	data, _ := json.Marshal(input)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *server) editEvent(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	data := eventEditorPage{page: basePage("New event", "events", session)}
	if value := r.PathValue("id"); value != "new" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id < 1 {
			http.Error(w, "Invalid event ID.", http.StatusBadRequest)
			return
		}
		var event model.Event
		if err := s.db.WithContext(r.Context()).Preload("File").First(&event, id).Error; err != nil {
			s.eventError(w, err)
			return
		}
		if event.SourceID.Valid {
			s.eventError(w, errEventOrigin)
			return
		}
		data.Title = "Edit event"
		data.Input = s.eventInput(event)
		data.Revision = data.Input.revision()
		data.Saved = r.Method == http.MethodGet && r.URL.Query().Get("saved") == "1"
		preview := s.eventView(event)
		data.Preview = &preview
	}

	status := http.StatusOK
	if r.Method == http.MethodPost {
		if data.Revision != r.PostForm.Get("revision") {
			s.eventError(w, errStaleEvent)
			return
		}
		action := r.PostForm.Get("action")
		if action != "preview" && action != "draft" && action != "publish" {
			http.Error(w, "Choose an event action.", http.StatusBadRequest)
			return
		}
		data.Input.readForm(r.PostForm)
		event, err := data.Input.event(s.eventZone)
		switch {
		case err != nil:
			data.Preview = nil
			status, data.Error = http.StatusBadRequest, "Please "+err.Error()+"."
		case action == "preview":
			preview := s.eventView(event)
			if data.Preview != nil {
				preview.ImageURL = data.Preview.ImageURL
			}
			data.Preview = &preview
		default:
			event.Published = action == "publish"
			err := s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
				return s.saveEvent(tx, session.Subject, data.Revision, &event)
			})
			if err != nil {
				s.eventError(w, err)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/admin/events/%d?saved=1", event.ID), http.StatusSeeOther)
			return
		}
	}

	// Directory imports replace rows. Suggest names without coupling event
	// ownership or lifetime to the current directory IDs.
	if err := s.db.WithContext(r.Context()).Raw(`
		SELECT name FROM student_clubs WHERE deleted_at IS NULL AND name <> ''
		UNION SELECT name FROM student_councils WHERE deleted_at IS NULL AND name <> ''
		ORDER BY name`).Scan(&data.Organizers).Error; err != nil {
		s.internalError(w, err)
		return
	}
	s.renderStatus(w, status, "event-editor", data)
}

type eventTextFields struct {
	Label, Lang, Suffix string
	model.EventText
}

func (input eventInput) Languages() []eventTextFields {
	return []eventTextFields{
		{"German", "de", "", input.EventText},
		{"English", "en", "_en", input.English},
	}
}

func (input eventInput) SharedOrganizer() string {
	return cmp.Or(input.Organizer, input.English.Organizer)
}

func (input eventInput) SharedLocation() string {
	return cmp.Or(input.Location, input.English.Location)
}

func (input eventInput) SharedLink() string {
	return cmp.Or(input.Link, input.English.Link)
}

func (input *eventInput) readForm(form url.Values) {
	input.EventText = model.EventText{
		Title:       strings.TrimSpace(form.Get("title")),
		Description: strings.TrimSpace(strings.ReplaceAll(form.Get("description"), "\r\n", "\n")),
		Organizer:   strings.TrimSpace(cmp.Or(form.Get("organizer"), form.Get("organizer_en"))),
		Location:    strings.TrimSpace(cmp.Or(form.Get("location"), form.Get("location_en"))),
		Link:        strings.TrimSpace(cmp.Or(form.Get("link"), form.Get("link_en"))),
	}
	input.English = model.EventText{
		Title:       strings.TrimSpace(form.Get("title_en")),
		Description: strings.TrimSpace(strings.ReplaceAll(form.Get("description_en"), "\r\n", "\n")),
	}
	input.StartDate, input.StartTime = form.Get("start_date"), form.Get("start_time")
	input.EndDate, input.EndTime = form.Get("end_date"), form.Get("end_time")
}

func (input eventInput) event(zone *time.Location) (model.Event, error) {
	var event model.Event
	if input.Title == "" && input.English.Title == "" {
		return event, errors.New("enter an event title in German or English")
	}
	for _, text := range input.Languages() {
		for _, field := range []struct {
			name, value string
			limit       int
		}{
			{"title", text.Title, 255},
			{"organizer", text.Organizer, 255},
			{"location", text.Location, 512},
			{"description", text.Description, 10000},
		} {
			if utf8.RuneCountInString(field.value) > field.limit {
				return event, fmt.Errorf("shorten the %s %s to %d characters or fewer", text.Label, field.name, field.limit)
			}
		}
		if text.Link != "" {
			u, err := url.Parse(text.Link)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || utf8.RuneCountInString(text.Link) > 512 {
				return event, fmt.Errorf("enter an HTTPS link of up to 512 characters without credentials for the %s version", text.Label)
			}
		}
	}
	start, err := eventTime(input.StartDate, input.StartTime, zone)
	if err != nil {
		return event, err
	}
	optional := func(value string) null.String { return null.NewString(value, value != "") }
	event = model.Event{
		ID: input.ID, Title: input.Title, Description: input.Description,
		Organizer: optional(input.Organizer), Location: optional(input.Location), Link: optional(input.Link),
		TitleEN: optional(input.English.Title), DescriptionEN: optional(input.English.Description),
		OrganizerEN: optional(input.English.Organizer), LocationEN: optional(input.English.Location), LinkEN: optional(input.English.Link),
		StartsAt: start, DateOnly: input.StartTime == "",
	}
	if input.EndTime != "" || input.EndDate != "" {
		if event.DateOnly || input.EndTime == "" {
			return event, errors.New("include both a start time and an end time, or leave the end blank")
		}
		end, err := eventTime(cmp.Or(input.EndDate, input.StartDate), input.EndTime, zone)
		if err != nil {
			return event, err
		}
		if !end.After(start) {
			return event, errors.New("choose an end after the start")
		}
		event.EndsAt = null.TimeFrom(end)
	}
	return event, nil
}

func eventTime(date, clock string, zone *time.Location) (time.Time, error) {
	if clock == "" {
		clock = "00:00"
	}
	const layout = "2006-01-02 15:04"
	value := date + " " + clock
	t, err := time.ParseInLocation(layout, value, zone)
	// ParseInLocation normalizes nonexistent times during the spring clock change.
	if err != nil || t.UTC().Year() < 1000 || t.Format(layout) != value {
		return time.Time{}, errors.New("enter a valid calendar date and time in Europe/Berlin")
	}
	return t, nil
}

var errStaleEvent = errors.New("event has changed, reload the editor before saving again")

func (s *server) saveEvent(tx *gorm.DB, subject, revision string, event *model.Event) error {
	if event.ID == 0 {
		if err := tx.Omit(clause.Associations).Create(event).Error; err != nil {
			return err
		}
		return recordChange(tx, subject, eventCreated, eventChange{After: s.eventInput(*event)})
	}
	var current model.Event
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, event.ID).Error; err != nil {
		return err
	}
	if current.SourceID.Valid {
		return errEventOrigin
	}
	before := s.eventInput(current)
	if before.revision() != revision {
		return errStaleEvent
	}
	// Include zero values so unpublishing and clearing optional fields work.
	if err := tx.Model(&current).Select(
		"title", "description", "organizer", "location", "link",
		"title_en", "description_en", "organizer_en", "location_en", "link_en",
		"starts_at", "ends_at", "date_only", "published",
	).Updates(event).Error; err != nil {
		return err
	}
	return recordChange(tx, subject, eventUpdated, eventChange{Before: before, After: s.eventInput(*event)})
}
