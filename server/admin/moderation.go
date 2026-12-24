package admin

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type moderationRow struct {
	model.ModerationRequest
	Title       string
	StatusLabel string
	StatusClass string
	KindLabel   string
}

type moderationListPage struct {
	page
	pagination
	Status   string
	Kind     string
	ClubID   string
	Clubs    []model.ClubAccount
	Requests []moderationRow
}

type moderationDetailPage struct {
	page
	Request         model.ModerationRequest
	StatusLabel     string
	StatusClass     string
	KindLabel       string
	EventPreview    *eventView
	FeedProposal    *clubFeedProposal
	Diffs           []auditChange
	Icons           []model.NewsSource
	DefaultIcon     int64
	DefaultInterval int32
	IsEvent         bool
	IsFeed          bool
	CanModerate     bool

	NewsSpreadEnabled  bool
	Infoscreen         *infoscreenInput
	InfoscreenImageURL string
}

func moderationSummaryTitle(req model.ModerationRequest) string {
	if req.Kind == model.ModerationKindEventCreate || req.Kind == model.ModerationKindEventUpdate {
		var in eventInput
		if json.Unmarshal([]byte(req.Payload), &in) == nil {
			return cmp.Or(in.Title, in.English.Title, "(Untitled event)")
		}
		return "(Invalid event payload)"
	}
	var p clubFeedProposal
	if json.Unmarshal([]byte(req.Payload), &p) == nil {
		return cmp.Or(p.Title, p.URL, "(Untitled feed)")
	}
	return "(Invalid feed payload)"
}

func (s *server) moderationList(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	status := cmp.Or(q.Get("status"), model.ModerationStatusPending)
	kind := q.Get("kind")
	clubFilter := q.Get("club")
	db := s.db.WithContext(r.Context())
	query := db.Model(&model.ModerationRequest{}).Preload("Club")
	switch status {
	case model.ModerationStatusPending, model.ModerationStatusApproved, model.ModerationStatusRejected:
		query = query.Where("status = ?", status)
	case "all":
		query = query.Where("status IN ?", []string{model.ModerationStatusPending, model.ModerationStatusApproved, model.ModerationStatusRejected})
	default:
		http.Error(w, "Invalid status filter.", http.StatusBadRequest)
		return
	}
	switch kind {
	case "events":
		query = query.Where("kind IN ?", []string{model.ModerationKindEventCreate, model.ModerationKindEventUpdate})
	case "feeds":
		query = query.Where("kind IN ?", []string{model.ModerationKindFeedCreate, model.ModerationKindFeedUpdate})
	case "":
	default:
		http.Error(w, "Invalid kind filter.", http.StatusBadRequest)
		return
	}
	if clubFilter != "" {
		cid, err := strconv.ParseUint(clubFilter, 10, 64)
		if err != nil || cid == 0 {
			http.Error(w, "Invalid club filter.", http.StatusBadRequest)
			return
		}
		query = query.Where("club_id = ?", cid)
	}
	var reqs []model.ModerationRequest
	if err := query.Order("submitted_at ASC, id ASC").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&reqs).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(reqs) > pageSize
	if paging.HasNext {
		reqs = reqs[:pageSize]
	}
	rows := make([]moderationRow, 0, len(reqs))
	for _, req := range reqs {
		rows = append(rows, moderationRow{
			ModerationRequest: req,
			Title:             moderationSummaryTitle(req),
			StatusLabel:       moderationStatusLabel(req.Status),
			StatusClass:       moderationStatusClass(req.Status),
			KindLabel:         moderationKindLabel(req.Kind),
		})
	}
	var clubs []model.ClubAccount
	if err := db.Order("name ASC").Find(&clubs).Error; err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, "moderation", moderationListPage{
		page: basePage("Moderation queue", "moderation", session), pagination: paging,
		Status: status, Kind: kind, ClubID: clubFilter, Clubs: clubs, Requests: rows,
	})
}

