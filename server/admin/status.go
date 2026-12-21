package admin

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// Tones classify every status on the page. They map to CSS classes and always come with a text label.
const (
	toneOK    = "ok"
	toneInfo  = "info"
	toneWarn  = "warn"
	toneCrit  = "crit"
	toneMuted = "muted"
)

// schedulerStall is how long the scheduler may go without a poll; it polls every 30 seconds.
const schedulerStall = 2 * time.Minute

// overdueGrace allows for the poll interval and a slow poll before a due job counts as overdue.
const overdueGrace = 2 * time.Minute

// quietFeedAge is how long a scheduled feed may go without a new article before the page mentions it.
const quietFeedAge = 30 * 24 * time.Hour

var jobNames = map[string]string{
	cron.NewsType:             "News feed",
	cron.FileDownloadType:     "File downloads",
	cron.DishNameDownload:     "Canteen menus",
	cron.DailyDishDigestType:  "Daily dish push",
	cron.ModerationDigestType: "Moderation digest",
	cron.CanteenHeadcount:     "Canteen occupancy",
	cron.MovieType:            "TU Film",
	cron.FeedbackEmail:        "Feedback emails",
	cron.StudentClubType:      "Student groups",
	cron.StudentCouncilType:   "Student councils",
	cron.TUMOnlineStatusType:  "TUM IT status",
}

type statusTile struct {
	Label, Value, Detail, Tone string
}

type attentionItem struct {
	Tone, Title, Detail, Error, Link, LinkText string
	kind                                       string
}

type statusJob struct {
	ID                            int64
	Name, Kind, Schedule          string
	State, Tone, Note, Error      string
	LastStart, LastStartUTC, Next string
	rank                          int
	stalled                       bool
}

type freshnessRow struct {
	Label, Value, Detail, Tone, Link string
}

type integration struct {
	Name, Effect string
	Enabled      bool
}

type dashboardPage struct {
	page
	Verdict, Database, Scheduler statusTile
	Version, Uptime, Host        string
	Rendered, Started            string
	// DBFailed hides the database-backed sections; the process and scheduler parts still render.
	DBFailed     bool
	Attention    []attentionItem
	Notices      []attentionItem
	Config       []attentionItem
	Jobs         []statusJob
	OffJobs      []statusJob
	JobSummary   string
	Freshness    []freshnessRow
	Integrations []integration
}

// statusFacts is everything the status page shows, gathered before any of it is judged.
type statusFacts struct {
	Now, Started time.Time
	Version      string
	Host         string
	Scheduler    cron.Status
	// DBErr is set when the database cannot be pinged or the crontab cannot be read.
	DBErr   error
	DBStats string
	Jobs    []model.Crontab
	// Feeds is nil when the news sources could not be read.
	Feeds []feedRow
	Fresh freshnessFacts
	// SMTP and Push report whether feedback email and FCM are configured.
	SMTP, Push bool
}

type freshnessFacts struct {
	NewsErr        error
	NewestBySource map[int64]time.Time

	MenuErr  error
	MenuWeek sql.NullInt64 // year*100 + ISO week of the latest menu
	MenuDay  bool          // whether today (a weekday) has a menu

	OccupancyErr error
	Occupancy    sql.NullTime

	EventsErr        error
	Upcoming, Drafts int64

	ModerationErr     error
	PendingModeration int64

	MovieErr      error
	NextScreening sql.NullTime

	DirectoryErr    error
	Clubs, Councils int64

	FeedbackErr    error
	Backlog        int64
	OldestFeedback sql.NullTime

	ServicesErr error
	Services    []model.ServiceStatusState
}

type feedRow struct {
	Source   int64
	Title    string
	Archived bool
}

var errTooManyJobs = errors.New("too many cron jobs")

func (s *server) dashboard(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	host, _ := os.Hostname()
	facts := statusFacts{
		Now: time.Now(), Started: s.started, Version: s.version, Host: host,
		Scheduler: s.cron.Status(), SMTP: smtpConfigured(), Push: fcm.Configured(),
	}
	if err := s.gatherFacts(s.db.WithContext(r.Context()), &facts); errors.Is(err, errTooManyJobs) {
		http.Error(w, "Too many cron jobs for this view; inspect the scheduler database.", http.StatusConflict)
		return
	}
	data := buildDashboard(facts, s.eventZone)
	data.page = basePage("System status", "status", session)
	status := http.StatusOK
	if data.DBFailed {
		status = http.StatusServiceUnavailable
	}
	s.renderStatus(w, status, "dashboard", data)
}

