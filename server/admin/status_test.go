package admin

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

// statusNow is a Wednesday, when canteens serve a menu.
var statusNow = time.Date(2026, 12, 16, 10, 20, 0, 0, time.UTC)

func healthyFacts() statusFacts {
	now := statusNow
	return statusFacts{
		Now: now, Started: now.Add(-48 * time.Hour), SMTP: true, Push: true,
		Scheduler: cron.Status{LastPoll: now.Add(-10 * time.Second), PollOK: true, Running: map[int64]bool{}},
		Jobs: []model.Crontab{
			{Cron: 1, Type: null.StringFrom(cron.NewsType), ID: null.IntFrom(1), Interval: 3600, LastRun: int32(now.Add(-10 * time.Minute).Unix()),
				LastResult: null.StringFrom("succeeded"), LastFinished: null.IntFrom(now.Add(-9 * time.Minute).Unix()), LastSuccess: null.IntFrom(now.Add(-9 * time.Minute).Unix())},
			{Cron: 2, Type: null.StringFrom(cron.DishNameDownload), Interval: 3600, LastRun: int32(now.Add(-30 * time.Minute).Unix())},
		},
		Feeds: []feedRow{{Source: 1, Title: "TUM news"}},
		Fresh: freshnessFacts{
			NewestBySource: map[int64]time.Time{1: now.Add(-time.Hour)},
			MenuWeek:       sql.NullInt64{Int64: 202651, Valid: true}, MenuDay: true,
			Clubs: 10, Councils: 5,
		},
	}
}

func berlin(t *testing.T) *time.Location {
	zone, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	return zone
}

func TestDashboardHealthy(t *testing.T) {
	data := buildDashboard(healthyFacts(), berlin(t))
	require.Empty(t, data.Attention)
	require.Equal(t, toneOK, data.Verdict.Tone)
	require.Equal(t, "TUM news", data.Jobs[1].Name, "news jobs are named after their source")
}

func TestDashboardMergesOverdueJobsIntoSchedulerProblem(t *testing.T) {
	facts := healthyFacts()
	facts.Jobs[1].LastRun = int32(statusNow.Add(-3 * time.Hour).Unix())
	data := buildDashboard(facts, berlin(t))
	require.Equal(t, toneCrit, data.Scheduler.Tone)
	require.Len(t, data.Attention, 1)
	require.Contains(t, data.Attention[0].Detail, "Canteen menus")
}

func TestDashboardFoldsFailingImportIntoMissingMenu(t *testing.T) {
	facts := healthyFacts()
	facts.Fresh.MenuDay = false
	failJob(&facts.Jobs[1], statusNow.Add(-20*time.Minute), "eat-api timeout")
	data := buildDashboard(facts, berlin(t))
	require.Len(t, data.Attention, 1, "one cause, one item")
	require.Equal(t, "No canteen menu for today", data.Attention[0].Title)
	require.Equal(t, "eat-api timeout", data.Attention[0].Error)
	require.Equal(t, toneCrit, data.Verdict.Tone)
}

func TestDashboardSingleRetryableFailureIsAWarning(t *testing.T) {
	facts := healthyFacts()
	failJob(&facts.Jobs[0], statusNow.Add(-9*time.Minute), "503")
	data := buildDashboard(facts, berlin(t))
	require.Len(t, data.Attention, 1)
	require.Equal(t, toneWarn, data.Attention[0].Tone)
}

func TestDashboardStandingConfigDoesNotCountAsProblem(t *testing.T) {
	facts := healthyFacts()
	facts.SMTP = false
	facts.Jobs = append(facts.Jobs,
		model.Crontab{Cron: 3, Type: null.StringFrom("ticketsale"), Interval: 60, LastRun: 1},
		model.Crontab{Cron: 4, Type: null.StringFrom(cron.FeedbackEmail), Interval: 60, LastRun: int32(statusNow.Unix())})
	facts.Feeds = append(facts.Feeds, feedRow{Source: 2, Title: "Unscheduled"})
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Attention)
	require.Len(t, data.Config, 3)
	require.Equal(t, toneOK, data.Verdict.Tone)
}

func TestDashboardDatabaseDownIsOneProblem(t *testing.T) {
	facts := healthyFacts()
	facts.DBErr = errors.New("refused")
	facts.Scheduler.PollOK = false
	data := buildDashboard(facts, berlin(t))
	require.True(t, data.DBFailed)
	require.Len(t, data.Attention, 1)
	require.Equal(t, "1 problem", data.Verdict.Value)
}

func TestDashboardWeekendNeedsNoMenu(t *testing.T) {
	facts := healthyFacts()
	facts.Now = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	facts.Jobs, facts.Scheduler = nil, cron.Status{LastPoll: facts.Now, PollOK: true}
	facts.Fresh.NewestBySource[1] = facts.Now.Add(-time.Hour)
	facts.Fresh.MenuDay = false
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Attention)
}

