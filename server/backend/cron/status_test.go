package cron

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestStatusReportsPollAndRunningJobs(t *testing.T) {
	service := &CronService{}
	require.True(t, service.Status().LastPoll.IsZero())
	service.recordPoll(false)
	require.False(t, service.Status().PollOK)
	require.True(t, service.tryMarkRunning(1))
	require.True(t, service.Status().Running[1])
	copy := service.Status()
	delete(copy.Running, 1)
	require.True(t, service.Status().Running[1])
	service.unmarkRunning(1)
	require.False(t, service.Status().Running[1])
}

func TestRecordResultPersistsFailuresAndSuccesses(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	job := model.Crontab{Type: null.StringFrom(NewsType), Interval: 7200}
	require.NoError(t, db.Create(&job).Error)
	service := New(db)

	service.recordResult(job.Cron, errors.New("upstream failed"))
	require.NoError(t, db.First(&job, job.Cron).Error)
	require.Equal(t, "failed", job.LastResult.String)
	require.Equal(t, "upstream failed", job.LastError.String)
	require.True(t, job.LastFinished.Valid)
	require.False(t, job.LastSuccess.Valid)

	service.recordResult(job.Cron, nil)
	// Reload into a fresh struct: GORM leaves fields unchanged when it scans NULL into a populated one.
	id := job.Cron
	job = model.Crontab{}
	require.NoError(t, db.First(&job, id).Error)
	require.Equal(t, "succeeded", job.LastResult.String)
	require.False(t, job.LastError.Valid, "a success clears the error")
	require.Equal(t, job.LastFinished, job.LastSuccess)
	success := job.LastSuccess

	service.recordResult(job.Cron, errors.New("upstream failed again"))
	require.NoError(t, db.First(&job, job.Cron).Error)
	require.Equal(t, "failed", job.LastResult.String)
	require.Equal(t, success, job.LastSuccess, "a failure must keep the previous success")
}

func TestTruncateErrorKeepsValidUTF8(t *testing.T) {
	long := strings.Repeat("ä", maxErrorLength)
	truncated := truncateError(long)
	require.LessOrEqual(t, len(truncated), maxErrorLength)
	require.True(t, utf8.ValidString(truncated))
	require.Equal(t, "short", truncateError("short"))
}