// gatherFacts reads the database. Only errTooManyJobs is returned; other failures are recorded in
// facts so the page can still render.
func (s *server) gatherFacts(db *gorm.DB, facts *statusFacts) error {
	sqlDB, err := db.DB()
	if err == nil {
		err = sqlDB.PingContext(db.Statement.Context)
	}
	if err != nil {
		log.WithError(err).Error("admin status page could not reach the database")
		facts.DBErr = err
		return nil
	}
	stats := sqlDB.Stats()
	facts.DBStats = fmt.Sprintf("%d open connections, %d in use", stats.OpenConnections, stats.InUse)
	if err := db.Order("cron").Limit(501).Find(&facts.Jobs).Error; err != nil {
		log.WithError(err).Error("admin status page could not read the crontab")
		facts.DBErr = err
		return nil
	}
	if len(facts.Jobs) > 500 {
		return errTooManyJobs
	}
	if err := db.Model(&model.NewsSource{}).Select("source, title, archived").Order("source").Limit(1000).Scan(&facts.Feeds).Error; err != nil {
		log.WithError(err).Warn("admin status page could not read news sources")
		facts.Feeds = nil
	} else if facts.Feeds == nil {
		facts.Feeds = []feedRow{}
	}

	f := &facts.Fresh
	var newest []struct {
		Src    int64
		Newest time.Time
	}
	f.NewsErr = db.Model(&model.News{}).Select("src, MAX(created) AS newest").Group("src").Scan(&newest).Error
	f.NewestBySource = make(map[int64]time.Time, len(newest))
	for _, row := range newest {
		f.NewestBySource[row.Src] = row.Newest
	}

	f.MenuErr = db.Model(&model.DishesOfTheWeek{}).Select("MAX(year * 100 + week)").Scan(&f.MenuWeek).Error
	if f.MenuErr == nil {
		year, week := facts.Now.In(s.eventZone).ISOWeek()
		if day := isoWeekday(facts.Now.In(s.eventZone)); day <= 4 {
			var today int64
			f.MenuErr = db.Model(&model.DishesOfTheWeek{}).Where("year = ? AND week = ? AND day = ?", year, week, day).Limit(1).Count(&today).Error
			f.MenuDay = today > 0
		}
	}

	f.OccupancyErr = db.Model(&model.CanteenHeadCount{}).Select("MAX(timestamp)").Scan(&f.Occupancy).Error

	f.EventsErr = db.Model(&model.Event{}).Where("published = ? AND starts_at >= ?", true, facts.Now).Count(&f.Upcoming).Error
	if f.EventsErr == nil {
		f.EventsErr = db.Model(&model.Event{}).Where("published = ? AND source_id IS NULL AND starts_at >= ?", false, facts.Now).Count(&f.Drafts).Error
	}

	f.ModerationErr = db.Model(&model.ModerationRequest{}).Where("status = ?", model.ModerationStatusPending).Count(&f.PendingModeration).Error

	f.MovieErr = db.Model(&model.Movie{}).Select("MIN(date)").Where("date >= ?", facts.Now).Scan(&f.NextScreening).Error

	f.DirectoryErr = db.Model(&model.StudentClub{}).Count(&f.Clubs).Error
	if f.DirectoryErr == nil {
		f.DirectoryErr = db.Model(&model.StudentCouncil{}).Count(&f.Councils).Error
	}

	var backlog struct {
		Count  int64
		Oldest sql.NullTime
	}
	f.FeedbackErr = db.Model(&model.Feedback{}).Select("COUNT(*) AS count, MIN(timestamp) AS oldest").Where("processed = ?", false).Scan(&backlog).Error
	f.Backlog, f.OldestFeedback = backlog.Count, backlog.Oldest

	f.ServicesErr = db.Order("service_key").Find(&f.Services).Error

	for name, err := range map[string]error{
		"news": f.NewsErr, "menus": f.MenuErr, "occupancy": f.OccupancyErr, "events": f.EventsErr,
		"moderation": f.ModerationErr, "movies": f.MovieErr, "directory": f.DirectoryErr,
		"feedback": f.FeedbackErr, "services": f.ServicesErr,
	} {
		if err != nil {
			log.WithError(err).WithField("row", name).Warn("admin status page could not load a freshness row")
		}
	}
	return nil
}

// isoWeekday numbers days like the menu table: 0 is Monday and 6 is Sunday.
func isoWeekday(t time.Time) int {
	return (int(t.Weekday()) + 6) % 7
}

