package admin

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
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
	Jobs          []model.Crontab
	State         string // "active", "broken", "attention", "paused", "unscheduled", "archived"
	Schedule      string
	Broken        bool
	ProblemTitle  string
	ProblemDetail string
	LastError     string
}

type feedsPage struct {
	page
	pagination
	Feeds         []feedView
	Icons         []model.NewsSource
	Groups        []string
	NewSource     model.NewsSource
	ShowArchived  bool
	ActiveCount   int64
	ArchivedCount int64
	Query         string
}

func (s *server) feeds(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var showArchived bool
	switch r.URL.Query().Get("status") {
	case "", "active":
	case "archived":
		showArchived = true
	default:
		http.Error(w, "Invalid status filter.", http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var activeCount, archivedCount int64
	if err := db.Model(&model.NewsSource{}).Where("archived = ?", false).Count(&activeCount).Error; err != nil {
		s.internalError(w, err)
		return
	}
	if err := db.Model(&model.NewsSource{}).Where("archived = ?", true).Count(&archivedCount).Error; err != nil {
		s.internalError(w, err)
		return
	}
	var sources []model.NewsSource
	if err := db.Where("archived = ?", showArchived).Order("source").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&sources).Error; err != nil {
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
		NewSource:    model.NewsSource{Language: model.FeedMixed},
		ShowArchived: showArchived, ActiveCount: activeCount, ArchivedCount: archivedCount,
		Query: r.URL.Query().Encode(),
	}
	if err := db.Model(&model.NewsSource{}).Distinct("feed_group").Where("feed_group IS NOT NULL AND archived = ?", false).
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
	now := time.Now()
	for _, source := range sources {
		view := feedView{NewsSource: source}
		for _, job := range jobs {
			if job.ID.Valid && job.ID.Int64 == source.Source {
				view.Jobs = append(view.Jobs, job)
			}
		}
		switch {
		case source.Archived:
			view.State, view.Schedule = "archived", "Archived"
		case len(view.Jobs) == 0:
			view.State, view.Schedule = "unscheduled", "No import schedule"
		case len(view.Jobs) > 1:
			view.State, view.Schedule = "attention", "Multiple import schedules"
			view.Broken = true
			view.ProblemTitle = "Multiple import schedules"
			view.ProblemDetail = "Resolve the extra crontab rows before editing, or archive this source."
		default:
			job := view.Jobs[0]
			if job.Interval <= 0 {
				view.State, view.Schedule = "paused", "Imports paused"
				break
			}
			view.Schedule = "Every " + intervalLabel(job.Interval)
			switch {
			case !source.URL.Valid || strings.TrimSpace(source.URL.String) == "":
				view.State = "broken"
				view.Broken = true
				view.ProblemTitle = "No feed URL configured"
				view.ProblemDetail = "Imports are enabled, but there is no URL to fetch."
			case job.LastResult.String == "failed":
				view.State = "broken"
				view.Broken = true
				view.LastError = job.LastError.String
				finished := unixTime(job.LastFinished.Int64)
				success := unixTime(job.LastSuccess.Int64)
				if !finished.IsZero() {
					view.ProblemTitle = "Last import failed " + ago(now, finished)
				} else {
					view.ProblemTitle = "Last import failed"
				}
				if !success.IsZero() {
					view.ProblemDetail = "Last succeeded " + ago(now, success) + "."
				} else {
					view.ProblemDetail = "No successful import recorded."
				}
			default:
				view.State = "active"
			}
		}
		data.Feeds = append(data.Feeds, view)
	}
	s.render(w, "feeds", data)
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
var errArchivedDuplicateEdition = errors.New("an archived source in this group already uses that language")
var errFeedTypeMismatch = errors.New("both feeds in a group must have the same Events only setting")
var errFeedArchived = errors.New("archived source cannot be edited; restore it first")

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
			if peer.Archived {
				return errArchivedDuplicateEdition
			}
			return errDuplicateEdition
		}
		if !peer.Archived && peer.EventsOnly != input.EventsOnly {
			return errFeedTypeMismatch
		}
	}
	return nil
}

func bumpNewsCacheVersion(tx *gorm.DB) error {
	version := tx.Model(&model.NewsCacheVersion{}).Where("id = ?", 1).UpdateColumn("version", gorm.Expr("version + 1"))
	if version.Error != nil {
		return version.Error
	}
	if version.RowsAffected != 1 {
		return errors.New("news cache version is missing")
	}
	return nil
}

