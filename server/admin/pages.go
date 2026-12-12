package admin

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
)

const pageSize = 50

type page struct {
	Title, Nav, Subject, CSRF string
}

func basePage(title, nav string, session model.AdminSession) page {
	return page{Title: title, Nav: nav, Subject: session.Subject, CSRF: session.CSRFToken}
}

func (s *server) render(w http.ResponseWriter, name string, data any) {
	s.renderStatus(w, http.StatusOK, name, data)
}

func (s *server) renderStatus(w http.ResponseWriter, status int, name string, data any) {
	var body bytes.Buffer
	if err := s.templates.ExecuteTemplate(&body, name, data); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

type jobView struct {
	ID          int64
	Type        string
	SourceID    null.Int
	Interval    int32
	LastStarted time.Time
	Observation cron.JobStatus
}

type dashboardPage struct {
	page
	Version         string
	Uptime          time.Duration
	Goroutines      int
	HeapMiB         uint64
	DBOpen, DBInUse int
	// DBFailed hides the database figures and jobs; the process and scheduler sections still render.
	DBFailed bool
	PollTime time.Time
	PollOK   bool
	Counts   map[string]int64
	Jobs     []jobView
}

func (s *server) dashboard(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	data := dashboardPage{
		page: basePage("System status", "status", session), Version: s.version,
		Uptime: time.Since(s.started).Round(time.Second), Goroutines: runtime.NumGoroutine(),
		Counts: make(map[string]int64),
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	data.HeapMiB = memory.HeapAlloc / (1 << 20)
	status := http.StatusOK
	jobs, err := s.loadDatabaseStatus(r, &data)
	if errors.Is(err, errTooManyJobs) {
		http.Error(w, "Too many cron jobs for this view; inspect the scheduler database.", http.StatusConflict)
		return
	}
	if err != nil {
		log.WithError(err).Error("admin status page could not read the database")
		data.DBFailed = true
		data.DBOpen, data.DBInUse, data.Counts = 0, 0, nil
		status = http.StatusServiceUnavailable
	}
	observation := s.cron.Status()
	data.PollTime, data.PollOK = observation.LastPoll, observation.PollOK
	for _, job := range jobs {
		last := time.Time{}
		if job.LastRun > 0 {
			last = time.Unix(int64(job.LastRun), 0).UTC()
		}
		data.Jobs = append(data.Jobs, jobView{
			ID: job.Cron, Type: job.Type.String, SourceID: job.ID, Interval: job.Interval,
			LastStarted: last, Observation: observation.Jobs[job.Cron],
		})
	}
	s.renderStatus(w, status, "dashboard", data)
}

var errTooManyJobs = errors.New("too many cron jobs")

// loadDatabaseStatus fills the database figures of the status page and returns the cron jobs.
func (s *server) loadDatabaseStatus(r *http.Request, data *dashboardPage) ([]model.Crontab, error) {
	db := s.db.WithContext(r.Context())
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	if err := sqlDB.PingContext(r.Context()); err != nil {
		return nil, err
	}
	stats := sqlDB.Stats()
	data.DBOpen, data.DBInUse = stats.OpenConnections, stats.InUse
	for name, table := range map[string]any{
		"News sources": &model.NewsSource{}, "News articles": &model.News{},
		"Student groups":   &model.StudentClub{},
		"Student councils": &model.StudentCouncil{},
	} {
		var count int64
		if err := db.Model(table).Count(&count).Error; err != nil {
			return nil, err
		}
		data.Counts[name] = count
	}
	var jobs []model.Crontab
	if err := db.Order("cron").Limit(501).Find(&jobs).Error; err != nil {
		return nil, err
	}
	if len(jobs) > 500 {
		return nil, errTooManyJobs
	}
	return jobs, nil
}

type pagination struct {
	Number, Previous, Next int
	HasNext                bool
	PreviousURL, NextURL   string
}

func requestedPage(r *http.Request) (pagination, error) {
	number := 1
	if value := r.URL.Query().Get("page"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 1000000 {
			return pagination{}, fmt.Errorf("invalid page number")
		}
		number = parsed
	}
	query := r.URL.Query()
	query.Set("page", strconv.Itoa(number-1))
	previous := "?" + query.Encode()
	query.Set("page", strconv.Itoa(number+1))
	return pagination{Number: number, Previous: number - 1, Next: number + 1, PreviousURL: previous, NextURL: "?" + query.Encode()}, nil
}

type directoryEntry struct {
	Name, Language, Collection, ImageURL string
	Description, LinkURL, ImageCaption   null.String
}

type directoryPage struct {
	page
	pagination
	Councils bool
	Entries  []directoryEntry
}

func localImageURL(file *model.File) string {
	if file == nil || !file.Downloaded.Valid || !file.Downloaded.Bool {
		return ""
	}
	return (&url.URL{Path: "/files/" + file.Path + file.Name}).String()
}

func (s *server) groups(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var groups []model.StudentClub
	if err := s.db.WithContext(r.Context()).Preload("StudentClubCollection").Preload("Image").
		Order("name").Order("id").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&groups).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(groups) > pageSize
	if paging.HasNext {
		groups = groups[:pageSize]
	}
	data := directoryPage{page: basePage("Student groups", "groups", session), pagination: paging}
	for _, group := range groups {
		data.Entries = append(data.Entries, directoryEntry{
			Name: group.Name, Language: group.Language, Collection: group.StudentClubCollection.Name,
			Description: group.Description, LinkURL: group.LinkUrl, ImageCaption: group.ImageCaption,
			ImageURL: localImageURL(group.Image),
		})
	}
	s.render(w, "groups", data)
}

func (s *server) councils(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var councils []model.StudentCouncil
	if err := s.db.WithContext(r.Context()).Preload("StudentCouncilCollection").Preload("Image").
		Order("name").Order("id").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&councils).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(councils) > pageSize
	if paging.HasNext {
		councils = councils[:pageSize]
	}
	data := directoryPage{page: basePage("Student councils", "groups", session), pagination: paging, Councils: true}
	for _, council := range councils {
		data.Entries = append(data.Entries, directoryEntry{
			Name: council.Name, Language: council.Language, Collection: council.StudentCouncilCollection.Name,
			Description: council.Description, LinkURL: council.LinkUrl, ImageCaption: council.ImageCaption,
			ImageURL: localImageURL(council.Image),
		})
	}
	s.render(w, "groups", data)
}
