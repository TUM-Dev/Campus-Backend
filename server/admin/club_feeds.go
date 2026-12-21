package admin

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type clubFeedProposal struct {
	Title      string `json:"title"`
	URL        string `json:"url"`
	Language   string `json:"language"`
	FeedGroup  string `json:"feed_group,omitempty"`
	EventsOnly bool   `json:"events_only"`
	Enabled    bool   `json:"enabled"`
	Note       string `json:"note,omitempty"`
}

type clubFeedView struct {
	model.NewsSource
	State    string
	Schedule string
	Enabled  bool
}

type clubFeedSubmission struct {
	model.ModerationRequest
	Proposal    clubFeedProposal
	StatusLabel string
	StatusClass string
	KindLabel   string
	Pending     bool
}

type clubFeedsPage struct {
	clubPage
	Feeds       []clubFeedView
	Submissions []clubFeedSubmission
	Saved       bool
}

func feedSnapshotRevision(source model.NewsSource, enabled bool) string {
	data, _ := json.Marshal(struct {
		ID         int64  `json:"id"`
		Title      string `json:"title"`
		URL        string `json:"url"`
		Language   string `json:"language"`
		FeedGroup  string `json:"feed_group"`
		EventsOnly bool   `json:"events_only"`
		Enabled    bool   `json:"enabled"`
	}{source.Source, source.Title, source.URL.String, source.Language, source.FeedGroup.String, source.EventsOnly, enabled})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func parseClubFeedProposal(r *http.Request) (clubFeedProposal, error) {
	title := strings.TrimSpace(r.PostForm.Get("title"))
	if title == "" || len(title) > 255 {
		return clubFeedProposal{}, errors.New("title must contain between 1 and 255 bytes")
	}
	feedURL := strings.TrimSpace(r.PostForm.Get("url"))
	u, err := url.Parse(feedURL)
	if err != nil || len(feedURL) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return clubFeedProposal{}, errors.New("feed URL must be an absolute HTTPS URL without credentials or fragment")
	}
	language := r.PostForm.Get("language")
	group := strings.ToLower(strings.TrimSpace(r.PostForm.Get("feed_group")))
	switch language {
	case model.FeedGerman, model.FeedEnglish:
	case model.FeedMixed:
		if group != "" {
			return clubFeedProposal{}, errors.New("mixed-language feeds must leave the feed group blank")
		}
	default:
		return clubFeedProposal{}, errors.New("select German, English or Mixed")
	}
	if group != "" && !feedGroupPattern.MatchString(group) {
		return clubFeedProposal{}, errors.New("use up to 64 lowercase letters, numbers or hyphens for the feed group")
	}
	eventsOnly := r.PostForm.Get("events_only")
	if eventsOnly != "" && eventsOnly != "on" {
		return clubFeedProposal{}, errors.New("invalid events only value")
	}
	enabled := r.PostForm.Get("enabled")
	if enabled != "" && enabled != "on" {
		return clubFeedProposal{}, errors.New("invalid enabled value")
	}
	note := strings.TrimSpace(r.PostForm.Get("note"))
	if len(note) > 500 {
		return clubFeedProposal{}, errors.New("note must be at most 500 bytes")
	}
	return clubFeedProposal{
		Title: title, URL: feedURL, Language: language, FeedGroup: group,
		EventsOnly: eventsOnly == "on", Enabled: enabled == "on", Note: note,
	}, nil
}

