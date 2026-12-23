package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type eventsPage struct {
	page
	pagination
	Period, Status, Origin, Query string
	Events                        []eventView
}

type eventView struct {
	eventInput
	Imported                                           bool
	Source, SourceLanguage, ImageURL, Month, Day, When string
}

func (s *server) eventInput(event model.Event) eventInput {
	start := event.StartsAt.In(s.eventZone)
	german, english := event.Texts()
	input := eventInput{
		ID: event.ID, Published: event.Published, StartDate: start.Format(time.DateOnly),
		EventText: german, English: english,
	}
	if !event.DateOnly {
		input.StartTime = start.Format("15:04")
	}
	if event.EndsAt.Valid {
		end := event.EndsAt.Time.In(s.eventZone)
		input.EndDate, input.EndTime = end.Format(time.DateOnly), end.Format("15:04")
	}
	if event.Latitude.Valid && event.Longitude.Valid {
		input.Latitude, input.Longitude = event.Latitude, event.Longitude
	}
	// Callers preload File, or the image would read as removed.
	input.Image = imageReference(event.File)
	if event.ImageFocus.Valid {
		input.ImageFocus = strconv.FormatInt(event.ImageFocus.Int64, 10)
	}
	input.ImageAuthor = event.ImageAuthor.String
	return input
}

func (s *server) eventView(event model.Event) eventView {
	start := event.StartsAt.In(s.eventZone)
	view := eventView{
		eventInput: s.eventInput(event), Imported: event.SourceID.Valid,
		Month: start.Format("Jan"), Day: start.Format("02"), When: start.Format("Mon, 2 Jan 2006"),
		ImageURL: localImageURL(event.File),
	}
	// Fall back for display only. Preserve empty inputs for editing and audit history.
	german, english := view.EventText, view.English
	view.EventText = german.WithFallback(english)
	view.English = english.WithFallback(german)
	if event.Source != nil {
		view.Source = event.Source.Title
		view.SourceLanguage = event.Source.Language
	}
	if view.StartTime != "" {
		view.When += " · " + view.StartTime
	}
	if event.EndsAt.Valid {
		view.When += " – "
		if view.EndDate != view.StartDate {
			view.When += event.EndsAt.Time.In(s.eventZone).Format("2 Jan 2006 · ")
		}
		view.When += view.EndTime
	}
	return view
}

func (s *server) events(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	data := eventsPage{page: basePage("Events", "events", session), pagination: paging,
		Period: q.Get("period"), Status: q.Get("status"), Origin: q.Get("origin"), Query: q.Encode()}
	query := s.db.WithContext(r.Context()).Joins("Source").Joins("File")
	// Partition events on the Europe/Berlin calendar day into upcoming, ongoing, and past.
	y, m, d := time.Now().In(s.eventZone).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, s.eventZone)
	order := "events.starts_at, events.id"
	switch data.Period {
	case "", "upcoming":
		query = query.Where("events.starts_at >= ?", today)
	case "ongoing":
		query = query.Where("events.starts_at < ? AND events.ends_at > ?", today, today)
		order = "events.ends_at, events.starts_at, events.id"
	case "past":
		query = query.Where("events.starts_at < ? AND (events.ends_at IS NULL OR events.ends_at <= ?)", today, today)
		order = "events.starts_at DESC, events.id DESC"
	case "all":
	default:
		http.Error(w, "Invalid date filter.", http.StatusBadRequest)
		return
	}
	switch data.Status {
	case "published":
		query = query.Where("events.published = ?", true)
	case "draft":
		query = query.Where("events.published = ? AND events.source_id IS NULL", false)
	case "hidden":
		query = query.Where("events.published = ? AND events.source_id IS NOT NULL", false)
	case "":
	default:
		http.Error(w, "Invalid publication filter.", http.StatusBadRequest)
		return
	}
	switch data.Origin {
	case "manual":
		query = query.Where("events.source_id IS NULL")
	case "feed":
		query = query.Where("events.source_id IS NOT NULL")
	case "":
	default:
		http.Error(w, "Invalid origin filter.", http.StatusBadRequest)
		return
	}

	var events []model.Event
	if err := query.Order(order).Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&events).Error; err != nil {
		s.internalError(w, err)
		return
	}
	data.HasNext = len(events) > pageSize
	for _, event := range events[:min(len(events), pageSize)] {
		data.Events = append(data.Events, s.eventView(event))
	}
	s.render(w, "events", data)
}

var errEventOrigin = errors.New("event does not support this action")

func (s *server) eventError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Event not found.", http.StatusNotFound)
	case errors.Is(err, errEventOrigin), errors.Is(err, errStaleEvent):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		s.internalError(w, err)
	}
}

func (s *server) eventVisibility(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	action := r.PostForm.Get("action")
	if err != nil || id <= 0 || (action != "hide" && action != "restore") {
		http.Error(w, "Invalid event or action.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var event model.Event
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("File").First(&event, id).Error; err != nil {
			return err
		}
		if !event.SourceID.Valid {
			return errEventOrigin
		}
		publish := action == "restore"
		if event.Published == publish {
			return nil
		}
		before := s.eventInput(event)
		if err := tx.Model(&event).Omit(clause.Associations).Update("published", publish).Error; err != nil {
			return err
		}
		change := eventHidden
		if publish {
			change = eventRestored
		}
		return recordChange(tx, session.Subject, change, eventChange{Before: before, After: s.eventInput(event)})
	})
	if err != nil {
		s.eventError(w, err)
		return
	}
	http.Redirect(w, r, "/events?"+r.URL.Query().Encode(), http.StatusSeeOther)
}