func (s *server) moderationDetail(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "Invalid request ID.", http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var req model.ModerationRequest
	if err := db.Preload("Club").Preload("TargetEvent.File").Preload("TargetSource").First(&req, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			http.Error(w, "Moderation request not found.", http.StatusNotFound)
			return
		}
		s.internalError(w, err)
		return
	}
	data := moderationDetailPage{
		page:            basePage("Review submission", "moderation", session),
		Request:         req,
		StatusLabel:     moderationStatusLabel(req.Status),
		StatusClass:     moderationStatusClass(req.Status),
		KindLabel:       moderationKindLabel(req.Kind),
		DefaultInterval: 7200,
		IsEvent:         req.Kind == model.ModerationKindEventCreate || req.Kind == model.ModerationKindEventUpdate,
		IsFeed:          req.Kind == model.ModerationKindFeedCreate || req.Kind == model.ModerationKindFeedUpdate,
		CanModerate:     req.Status == model.ModerationStatusPending,

		NewsSpreadEnabled: s.newsSpreadEnabled(),
	}
	if data.IsEvent {
		var in eventInput
		if err := json.Unmarshal([]byte(req.Payload), &in); err != nil {
			s.internalError(w, err)
			return
		}
		if in.Infoscreen != nil && in.Infoscreen.Enabled {
			data.Infoscreen = in.Infoscreen
			if in.Infoscreen.ImageFile != "" {
				data.InfoscreenImageURL = "/infoscreen-images/" + in.Infoscreen.ImageFile
			}
		}
		if ev, err := in.event(s.eventZone); err == nil {
			preview := s.eventView(ev)
			data.EventPreview = &preview
		}
		if req.Kind == model.ModerationKindEventUpdate && req.TargetEvent != nil {
			var entry auditEntry
			after := in
			after.Published = true
			eventChange{Before: s.eventInput(*req.TargetEvent), After: after}.describe(&entry)
			data.Diffs = entry.Changes
		}
	} else if data.IsFeed {
		var p clubFeedProposal
		if err := json.Unmarshal([]byte(req.Payload), &p); err != nil {
			s.internalError(w, err)
			return
		}
		data.FeedProposal = &p
		if err := db.Table("files").
			Select("files.file AS icon, COALESCE(MIN(news_sources.title), files.name) AS title").
			Joins("LEFT JOIN news_sources ON news_sources.icon = files.file").
			Where(sourceIconCondition, sourceIconPath, true).
			Group("files.file, files.name").Order("files.file").Limit(500).Scan(&data.Icons).Error; err != nil {
			s.internalError(w, err)
			return
		}
		if req.TargetSource != nil {
			data.DefaultIcon = req.TargetSource.FileID
			var job model.Crontab
			if err := db.Where("type = ? AND id = ?", cron.NewsType, req.TargetSource.Source).Order("cron ASC").First(&job).Error; err == nil && job.Interval > 0 {
				data.DefaultInterval = job.Interval
			}
			before := feedInput{
				ID: req.TargetSource.Source, Title: req.TargetSource.Title, URL: req.TargetSource.URL.String,
				IconID: req.TargetSource.FileID, Language: req.TargetSource.Language, FeedGroup: req.TargetSource.FeedGroup.String,
				EventsOnly: req.TargetSource.EventsOnly,
			}
			after := feedInput{
				ID: req.TargetSource.Source, Title: p.Title, URL: p.URL,
				IconID: req.TargetSource.FileID, Language: p.Language, FeedGroup: p.FeedGroup,
				EventsOnly: p.EventsOnly,
			}
			if p.Enabled {
				after.Interval = data.DefaultInterval
			}
			if job.Interval > 0 {
				before.Interval = job.Interval
			}
			var entry auditEntry
			feedChange{Before: before, After: after}.describe(&entry)
			data.Diffs = entry.Changes
		}
	}
	s.render(w, "moderation-detail", data)
}