// buildDashboard judges the facts. It does no I/O, so every state can be tested and previewed.
func buildDashboard(f statusFacts, zone *time.Location) dashboardPage {
	now, uptime := f.Now, f.Now.Sub(f.Started)
	data := dashboardPage{
		Version: f.Version, Uptime: durationLabel(uptime), Host: f.Host,
		Rendered: now.UTC().Format("2006-01-02 15:04:05 UTC"),
		Started:  f.Started.UTC().Format("2006-01-02 15:04 UTC"),
	}
	data.Scheduler = schedulerTile(f.Scheduler, now, uptime)

	if f.DBErr != nil {
		data.DBFailed = true
		data.Database = statusTile{Label: "Database", Value: "Unavailable", Detail: "Queries fail; see server logs", Tone: toneCrit}
		// The scheduler reads the same database, so its failure is not a second problem.
		data.Attention = append(data.Attention, attentionItem{
			Tone: toneCrit, Title: "Database unavailable",
			Detail: "The API cannot serve stored data and no imports run. Check the Cloud SQL proxy and the server logs.",
		})
		data.Verdict = verdictTile(data.Attention)
		return data
	}
	data.Database = statusTile{Label: "Database", Value: "Connected", Detail: f.DBStats, Tone: toneOK}
	data.Integrations = integrations(f.SMTP, f.Push)

	titles := make(map[int64]string, len(f.Feeds))
	for _, feed := range f.Feeds {
		titles[feed.Source] = feed.Title
	}
	jobItems := map[string][]attentionItem{}
	var stalled []string
	healthy, problems, standing := 0, 0, 0
	for _, job := range f.Jobs {
		view := assessJob(job, f.Scheduler.Running[job.Cron], titles, now, uptime, f.Push, f.SMTP)
		if view.Tone == toneMuted {
			data.OffJobs = append(data.OffJobs, view)
			continue
		}
		data.Jobs = append(data.Jobs, view)
		switch {
		case view.stalled:
			problems++
			stalled = append(stalled, view.Name)
		case view.Tone == toneCrit || view.Tone == toneWarn:
			problems++
			item := attentionItem{
				Tone: view.Tone, Title: view.Name + ": " + view.State, Detail: view.Note, Error: view.Error,
				Link: fmt.Sprintf("#job-%d", view.ID), LinkText: "Show job", kind: view.Kind,
			}
			if !cron.Handles(job.Type.String) || (job.Type.String == cron.FeedbackEmail && !f.SMTP) {
				problems--
				standing++
				data.Config = append(data.Config, item)
			} else {
				jobItems[job.Type.String] = append(jobItems[job.Type.String], item)
			}
		default:
			healthy++
		}
	}
	sortJobs(data.Jobs)
	sortJobs(data.OffJobs)
	data.JobSummary = fmt.Sprintf("%d healthy, %d need attention", healthy, problems)
	if standing > 0 {
		data.JobSummary += fmt.Sprintf(", %d misconfigured", standing)
	}

	// Items about what users see come first; sorting by tone keeps this order within a tone.
	rows, items := assessFreshness(f, zone, jobItems)
	data.Freshness = rows
	for _, item := range items {
		switch {
		case item.kind == "config":
			data.Config = append(data.Config, item)
		case item.Tone == toneInfo:
			data.Notices = append(data.Notices, item)
		default:
			data.Attention = append(data.Attention, item)
		}
	}
	if !f.SMTP && f.Fresh.Backlog > 0 {
		for i := range data.Config {
			if data.Config[i].kind == cron.FeedbackEmail {
				data.Config[i].Detail += " " + plural(int(f.Fresh.Backlog), "message") + " waiting now."
			}
		}
	}

	if len(stalled) > 0 && data.Scheduler.Tone == toneOK {
		// Polls succeed, so due jobs should start within 30 seconds. One root cause, one item.
		data.Scheduler = statusTile{Label: "Import scheduler", Value: "Not starting jobs", Tone: toneCrit,
			Detail: "Polling, but " + plural(len(stalled), "due job") + " did not start"}
		data.Attention = append(data.Attention, attentionItem{
			Tone: toneCrit, Title: "Scheduler polls but " + plural(len(stalled), "due job") + " did not start",
			Detail: strings.Join(stalled, ", ") + ". Check every replica's logs for \"Could not persist cron run\" or \"still in progress\".",
		})
	} else if data.Scheduler.Tone == toneCrit {
		data.Attention = append(data.Attention, attentionItem{
			Tone: toneCrit, Title: "Scheduler " + strings.ToLower(data.Scheduler.Value),
			Detail: data.Scheduler.Detail + ". No imports start until it recovers; check the server logs.",
		})
	}

	for _, kind := range sortedKeys(jobItems) {
		data.Attention = append(data.Attention, jobItems[kind]...)
	}
	sortAttention(data.Attention)
	data.Verdict = verdictTile(data.Attention)
	return data
}

