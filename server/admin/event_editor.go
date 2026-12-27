package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type eventEditorPage struct {
	page
	Input             eventInput
	SavedInput        eventInput // what the Infoscreens form publishes
	Organizers        []string
	Locations         []eventLocation
	Preview           *eventView
	Revision, Error   string
	Saved             bool
	NewsSpreadEnabled bool
	NewsSpreadID      int64
	NewsSpreadURL     string
	NewsSpreadSaved   bool
	NewsSpreadError   bool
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
		data.SavedInput = data.Input
		data.Revision = data.Input.revision()
		data.Saved = r.Method == http.MethodGet && r.URL.Query().Get("saved") == "1"
		data.NewsSpreadEnabled = s.newsSpreadEnabled()
		data.NewsSpreadID = event.NewsSpreadID.Int64
		data.NewsSpreadURL = event.NewsSpreadURL.String
		data.NewsSpreadSaved = r.Method == http.MethodGet && r.URL.Query().Get("newsspread") == "1"
		data.NewsSpreadError = r.Method == http.MethodGet && r.URL.Query().Get("newsspread_error") == "1"
		preview := s.eventView(event)
		data.Preview = &preview
	} else if r.Method == http.MethodGet {
		data.Input.StartDate = time.Now().In(s.eventZone).Format(time.DateOnly)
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
			data.Preview = &preview
		default:
			event.Published = action == "publish"
			err := s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
				return s.saveEvent(tx, session.Subject, data.Revision, data.Input, &event)
			})
			if errors.Is(err, errEventImageMissing) {
				status, data.Error = http.StatusBadRequest, "Please "+err.Error()+"."
				break
			}
			if err != nil {
				s.eventError(w, err)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/events/%d?saved=1", event.ID), http.StatusSeeOther)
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
	locations, err := s.eventLocations(r.Context(), 0)
	if err != nil {
		s.internalError(w, err)
		return
	}
	data.Locations = locations
	s.renderStatus(w, status, "event-editor", data)
}

type eventLocation struct {
	Name, Pin string
}

// eventLocations suggests the locations of earlier manual events, of one
// club's events when clubID is set, so clubs never see each other's.
func (s *server) eventLocations(ctx context.Context, clubID uint64) ([]eventLocation, error) {
	var rows []struct {
		Location, LocationEN null.String
		Latitude, Longitude  null.Float
	}
	query := s.db.WithContext(ctx).Model(&model.Event{}).
		Select("location, location_en, latitude, longitude").
		Where("source_id IS NULL").Order("starts_at DESC").Order("id DESC").Limit(2000)
	if clubID > 0 {
		query = query.Where("club_id = ?", clubID)
	}
	if err := query.Scan(&rows).Error; err != nil {
		return nil, err
	}
	// Rows come newest first, so the first pin seen for a name is the latest.
	pins := map[string]string{}
	for _, row := range rows {
		pin := ""
		if row.Latitude.Valid && row.Longitude.Valid {
			pin = formatPin(row.Latitude.Float64, row.Longitude.Float64)
		}
		for _, name := range []null.String{row.Location, row.LocationEN} {
			if name.String == "" {
				continue
			}
			if known, ok := pins[name.String]; !ok || known == "" {
				pins[name.String] = pin
			}
		}
	}
	locations := make([]eventLocation, 0, len(pins))
	for name, pin := range pins {
		locations = append(locations, eventLocation{Name: name, Pin: pin})
	}
	slices.SortFunc(locations, func(a, b eventLocation) int { return strings.Compare(a.Name, b.Name) })
	return locations[:min(len(locations), 200)], nil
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
	input.StartDate = strings.TrimSpace(form.Get("start_date"))
	input.StartTime = normalizeClock(form.Get("start_time"))
	input.EndDate = strings.TrimSpace(form.Get("end_date"))
	input.EndTime = normalizeClock(form.Get("end_time"))
	// NavigaTUM shows events with a pin, so an event it should not show has none.
	input.navigaTUM = form.Get("navigatum") == "on"
	input.Latitude, input.Longitude, input.pinText = null.Float{}, null.Float{}, ""
	if raw := strings.TrimSpace(form.Get("pin")); raw != "" && input.navigaTUM {
		if lat, lon, err := parsePin(raw); err == nil {
			input.Latitude, input.Longitude = null.FloatFrom(lat), null.FloatFrom(lon)
		} else {
			input.pinText = raw
		}
	}
	previous, previousFocus := input.Image, input.ImageFocus
	input.Image = strings.TrimSpace(form.Get("image"))
	input.ImageFocus, input.ImageAuthor = "", ""
	if input.Image != "" {
		input.ImageFocus = strings.TrimSpace(form.Get("image_focus"))
		// The editor sends no marker crop for events that skip NavigaTUM.
		if input.ImageFocus == "" && input.Image == previous {
			input.ImageFocus = previousFocus
		}
		input.ImageAuthor = strings.TrimSpace(form.Get("image_author"))
	}
}

