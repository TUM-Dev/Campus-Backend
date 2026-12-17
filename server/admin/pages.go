package admin

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const pageSize = 50

type page struct {
	Title, Nav, Subject, DisplayName, CSRF string
}

func basePage(title, nav string, session model.AdminSession) page {
	return page{Title: title, Nav: nav, Subject: session.Subject, DisplayName: session.DisplayName, CSRF: session.CSRFToken}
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
	// Running is true only while this process runs the job.
	Running      bool
	Result       string
	LastFinished time.Time
	LastSuccess  time.Time
	// Unfinished means the latest start has no recorded result: it still runs elsewhere, or it was interrupted.
	Unfinished bool
}

func unixTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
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
		view := jobView{
			ID: job.Cron, Type: job.Type.String, SourceID: job.ID, Interval: job.Interval,
			LastStarted: unixTime(int64(job.LastRun)), Running: observation.Running[job.Cron],
			LastFinished: unixTime(job.LastFinished.Int64), LastSuccess: unixTime(job.LastSuccess.Int64),
		}
		switch job.LastResult.String {
		case "succeeded":
			view.Result = "Succeeded"
		case "failed":
			view.Result = "Failed"
		}
		view.Unfinished = !view.Running && job.LastRun > 0 && job.LastFinished.Int64 < int64(job.LastRun)
		data.Jobs = append(data.Jobs, view)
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

type feedView struct {
	model.NewsSource
	Jobs            []model.Crontab
	State, Schedule string
}

type feedsPage struct {
	page
	pagination
	Feeds     []feedView
	Icons     []model.NewsSource
	Groups    []string
	NewSource model.NewsSource
}

func (s *server) feeds(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var sources []model.NewsSource
	if err := db.Order("source").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&sources).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(sources) > pageSize
	if paging.HasNext {
		sources = sources[:pageSize]
	}
	var icons []model.NewsSource
	if err := db.Table("files").
		Select("files.file AS icon, COALESCE(MIN(news_sources.title), files.name) AS title").
		Joins("LEFT JOIN news_sources ON news_sources.icon = files.file").
		Where(sourceIconCondition, sourceIconPath, true).
		Group("files.file, files.name").Order("files.file").Limit(501).Scan(&icons).Error; err != nil {
		s.internalError(w, err)
		return
	}
	if len(icons) > 500 {
		http.Error(w, "Too many icons for the feed editor.", http.StatusConflict)
		return
	}
	data := feedsPage{
		page: basePage("News and event feeds", "feeds", session), pagination: paging, Icons: icons,
		NewSource: model.NewsSource{Language: model.FeedMixed},
	}
	if err := db.Model(&model.NewsSource{}).Distinct("feed_group").Where("feed_group IS NOT NULL").
		Order("feed_group").Pluck("feed_group", &data.Groups).Error; err != nil {
		s.internalError(w, err)
		return
	}
	ids := make([]int64, 0, len(sources))
	for _, source := range sources {
		ids = append(ids, source.Source)
	}
	var jobs []model.Crontab
	if len(ids) > 0 {
		if err := db.Where("type = ? AND id IN ?", cron.NewsType, ids).Order("cron").Find(&jobs).Error; err != nil {
			s.internalError(w, err)
			return
		}
	}
	for _, source := range sources {
		view := feedView{NewsSource: source}
		for _, job := range jobs {
			if job.ID.Valid && job.ID.Int64 == source.Source {
				view.Jobs = append(view.Jobs, job)
			}
		}
		switch len(view.Jobs) {
		case 0:
			view.State, view.Schedule = "unscheduled", "No import schedule"
		case 1:
			view.State, view.Schedule = "paused", "Imports paused"
			if view.Jobs[0].Interval > 0 {
				view.State, view.Schedule = "active", "Every "+intervalLabel(view.Jobs[0].Interval)
			}
		default:
			view.State, view.Schedule = "attention", "Multiple import schedules"
		}
		data.Feeds = append(data.Feeds, view)
	}
	s.render(w, "feeds", data)
}