// assessJob judges one crontab row. Results, errors and successes come from the row, so they cover
// every replica and survive restarts; running is known only for runs in this process.
func assessJob(job model.Crontab, running bool, titles map[int64]string, now time.Time, uptime time.Duration, push, smtp bool) statusJob {
	jobType := job.Type.String
	view := statusJob{ID: job.Cron, Name: jobNames[jobType], Kind: jobType, Schedule: "Off", Next: "—"}
	if view.Name == "" {
		view.Name = jobType
		if jobType == "" {
			view.Name = "Untyped job"
		}
	}
	if jobType == cron.NewsType && job.ID.Valid {
		if title, ok := titles[job.ID.Int64]; ok {
			view.Name = title
		} else {
			view.Name = fmt.Sprintf("News source %d", job.ID.Int64)
		}
		view.Kind = fmt.Sprintf("news · source %d", job.ID.Int64)
	} else if job.ID.Valid {
		view.Kind = fmt.Sprintf("%s · %d", jobType, job.ID.Int64)
	}
	interval := time.Duration(job.Interval) * time.Second
	if job.Interval > 0 {
		view.Schedule = "Every " + intervalLabel(job.Interval)
	}
	lastRun := time.Time{}
	view.LastStart = "Never"
	if job.LastRun > 0 {
		lastRun = time.Unix(int64(job.LastRun), 0)
		view.LastStart = ago(now, lastRun)
		view.LastStartUTC = lastRun.UTC().Format("2006-01-02 15:04:05 UTC")
	}
	finished, success := unixTime(job.LastFinished.Int64), unixTime(job.LastSuccess.Int64)
	failed := job.LastResult.String == "failed"
	// A start newer than the latest result runs on another replica now, or was interrupted.
	// Rows without any result predate result tracking, so they say nothing about the latest start.
	unfinished := !running && job.LastFinished.Valid && finished.Before(lastRun)
	set := func(rank int, tone, state, note string) {
		view.rank, view.Tone, view.State, view.Note = rank, tone, state, note
	}
	due := lastRun.Add(interval)
	if job.Interval > 0 && cron.Handles(jobType) {
		if due.After(now) {
			view.Next = "in " + durationLabel(due.Sub(now))
		} else {
			view.Next = "Due now"
		}
	}

	switch {
	case !cron.Handles(jobType):
		view.Next = "—"
		if job.Interval > 0 {
			set(2, toneWarn, "Ignored", "This server has no handler for this job type, so the row never runs. Delete or disable it.")
		} else {
			set(9, toneMuted, "Retired", "Job type is no longer run by this server.")
		}
	case job.Interval <= 0:
		set(9, toneMuted, "Off", "Disabled in the crontab.")
		if running {
			view.Note = "Disabled, but a run started " + ago(now, lastRun) + " is still in progress."
		}
	case jobType == cron.FeedbackEmail && !smtp:
		set(2, toneWarn, "No SMTP", "SMTP_URL is unset, so feedback stays queued in the database and is never emailed.")
	case !running && jobType != cron.DailyDishDigestType && jobType != cron.ModerationDigestType && !lastRun.IsZero() && now.After(due.Add(overdueGrace)):
		// Checked before failures: a failed job that is not retried points at the scheduler, not upstream.
		note := "Was due " + ago(now, due) + " but has not started."
		if failed && !unfinished {
			note = "Last run failed and the retry " + strings.TrimPrefix(note, "Was ")
			view.Error = job.LastError.String
		}
		set(0, toneCrit, "Overdue", note)
		view.stalled = true
	case running || unfinished:
		age := now.Sub(lastRun)
		switch {
		case age > time.Hour:
			// No import should take an hour; a start that old without a result is stuck or was lost.
			if running {
				set(2, toneWarn, "Stuck?", "Running for "+durationLabel(age)+"; later runs are skipped until it ends.")
			} else {
				set(2, toneWarn, "No result", "Started "+ago(now, lastRun)+" but no result was recorded: it was interrupted, or it is stuck on another replica.")
			}
		case running:
			set(5, toneInfo, "Running", "Started "+ago(now, lastRun)+" in this process.")
		default:
			set(5, toneInfo, "Running?", "Started "+ago(now, lastRun)+" on another replica, or interrupted.")
		}
	case failed:
		view.Error = job.LastError.String
		// A single failure retries at the next interval; only repeated failures are a problem.
		note := "Failed " + ago(now, finished) + "; "
		if success.IsZero() {
			set(1, toneWarn, "Failed", note+"no success recorded. Retries "+view.Next+".")
		} else if note += "last success " + ago(now, success) + "."; now.Sub(success) > 3*interval {
			set(0, toneCrit, "Failing", note)
		} else {
			set(1, toneWarn, "Failed", note+" Retries "+view.Next+".")
		}
	case jobType == cron.DailyDishDigestType:
		// The digest sends once per weekday morning, so its interval is not a deadline.
		view.Schedule, view.Next = "Weekday mornings", "—"
		switch {
		case !push:
			set(9, toneMuted, "Skipped", "Push notifications (FCM) are not configured, so the digest never sends.")
		case !lastRun.IsZero() && now.Sub(lastRun) > 4*24*time.Hour:
			set(2, toneWarn, "Not sent", "Last sent "+ago(now, lastRun)+".")
		default:
			set(6, toneOK, "On schedule", "Sends once per weekday morning.")
		}
	case jobType == cron.ModerationDigestType:
		// The moderation digest checks once per day at 15:00 Europe/Berlin, so its interval is not a deadline.
		view.Schedule, view.Next = "Daily at 15:00", "—"
		switch {
		case !smtp:
			set(9, toneMuted, "Skipped", "SMTP_URL is unset, so moderation digest emails are not sent.")
		case !lastRun.IsZero() && now.Sub(lastRun) > 36*time.Hour:
			set(2, toneWarn, "Not sent", "Last checked "+ago(now, lastRun)+".")
		default:
			set(6, toneOK, "On schedule", "Checks daily at 15:00 Europe/Berlin and emails opted-in admins when new items await review.")
		}
	case lastRun.IsZero() && uptime < overdueGrace:
		set(5, toneInfo, "Waiting", "The scheduler has not picked it up yet.")
	case lastRun.IsZero():
		set(0, toneCrit, "Never run", "Enabled but has never started.")
		view.stalled = true
	case job.LastResult.String == "succeeded":
		set(6, toneOK, "OK", "Succeeded "+ago(now, finished)+".")
	default:
		set(6, toneOK, "On schedule", "Started on time; no result recorded yet.")
	}
	return view
}

