package admin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/internal/newsspread"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxInfoscreenImageBytes = 10 << 20
	maxInfoscreenFormBytes  = 12 << 20
)

var (
	reInfoscreenFilename = regexp.MustCompile(`^[0-9a-f]{32}\.(png|jpg)$`)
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
	Enabled     bool     `json:"enabled"`
	Campuses    []string `json:"campuses,omitempty"`
	ShowFrom    string   `json:"show_from,omitempty"`
	ShowUntil   string   `json:"show_until,omitempty"`
	Copyright   string   `json:"copyright,omitempty"`
	Link        string   `json:"link,omitempty"`
	ImageFile   string   `json:"image_file,omitempty"`
	ImageWidth  int      `json:"image_width,omitempty"`
	ImageHeight int      `json:"image_height,omitempty"`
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
	if i == nil || i.ImageFile == "" {
		return "Text only"
	}
	if newsspread.RecommendedMeldungTemplate(&newsspread.ImageInfo{Width: i.ImageWidth, Height: i.ImageHeight}) == newsspread.TemplateMeldungSmallImg {
		return fmt.Sprintf("Small image (%d×%d)", i.ImageWidth, i.ImageHeight)
	}
	return fmt.Sprintf("Large image (%d×%d)", i.ImageWidth, i.ImageHeight)
}

func (s *server) newsSpreadEnabled() bool { return s.newsSpread != nil && s.newsSpread.Enabled() }
func infoscreenStorageDir() string        { return filepath.Join(cron.StorageDir, "infoscreen") }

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
	copyright := strings.TrimSpace(r.PostForm.Get("infoscreen_copyright"))
	if utf8.RuneCountInString(copyright) > 255 {
		return nil, errors.New("shorten the Infoscreen copyright notice to 255 characters or fewer")
	}
	link := newsspread.FormatDisplayLink(r.PostForm.Get("infoscreen_link"))
	if err := newsspread.ValidateDisplayLink(link); err != nil {
		return nil, errors.New("enter a short Infoscreen link of fewer than 40 characters without spaces")
	}
	return &infoscreenInput{Enabled: true, Campuses: campuses, ShowFrom: showFrom, ShowUntil: showUntil, Copyright: copyright, Link: link}, nil
}

func readInfoscreenForm(r *http.Request, prev *infoscreenInput, forceEnabled bool) (*infoscreenInput, error) {
	in, err := readInfoscreenOptions(r, forceEnabled)
	if err != nil || in == nil {
		return in, err
	}
	if prev != nil && r.PostForm.Get("infoscreen_remove_image") != "on" && reInfoscreenFilename.MatchString(prev.ImageFile) {
		in.ImageFile, in.ImageWidth, in.ImageHeight = prev.ImageFile, prev.ImageWidth, prev.ImageHeight
	}
	if r.MultipartForm != nil && len(r.MultipartForm.File["infoscreen_image"]) > 0 {
		var err error
		if in.ImageFile, in.ImageWidth, in.ImageHeight, err = saveInfoscreenUpload(r.MultipartForm.File["infoscreen_image"][0]); err != nil {
			return nil, err
		}
	}
	return in, nil
}

func saveInfoscreenUpload(hdr *multipart.FileHeader) (string, int, int, error) {
	if hdr.Size > maxInfoscreenImageBytes {
		return "", 0, 0, errors.New("upload an Infoscreen image of 10 MiB or smaller")
	}
	f, err := hdr.Open()
	if err != nil {
		return "", 0, 0, errors.New("read the uploaded Infoscreen image")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxInfoscreenImageBytes+1))
	if err != nil || len(data) > maxInfoscreenImageBytes {
		return "", 0, 0, errors.New("upload an Infoscreen image of 10 MiB or smaller")
	}
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg"}[http.DetectContentType(data)]
	if ext == "" {
		return "", 0, 0, errors.New("upload a PNG or JPEG Infoscreen image")
	}
	info, err := newsspread.InspectImage(bytes.NewReader(data))
	if err != nil || info.Width <= 0 || info.Height <= 0 {
		return "", 0, 0, errors.New("upload a valid PNG or JPEG Infoscreen image")
	}
	if err := newsspread.ValidateSlideImage(info); err != nil {
		return "", 0, 0, fmt.Errorf("upload an Infoscreen image of exactly 922×1080 or 384×1080 pixels (got %d×%d)", info.Width, info.Height)
	}
	var randBytes [16]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return "", 0, 0, fmt.Errorf("generate infoscreen filename: %w", err)
	}
	name, dir := hex.EncodeToString(randBytes[:])+ext, infoscreenStorageDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, 0, fmt.Errorf("create infoscreen directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		return "", 0, 0, fmt.Errorf("save infoscreen image: %w", err)
	}
	return name, info.Width, info.Height, nil
}

func serveInfoscreenFile(w http.ResponseWriter, r *http.Request, name string) {
	if !reInfoscreenFilename.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	fullPath := filepath.Join(infoscreenStorageDir(), name)
	if _, err := os.Stat(fullPath); errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		http.Error(w, "Could not load image.", http.StatusInternalServerError)
		return
	}
	ct := "image/jpeg"
	if strings.HasSuffix(name, ".png") {
		ct = "image/png"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, fullPath)
}

func (s *server) adminInfoscreenImage(w http.ResponseWriter, r *http.Request, _ model.AdminSession) {
	serveInfoscreenFile(w, r, r.PathValue("file"))
}

func (s *server) clubInfoscreenImage(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	name := r.PathValue("file")
	if !reInfoscreenFilename.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	var payloads []string
	if err := s.db.WithContext(r.Context()).Model(&model.ModerationRequest{}).
		Where("club_id = ? AND kind IN ? AND payload LIKE ?", club.ID,
			[]string{model.ModerationKindEventCreate, model.ModerationKindEventUpdate},
			"%"+name+"%").
		Pluck("payload", &payloads).Error; err != nil {
		s.internalError(w, err)
		return
	}
	for _, raw := range payloads {
		var in eventInput
		if json.Unmarshal([]byte(raw), &in) == nil && in.Infoscreen != nil && in.Infoscreen.ImageFile == name {
			serveInfoscreenFile(w, r, name)
			return
		}
	}
	http.NotFound(w, r)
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
	var imgInfo *newsspread.ImageInfo
	if in != nil && in.ImageFile != "" {
		imgInfo = &newsspread.ImageInfo{Width: in.ImageWidth, Height: in.ImageHeight}
	}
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
		TemplateID:    newsspread.RecommendedMeldungTemplate(imgInfo),
		PublishModeID: newsspread.PublishModeActive, ChannelMixIDs: mixes,
		Note: fmt.Sprintf("Campus-Backend event #%d", ev.ID),
	}
	if in != nil {
		req.Copyright = in.Copyright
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
	if err := db.First(&ev, eventID).Error; err != nil {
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
	req, err := s.buildNewsSpreadRequest(ev, in)
	if err != nil {
		return nil, err
	}
	var imgReader io.Reader
	var imgName string
	if in != nil && in.ImageFile != "" {
		if !reInfoscreenFilename.MatchString(in.ImageFile) {
			return nil, errors.New("invalid Infoscreen image reference")
		}
		f, err := os.Open(filepath.Join(infoscreenStorageDir(), in.ImageFile))
		if err != nil {
			return nil, fmt.Errorf("open infoscreen image: %w", err)
		}
		defer func() { _ = f.Close() }()
		imgReader, imgName = f, in.ImageFile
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
	in, err := readInfoscreenForm(r, nil, true)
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