type feedInput struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	IconID     int64  `json:"icon_id"`
	Interval   int32  `json:"interval"`
	EventsOnly bool   `json:"events_only"`
	Language   string `json:"language"`
	FeedGroup  string `json:"feed_group"`
}

type feedAuditDetails struct {
	Before feedInput `json:"before"`
	After  feedInput `json:"after"`
}

func intervalLabel(seconds int32) string {
	if seconds <= 0 {
		return "Not scheduled"
	}
	for _, unit := range []struct {
		seconds int32
		name    string
	}{{86400, "day"}, {3600, "hour"}, {60, "minute"}, {1, "second"}} {
		if seconds%unit.seconds == 0 {
			count := seconds / unit.seconds
			if count == 1 {
				return "1 " + unit.name
			}
			return fmt.Sprintf("%d %ss", count, unit.name)
		}
	}
	panic("unreachable interval unit")
}

var feedGroupPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func parseFeed(r *http.Request) (feedInput, error) {
	id, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 32)
	if err != nil || id < 0 {
		return feedInput{}, fmt.Errorf("invalid source ID")
	}
	icon, err := strconv.ParseInt(r.PostForm.Get("icon"), 10, 32)
	if err != nil || icon <= 0 {
		return feedInput{}, fmt.Errorf("choose an existing icon")
	}
	interval, err := strconv.ParseInt(r.PostForm.Get("interval"), 10, 32)
	if err != nil || interval < 60 || interval > 31536000 {
		return feedInput{}, fmt.Errorf("import interval must be between 60 and 31536000 seconds")
	}
	title := strings.TrimSpace(r.PostForm.Get("title"))
	if title == "" || len(title) > 255 {
		return feedInput{}, fmt.Errorf("title must contain between 1 and 255 bytes")
	}
	feedURL := strings.TrimSpace(r.PostForm.Get("url"))
	u, err := url.Parse(feedURL)
	if err != nil || len(feedURL) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return feedInput{}, fmt.Errorf("feed URL must be an absolute HTTPS URL without credentials or fragment")
	}
	switch r.PostForm.Get("enabled") {
	case "on":
	case "":
		interval = 0
	default:
		return feedInput{}, fmt.Errorf("invalid import enabled value")
	}
	eventsOnly := r.PostForm.Get("events_only")
	if eventsOnly != "" && eventsOnly != "on" {
		return feedInput{}, fmt.Errorf("invalid events only value")
	}
	language := r.PostForm.Get("language")
	group := strings.ToLower(strings.TrimSpace(r.PostForm.Get("feed_group")))
	if !r.PostForm.Has("language") && !r.PostForm.Has("feed_group") {
		// Older forms lack both fields. Preserve existing settings on edit.
		if id == 0 {
			language = model.FeedMixed
		}
	} else {
		switch language {
		case model.FeedGerman, model.FeedEnglish:
		case model.FeedMixed:
			if group != "" {
				return feedInput{}, fmt.Errorf("mixed-language feeds must leave the feed group blank")
			}
		default:
			return feedInput{}, fmt.Errorf("select German, English or Mixed")
		}
		if group != "" && !feedGroupPattern.MatchString(group) {
			return feedInput{}, fmt.Errorf("use up to 64 letters, numbers or hyphens for the feed group, starting with a letter or number")
		}
	}
	return feedInput{
		ID: id, Title: title, URL: feedURL, IconID: icon, Interval: int32(interval),
		EventsOnly: eventsOnly == "on", Language: language, FeedGroup: group,
	}, nil
}

// sourceIconCondition matches the files the feed editor offers as icons: icons of existing
// sources and downloaded news source icons. Other files, such as feedback uploads, are private.
const sourceIconCondition = "(EXISTS (SELECT 1 FROM news_sources WHERE news_sources.icon = files.file) OR (files.path = ? AND files.downloaded = ?))"

const sourceIconPath = "news/sources/"

var errMultipleSchedules = errors.New("source has multiple news schedules; resolve them before editing")
var errDuplicateEdition = errors.New("this group already has a feed in that language")
var errFeedTypeMismatch = errors.New("both feeds in a group must have the same Events only setting")