// unixTime converts Unix seconds from the crontab, where zero means never.
func unixTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

func schedulerTile(observation cron.Status, now time.Time, uptime time.Duration) statusTile {
	tile := statusTile{Label: "Import scheduler"}
	switch {
	case observation.LastPoll.IsZero() && uptime < schedulerStall:
		tile.Value, tile.Detail, tile.Tone = "Starting", "No poll yet", toneInfo
	case observation.LastPoll.IsZero():
		tile.Value, tile.Detail, tile.Tone = "Not polling", "No poll since start "+ago(now, now.Add(-uptime)), toneCrit
	case !observation.PollOK:
		tile.Value, tile.Detail, tile.Tone = "Poll failing", "Last poll "+ago(now, observation.LastPoll)+" could not read the crontab", toneCrit
	case now.Sub(observation.LastPoll) > schedulerStall:
		tile.Value, tile.Detail, tile.Tone = "Stalled", "Last poll "+ago(now, observation.LastPoll)+"; it should poll every 30 s", toneCrit
	default:
		tile.Value, tile.Detail, tile.Tone = "Polling", "Last poll "+ago(now, observation.LastPoll), toneOK
	}
	return tile
}

func verdictTile(items []attentionItem) statusTile {
	critical, warnings := 0, 0
	for _, item := range items {
		switch item.Tone {
		case toneCrit:
			critical++
		case toneWarn:
			warnings++
		}
	}
	tile := statusTile{Label: "Overall"}
	switch {
	case critical > 0:
		tile.Value, tile.Tone, tile.Detail = plural(critical, "problem"), toneCrit, "Users are affected"
		if warnings > 0 {
			tile.Detail = "and " + plural(warnings, "warning")
		}
	case warnings > 0:
		tile.Value, tile.Tone, tile.Detail = plural(warnings, "warning"), toneWarn, "Nothing user-facing is broken"
	default:
		tile.Value, tile.Tone, tile.Detail = "All clear", toneOK, "Nothing failing or stale"
	}
	return tile
}

