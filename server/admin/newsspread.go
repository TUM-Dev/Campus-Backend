package admin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/internal/newsspread"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Slide layouts with an image. An empty Slide is a text-only slide.
const (
	slideLarge = "large"
	slideSmall = "small"
)

var (
	errEventNotPublished = errors.New("publish this event before sending it to TUM Infoscreens")
	errNewsSpreadExists  = errors.New("this event has already been published to TUM Infoscreens")
)

type (
	newsSpreadPublisher interface {
		Enabled() bool
		PublishSlide(ctx context.Context, req newsspread.CreateMeldungRequest, imgFilename string, imgReader io.Reader) (*newsspread.CreatedNewsitem, error)
	}

	defaultNewsSpreadPublisher struct{ cfg newsspread.Config }
)

func (p defaultNewsSpreadPublisher) Enabled() bool { return p.cfg.Enabled() }

func (p defaultNewsSpreadPublisher) PublishSlide(ctx context.Context, req newsspread.CreateMeldungRequest, imgFilename string, imgReader io.Reader) (*newsspread.CreatedNewsitem, error) {
	client, err := newsspread.New(p.cfg, nil)
	if err != nil {
		return nil, err
	}
	return client.PublishSlide(ctx, req, imgFilename, imgReader)
}

type infoscreenInput struct {
	Enabled   bool     `json:"enabled"`
	Campuses  []string `json:"campuses,omitempty"`
	ShowFrom  string   `json:"show_from,omitempty"`
	ShowUntil string   `json:"show_until,omitempty"`
	Link      string   `json:"link,omitempty"`
	// The slide shows the event image, cropped at SlideFocus (0 to 1000).
	Slide      string `json:"slide,omitempty"`
	SlideFocus int    `json:"slide_focus,omitempty"`
}

// slideImage is the size of the slide's image, or nil for a text-only slide.
func (i *infoscreenInput) slideImage() *newsspread.ImageInfo {
	if i == nil {
		return nil
	}
	switch i.Slide {
	case slideLarge:
		return &newsspread.ImageInfo{Width: newsspread.LargeImageWidth, Height: newsspread.SlideImageHeight}
	case slideSmall:
		return &newsspread.ImageInfo{Width: newsspread.SmallImageWidth, Height: newsspread.SlideImageHeight}
	}
	return nil
}

// SlideLayout is the layout the editors preselect: large, unless the club
// chose another one for its image.
func (input eventInput) SlideLayout() string {
	if input.Infoscreen == nil || input.Image == "" {
		return slideLarge
	}
	return input.Infoscreen.Slide
}

func (input eventInput) SlideFocus() int {
	if input.Infoscreen == nil || input.Image == "" {
		return model.EventImageFocusMax / 2
	}
	return input.Infoscreen.SlideFocus
}

func (i *infoscreenInput) HasCampus(code string) bool {
	if i == nil || len(i.Campuses) == 0 {
		return true
	}
	for _, c := range i.Campuses {
		if c == code {
			return true
		}
	}
	return false
}

func (i *infoscreenInput) CampusesLabel() string {
	if i == nil || len(i.Campuses) == 0 {
		return "All campuses (24 displays)"
	}
	names := map[string]string{"mu": "Munich", "ga": "Garching", "fs": "Weihenstephan", "hn": "Heilbronn"}
	out := make([]string, 0, len(i.Campuses))
	for _, code := range i.Campuses {
		out = append(out, cmp.Or(names[code], code))
	}
	return strings.Join(out, ", ")
}

func (i *infoscreenInput) TemplateLabel() string {
	size := i.slideImage()
	if size == nil {
		return "Text only"
	}
	if i.Slide == slideSmall {
		return fmt.Sprintf("Small image (%d×%d)", size.Width, size.Height)
	}
	return fmt.Sprintf("Large image (%d×%d)", size.Width, size.Height)
}

func (s *server) newsSpreadEnabled() bool { return s.newsSpread != nil && s.newsSpread.Enabled() }