func checkFeedGroup(tx *gorm.DB, input feedInput) error {
	if input.FeedGroup == "" {
		return nil
	}
	var peers []model.NewsSource
	if err := tx.Where("feed_group = ? AND source <> ?", input.FeedGroup, input.ID).Find(&peers).Error; err != nil {
		return err
	}
	for _, peer := range peers {
		if peer.Language == input.Language {
			return errDuplicateEdition
		}
		if peer.EventsOnly != input.EventsOnly {
			return errFeedTypeMismatch
		}
	}
	return nil
}

func (s *server) saveFeed(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	input, err := parseFeed(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		// Lock the version row first so concurrent feed saves cannot both
		// validate against an empty group. Failed saves roll back this bump.
		version := tx.Model(&model.NewsCacheVersion{}).Where("id = ?", 1).UpdateColumn("version", gorm.Expr("version + 1"))
		if version.Error != nil {
			return version.Error
		}
		if version.RowsAffected != 1 {
			return errors.New("news cache version is missing")
		}
		var source model.NewsSource
		if input.ID != 0 {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&source, input.ID).Error; err != nil {
				return err
			}
		}
		if input.Language == "" {
			input.Language, input.FeedGroup = source.Language, source.FeedGroup.String
		}
		if err := checkFeedGroup(tx, input); err != nil {
			return err
		}
		group := null.NewString(input.FeedGroup, input.FeedGroup != "")
		var icon model.File
		if err := tx.Where(sourceIconCondition, sourceIconPath, true).Where("files.file = ?", input.IconID).Take(&icon).Error; err != nil {
			return err
		}
		var jobs []model.Crontab
		if input.ID != 0 {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("type = ? AND id = ?", cron.NewsType, input.ID).Find(&jobs).Error; err != nil {
				return err
			}
		}
		if len(jobs) > 1 {
			return errMultipleSchedules
		}
		before := feedInput{
			ID: source.Source, Title: source.Title, URL: source.URL.String, IconID: source.FileID,
			EventsOnly: source.EventsOnly, Language: source.Language, FeedGroup: source.FeedGroup.String,
		}
		if len(jobs) == 1 {
			before.Interval = jobs[0].Interval
		}
		action := "feed.update"
		if input.ID == 0 {
			action = "feed.create"
			source = model.NewsSource{
				Title: input.Title, URL: null.StringFrom(input.URL), FileID: input.IconID,
				EventsOnly: input.EventsOnly, Language: input.Language, FeedGroup: group,
			}
			if err := tx.Omit(clause.Associations).Create(&source).Error; err != nil {
				return err
			}
			input.ID = source.Source
		} else if err := tx.Model(&source).Updates(map[string]any{
			"title": input.Title, "url": input.URL, "icon": input.IconID, "events_only": input.EventsOnly,
			"language": input.Language, "feed_group": group,
		}).Error; err != nil {
			return err
		}
		if len(jobs) == 0 {
			job := model.Crontab{Type: null.StringFrom(cron.NewsType), ID: null.IntFrom(source.Source), Interval: input.Interval}
			if err := tx.Create(&job).Error; err != nil {
				return err
			}
			// GORM's default tag treats a zero interval as unspecified on insert.
			if input.Interval == 0 {
				if err := tx.Model(&job).UpdateColumn("interval", 0).Error; err != nil {
					return err
				}
			}
		} else if err := tx.Model(&jobs[0]).UpdateColumn("interval", input.Interval).Error; err != nil {
			return err
		}
		details, err := json.Marshal(feedAuditDetails{Before: before, After: input})
		if err != nil {
			return err
		}
		if err := tx.Create(&model.AdminAudit{
			Subject: session.Subject, Action: action, SourceID: null.IntFrom(source.Source), Details: string(details),
		}).Error; err != nil {
			return err
		}
		return nil
	})
	if errors.Is(err, errMultipleSchedules) || errors.Is(err, errDuplicateEdition) || errors.Is(err, errFeedTypeMismatch) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Source or icon not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/feeds", http.StatusSeeOther)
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