// assessFreshness judges how current the data the apps serve is. Problems caused by a failing
// import replace that import's own item, so one cause shows up once.
func assessFreshness(f statusFacts, zone *time.Location, jobItems map[string][]attentionItem) ([]freshnessRow, []attentionItem) {
	now := f.Now
	var rows []freshnessRow
	var items []attentionItem
	unavailable := func(label string) {
		rows = append(rows, freshnessRow{Label: label, Value: "Unavailable", Detail: "Query failed; see server logs", Tone: toneMuted})
	}
	// cause folds a failing import into the item for the data it feeds, and returns its error text.
	cause := func(item *attentionItem, jobType string) {
		found := jobItems[jobType]
		if len(found) == 0 {
			return
		}
		delete(jobItems, jobType)
		item.Detail += " Cause: " + found[0].Title + " (" + strings.TrimSuffix(found[0].Detail, ".") + ")."
		if item.Error == "" {
			item.Error = found[0].Error
		}
		if item.Link == "" {
			item.Link, item.LinkText = found[0].Link, found[0].LinkText
		}
	}
	fr := f.Fresh

	// News: the newest article overall, plus sources that are failing, quiet or misconfigured.
	if fr.NewsErr != nil || f.Feeds == nil {
		unavailable("News")
	} else {
		archived := make(map[int64]bool, len(f.Feeds))
		for _, feed := range f.Feeds {
			if feed.Archived {
				archived[feed.Source] = true
			}
		}
		latest := time.Time{}
		for src, newest := range fr.NewestBySource {
			if archived[src] {
				continue
			}
			if newest.After(latest) {
				latest = newest
			}
		}
		schedules := make(map[int64][]model.Crontab)
		for _, job := range f.Jobs {
			if job.Type.String == cron.NewsType && job.ID.Valid {
				schedules[job.ID.Int64] = append(schedules[job.ID.Int64], job)
			}
		}
		activeFeeds, unscheduled, duplicated, quiet := 0, 0, 0, 0
		for _, feed := range f.Feeds {
			if feed.Archived {
				continue
			}
			activeFeeds++
			switch jobs := schedules[feed.Source]; {
			case len(jobs) == 0:
				unscheduled++
			case len(jobs) > 1:
				duplicated++
			case jobs[0].Interval > 0 && now.Sub(fr.NewestBySource[feed.Source]) > quietFeedAge:
				quiet++
			}
		}
		row := freshnessRow{Label: "News", Link: "/feeds", Tone: toneOK}
		parts := []string{plural(activeFeeds, "source")}
		if failing := jobItems[cron.NewsType]; len(failing) > 0 {
			row.Tone = toneWarn
			for _, item := range failing {
				if item.Tone == toneCrit {
					row.Tone = toneCrit
				}
			}
			parts = append(parts, fmt.Sprintf("%d failing", len(failing)))
		}
		if quiet > 0 {
			parts = append(parts, fmt.Sprintf("%d without new articles for 30+ days", quiet))
		}
		if latest.IsZero() {
			row.Value, row.Tone = "No articles", toneWarn
		} else {
			row.Value = "Newest article " + ago(now, latest)
			if now.Sub(latest) > 2*24*time.Hour {
				row.Tone = toneCrit
				item := attentionItem{Tone: toneCrit, Title: "No new news articles in " + durationLabel(now.Sub(latest)),
					Detail: "The apps show an outdated news feed.", Link: "/feeds", LinkText: "Open feeds"}
				cause(&item, cron.NewsType)
				items = append(items, item)
			}
		}
		row.Detail = strings.Join(parts, " · ")
		rows = append(rows, row)
		if unscheduled > 0 {
			items = append(items, attentionItem{Tone: toneWarn, kind: "config", Title: plural(unscheduled, "feed") + " without an import schedule",
				Detail: "These sources never update. Enable imports or archive them.", Link: "/feeds", LinkText: "Open feeds"})
		}
		if duplicated > 0 {
			items = append(items, attentionItem{Tone: toneWarn, kind: "config", Title: plural(duplicated, "feed") + " with several import schedules",
				Detail: "The feed editor refuses to edit these until the extra crontab rows are removed.", Link: "/feeds", LinkText: "Open feeds"})
		}
	}

	// Canteen menus: whether today has a menu, which is what users notice.
	if fr.MenuErr != nil {
		unavailable("Canteen menus")
	} else {
		local := now.In(zone)
		row := freshnessRow{Label: "Canteen menus", Tone: toneOK}
		if fr.MenuWeek.Valid {
			row.Value = fmt.Sprintf("Loaded through week %d / %d", fr.MenuWeek.Int64%100, fr.MenuWeek.Int64/100)
		} else {
			row.Value = "No menus loaded"
		}
		if isoWeekday(local) <= 4 {
			if fr.MenuDay {
				row.Value, row.Detail = "Today's menu is loaded", row.Value
			} else {
				row.Tone, row.Detail = toneCrit, "No menu for today"
				item := attentionItem{Tone: toneCrit, Title: "No canteen menu for today",
					Detail: "The apps show an empty menu for " + local.Format("Monday 2 January") + ". Expected only when canteens are closed, such as on holidays."}
				cause(&item, cron.DishNameDownload)
				items = append(items, item)
			}
		} else {
			row.Detail = "Weekend; canteens are closed"
		}
		rows = append(rows, row)
	}

	// Canteen occupancy: counts only change while canteens are open, so a quiet night or weekend is normal.
	switch {
	case fr.OccupancyErr != nil:
		unavailable("Canteen occupancy")
	case !fr.Occupancy.Valid:
		rows = append(rows, freshnessRow{Label: "Canteen occupancy", Value: "No data", Tone: toneMuted})
	default:
		row := freshnessRow{Label: "Canteen occupancy", Value: "Last change " + ago(now, fr.Occupancy.Time), Tone: toneOK}
		if now.Sub(fr.Occupancy.Time) > 3*24*time.Hour {
			row.Tone, row.Detail = toneWarn, "Counts usually change every opening day"
		}
		rows = append(rows, row)
	}

	// Events: what the apps list next, and drafts that nobody has published.
	if fr.EventsErr != nil {
		unavailable("Events")
	} else {
		row := freshnessRow{Label: "Events", Value: fmt.Sprintf("%d upcoming published", fr.Upcoming), Tone: toneOK, Link: "/events"}
		if fr.Drafts > 0 {
			row.Detail = plural(int(fr.Drafts), "upcoming draft") + " not published"
			row.Link = "/events?status=draft"
		}
		rows = append(rows, row)
	}

	switch {
	case fr.MovieErr != nil:
		unavailable("TU Film")
	case !fr.NextScreening.Valid:
		rows = append(rows, freshnessRow{Label: "TU Film", Value: "No upcoming screenings", Detail: "Normal outside the semester", Tone: toneMuted})
	default:
		rows = append(rows, freshnessRow{Label: "TU Film", Value: "Next screening " + fr.NextScreening.Time.In(zone).Format("Mon 2 Jan"), Tone: toneOK})
	}

	// Student directory: an empty table means the scraper broke and the apps list nothing.
	if fr.DirectoryErr != nil {
		unavailable("Student directory")
	} else {
		row := freshnessRow{Label: "Student directory", Value: fmt.Sprintf("%d groups, %d councils", fr.Clubs, fr.Councils), Tone: toneOK, Link: "/groups"}
		if fr.Clubs == 0 || fr.Councils == 0 {
			row.Tone = toneCrit
			item := attentionItem{Tone: toneCrit, Title: "Student directory is empty",
				Detail: row.Value + "; the apps show an empty list.", Link: "/groups", LinkText: "Open groups"}
			cause(&item, cron.StudentClubType)
			cause(&item, cron.StudentCouncilType)
			items = append(items, item)
		}
		rows = append(rows, row)
	}

	// Feedback: messages the email job has not sent yet.
	if fr.FeedbackErr != nil {
		unavailable("Feedback inbox")
	} else {
		row := freshnessRow{Label: "Feedback inbox", Value: "Nothing waiting", Tone: toneOK}
		if fr.Backlog > 0 {
			row.Value = plural(int(fr.Backlog), "message") + " not emailed yet"
			if fr.OldestFeedback.Valid {
				age := now.Sub(fr.OldestFeedback.Time)
				row.Detail = "Oldest from " + ago(now, fr.OldestFeedback.Time)
				switch {
				case !f.SMTP:
					// The SMTP configuration item already covers this.
					row.Tone = toneWarn
				case age > 2*time.Hour:
					row.Tone = toneCrit
				case age > 15*time.Minute:
					row.Tone = toneWarn
				}
				if f.SMTP && row.Tone != toneOK {
					item := attentionItem{Tone: row.Tone, Title: "Feedback is not being emailed",
						Detail: plural(int(fr.Backlog), "message") + " waiting, the oldest from " + ago(now, fr.OldestFeedback.Time) + "."}
					cause(&item, cron.FeedbackEmail)
					items = append(items, item)
				}
			}
		}
		rows = append(rows, row)
	}

	// TUM IT services as last seen by the status job; the apps show these to users.
	if fr.ServicesErr != nil {
		unavailable("TUM IT services")
	} else {
		row := freshnessRow{Label: "TUM IT services", Value: "All tracked services OK", Tone: toneOK}
		if len(fr.Services) == 0 {
			row.Value, row.Tone = "Not checked yet", toneMuted
		}
		var down []string
		for _, service := range fr.Services {
			if service.Status != model.ServiceStatusOK {
				down = append(down, fmt.Sprintf("%s is %s (since %s)", service.ServiceKey, service.Status, ago(now, service.UpdatedAt)))
			}
		}
		if len(down) > 0 {
			row.Value, row.Tone = plural(len(down), "service")+" not OK", toneInfo
			row.Detail = strings.Join(down, " · ")
			items = append(items, attentionItem{Tone: toneInfo, Title: "TUM reports " + strings.Join(down, ", "),
				Detail: "External outage; expect user reports."})
		}
		rows = append(rows, row)
	}

	// Club moderation queue: pending student club event and feed submissions.
	if fr.ModerationErr != nil {
		unavailable("Club moderation")
	} else {
		row := freshnessRow{Label: "Club moderation", Value: "Queue clear", Tone: toneOK, Link: "/moderation"}
		if fr.PendingModeration > 0 {
			row.Value = plural(int(fr.PendingModeration), "submission") + " awaiting review"
			row.Tone = toneInfo
			items = append(items, attentionItem{
				Tone: toneInfo, Title: plural(int(fr.PendingModeration), "club submission") + " awaiting moderation",
				Detail: "Review pending student club events and feed requests.",
				Link:   "/moderation", LinkText: "Open queue",
			})
		}
		rows = append(rows, row)
	}
	return rows, items
}

