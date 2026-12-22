package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"gorm.io/gorm"
)

// eventDuplicateWindow is how far from now a same-named event counts as a
// duplicate. NavigaTUM uses the same window.
const eventDuplicateWindow = 270 * 24 * time.Hour

type eventDuplicateReply struct {
	Duplicate *eventDuplicate `json:"duplicate"`
}

type eventDuplicate struct {
	Title string `json:"title"`
	When  string `json:"when"`
	// URL opens the event in the editor, and CopyURL starts a new event from
	// a copy of it. Both are empty unless the user may edit the event.
	URL     string `json:"url,omitempty"`
	CopyURL string `json:"copy_url,omitempty"`
}

// findEventDuplicate returns the latest event named like one of titles,
// ignoring case. Clubs only match published events and their own.
func (s *server) findEventDuplicate(ctx context.Context, titles []string, exclude int64, clubID uint64) (*model.Event, error) {
	var names []string
	for _, title := range titles {
		title = strings.ToLower(strings.TrimSpace(title))
		if utf8.RuneCountInString(title) >= 2 {
			names = append(names, title)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	now := time.Now()
	query := s.db.WithContext(ctx).
		Where("LOWER(title) IN ? OR LOWER(title_en) IN ?", names, names).
		Where("starts_at BETWEEN ? AND ?", now.Add(-eventDuplicateWindow), now.Add(eventDuplicateWindow)).
		Where("id <> ?", exclude)
	if clubID > 0 {
		query = query.Where("published = ? OR (club_id = ? AND source_id IS NULL)", true, clubID)
	}
	var event model.Event
	err := query.Order("starts_at DESC").Order("id DESC").First(&event).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &event, err
}

// serveEventDuplicate answers the editors' duplicate check. links returns the
// edit and copy URLs the user may follow.
func (s *server) serveEventDuplicate(w http.ResponseWriter, r *http.Request, clubID uint64, links func(model.Event) (edit, copy string)) {
	exclude, _ := strconv.ParseInt(r.URL.Query().Get("exclude"), 10, 64)
	event, err := s.findEventDuplicate(r.Context(), r.URL.Query()["title"], exclude, clubID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	var reply eventDuplicateReply
	if event != nil {
		// Name the event by the title that matched.
		title := event.Title
		for _, typed := range r.URL.Query()["title"] {
			if strings.EqualFold(strings.TrimSpace(typed), event.TitleEN.String) || title == "" {
				title = event.TitleEN.String
			}
		}
		reply.Duplicate = &eventDuplicate{Title: title, When: s.eventView(*event).When}
		reply.Duplicate.URL, reply.Duplicate.CopyURL = links(*event)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

func (s *server) eventDuplicates(w http.ResponseWriter, r *http.Request, _ model.AdminSession) {
	// Admins have no clone; they edit the event or start a new one.
	s.serveEventDuplicate(w, r, 0, func(event model.Event) (string, string) {
		if event.SourceID.Valid {
			return "", ""
		}
		return fmt.Sprintf("/events/%d", event.ID), ""
	})
}

func (s *server) clubEventDuplicates(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	s.serveEventDuplicate(w, r, club.ID, func(event model.Event) (string, string) {
		if event.SourceID.Valid || !event.ClubID.Valid || uint64(event.ClubID.Int64) != club.ID {
			return "", ""
		}
		return fmt.Sprintf("/%d/events/%d", club.ID, event.ID), fmt.Sprintf("/%d/events/new?from_event=%d", club.ID, event.ID)
	})
}