type auditPage struct {
	page
	pagination
	Days   []auditDay
	Actors []auditActor
	Filter auditFilter
	// ItemLabel names the item whose history is shown, if filtered to one.
	ItemLabel, ItemURL string
	// Total is the number of changes matching the filter; First and Last
	// are the positions of the shown changes.
	Total       int64
	First, Last int
}

type auditFilter struct {
	Actor, Kind, From, To, Item string
	ID, EventID, SourceID       int64
}

// auditItem matches item references such as "event 4412" or "Source #12".
var auditItem = regexp.MustCompile(`(?i)^\s*(event|source)\s*#?\s*(\d+)\s*$`)

func (f auditFilter) Active() bool {
	return f.Actor != "" || f.Kind != "" || f.From != "" || f.To != "" || f.ID != 0 || f.EventID != 0 || f.SourceID != 0
}

type auditActor struct {
	Subject, Name string
}

type auditDay struct {
	Label   string
	Date    time.Time
	Entries []auditEntry
}

type auditChange struct {
	Field, Before, After string
}

// Mode chooses how a change is shown: "inline" values are short enough to
// show whole, "url" values have no spaces and are shown whole with their
// shared prefix dimmed, and "words" and "text" values highlight the changed
// words, inline or as before and after excerpts.
func (c auditChange) Mode() string {
	switch {
	case c.Before == "" || c.After == "" || len(c.Before)+len(c.After) <= 40:
		return "inline"
	case !strings.ContainsFunc(c.Before+c.After, unicode.IsSpace):
		return "url"
	case len(c.Before)+len(c.After) > 120 || strings.ContainsRune(c.Before+c.After, '\n'):
		return "text"
	default:
		return "words"
	}
}

// Prefix returns the part of both values up to the last shared slash.
func (c auditChange) Prefix() string {
	n := 0
	for n < len(c.Before) && n < len(c.After) && c.Before[n] == c.After[n] {
		n++
	}
	return c.Before[:strings.LastIndexByte(c.Before[:n], '/')+1]
}

type auditDiff struct {
	Before, After []diffSegment
	// Removed and Added report whether any text was removed or added.
	Removed, Added bool
	// Shortened is set if unchanged text was left out of the excerpts.
	Shortened bool
}

// Diff marks the words that differ between the values. For long text, it
// keeps only the changed passages and some context.
func (c auditChange) Diff() auditDiff {
	before, after := wordDiff(c.Before, c.After)
	if c.Mode() != "text" {
		return auditDiff{Before: before, After: after}
	}
	diff := auditDiff{Removed: anyChanged(before), Added: anyChanged(after)}
	var shortenedBefore, shortenedAfter bool
	diff.Before, shortenedBefore = excerpt(before)
	diff.After, shortenedAfter = excerpt(after)
	// A side without changes is only shown in the full text.
	diff.Shortened = shortenedBefore && diff.Removed || shortenedAfter && diff.Added || !diff.Removed || !diff.Added
	return diff
}

func anyChanged(segments []diffSegment) bool {
	for _, segment := range segments {
		if segment.Changed {
			return true
		}
	}
	return false
}

type auditEntry struct {
	model.AdminAudit
	Title, ActionLabel, Target, ActorName string
	// Local is the time of the change in the admins' time zone.
	Local time.Time
	// Kind is one of added, edited, removed, hidden, or restored.
	Kind                             string
	Created, Removed, InvalidDetails bool
	Changes                          []auditChange
	HistoryURL, OpenURL              string
}

func auditView(entry model.AdminAudit) auditEntry {
	var view auditEntry
	switch {
	case entry.Action == "user.add" || entry.Action == "user.remove":
		view = userAuditView(entry)
	case entry.EventID.Valid:
		view = eventAuditView(entry)
		view.HistoryURL = fmt.Sprintf("/admin/audit?event=%d", entry.EventID.Int64)
		if entry.Action == "event.create" || entry.Action == "event.update" {
			view.OpenURL = fmt.Sprintf("/admin/events/%d", entry.EventID.Int64)
		}
	default:
		view = feedAuditView(entry)
		if entry.SourceID.Valid {
			view.HistoryURL = fmt.Sprintf("/admin/audit?source=%d", entry.SourceID.Int64)
		}
	}
	return view
}

