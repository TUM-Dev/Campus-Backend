package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type clubPage struct {
	page
	Club     model.ClubAccount
	Clubs    []model.ClubAccount
	IsAdmin  bool
	AdminURL string
}

type clubPickerPage struct {
	page
	Clubs    []model.ClubAccount
	IsAdmin  bool
	AdminURL string
}

type clubEventSubmission struct {
	model.ModerationRequest
	Title       string
	When        string
	StatusLabel string
	StatusClass string
	KindLabel   string
	CanEdit     bool
	CanClone    bool
	CanWithdraw bool
}

func moderationStatusLabel(status string) string {
	switch status {
	case model.ModerationStatusDraft:
		return "Draft"
	case model.ModerationStatusPending:
		return "Pending review"
	case model.ModerationStatusApproved:
		return "Approved"
	case model.ModerationStatusRejected:
		return "Rejected"
	case model.ModerationStatusWithdrawn:
		return "Withdrawn"
	default:
		return status
	}
}

func moderationStatusClass(status string) string {
	switch status {
	case model.ModerationStatusPending:
		return "badge-pending"
	case model.ModerationStatusApproved:
		return "badge-added"
	case model.ModerationStatusRejected:
		return "badge-removed"
	default:
		return ""
	}
}

func moderationKindLabel(kind string) string {
	switch kind {
	case model.ModerationKindEventCreate:
		return "New event"
	case model.ModerationKindEventUpdate:
		return "Event edit"
	case model.ModerationKindFeedCreate:
		return "New feed"
	case model.ModerationKindFeedUpdate:
		return "Feed edit"
	default:
		return kind
	}
}

type clubEventsPage struct {
	clubPage
	Submissions []clubEventSubmission
	Events      []eventView
}

type clubEventEditorPage struct {
	clubPage
	Input       eventInput
	Locations   []eventLocation
	Preview     *eventView
	ActionURL   string
	BackURL     string
	Status      string
	StatusLabel string
	StatusClass string
	ReviewNote  string
	Error       string
	Saved       bool
	AllowDraft  bool
	IsLiveEdit  bool
	ClonedFrom  string

	NewsSpreadEnabled bool
}

// clubEventFromInput validates a club's form like approval will, so a stale
// image reference is reported to the club instead of the reviewer.
func (s *server) clubEventFromInput(ctx context.Context, input eventInput, current *model.File) (model.Event, error) {
	event, err := input.event(s.eventZone)
	if err != nil {
		return event, err
	}
	_, err = resolveEventImage(s.db.WithContext(ctx), input, current)
	if err != nil && !errors.Is(err, errEventImageMissing) {
		// Callers show the error to the club, so keep database errors in the log.
		log.WithError(err).Error("checking event image failed")
		err = errors.New("submit again; the image could not be checked")
	}
	return event, err
}

func (s *server) clubReadEventForm(r *http.Request, in *eventInput, prev *infoscreenInput, nsEnabled bool, current *model.File) (model.Event, error) {
	in.readForm(r.PostForm)
	var infoErr error
	if nsEnabled {
		in.Infoscreen, infoErr = readInfoscreenForm(r, prev, false)
	}
	ev, err := s.clubEventFromInput(r.Context(), *in, current)
	if err == nil {
		err = infoErr
	}
	return ev, err
}

func (s *server) clubLoginPage(w http.ResponseWriter, _ *http.Request) {
	s.render(w, "club-login", loginView{SAML: s.saml != nil})
}

func (s *server) clubHome(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	if len(session.ClubIDs) == 1 {
		http.Redirect(w, r, fmt.Sprintf("/%d/events", session.ClubIDs[0]), http.StatusSeeOther)
		return
	}
	var clubs []model.ClubAccount
	if err := s.db.WithContext(r.Context()).Where("id IN ?", session.ClubIDs).
		Order("name ASC, id ASC").Find(&clubs).Error; err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, "club-picker", clubPickerPage{
		page:     basePage("Choose club", "events", session),
		Clubs:    clubs,
		IsAdmin:  session.IsAdmin,
		AdminURL: s.cfg.BaseURL + "/",
	})
}