func (s *server) approveModeration(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "Invalid request ID.", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(r.PostForm.Get("review_note"))
	if len(note) > 2000 {
		http.Error(w, "Review note must be at most 2000 bytes.", http.StatusBadRequest)
		return
	}
	var (
		approvedEventID    int64
		approvedInfoscreen *infoscreenInput
	)
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var req model.ModerationRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("Club").First(&req, id).Error; err != nil {
			return err
		}
		if req.Status != model.ModerationStatusPending {
			return errStaleSubmission
		}
		title := moderationSummaryTitle(req)
		now := time.Now().UTC()
		updates := map[string]any{
			"status": model.ModerationStatusApproved, "reviewed_by": session.Subject,
			"reviewed_at": null.TimeFrom(now), "review_note": note, "updated_at": now,
		}
		switch req.Kind {
		case model.ModerationKindEventCreate:
			var in eventInput
			if err := json.Unmarshal([]byte(req.Payload), &in); err != nil {
				return err
			}
			ev, err := in.event(s.eventZone)
			if err != nil {
				return err
			}
			ev.ID, ev.Published, ev.ClubID = 0, true, null.IntFrom(int64(req.ClubID))
			if err := attachEventImage(tx, in, nil, &ev); err != nil {
				return err
			}
			if err := tx.Omit(clause.Associations).Create(&ev).Error; err != nil {
				return err
			}
			approvedEventID = ev.ID
			approvedInfoscreen = in.Infoscreen
			updates["target_event_id"] = null.IntFrom(ev.ID)
			if err := recordChange(tx, session.Subject, eventCreated, eventChange{After: s.eventInput(ev)}); err != nil {
				return err
			}
		case model.ModerationKindEventUpdate:
			var in eventInput
			if err := json.Unmarshal([]byte(req.Payload), &in); err != nil {
				return err
			}
			var current model.Event
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("File").
				Where("id = ? AND club_id = ? AND source_id IS NULL", req.TargetEventID.Int64, req.ClubID).First(&current).Error; err != nil {
				return err
			}
			before := s.eventInput(current)
			if r.PostForm.Get("force") != "on" && req.TargetRevision != "" && before.revision() != req.TargetRevision {
				return errStaleEvent
			}
			ev, err := in.event(s.eventZone)
			if err != nil {
				return err
			}
			ev.ID, ev.Published = current.ID, true
			approvedEventID = current.ID
			approvedInfoscreen = in.Infoscreen
			if err := attachEventImage(tx, in, current.File, &ev); err != nil {
				return err
			}
			if err := tx.Model(&current).Select(editableEventColumns).Omit(clause.Associations).Updates(&ev).Error; err != nil {
				return err
			}
			if err := recordChange(tx, session.Subject, eventUpdated, eventChange{Before: before, After: s.eventInput(ev)}); err != nil {
				return err
			}
		case model.ModerationKindFeedCreate, model.ModerationKindFeedUpdate:
			var p clubFeedProposal
			if err := json.Unmarshal([]byte(req.Payload), &p); err != nil {
				return err
			}
			iconID, err := strconv.ParseInt(r.PostForm.Get("icon"), 10, 64)
			if err != nil || iconID <= 0 {
				return errors.New("choose an existing icon")
			}
			interval, err := strconv.ParseInt(r.PostForm.Get("interval"), 10, 32)
			if err != nil || interval < 60 || interval > 31536000 {
				return errors.New("import interval must be between 60 and 31536000 seconds")
			}
			if !p.Enabled {
				interval = 0
			}
			input := feedInput{
				Title: p.Title, URL: p.URL, IconID: iconID, Interval: int32(interval),
				EventsOnly: p.EventsOnly, Language: p.Language, FeedGroup: p.FeedGroup,
			}
			if req.Kind == model.ModerationKindFeedUpdate {
				var link model.ClubNewsSource
				if err := tx.Where("club_id = ? AND source_id = ?", req.ClubID, req.TargetSourceID.Int64).First(&link).Error; err != nil {
					return err
				}
				input.ID = req.TargetSourceID.Int64
			}
			src, err := applyFeedSave(tx, session.Subject, input)
			if err != nil {
				return err
			}
			if req.Kind == model.ModerationKindFeedCreate {
				if err := tx.Create(&model.ClubNewsSource{ClubID: req.ClubID, SourceID: src.Source}).Error; err != nil {
					return err
				}
				updates["target_source_id"] = null.IntFrom(src.Source)
				if err := recordChange(tx, session.Subject, clubSourceLinked, clubChange{
					ClubID: req.ClubID, ClubName: req.Club.Name, SourceID: src.Source, SourceTitle: src.Title,
				}); err != nil {
					return err
				}
			}
		}
		if err := tx.Model(&req).Updates(updates).Error; err != nil {
			return err
		}
		return recordChange(tx, session.Subject, moderationApproved, moderationChange{
			RequestID: req.ID, ClubName: req.Club.Name, Kind: req.Kind, Title: title, SubmittedBy: req.SubmittedBy, Note: note,
		})
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Moderation request or target not found.", http.StatusNotFound)
	case errors.Is(err, errStaleSubmission), errors.Is(err, errStaleEvent), errors.Is(err, errMultipleSchedules), errors.Is(err, errDuplicateEdition), errors.Is(err, errArchivedDuplicateEdition), errors.Is(err, errFeedTypeMismatch), errors.Is(err, errFeedArchived):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		if s.newsSpreadEnabled() && approvedEventID > 0 && r.PostForm.Get("publish_newsspread") == "on" {
			opts, optErr := readInfoscreenOptions(r, true)
			if optErr != nil {
				log.WithError(optErr).WithField("event_id", approvedEventID).Warn("invalid NewsSpread override on moderation approval")
				http.Redirect(w, r, fmt.Sprintf("/events/%d?newsspread_error=1", approvedEventID), http.StatusSeeOther)
				return
			}
			if approvedInfoscreen != nil {
				opts.ImageFile = approvedInfoscreen.ImageFile
				opts.ImageWidth = approvedInfoscreen.ImageWidth
				opts.ImageHeight = approvedInfoscreen.ImageHeight
				if opts.Copyright == "" {
					opts.Copyright = approvedInfoscreen.Copyright
				}
				if opts.Link == "" {
					opts.Link = approvedInfoscreen.Link
				}
			}
			if _, pubErr := s.publishEventToNewsSpread(r.Context(), session.Subject, approvedEventID, opts); pubErr != nil {
				log.WithError(pubErr).WithField("event_id", approvedEventID).Error("publish approved event to TUM NewsSpread failed")
				http.Redirect(w, r, fmt.Sprintf("/events/%d?newsspread_error=1", approvedEventID), http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/events/%d?newsspread=1", approvedEventID), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/moderation", http.StatusSeeOther)
	}
}

func (s *server) rejectModeration(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "Invalid request ID.", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(r.PostForm.Get("review_note"))
	if len(note) > 2000 {
		http.Error(w, "Review note must be at most 2000 bytes.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var req model.ModerationRequest
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Preload("Club").First(&req, id).Error; err != nil {
			return err
		}
		if req.Status != model.ModerationStatusPending {
			return errStaleSubmission
		}
		now := time.Now().UTC()
		if err := tx.Model(&req).Updates(map[string]any{
			"status": model.ModerationStatusRejected, "reviewed_by": session.Subject,
			"reviewed_at": null.TimeFrom(now), "review_note": note, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		return recordChange(tx, session.Subject, moderationRejected, moderationChange{
			RequestID: req.ID, ClubName: req.Club.Name, Kind: req.Kind,
			Title: moderationSummaryTitle(req), SubmittedBy: req.SubmittedBy, Note: note,
		})
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Moderation request not found.", http.StatusNotFound)
	case errors.Is(err, errStaleSubmission):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, "/moderation", http.StatusSeeOther)
	}
}