func TestDashboardRunsElsewhereAreNotProblems(t *testing.T) {
	facts := healthyFacts()
	// Started 2 minutes ago, after the latest result: another replica is running it.
	facts.Jobs[0].LastRun = int32(statusNow.Add(-2 * time.Minute).Unix())
	facts.Jobs[0].LastFinished = null.IntFrom(statusNow.Add(-62 * time.Minute).Unix())
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Attention)
	require.Equal(t, "Running?", data.Jobs[0].State)
}

func TestDashboardStartWithoutResultForLongIsAWarning(t *testing.T) {
	facts := healthyFacts()
	facts.Jobs[0].LastRun = int32(statusNow.Add(-2 * time.Hour).Unix())
	facts.Jobs[0].Interval = 86400
	facts.Jobs[0].LastFinished = null.IntFrom(statusNow.Add(-26 * time.Hour).Unix())
	data := buildDashboard(facts, berlin(t))
	require.Len(t, data.Attention, 1)
	require.Equal(t, "TUM news: No result", data.Attention[0].Title)
}

func TestDashboardRepeatedFailureIsCritical(t *testing.T) {
	facts := healthyFacts()
	failJob(&facts.Jobs[0], statusNow.Add(-9*time.Minute), "503")
	facts.Jobs[0].LastSuccess = null.IntFrom(statusNow.Add(-5 * time.Hour).Unix())
	data := buildDashboard(facts, berlin(t))
	require.Equal(t, "Failing", data.Jobs[0].State)
	require.Equal(t, "503", data.Attention[0].Error)
}

// failJob records a failed run that finished at the given time.
func failJob(job *model.Crontab, finished time.Time, message string) {
	job.LastResult, job.LastError = null.StringFrom("failed"), null.StringFrom(message)
	job.LastFinished = null.IntFrom(finished.Unix())
}

func TestDashboardFailedJobThatIsNotRetriedIsStalled(t *testing.T) {
	facts := healthyFacts()
	facts.Jobs[1].LastRun = int32(statusNow.Add(-3 * time.Hour).Unix())
	failJob(&facts.Jobs[1], statusNow.Add(-3*time.Hour), "timeout")
	data := buildDashboard(facts, berlin(t))
	require.Equal(t, "Not starting jobs", data.Scheduler.Value)
	require.Equal(t, "Overdue", data.Jobs[0].State)
	require.Equal(t, "timeout", data.Jobs[0].Error)
}

func TestDashboardDailyDigestIntervalIsNotADeadline(t *testing.T) {
	facts := healthyFacts()
	facts.Jobs = append(facts.Jobs, model.Crontab{Cron: 5, Type: null.StringFrom(cron.DailyDishDigestType), Interval: 3600, LastRun: int32(statusNow.Add(-20 * time.Hour).Unix())})
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Attention)
}

func TestDashboardRowsWithoutResultsAreOnSchedule(t *testing.T) {
	facts := healthyFacts()
	// Rows started before result tracking existed have a start but no result.
	facts.Jobs[0].LastResult, facts.Jobs[0].LastFinished, facts.Jobs[0].LastSuccess = null.String{}, null.Int{}, null.Int{}
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Attention)
	require.Equal(t, "On schedule", data.Jobs[1].State)
}

func TestDashboardModerationDigestAndNotice(t *testing.T) {
	facts := healthyFacts()
	facts.Jobs = append(facts.Jobs, model.Crontab{Cron: 6, Type: null.StringFrom(cron.ModerationDigestType), Interval: 1800, LastRun: int32(statusNow.Add(-20 * time.Hour).Unix())})
	facts.Fresh.PendingModeration = 2
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Attention)
	require.Len(t, data.Notices, 1)
	require.Equal(t, "/moderation", data.Notices[0].Link)
	require.Contains(t, data.Notices[0].Title, "2 club submissions")
}

func TestDashboardIgnoresArchivedFeeds(t *testing.T) {
	facts := healthyFacts()
	facts.Feeds = append(facts.Feeds, feedRow{Source: 99, Title: "Old Feed", Archived: true})
	facts.Fresh.NewestBySource[99] = statusNow
	// Make the active source stale to confirm the archived source's fresh timestamp is ignored.
	facts.Fresh.NewestBySource[1] = statusNow.Add(-72 * time.Hour)
	data := buildDashboard(facts, berlin(t))
	require.Empty(t, data.Config, "archived unscheduled feed must not trigger config warnings")
	require.Equal(t, "1 source", data.Freshness[0].Detail)
	require.Equal(t, toneCrit, data.Freshness[0].Tone)
}