func (s *server) resolveClub(w http.ResponseWriter, r *http.Request, session model.AdminSession) (model.ClubAccount, []model.ClubAccount, bool) {
	clubID, err := strconv.ParseUint(r.PathValue("clubID"), 10, 64)
	if err != nil || clubID == 0 {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return model.ClubAccount{}, nil, false
	}
	if !hasClub(session, clubID) {
		http.Error(w, "Club access denied.", http.StatusForbidden)
		return model.ClubAccount{}, nil, false
	}
	var clubs []model.ClubAccount
	if err := s.db.WithContext(r.Context()).Where("id IN ?", session.ClubIDs).
		Order("name ASC, id ASC").Find(&clubs).Error; err != nil {
		s.internalError(w, err)
		return model.ClubAccount{}, nil, false
	}
	for _, club := range clubs {
		if club.ID == clubID {
			return club, clubs, true
		}
	}
	http.Error(w, "Club not found.", http.StatusNotFound)
	return model.ClubAccount{}, nil, false
}

func (s *server) newClubPage(title, nav string, session model.AdminSession, club model.ClubAccount, clubs []model.ClubAccount) clubPage {
	return clubPage{
		page:     basePage(title, nav, session),
		Club:     club,
		Clubs:    clubs,
		IsAdmin:  session.IsAdmin,
		AdminURL: s.cfg.BaseURL + "/",
	}
}

func (s *server) clubEvents(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, clubs, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	db := s.db.WithContext(r.Context())
	var requests []model.ModerationRequest
	if err := db.Where("club_id = ? AND kind IN ?", club.ID, []string{model.ModerationKindEventCreate, model.ModerationKindEventUpdate}).
		Order("updated_at DESC, id DESC").Limit(100).Find(&requests).Error; err != nil {
		s.internalError(w, err)
		return
	}
	submissions := make([]clubEventSubmission, 0, len(requests))
	for _, req := range requests {
		sub := clubEventSubmission{
			ModerationRequest: req,
			StatusLabel:       moderationStatusLabel(req.Status),
			StatusClass:       moderationStatusClass(req.Status),
			KindLabel:         moderationKindLabel(req.Kind),
			CanEdit:           req.Status == model.ModerationStatusDraft || req.Status == model.ModerationStatusPending || req.Status == model.ModerationStatusRejected,
			CanWithdraw:       req.Status == model.ModerationStatusDraft || req.Status == model.ModerationStatusPending || req.Status == model.ModerationStatusRejected,
		}
		var input eventInput
		if err := json.Unmarshal([]byte(req.Payload), &input); err == nil {
			sub.CanClone = true
			sub.Title = cmp.Or(input.Title, input.English.Title, "(Untitled event)")
			if event, err := input.event(s.eventZone); err == nil {
				sub.When = s.eventView(event).When
			}
		} else {
			sub.Title = "(Invalid submission)"
		}
		submissions = append(submissions, sub)
	}
	var events []model.Event
	if err := db.Preload("File").Where("club_id = ? AND source_id IS NULL", club.ID).
		Order("starts_at DESC, id DESC").Limit(100).Find(&events).Error; err != nil {
		s.internalError(w, err)
		return
	}
	views := make([]eventView, 0, len(events))
	for _, event := range events {
		views = append(views, s.eventView(event))
	}
	s.render(w, "club-events", clubEventsPage{
		clubPage:    s.newClubPage(club.Name+" events", "events", session, club, clubs),
		Submissions: submissions,
		Events:      views,
	})
}