func (s *server) clubFeeds(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, clubs, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	db := s.db.WithContext(r.Context())
	var sources []model.NewsSource
	if err := db.Table("news_sources").
		Joins("JOIN club_news_sources ON club_news_sources.source_id = news_sources.source").
		Where("club_news_sources.club_id = ?", club.ID).
		Order("news_sources.title ASC, news_sources.source ASC").
		Find(&sources).Error; err != nil {
		s.internalError(w, err)
		return
	}
	ids := make([]int64, 0, len(sources))
	for _, src := range sources {
		ids = append(ids, src.Source)
	}
	var jobs []model.Crontab
	if len(ids) > 0 {
		if err := db.Where("type = ? AND id IN ?", cron.NewsType, ids).Order("cron ASC").Find(&jobs).Error; err != nil {
			s.internalError(w, err)
			return
		}
	}
	feeds := make([]clubFeedView, 0, len(sources))
	for _, src := range sources {
		view := clubFeedView{NewsSource: src, State: "unscheduled", Schedule: "No import schedule"}
		if src.Archived {
			view.State, view.Schedule, view.Enabled = "archived", "Archived", false
			feeds = append(feeds, view)
			continue
		}
		for _, job := range jobs {
			if job.ID.Valid && job.ID.Int64 == src.Source {
				if job.Interval > 0 {
					view.State, view.Schedule, view.Enabled = "active", "Every "+intervalLabel(job.Interval), true
				} else {
					view.State, view.Schedule, view.Enabled = "paused", "Imports paused", false
				}
				break
			}
		}
		feeds = append(feeds, view)
	}
	var requests []model.ModerationRequest
	if err := db.Where("club_id = ? AND kind IN ?", club.ID, []string{model.ModerationKindFeedCreate, model.ModerationKindFeedUpdate}).
		Order("updated_at DESC, id DESC").Limit(100).Find(&requests).Error; err != nil {
		s.internalError(w, err)
		return
	}
	submissions := make([]clubFeedSubmission, 0, len(requests))
	for _, req := range requests {
		sub := clubFeedSubmission{
			ModerationRequest: req,
			StatusLabel:       moderationStatusLabel(req.Status),
			StatusClass:       moderationStatusClass(req.Status),
			KindLabel:         moderationKindLabel(req.Kind),
			Pending:           req.Status == model.ModerationStatusPending,
		}
		_ = json.Unmarshal([]byte(req.Payload), &sub.Proposal)
		submissions = append(submissions, sub)
	}
	s.render(w, "club-feeds", clubFeedsPage{
		clubPage:    s.newClubPage(club.Name+" feeds", "feeds", session, club, clubs),
		Feeds:       feeds,
		Submissions: submissions,
		Saved:       r.URL.Query().Get("saved") == "1",
	})
}

func (s *server) clubRequestFeed(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	var sourceID int64
	if raw := strings.TrimSpace(r.PostForm.Get("source_id")); raw != "" && raw != "0" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			http.Error(w, "Invalid feed source ID.", http.StatusBadRequest)
			return
		}
		sourceID = parsed
	}
	proposal, err := parseClubFeedProposal(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	payload, err := json.Marshal(proposal)
	if err != nil {
		s.internalError(w, err)
		return
	}
	now := time.Now().UTC()
	req := model.ModerationRequest{
		ClubID:      club.ID,
		Kind:        model.ModerationKindFeedCreate,
		Status:      model.ModerationStatusPending,
		Payload:     string(payload),
		SubmittedBy: session.Subject,
		SubmittedAt: null.TimeFrom(now),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	db := s.db.WithContext(r.Context())
	if sourceID > 0 {
		var link model.ClubNewsSource
		if err := db.Where("club_id = ? AND source_id = ?", club.ID, sourceID).First(&link).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				http.Error(w, "Linked feed not found for this club.", http.StatusNotFound)
				return
			}
			s.internalError(w, err)
			return
		}
		var source model.NewsSource
		if err := db.First(&source, sourceID).Error; err != nil {
			s.internalError(w, err)
			return
		}
		if source.Archived {
			http.Error(w, "Archived feeds cannot be updated.", http.StatusConflict)
			return
		}
		var job model.Crontab
		enabled := false
		if err := db.Where("type = ? AND id = ?", cron.NewsType, sourceID).Order("cron ASC").First(&job).Error; err == nil {
			enabled = job.Interval > 0
		}
		req.Kind = model.ModerationKindFeedUpdate
		req.TargetSourceID = null.IntFrom(sourceID)
		req.TargetRevision = feedSnapshotRevision(source, enabled)
	}
	if err := db.Create(&req).Error; err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/%d/feeds?saved=1", club.ID), http.StatusSeeOther)
}

func (s *server) clubWithdrawFeedSubmission(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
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
				[]string{model.ModerationKindFeedCreate, model.ModerationKindFeedUpdate}).
			First(&req).Error; err != nil {
			return err
		}
		if req.Status != model.ModerationStatusPending {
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
		http.Redirect(w, r, fmt.Sprintf("/%d/feeds", club.ID), http.StatusSeeOther)
	}
}