func applyFeedSave(tx *gorm.DB, subject string, input feedInput) (model.NewsSource, error) {
	// Lock the version row first so concurrent feed saves cannot both
	// validate against an empty group. Failed saves roll back this bump.
	if err := bumpNewsCacheVersion(tx); err != nil {
		return model.NewsSource{}, err
	}
	var source model.NewsSource
	if input.ID != 0 {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&source, input.ID).Error; err != nil {
			return model.NewsSource{}, err
		}
		if source.Archived {
			return model.NewsSource{}, errFeedArchived
		}
	}
	if input.Language == "" {
		input.Language, input.FeedGroup = source.Language, source.FeedGroup.String
	}
	if err := checkFeedGroup(tx, input); err != nil {
		return model.NewsSource{}, err
	}
	group := null.NewString(input.FeedGroup, input.FeedGroup != "")
	var icon model.File
	if err := tx.Where(sourceIconCondition, sourceIconPath, true).Where("files.file = ?", input.IconID).Take(&icon).Error; err != nil {
		return model.NewsSource{}, err
	}
	var jobs []model.Crontab
	if input.ID != 0 {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("type = ? AND id = ?", cron.NewsType, input.ID).Find(&jobs).Error; err != nil {
			return model.NewsSource{}, err
		}
	}
	if len(jobs) > 1 {
		return model.NewsSource{}, errMultipleSchedules
	}
	before := feedInput{
		ID: source.Source, Title: source.Title, URL: source.URL.String, IconID: source.FileID,
		EventsOnly: source.EventsOnly, Language: source.Language, FeedGroup: source.FeedGroup.String,
	}
	if len(jobs) == 1 {
		before.Interval = jobs[0].Interval
	}
	action := feedUpdated
	if input.ID == 0 {
		action = feedCreated
		source = model.NewsSource{
			Title: input.Title, URL: null.StringFrom(input.URL), FileID: input.IconID,
			EventsOnly: input.EventsOnly, Language: input.Language, FeedGroup: group,
		}
		if err := tx.Omit(clause.Associations).Create(&source).Error; err != nil {
			return model.NewsSource{}, err
		}
		input.ID = source.Source
	} else if err := tx.Model(&source).Updates(map[string]any{
		"title": input.Title, "url": input.URL, "icon": input.IconID, "events_only": input.EventsOnly,
		"language": input.Language, "feed_group": group,
	}).Error; err != nil {
		return model.NewsSource{}, err
	}
	if len(jobs) == 0 {
		job := model.Crontab{Type: null.StringFrom(cron.NewsType), ID: null.IntFrom(source.Source), Interval: input.Interval}
		if err := tx.Create(&job).Error; err != nil {
			return model.NewsSource{}, err
		}
		// GORM's default tag treats a zero interval as unspecified on insert.
		if input.Interval == 0 {
			if err := tx.Model(&job).UpdateColumn("interval", 0).Error; err != nil {
				return model.NewsSource{}, err
			}
		}
	} else if err := tx.Model(&jobs[0]).UpdateColumn("interval", input.Interval).Error; err != nil {
		return model.NewsSource{}, err
	}
	return source, recordChange(tx, subject, action, feedChange{Before: before, After: input})
}

func (s *server) saveFeed(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	input, err := parseFeed(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		_, err := applyFeedSave(tx, session.Subject, input)
		return err
	})
	if errors.Is(err, errMultipleSchedules) || errors.Is(err, errDuplicateEdition) || errors.Is(err, errArchivedDuplicateEdition) || errors.Is(err, errFeedTypeMismatch) || errors.Is(err, errFeedArchived) {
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
	http.Redirect(w, r, "/feeds", http.StatusSeeOther)
}

func (s *server) archiveFeed(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	action := r.PostForm.Get("action")
	if err != nil || id <= 0 || (action != "archive" && action != "restore") {
		http.Error(w, "Invalid source or action.", http.StatusBadRequest)
		return
	}
	wantArchived := action == "archive"
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		if err := bumpNewsCacheVersion(tx); err != nil {
			return err
		}
		var source model.NewsSource
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&source, id).Error; err != nil {
			return err
		}
		if source.Archived == wantArchived {
			return nil
		}
		var jobs []model.Crontab
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("type = ? AND id = ?", cron.NewsType, source.Source).Find(&jobs).Error; err != nil {
			return err
		}
		before := feedInput{
			ID: source.Source, Title: source.Title, URL: source.URL.String, IconID: source.FileID,
			EventsOnly: source.EventsOnly, Language: source.Language, FeedGroup: source.FeedGroup.String,
			Archived: source.Archived,
		}
		if len(jobs) == 1 {
			before.Interval = jobs[0].Interval
		} else {
			for _, job := range jobs {
				if job.Interval > before.Interval {
					before.Interval = job.Interval
				}
			}
		}
		if err := tx.Model(&source).UpdateColumn("archived", wantArchived).Error; err != nil {
			return err
		}
		if wantArchived && len(jobs) > 0 {
			if err := tx.Model(&model.Crontab{}).
				Where("type = ? AND id = ?", cron.NewsType, source.Source).
				UpdateColumn("interval", 0).Error; err != nil {
				return err
			}
		}
		after := before
		after.Archived = wantArchived
		if wantArchived {
			after.Interval = 0
		}
		change := feedRestored
		if wantArchived {
			change = feedArchived
		}
		return recordChange(tx, session.Subject, change, feedChange{Before: before, After: after})
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Source not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	target := "/feeds"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