func (s *server) clubNewEvent(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, clubs, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	data := clubEventEditorPage{
		clubPage:   s.newClubPage("New event", "events", session, club, clubs),
		ActionURL:  fmt.Sprintf("/%d/events/new", club.ID),
		BackURL:    fmt.Sprintf("/%d/events", club.ID),
		AllowDraft: true,

		NewsSpreadEnabled: s.newsSpreadEnabled(),
	}
	data.Input.Organizer = club.Name
	data.Input.English.Organizer = club.Name
	if r.Method == http.MethodGet {
		data.Input.StartDate = time.Now().In(s.eventZone).Format(time.DateOnly)
	}

	if r.Method == http.MethodGet {
		if !s.loadClonedClubEvent(w, r, club.ID, &data) {
			return
		}
	}

	status := http.StatusOK
	if r.Method == http.MethodPost {
		action := r.PostForm.Get("action")
		if action != "preview" && action != "draft" && action != "submit" {
			http.Error(w, "Choose an event action.", http.StatusBadRequest)
			return
		}
		event, err := s.clubReadEventForm(r, &data.Input, nil, data.NewsSpreadEnabled, nil)
		switch {
		case err != nil:
			status, data.Error = http.StatusBadRequest, "Please "+err.Error()+"."
		case action == "preview":
			preview := s.eventView(event)
			data.Preview = &preview
		default:
			payload, err := json.Marshal(data.Input)
			if err != nil {
				s.internalError(w, err)
				return
			}
			now := time.Now().UTC()
			req := model.ModerationRequest{
				ClubID:      club.ID,
				Kind:        model.ModerationKindEventCreate,
				Status:      model.ModerationStatusDraft,
				Payload:     string(payload),
				SubmittedBy: session.Subject,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if action == "submit" {
				req.Status = model.ModerationStatusPending
				req.SubmittedAt = null.TimeFrom(now)
			}
			if err := s.db.WithContext(r.Context()).Create(&req).Error; err != nil {
				s.internalError(w, err)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/%d/event-submissions/%d?saved=1", club.ID, req.ID), http.StatusSeeOther)
			return
		}
	}
	locations, err := s.eventLocations(r.Context(), club.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	data.Locations = locations
	s.renderStatus(w, status, "club-event-editor", data)
}

func (s *server) loadClonedClubEvent(w http.ResponseWriter, r *http.Request, clubID uint64, data *clubEventEditorPage) bool {
	fromEvent := r.URL.Query().Get("from_event")
	fromSub := r.URL.Query().Get("from_submission")
	if fromEvent == "" && fromSub == "" {
		return true
	}
	if fromEvent != "" && fromSub != "" {
		http.Error(w, "Choose at most one event or submission to clone.", http.StatusBadRequest)
		return false
	}

	db := s.db.WithContext(r.Context())
	var cloned eventInput
	if fromEvent != "" {
		eventID, err := strconv.ParseInt(fromEvent, 10, 64)
		if err != nil || eventID <= 0 {
			http.Error(w, "Invalid event ID.", http.StatusBadRequest)
			return false
		}
		var event model.Event
		if err := db.Preload("File").Where("id = ? AND club_id = ? AND source_id IS NULL", eventID, clubID).First(&event).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				http.Error(w, "Event not found.", http.StatusNotFound)
				return false
			}
			s.internalError(w, err)
			return false
		}
		cloned = s.eventInput(event)
	} else {
		reqID, err := strconv.ParseUint(fromSub, 10, 64)
		if err != nil || reqID == 0 {
			http.Error(w, "Invalid submission ID.", http.StatusBadRequest)
			return false
		}
		var req model.ModerationRequest
		if err := db.Where("id = ? AND club_id = ? AND kind IN ?", reqID, clubID,
			[]string{model.ModerationKindEventCreate, model.ModerationKindEventUpdate}).First(&req).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				http.Error(w, "Submission not found.", http.StatusNotFound)
				return false
			}
			s.internalError(w, err)
			return false
		}
		if err := json.Unmarshal([]byte(req.Payload), &cloned); err != nil {
			s.internalError(w, err)
			return false
		}
	}

	data.ClonedFrom = cmp.Or(cloned.Title, cloned.English.Title, "(Untitled event)")
	cloned.ID = 0
	cloned.Published = false
	cloned.StartDate = ""
	cloned.EndDate = ""
	cloned.Infoscreen = nil
	data.Input = cloned
	return true
}