func smtpConfigured() bool {
	return strings.TrimSpace(os.Getenv("SMTP_URL")) != ""
}

func integrations(smtp, push bool) []integration {
	env := func(key string) bool { return strings.TrimSpace(os.Getenv(key)) != "" }
	return []integration{
		{Name: "Push notifications", Enabled: push, Effect: "FCM_ENABLED, FIREBASE_PROJECT_ID: dish digest and IT status alerts"},
		{Name: "Feedback email", Enabled: smtp, Effect: "SMTP_URL: app feedback reaches the team"},
		{Name: "Movie metadata", Enabled: env("OMDB_API_KEY"), Effect: "OMDB_API_KEY: TU Film ratings and covers"},
		{Name: "Error reporting", Enabled: env("SENTRY_DSN"), Effect: "SENTRY_DSN: errors reach Sentry"},
		{Name: "IT status sync", Enabled: env("FIREBASE_PROJECT_ID") && os.Getenv("TUMONLINE_STATUS_SYNC_ENABLED") == "true", Effect: "TUMONLINE_STATUS_SYNC_ENABLED: optional app banner for TUMonline outages"},
		{Name: "TUM NewsSpread", Enabled: env("TUM_NEWS_USER") && env("TUM_NEWS_PASS") && env("TUM_NEWS_CHANNEL_ID") && env("TUM_NEWS_MANDANT_ID") && env("TUM_NEWS_ABSENDER_ID"), Effect: "TUM_NEWS_USER, TUM_NEWS_PASS, TUM_NEWS_CHANNEL_ID, TUM_NEWS_MANDANT_ID, TUM_NEWS_ABSENDER_ID: publish approved events to campus Infoscreens"},
	}
}