type directoryEntry struct {
	Name, Language, Collection, ImageURL string
	Description, LinkURL, ImageCaption   null.String
	ClubID                               uint64
	ClubName                             string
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

func (s *server) loadDirectoryLinkIndex(db *gorm.DB, kind string) (*model.DirectoryLinkIndex, error) {
	var links []model.ClubDirectoryLink
	if err := db.Preload("Club").Where("directory_kind = ?", kind).Find(&links).Error; err != nil {
		return nil, err
	}
	return model.NewDirectoryLinkIndex(links), nil
}

func (s *server) groups(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var groups []model.StudentClub
	if err := db.Preload("StudentClubCollection").Preload("Image").
		Order("name").Order("id").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&groups).Error; err != nil {
		s.internalError(w, err)
		return
	}
	linkIndex, err := s.loadDirectoryLinkIndex(db, model.DirectoryKindClub)
	if err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(groups) > pageSize
	if paging.HasNext {
		groups = groups[:pageSize]
	}
	data := directoryPage{page: basePage("Student groups", "groups", session), pagination: paging}
	for _, group := range groups {
		entry := directoryEntry{
			Name: group.Name, Language: group.Language, Collection: group.StudentClubCollection.Name,
			Description: group.Description, LinkURL: group.LinkUrl, ImageCaption: group.ImageCaption,
			ImageURL: localImageURL(group.Image),
		}
		if link, ok := linkIndex.Match(model.DirectoryKindClub, group.Name, group.LinkUrl); ok {
			entry.ClubID = link.ClubID
			entry.ClubName = link.Club.Name
		}
		data.Entries = append(data.Entries, entry)
	}
	s.render(w, "groups", data)
}

func (s *server) councils(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var councils []model.StudentCouncil
	if err := db.Preload("StudentCouncilCollection").Preload("Image").
		Order("name").Order("id").Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Find(&councils).Error; err != nil {
		s.internalError(w, err)
		return
	}
	linkIndex, err := s.loadDirectoryLinkIndex(db, model.DirectoryKindCouncil)
	if err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(councils) > pageSize
	if paging.HasNext {
		councils = councils[:pageSize]
	}
	data := directoryPage{page: basePage("Student councils", "groups", session), pagination: paging, Councils: true}
	for _, council := range councils {
		entry := directoryEntry{
			Name: council.Name, Language: council.Language, Collection: council.StudentCouncilCollection.Name,
			Description: council.Description, LinkURL: council.LinkUrl, ImageCaption: council.ImageCaption,
			ImageURL: localImageURL(council.Image),
		}
		if link, ok := linkIndex.Match(model.DirectoryKindCouncil, council.Name, council.LinkUrl); ok {
			entry.ClubID = link.ClubID
			entry.ClubName = link.Club.Name
		}
		data.Entries = append(data.Entries, entry)
	}
	s.render(w, "groups", data)
}

type auditPage struct {
	page
	pagination
	Days   []auditDay
	Actors []auditActor
	Filter auditFilter
	Kinds  []auditKindOption
	// ItemLabel names the item whose history is shown, if filtered to one.
	ItemLabel, ItemURL string
	// Total is the number of changes matching the filter; First and Last
	// are the positions of the shown changes.
	Total       int64
	First, Last int
}

type auditActor struct {
	Subject, Name string
}

type auditDay struct {
	Label   string
	Date    time.Time
	Entries []auditEntry
}

func (s *server) audit(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	filter, err := parseAuditFilter(r.URL.Query(), s.eventZone)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	offset := (paging.Number - 1) * pageSize
	entries, total, err := queryChanges(db, filter, offset, pageSize)
	if err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = int64(offset+len(entries)) < total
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
		var members []model.ClubMember
		if err := db.Select("subject", "display_name").Where("subject IN ? AND display_name <> ''", subjects).
			Order("last_login_at DESC, id DESC").Find(&members).Error; err != nil {
			s.internalError(w, err)
			return
		}
		for _, member := range members {
			if names[member.Subject] == "" {
				names[member.Subject] = member.DisplayName
			}
		}
	}
	data := auditPage{page: basePage("Change history", "audit", session), pagination: paging, Filter: filter, Kinds: auditKindOptions(), Total: total}
	if len(entries) > 0 {
		data.First = (paging.Number-1)*pageSize + 1
		data.Last = data.First + len(entries) - 1
	}
	for _, subject := range subjects {
		data.Actors = append(data.Actors, auditActor{Subject: subject, Name: names[subject]})
	}
	for i := range entries {
		entries[i].ActorName = names[entries[i].Subject]
		entries[i].Local = entries[i].CreatedAt.In(s.eventZone)
	}
	data.Days = auditDays(entries, time.Now().In(s.eventZone))
	if data.ItemLabel = filter.itemLabel(); data.ItemLabel != "" {
		// Entries are newest first, so this is the most recent title.
		var title string
		for _, entry := range entries {
			title = cmp.Or(title, entry.Title)
			data.ItemURL = cmp.Or(data.ItemURL, entry.OpenURL)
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