func parseInfoscreenCampuses(raw []string) ([]string, error) {
	allowed := map[string]bool{"mu": true, "ga": true, "fs": true, "hn": true}
	seen := make(map[string]bool)
	var out []string
	for _, item := range raw {
		code := strings.ToLower(strings.TrimSpace(item))
		if code == "" || seen[code] {
			continue
		}
		if !allowed[code] {
			return nil, errors.New("select valid Infoscreen campuses")
		}
		seen[code] = true
		out = append(out, code)
	}
	return out, nil
}

func validateOptionalDate(raw, label string) (string, error) {
	val := strings.TrimSpace(raw)
	if val != "" {
		if _, err := time.Parse("2006-01-02", val); err != nil {
			return "", fmt.Errorf("enter a valid %s date", label)
		}
	}
	return val, nil
}

func readInfoscreenOptions(r *http.Request, forceEnabled bool) (*infoscreenInput, error) {
	if !forceEnabled && r.PostForm.Get("infoscreen_enabled") != "on" {
		return nil, nil
	}
	campuses, err := parseInfoscreenCampuses(r.PostForm["infoscreen_campuses"])
	if err != nil {
		return nil, err
	}
	switch len(campuses) {
	case 0:
		return nil, errors.New("choose at least one Infoscreen campus")
	case len(newsspread.CampusMixes):
		campuses = nil // all campuses
	}
	showFrom, err := validateOptionalDate(r.PostForm.Get("infoscreen_show_from"), "Infoscreen start")
	if err != nil {
		return nil, err
	}
	showUntil, err := validateOptionalDate(r.PostForm.Get("infoscreen_show_until"), "Infoscreen end")
	if err != nil {
		return nil, err
	}
	if showFrom != "" && showUntil != "" && showUntil < showFrom {
		return nil, errors.New("choose an Infoscreen end date on or after the start date")
	}
	slide := r.PostForm.Get("infoscreen_slide")
	if slide != "" && slide != slideLarge && slide != slideSmall {
		return nil, errors.New("choose an Infoscreen slide layout")
	}
	focus, ok := parseImageFocus(r.PostForm.Get("infoscreen_slide_focus"))
	if !ok {
		return nil, errors.New("choose the Infoscreen slide crop again")
	}
	link := newsspread.FormatDisplayLink(r.PostForm.Get("infoscreen_link"))
	if err := newsspread.ValidateDisplayLink(link); err != nil {
		return nil, errors.New("enter a short Infoscreen link of fewer than 40 characters without spaces")
	}
	return &infoscreenInput{Enabled: true, Campuses: campuses, ShowFrom: showFrom, ShowUntil: showUntil, Link: link, Slide: slide, SlideFocus: focus}, nil
}

func (s *server) buildNewsSpreadRequest(ev model.Event, in *infoscreenInput) (newsspread.CreateMeldungRequest, error) {
	var campuses []string
	if in != nil {
		campuses = in.Campuses
	}
	mixes, err := newsspread.ResolveCampusMixes(campuses)
	if err != nil {
		return newsspread.CreateMeldungRequest{}, err
	}
	title := cmp.Or(ev.Title, ev.TitleEN.String)
	parts := []string{s.eventView(ev).When}
	if loc := cmp.Or(ev.Location.String, ev.LocationEN.String); loc != "" {
		parts = append(parts, loc)
	}
	if org := cmp.Or(ev.Organizer.String, ev.OrganizerEN.String); org != "" {
		parts = append(parts, org)
	}
	infotext := strings.Join(parts, " · ")
	if desc := strings.TrimSpace(cmp.Or(ev.Description, ev.DescriptionEN.String)); desc != "" {
		infotext += "\n\n" + desc
	}
	slide := in.slideImage()
	link := ""
	if in != nil && in.Link != "" {
		link = newsspread.FormatDisplayLink(in.Link)
		if err := newsspread.ValidateDisplayLink(link); err != nil {
			return newsspread.CreateMeldungRequest{}, err
		}
	} else if cand := newsspread.FormatDisplayLink(cmp.Or(ev.Link.String, ev.LinkEN.String)); newsspread.ValidateDisplayLink(cand) == nil {
		link = cand
	}
	req := newsspread.CreateMeldungRequest{
		Title: title, SlideTitle: title, Infotext: infotext, Link: link,
		TemplateID:    newsspread.RecommendedMeldungTemplate(slide),
		PublishModeID: newsspread.PublishModeActive, ChannelMixIDs: mixes,
		Note: fmt.Sprintf("Campus-Backend event #%d", ev.ID),
	}
	if slide != nil {
		req.Copyright = ev.ImageAuthor.String
	}
	if in != nil {
		if in.ShowFrom != "" {
			req.PublishOn = in.ShowFrom + " 00:00:00"
		}
		if in.ShowUntil != "" {
			req.UnpublishOn = in.ShowUntil + " 23:59:59"
		}
	}
	return req, nil
}

