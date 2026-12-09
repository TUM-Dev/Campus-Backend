package admin

import (
	"bytes"
	"net/http"
	"runtime"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
)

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
	PollTime        time.Time
	PollOK          bool
	Counts          map[string]int64
	Jobs            []jobView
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
	db := s.db.WithContext(r.Context())
	sqlDB, err := db.DB()
	if err != nil {
		s.internalError(w, err)
		return
	}
	if err := sqlDB.PingContext(r.Context()); err != nil {
		s.internalError(w, err)
		return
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
			s.internalError(w, err)
			return
		}
		data.Counts[name] = count
	}
	var jobs []model.Crontab
	if err := db.Order("cron").Limit(501).Find(&jobs).Error; err != nil {
		s.internalError(w, err)
		return
	}
	if len(jobs) > 500 {
		http.Error(w, "Too many cron jobs for this view; inspect the scheduler database.", http.StatusConflict)
		return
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
	s.render(w, "dashboard", data)
}