func (s *server) clubEditSubmission(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, clubs, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	reqID, err := strconv.ParseUint(r.PathValue("reqID"), 10, 64)
	if err != nil || reqID == 0 {
		http.Error(w, "Invalid submission ID.", http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var req model.ModerationRequest
	if err := db.Where("id = ? AND club_id = ? AND kind IN ?", reqID, club.ID,
		[]string{model.ModerationKindEventCreate, model.ModerationKindEventUpdate}).First(&req).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			http.Error(w, "Submission not found.", http.StatusNotFound)
			return
		}
		s.internalError(w, err)
		return
	}
	var input eventInput
	if err := json.Unmarshal([]byte(req.Payload), &input); err != nil {
		s.internalError(w, err)
		return
	}
	data := clubEventEditorPage{
		clubPage:    s.newClubPage("Edit event submission", "events", session, club, clubs),
		Input:       input,
		ActionURL:   fmt.Sprintf("/%d/event-submissions/%d", club.ID, req.ID),
		BackURL:     fmt.Sprintf("/%d/events", club.ID),
		Status:      req.Status,
		StatusLabel: moderationStatusLabel(req.Status),
		StatusClass: moderationStatusClass(req.Status),
		ReviewNote:  req.ReviewNote,
		Saved:       r.Method == http.MethodGet && r.URL.Query().Get("saved") == "1",
		AllowDraft:  req.Kind == model.ModerationKindEventCreate,
		IsLiveEdit:  req.Kind == model.ModerationKindEventUpdate,

		NewsSpreadEnabled: s.newsSpreadEnabled(),
	}
	if event, err := input.event(s.eventZone); err == nil {
		preview := s.eventView(event)
		data.Preview = &preview
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		if req.Status != model.ModerationStatusDraft && req.Status != model.ModerationStatusPending && req.Status != model.ModerationStatusRejected {
			http.Error(w, "This submission can no longer be edited.", http.StatusConflict)
			return
		}
		action := r.PostForm.Get("action")
		if action != "preview" && action != "submit" && (action != "draft" || !data.AllowDraft) {
			http.Error(w, "Choose an event action.", http.StatusBadRequest)
			return
		}
		var current *model.File
		if req.TargetEventID.Valid {
			var target model.Event
			if err := db.Preload("File").First(&target, req.TargetEventID.Int64).Error; err == nil {
				current = target.File
			}
		}
		event, err := s.clubReadEventForm(r, &data.Input, data.Input.Infoscreen, data.NewsSpreadEnabled, current)
		switch {
		case err != nil:
			data.Preview = nil
			status, data.Error = http.StatusBadRequest, "Please "+err.Error()+"."
		case action == "preview":
			preview := s.eventView(event)
			data.Preview = &preview
		default:
			payload, err := json.Marshal(data.Input)
			if err != nil {
				s.internalError(w, err)
				return
			}
			now := time.Now().UTC()
			updates := map[string]any{"payload": string(payload), "submitted_by": session.Subject, "updated_at": now}
			if action == "draft" {
				updates["status"] = model.ModerationStatusDraft
			} else {
				updates["status"] = model.ModerationStatusPending
				updates["submitted_at"] = null.TimeFrom(now)
				updates["notified_at"] = nil
				updates["reviewed_by"] = ""
				updates["reviewed_at"] = nil
				updates["review_note"] = ""
			}
			result := db.Model(&model.ModerationRequest{}).
				Where("id = ? AND club_id = ? AND status IN ?", req.ID, club.ID,
					[]string{model.ModerationStatusDraft, model.ModerationStatusPending, model.ModerationStatusRejected}).
				Updates(updates)
			if result.Error != nil {
				s.internalError(w, result.Error)
				return
			}
			if result.RowsAffected == 0 {
				http.Error(w, "This submission can no longer be edited.", http.StatusConflict)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/%d/event-submissions/%d?saved=1", club.ID, req.ID), http.StatusSeeOther)
			return
		}
	}
	locations, err := s.eventLocations(r.Context(), club.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	data.Locations = locations
	s.renderStatus(w, status, "club-event-editor", data)
}

func (s *server) clubWithdrawSubmission(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	reqID, err := strconv.ParseUint(r.PathValue("reqID"), 10, 64)
	if err != nil || reqID == 0 {
		http.Error(w, "Invalid submission ID.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var req model.ModerationRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND club_id = ? AND kind IN ?", reqID, club.ID,
				[]string{model.ModerationKindEventCreate, model.ModerationKindEventUpdate}).
			First(&req).Error; err != nil {
			return err
		}
		if req.Status != model.ModerationStatusDraft && req.Status != model.ModerationStatusPending && req.Status != model.ModerationStatusRejected {
			return errStaleSubmission
		}
		return tx.Model(&req).Updates(map[string]any{"status": model.ModerationStatusWithdrawn, "updated_at": time.Now().UTC()}).Error
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Submission not found.", http.StatusNotFound)
	case errors.Is(err, errStaleSubmission):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/%d/events", club.ID), http.StatusSeeOther)
	}
}

var errStaleSubmission = errors.New("this submission can no longer be changed")

func (s *server) clubProposeEventEdit(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, clubs, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	eventID, err := strconv.ParseInt(r.PathValue("eventID"), 10, 64)
	if err != nil || eventID <= 0 {
		http.Error(w, "Invalid event ID.", http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var event model.Event
	if err := db.Preload("File").Where("id = ? AND club_id = ? AND source_id IS NULL", eventID, club.ID).First(&event).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			http.Error(w, "Event not found.", http.StatusNotFound)
			return
		}
		s.internalError(w, err)
		return
	}
	current := s.eventInput(event)
	preview := s.eventView(event)
	data := clubEventEditorPage{
		clubPage:   s.newClubPage("Propose event edit", "events", session, club, clubs),
		Input:      current,
		Preview:    &preview,
		ActionURL:  fmt.Sprintf("/%d/events/%d", club.ID, event.ID),
		BackURL:    fmt.Sprintf("/%d/events", club.ID),
		IsLiveEdit: true,

		NewsSpreadEnabled: s.newsSpreadEnabled(),
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		action := r.PostForm.Get("action")
		if action != "preview" && action != "submit" {
			http.Error(w, "Choose an event action.", http.StatusBadRequest)
			return
		}
		updated, err := s.clubReadEventForm(r, &data.Input, data.Input.Infoscreen, data.NewsSpreadEnabled, event.File)
		switch {
		case err != nil:
			data.Preview = nil
			status, data.Error = http.StatusBadRequest, "Please "+err.Error()+"."
		case action == "preview":
			next := s.eventView(updated)
			data.Preview = &next
		default:
			data.Input.ID = event.ID
			data.Input.Published = true
			payload, err := json.Marshal(data.Input)
			if err != nil {
				s.internalError(w, err)
				return
			}
			now := time.Now().UTC()
			req := model.ModerationRequest{
				ClubID:         club.ID,
				Kind:           model.ModerationKindEventUpdate,
				Status:         model.ModerationStatusPending,
				TargetEventID:  null.IntFrom(event.ID),
				TargetRevision: current.revision(),
				Payload:        string(payload),
				SubmittedBy:    session.Subject,
				SubmittedAt:    null.TimeFrom(now),
				CreatedAt:      now,
				UpdatedAt:      now,
			}
			if err := db.Create(&req).Error; err != nil {
				s.internalError(w, err)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/%d/event-submissions/%d?saved=1", club.ID, req.ID), http.StatusSeeOther)
			return
		}
	}
	locations, err := s.eventLocations(r.Context(), club.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	data.Locations = locations
	s.renderStatus(w, status, "club-event-editor", data)
}

func (s *server) clubUnpublishEvent(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	eventID, err := strconv.ParseInt(r.PathValue("eventID"), 10, 64)
	if err != nil || eventID <= 0 {
		http.Error(w, "Invalid event ID.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var event model.Event
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Preload("File").Where("id = ? AND club_id = ? AND source_id IS NULL", eventID, club.ID).First(&event).Error; err != nil {
			return err
		}
		if !event.Published {
			return nil
		}
		before := s.eventInput(event)
		if err := tx.Model(&event).Omit(clause.Associations).Update("published", false).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.ModerationRequest{}).
			Where("target_event_id = ? AND kind = ? AND status = ?", event.ID, model.ModerationKindEventUpdate, model.ModerationStatusPending).
			Updates(map[string]any{"status": model.ModerationStatusWithdrawn, "updated_at": time.Now().UTC()}).Error; err != nil {
			return err
		}
		return recordChange(tx, session.Subject, eventUpdated, eventChange{Before: before, After: s.eventInput(event)})
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Event not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/%d/events", club.ID), http.StatusSeeOther)
}
