package cron

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
	"github.com/TUM-Dev/Campus-Backend/server/internal/webfetch"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/getsentry/sentry-go"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const defaultPollInterval = 30 * time.Second

var (
	cronJobRunsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "campus_cron_job_runs_total",
		Help: "Total number of cron job executions by type and outcome.",
	}, []string{"type", "status"})
	cronJobDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "campus_cron_job_duration_seconds",
		Help:    "Duration of cron job executions by type.",
		Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30, 60, 120, 300},
	}, []string{"type"})
)

type CronService struct {
	db           *gorm.DB
	client       *http.Client
	pollInterval time.Duration

	mu       sync.Mutex
	running  map[int64]bool
	lastPoll time.Time
	pollOK   bool
	wg       sync.WaitGroup

	// executeOverride is used in tests to substitute cron job execution.
	executeOverride func(cronjob model.Crontab) error
}

// Status contains this process's scheduler observations. Job results are stored in the crontab table.
type Status struct {
	LastPoll time.Time
	PollOK   bool
	// Running holds the jobs this process is running now. Other replicas' runs are not included.
	Running map[int64]bool
}

func (c *CronService) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := Status{LastPoll: c.lastPoll, PollOK: c.pollOK, Running: make(map[int64]bool, len(c.running))}
	for id := range c.running {
		result.Running[id] = true
	}
	return result
}

func (c *CronService) recordPoll(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastPoll, c.pollOK = time.Now(), ok
}

// maxErrorLength bounds the error text stored for the admin status page, in bytes.
const maxErrorLength = 500

func truncateError(message string) string {
	if len(message) <= maxErrorLength {
		return message
	}
	return strings.ToValidUTF8(message[:maxErrorLength-len("…")], "") + "…"
}

// recordResult stores the outcome of a finished run in the job's crontab row.
func (c *CronService) recordResult(id int64, jobErr error) {
	finished := time.Now().Unix()
	columns := map[string]any{"last_finished": finished, "last_result": "succeeded", "last_error": nil}
	if jobErr != nil {
		columns["last_result"], columns["last_error"] = "failed", truncateError(jobErr.Error())
	} else {
		columns["last_success"] = finished
	}
	// The run has already finished, so record it even while the scheduler is shutting down.
	if err := c.db.Session(&gorm.Session{SkipDefaultTransaction: true}).Model(&model.Crontab{}).
		Where("cron = ?", id).UpdateColumns(columns).Error; err != nil {
		log.WithError(err).WithField("Cron (id)", id).Error("Could not record cron job result")
	}
}

// claimJob records the run only if the row still has the interval and lastRun
// that were polled, so a concurrent edit or another replica's claim wins.
func (c *CronService) claimJob(ctx context.Context, job *model.Crontab) (bool, error) {
	started := int32(time.Now().Unix())
	result := c.db.WithContext(ctx).Model(job).Where("`interval` = ? AND lastRun = ?", job.Interval, job.LastRun).
		UpdateColumn("lastRun", started)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	job.LastRun = started
	return true, nil
}

// StorageDir is the directory where files are stored
// this is a variable, so it can be changed during tests
var StorageDir = "/Storage/" // target location of files

// names for cron jobs as specified in database
const (
	NewsType             = "news"
	FileDownloadType     = "fileDownload"
	DishNameDownload     = "dishNameDownload"
	DailyDishDigestType  = "dailyDishDigest"
	ModerationDigestType = "moderationDigest"
	CanteenHeadcount     = "canteenHeadCount"
	MovieType            = "movie"
	FeedbackEmail        = "feedbackEmail"
	StudentClubType      = "scrapeStudentClubs"
	StudentCouncilType   = "scrapeStudentCouncils"
	TUMOnlineStatusType  = "tumonlineStatus"
)

// handledTypes are the job types this server runs. Rows of other types stay in the
// crontab table but are never picked up.
var handledTypes = []string{
	NewsType, FileDownloadType, DishNameDownload, DailyDishDigestType, ModerationDigestType, CanteenHeadcount,
	MovieType, FeedbackEmail, StudentClubType, StudentCouncilType, TUMOnlineStatusType,
}

// Handles reports whether the scheduler runs jobs of this type.
func Handles(jobType string) bool {
	return slices.Contains(handledTypes, jobType)
}

func New(db *gorm.DB) *CronService {
	return &CronService{
		db:           db,
		client:       webfetch.Client,
		pollInterval: defaultPollInterval,
		running:      make(map[int64]bool),
	}
}

func (c *CronService) Run() error {
	return c.RunContext(context.Background())
}

// RunContext polls for due cron jobs until ctx is cancelled, then waits for
// any in-flight jobs to complete. Jobs run independently without blocking the
// scheduler loop, while a job that is still running will not overlap itself.
func (c *CronService) RunContext(ctx context.Context) error {
	interval := c.pollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}

	c.pollOnce(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Info("Cron: shutting down, waiting for running jobs to finish")
			c.wg.Wait()
			return nil
		case <-ticker.C:
			c.pollOnce(ctx)
		}
	}
}