func sortedKeys(m map[string][]attentionItem) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// sortJobs puts failures first and disabled jobs last.
func sortJobs(jobs []statusJob) {
	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].rank != jobs[j].rank {
			return jobs[i].rank < jobs[j].rank
		}
		return jobs[i].Name < jobs[j].Name
	})
}

func sortAttention(items []attentionItem) {
	sort.SliceStable(items, func(i, j int) bool { return toneRank(items[i].Tone) < toneRank(items[j].Tone) })
}

func toneRank(tone string) int {
	switch tone {
	case toneCrit:
		return 0
	case toneWarn:
		return 1
	case toneInfo:
		return 2
	default:
		return 3
	}
}

func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}

// ago describes how long before now t was, at the coarsest useful unit.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		return "in " + durationLabel(-d)
	}
	if d < 10*time.Second {
		return "just now"
	}
	return durationLabel(d) + " ago"
}

// durationLabel renders a duration with at most two units, such as "3 h 12 min".
func durationLabel(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		if m := int(d.Minutes()) % 60; m > 0 {
			return fmt.Sprintf("%d h %d min", int(d.Hours()), m)
		}
		return fmt.Sprintf("%d h", int(d.Hours()))
	default:
		days := int(d.Hours()) / 24
		if h := int(d.Hours()) % 24; h > 0 && days < 7 {
			return fmt.Sprintf("%d d %d h", days, h)
		}
		return fmt.Sprintf("%d d", days)
	}
}
