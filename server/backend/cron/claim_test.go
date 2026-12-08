package cron

import (
	"context"
	"testing"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestClaimJobDoesNotOverwriteChangesOrStartTwice(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	job := model.Crontab{Type: null.StringFrom(NewsType), Interval: 7200}
	require.NoError(t, db.Create(&job).Error)
	service := New(db)
	stale := job
	require.NoError(t, db.Model(&job).UpdateColumn("interval", 0).Error)
	claimed, err := service.claimJob(ctx, &stale)
	require.NoError(t, err)
	require.False(t, claimed)
	require.NoError(t, db.First(&job, job.Cron).Error)
	require.Zero(t, job.Interval)
	require.Zero(t, job.LastRun)
	require.NoError(t, db.Model(&job).UpdateColumn("interval", 3600).Error)
	require.NoError(t, db.First(&job, job.Cron).Error)
	stale = job
	claimed, err = service.claimJob(ctx, &job)
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = service.claimJob(ctx, &stale)
	require.NoError(t, err)
	require.False(t, claimed)
}