func (c *CronService) pollOnce(ctx context.Context) {
	now := time.Now()
	log.Trace("Cron: checking for pending")
	var res []model.Crontab

	if err := c.db.WithContext(ctx).Model(&model.Crontab{}).
		Find(&res, "`interval` > 0 AND (lastRun+`interval`) < ? AND type IN ?", now.Unix(), handledTypes).Error; err != nil {
		c.recordPoll(false)
		if ctx.Err() == nil {
			log.WithError(err).Error("Could not load pending cron jobs")
		}
		return
	}
	c.recordPoll(true)

	for _, cronjob := range res {
		if cronjob.Type.String == DailyDishDigestType && (!fcm.Configured() || !dailyDishDigestDue(now, cronjob.LastRun)) {
			continue
		}
		if cronjob.Type.String == ModerationDigestType && (!smtpConfigured() || !moderationDigestDue(now, cronjob.LastRun)) {
			continue
		}
		if !c.tryMarkRunning(cronjob.Cron) {
			log.WithFields(log.Fields{"Cron (id)": cronjob.Cron, "type": cronjob.Type.String}).
				Warn("Skipping cron job because previous run is still in progress")
			continue
		}

		// Persist run to DB right away
		cronFields := log.Fields{
			"Cron (id)":        cronjob.Cron,
			"type":             cronjob.Type.String,
			"LastRun":          cronjob.LastRun,
			"interval":         cronjob.Interval,
			"id (not real id)": cronjob.ID.Int64,
		}
		log.WithFields(cronFields).Trace("Running cronjob")

		claimed, err := c.claimJob(ctx, &cronjob)
		if err != nil {
			c.unmarkRunning(cronjob.Cron)
			log.WithFields(cronFields).WithError(err).Error("Could not persist cron run")
			continue
		}
		if !claimed {
			c.unmarkRunning(cronjob.Cron)
			log.WithFields(cronFields).Trace("Cron job changed or was claimed since polling")
			continue
		}

		jobCopy := cronjob
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			defer c.unmarkRunning(jobCopy.Cron)
			c.executeJob(jobCopy, cronFields)
		}()
	}
}

func (c *CronService) tryMarkRunning(cronID int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running == nil {
		c.running = make(map[int64]bool)
	}
	if c.running[cronID] {
		return false
	}
	c.running[cronID] = true
	return true
}

func (c *CronService) unmarkRunning(cronID int64) {
	c.mu.Lock()
	delete(c.running, cronID)
	c.mu.Unlock()
}

func (c *CronService) executeJob(cronjob model.Crontab, cronFields log.Fields) {
	jobType := cronjob.Type.String
	start := time.Now()
	defer func() {
		cronJobDuration.WithLabelValues(jobType).Observe(time.Since(start).Seconds())
		if r := recover(); r != nil {
			c.recordResult(cronjob.Cron, fmt.Errorf("panic: %v", r))
			cronJobRunsTotal.WithLabelValues(jobType, "panic").Inc()
			log.WithFields(cronFields).WithFields(log.Fields{
				"panic": r,
				"stack": string(debug.Stack()),
			}).Error("Cron job panicked")
			sentry.CurrentHub().Recover(r)
		}
	}()

	var err error
	if c.executeOverride != nil {
		err = c.executeOverride(cronjob)
	} else {
		err = c.dispatchJob(cronjob)
	}
	c.recordResult(cronjob.Cron, err)
	if err != nil {
		cronJobRunsTotal.WithLabelValues(jobType, "error").Inc()
		log.WithFields(cronFields).WithError(err).Error("Cron job failed")
		return
	}
	cronJobRunsTotal.WithLabelValues(jobType, "ok").Inc()
}

func (c *CronService) dispatchJob(cronjob model.Crontab) error {
	switch cronjob.Type.String {
	case TUMOnlineStatusType:
		return c.tumonlineStatusCron()
	case StudentClubType:
		// sequential, since both languages share the same images and would otherwise race on creating the file rows
		return errors.Join(c.studentClubCron(pb.Language_German), c.studentClubCron(pb.Language_English))
	case StudentCouncilType:
		// sequential, since both languages share the same images and would otherwise race on creating the file rows
		return errors.Join(c.studentCouncilCron(pb.Language_German), c.studentCouncilCron(pb.Language_English))
	case NewsType:
		copyCronjob := cronjob
		return c.newsCron(&copyCronjob)
	case FileDownloadType:
		return c.fileDownloadCron()
	case DishNameDownload:
		return c.dishNameDownloadCron()
	case DailyDishDigestType:
		return c.dailyDishDigestCron()
	case ModerationDigestType:
		return c.moderationDigestCron()
	case MovieType:
		return c.movieCron()
	case CanteenHeadcount:
		return errors.Join(c.canteenHeadCountCron(), c.libraryOccupancyCron())
	case FeedbackEmail:
		return c.feedbackEmailCron()
	default:
		return nil
	}
}