// parsePin reads "latitude, longitude", as map apps copy it, rounded to six
// decimals (about 10 cm).
func parsePin(raw string) (lat, lon float64, err error) {
	errPin := errors.New("place the map pin again, or enter coordinates as latitude, longitude (for example 48.149030, 11.567350)")
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) })
	if len(fields) != 2 {
		return 0, 0, errPin
	}
	lat, errLat := strconv.ParseFloat(fields[0], 64)
	lon, errLon := strconv.ParseFloat(fields[1], 64)
	// The range checks also reject NaN.
	if errLat != nil || errLon != nil || !(lat >= -90 && lat <= 90) || !(lon >= -180 && lon <= 180) {
		return 0, 0, errPin
	}
	return math.Round(lat*1e6) / 1e6, math.Round(lon*1e6) / 1e6, nil
}

func formatPin(lat, lon float64) string {
	return strconv.FormatFloat(lat, 'f', 6, 64) + ", " + strconv.FormatFloat(lon, 'f', 6, 64)
}

// Pin is the editor's pin field: the coordinates, or the text that did not parse.
func (input eventInput) Pin() string {
	if input.pinText != "" {
		return input.pinText
	}
	if input.Latitude.Valid && input.Longitude.Valid {
		return formatPin(input.Latitude.Float64, input.Longitude.Float64)
	}
	return ""
}

// NavigaTUM reports whether the editor ticks "Publish to NavigaTUM".
func (input eventInput) NavigaTUM() bool {
	return input.navigaTUM || input.Pin() != ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeClock(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	meridiem := ""
	if strings.HasSuffix(lower, "am") {
		meridiem = "am"
		lower = strings.TrimSpace(lower[:len(lower)-2])
	} else if strings.HasSuffix(lower, "pm") {
		meridiem = "pm"
		lower = strings.TrimSpace(lower[:len(lower)-2])
	}

	var hourStr, minStr string
	switch {
	case strings.Contains(lower, ":"):
		var ok bool
		hourStr, minStr, ok = strings.Cut(lower, ":")
		if !ok || strings.Contains(minStr, ":") || len(minStr) != 2 || len(hourStr) < 1 || len(hourStr) > 2 {
			return trimmed
		}
	case strings.Contains(lower, "."):
		var ok bool
		hourStr, minStr, ok = strings.Cut(lower, ".")
		if !ok || strings.Contains(minStr, ".") || len(minStr) != 2 || len(hourStr) < 1 || len(hourStr) > 2 {
			return trimmed
		}
	case len(lower) == 1 || len(lower) == 2:
		hourStr, minStr = lower, "00"
	case len(lower) == 3:
		hourStr, minStr = lower[:1], lower[1:]
	case len(lower) == 4:
		hourStr, minStr = lower[:2], lower[2:]
	default:
		return trimmed
	}

	if !isDigits(hourStr) || !isDigits(minStr) {
		return trimmed
	}
	hour, err := strconv.Atoi(hourStr)
	if err != nil {
		return trimmed
	}
	minute, err := strconv.Atoi(minStr)
	if err != nil || minute < 0 || minute > 59 {
		return trimmed
	}
	if meridiem != "" {
		if hour < 1 || hour > 12 {
			return trimmed
		}
		if meridiem == "am" && hour == 12 {
			hour = 0
		} else if meridiem == "pm" && hour != 12 {
			hour += 12
		}
	} else if hour < 0 || hour > 23 {
		return trimmed
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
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
	if input.pinText != "" {
		_, _, err := parsePin(input.pinText)
		return event, err
	}
	if input.Latitude.Valid && input.Longitude.Valid {
		event.Latitude, event.Longitude = input.Latitude, input.Longitude
	} else if input.navigaTUM {
		return event, errors.New("place the map pin, or untick “Publish to NavigaTUM”")
	}
	if event.ImageAuthor, event.ImageFocus, err = input.eventImageFields(); err != nil {
		return event, err
	}
	if input.Image != "" {
		// Previews show the image from its path; attachEventImage resolves the row before saving.
		dir, name := path.Split(input.Image)
		event.File = &model.File{Path: dir, Name: name, Downloaded: null.BoolFrom(true)}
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

// editableEventColumns are written on every edit, zero values included, so
// fields can be cleared.
var editableEventColumns = []string{
	"title", "description", "organizer", "location", "link",
	"title_en", "description_en", "organizer_en", "location_en", "link_en",
	"starts_at", "ends_at", "date_only", "latitude", "longitude",
	"file", "image_author", "image_focus", "published",
}

func (s *server) saveEvent(tx *gorm.DB, subject, revision string, input eventInput, event *model.Event) error {
	if event.ID == 0 {
		if err := attachEventImage(tx, input, nil, event); err != nil {
			return err
		}
		if err := tx.Omit(clause.Associations).Create(event).Error; err != nil {
			return err
		}
		return recordChange(tx, subject, eventCreated, eventChange{After: s.eventInput(*event)})
	}
	var current model.Event
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("File").First(&current, event.ID).Error; err != nil {
		return err
	}
	if current.SourceID.Valid {
		return errEventOrigin
	}
	before := s.eventInput(current)
	if before.revision() != revision {
		return errStaleEvent
	}
	if err := attachEventImage(tx, input, current.File, event); err != nil {
		return err
	}
	if err := tx.Model(&current).Select(editableEventColumns).Omit(clause.Associations).Updates(event).Error; err != nil {
		return err
	}
	return recordChange(tx, subject, eventUpdated, eventChange{Before: before, After: s.eventInput(*event)})
}