func feedAuditView(entry model.AdminAudit) auditEntry {
	view := auditEntry{AdminAudit: entry, Target: fmt.Sprintf("Source #%d", entry.SourceID.Int64), ActionLabel: "Source edited", Kind: "edited", Created: entry.Action == "feed.create"}
	if view.Created {
		view.ActionLabel = "Source added"
		view.Kind = "added"
	}
	var details feedAuditDetails
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil {
		log.WithError(err).WithField("audit_id", entry.ID).Error("could not decode admin change details")
		view.InvalidDetails = true
		return view
	}
	if (entry.Action != "feed.create" && entry.Action != "feed.update") || !entry.SourceID.Valid || details.After.ID != entry.SourceID.Int64 || details.After.Title == "" {
		log.WithField("audit_id", entry.ID).Error("unsupported or inconsistent admin change details")
		view.InvalidDetails = true
		return view
	}
	view.Title = details.After.Title
	state := func(interval int32) string {
		if interval > 0 {
			return "Enabled"
		}
		return "Paused"
	}
	feedType := func(eventsOnly bool) string {
		if eventsOnly {
			return "Events only"
		}
		return "News and mixed"
	}
	changes := []auditChange{
		{"Title", details.Before.Title, details.After.Title},
		{"Feed URL", details.Before.URL, details.After.URL},
		{"Feed type", feedType(details.Before.EventsOnly), feedType(details.After.EventsOnly)},
		{"Language", details.Before.Language, details.After.Language},
		{"Feed group", details.Before.FeedGroup, details.After.FeedGroup},
		{"Icon", fmt.Sprintf("File #%d", details.Before.IconID), fmt.Sprintf("File #%d", details.After.IconID)},
		{"Imports", state(details.Before.Interval), state(details.After.Interval)},
		{"Import interval", intervalLabel(details.Before.Interval), intervalLabel(details.After.Interval)},
	}
	view.addChanges(changes)
	return view
}

func (view *auditEntry) addChanges(changes []auditChange) {
	for _, change := range changes {
		if view.Created && change.After == "" || view.Removed && change.Before == "" {
			continue
		}
		if view.Created || view.Removed || change.Before != change.After {
			view.Changes = append(view.Changes, change)
		}
	}
}