func (s *server) publishEventToNewsSpread(ctx context.Context, subject string, eventID int64, in *infoscreenInput) (*newsspread.CreatedNewsitem, error) {
	if !s.newsSpreadEnabled() {
		return nil, errors.New("TUM NewsSpread is not configured")
	}
	db := s.db.WithContext(ctx)
	var ev model.Event
	if err := db.Preload("File").First(&ev, eventID).Error; err != nil {
		return nil, err
	}
	if ev.SourceID.Valid {
		return nil, errEventOrigin
	}
	if !ev.Published {
		return nil, errEventNotPublished
	}
	if ev.NewsSpreadID.Valid {
		return nil, errNewsSpreadExists
	}
	if in != nil && ev.File == nil {
		in.Slide = ""
	}
	req, err := s.buildNewsSpreadRequest(ev, in)
	if err != nil {
		return nil, err
	}
	var imgReader io.Reader
	var imgName string
	if size := in.slideImage(); size != nil {
		slide, err := eventSlideImage(ev.File, size.Width, size.Height, int64(in.SlideFocus))
		if err != nil {
			return nil, fmt.Errorf("crop infoscreen slide: %w", err)
		}
		imgReader, imgName = slide, fmt.Sprintf("event-%d.jpg", ev.ID)
	}
	created, err := s.newsSpread.PublishSlide(ctx, req, imgName, imgReader)
	if err != nil {
		return nil, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		var current model.Event
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, eventID).Error; err != nil {
			return err
		}
		if current.NewsSpreadID.Valid {
			return errNewsSpreadExists
		}
		before := s.eventInput(current)
		if err := tx.Model(&current).Updates(map[string]any{"newsspread_id": null.IntFrom(int64(created.ID)), "newsspread_url": null.NewString(created.EditURL, created.EditURL != "")}).Error; err != nil {
			return err
		}
		after := s.eventInput(current)
		after.Infoscreen = in
		return recordChange(tx, subject, eventNewsSpreadPublished, eventChange{Before: before, After: after})
	})
	return created, err
}

func (s *server) publishEventNewsSpread(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	if !s.newsSpreadEnabled() {
		http.Error(w, "TUM NewsSpread is not configured.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "Invalid event ID.", http.StatusBadRequest)
		return
	}
	in, err := readInfoscreenOptions(r, true)
	if err != nil {
		http.Error(w, "Please "+err.Error()+".", http.StatusBadRequest)
		return
	}
	_, err = s.publishEventToNewsSpread(r.Context(), session.Subject, id, in)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Event not found.", http.StatusNotFound)
	case errors.Is(err, errEventOrigin), errors.Is(err, errEventNotPublished), errors.Is(err, errNewsSpreadExists):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		log.WithError(err).WithField("event_id", id).Error("publish event to TUM NewsSpread failed")
		http.Redirect(w, r, fmt.Sprintf("/events/%d?newsspread_error=1", id), http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("/events/%d?newsspread=1", id), http.StatusSeeOther)
	}
}
