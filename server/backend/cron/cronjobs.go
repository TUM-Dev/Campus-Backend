package cron

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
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

	mu      sync.Mutex
	running map[int64]bool
	status  Status
	wg      sync.WaitGroup

	// executeOverride is used in tests to substitute cron job execution.
	executeOverride func(cronjob model.Crontab) error
}

type JobStatus struct {
	StartedAt   time.Time
	FinishedAt  time.Time
	LastSuccess time.Time
	State       string
}

// Status contains observations since this process started, not historical job results.
type Status struct {
	LastPoll time.Time
	PollOK   bool
	Jobs     map[int64]JobStatus
}

func (c *CronService) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := Status{LastPoll: c.status.LastPoll, PollOK: c.status.PollOK, Jobs: make(map[int64]JobStatus)}
	for id, job := range c.status.Jobs {
		result.Jobs[id] = job
	}
	return result
}

func (c *CronService) recordPoll(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.LastPoll, c.status.PollOK = time.Now(), ok
}

func (c *CronService) recordJob(id int64, finished bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status.Jobs == nil {
		c.status.Jobs = make(map[int64]JobStatus)
	}
	job := c.status.Jobs[id]
	if !finished {
		job.StartedAt, job.FinishedAt, job.State = time.Now(), time.Time{}, "Running"
	} else {
		job.FinishedAt, job.State = time.Now(), "Succeeded"
		if err != nil {
			job.State = "Failed"
		} else {
			job.LastSuccess = job.FinishedAt
		}
	}
	c.status.Jobs[id] = job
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
	NewsType            = "news"
	FileDownloadType    = "fileDownload"
	DishNameDownload    = "dishNameDownload"
	DailyDishDigestType = "dailyDishDigest"
	CanteenHeadcount    = "canteenHeadCount"
	MovieType           = "movie"
	FeedbackEmail       = "feedbackEmail"
	StudentClubType     = "scrapeStudentClubs"
	StudentCouncilType  = "scrapeStudentCouncils"
	TUMOnlineStatusType = "tumonlineStatus"
)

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
		Find(&res, "`interval` > 0 AND (lastRun+`interval`) < ? AND type IN (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			now.Unix(),
			NewsType,
			FileDownloadType,
			DishNameDownload,
			DailyDishDigestType,
			CanteenHeadcount,
			MovieType,
			FeedbackEmail,
			StudentClubType,
			StudentCouncilType,
			TUMOnlineStatusType,
		).Error; err != nil {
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
	c.recordJob(cronjob.Cron, false, nil)
	defer func() {
		cronJobDuration.WithLabelValues(jobType).Observe(time.Since(start).Seconds())
		if r := recover(); r != nil {
			c.recordJob(cronjob.Cron, true, fmt.Errorf("panic: %v", r))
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
	c.recordJob(cronjob.Cron, true, err)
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