func (s *server) audit(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	filter := auditFilter{Actor: query.Get("actor"), Kind: query.Get("kind"), From: query.Get("from"), To: query.Get("to")}
	if item := query.Get("item"); item != "" {
		match := auditItem.FindStringSubmatch(item)
		if match == nil {
			http.Error(w, "invalid item filter, use for example \"event 4412\" or \"source 12\"", http.StatusBadRequest)
			return
		}
		query.Set(strings.ToLower(match[1]), match[2])
	}
	for name, target := range map[string]*int64{"id": &filter.ID, "event": &filter.EventID, "source": &filter.SourceID} {
		if value := query.Get(name); value != "" {
			if *target, err = strconv.ParseInt(value, 10, 64); err != nil || *target < 1 {
				http.Error(w, "invalid "+name+" filter", http.StatusBadRequest)
				return
			}
		}
	}
	switch {
	case filter.EventID != 0:
		filter.Item = fmt.Sprintf("event %d", filter.EventID)
	case filter.SourceID != 0:
		filter.Item = fmt.Sprintf("source %d", filter.SourceID)
	}
	db := s.db.WithContext(r.Context())
	entriesQuery := db.Model(&model.AdminAudit{})
	if filter.Actor != "" {
		entriesQuery = entriesQuery.Where("subject = ?", filter.Actor)
	}
	switch filter.Kind {
	case "":
	case "event", "feed", "user":
		entriesQuery = entriesQuery.Where("action LIKE ?", filter.Kind+".%")
	default:
		http.Error(w, "invalid kind filter", http.StatusBadRequest)
		return
	}
	if filter.ID != 0 {
		entriesQuery = entriesQuery.Where("id = ?", filter.ID)
	}
	if filter.EventID != 0 {
		entriesQuery = entriesQuery.Where("event_id = ?", filter.EventID)
	}
	for _, bound := range []struct {
		value, condition string
		days             int
	}{{filter.From, "created_at >= ?", 0}, {filter.To, "created_at < ?", 1}} {
		if bound.value == "" {
			continue
		}
		day, err := time.ParseInLocation("2006-01-02", bound.value, s.eventZone)
		if err != nil {
			http.Error(w, "invalid date filter", http.StatusBadRequest)
			return
		}
		entriesQuery = entriesQuery.Where(bound.condition, day.AddDate(0, 0, bound.days).UTC())
	}
	if filter.SourceID != 0 {
		entriesQuery = entriesQuery.Where("source_id = ? AND event_id IS NULL", filter.SourceID)
	}
	var total int64
	if err := entriesQuery.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		s.internalError(w, err)
		return
	}
	var entries []model.AdminAudit
	if err := entriesQuery.Order("id DESC").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&entries).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(entries) > pageSize
	if paging.HasNext {
		entries = entries[:pageSize]
	}
	var subjects []string
	if err := db.Model(&model.AdminAudit{}).Distinct("subject").Order("subject").Pluck("subject", &subjects).Error; err != nil {
		s.internalError(w, err)
		return
	}
	names := make(map[string]string, len(subjects))
	if len(subjects) > 0 {
		var users []model.AdminUser
		if err := db.Select("subject", "display_name").Where("subject IN ?", subjects).Find(&users).Error; err != nil {
			s.internalError(w, err)
			return
		}
		for _, user := range users {
			if user.DisplayName != "" {
				names[user.Subject] = user.DisplayName
			}
		}
	}
	data := auditPage{page: basePage("Change history", "audit", session), pagination: paging, Filter: filter, Total: total}
	if len(entries) > 0 {
		data.First = (paging.Number-1)*pageSize + 1
		data.Last = data.First + len(entries) - 1
	}
	for _, subject := range subjects {
		data.Actors = append(data.Actors, auditActor{Subject: subject, Name: names[subject]})
	}
	views := make([]auditEntry, 0, len(entries))
	for _, entry := range entries {
		view := auditView(entry)
		view.ActorName = names[entry.Subject]
		view.Local = entry.CreatedAt.In(s.eventZone)
		views = append(views, view)
	}
	data.Days = auditDays(views, time.Now().In(s.eventZone))
	if filter.EventID != 0 || filter.SourceID != 0 {
		data.ItemLabel = fmt.Sprintf("Source #%d", filter.SourceID)
		if filter.EventID != 0 {
			data.ItemLabel = fmt.Sprintf("Event #%d", filter.EventID)
		}
		// Entries are newest first, so this is the most recent title.
		var title string
		for _, view := range views {
			title = cmp.Or(title, view.Title)
			data.ItemURL = cmp.Or(data.ItemURL, view.OpenURL)
		}
		if title != "" {
			data.ItemLabel = title + " (" + data.ItemLabel + ")"
		}
	}
	s.render(w, "audit", data)
}

// auditDays groups entries by calendar day in the time zone of now, keeping their order.
func auditDays(entries []auditEntry, now time.Time) []auditDay {
	dayOf := func(t time.Time) time.Time {
		year, month, day := t.In(now.Location()).Date()
		return time.Date(year, month, day, 0, 0, 0, 0, now.Location())
	}
	today := dayOf(now)
	var days []auditDay
	for _, entry := range entries {
		date := dayOf(entry.CreatedAt)
		if len(days) == 0 || !days[len(days)-1].Date.Equal(date) {
			label := date.Format("Monday, 2006-01-02")
			switch {
			case date.Equal(today):
				label = "Today · " + label
			case date.Equal(today.AddDate(0, 0, -1)):
				label = "Yesterday · " + label
			}
			days = append(days, auditDay{Label: label, Date: date})
		}
		days[len(days)-1].Entries = append(days[len(days)-1].Entries, entry)
	}
	return days
}
