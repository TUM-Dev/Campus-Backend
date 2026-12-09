package cron

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStatusDistinguishesRunningFailuresAndSuccesses(t *testing.T) {
	service := &CronService{}
	require.True(t, service.Status().LastPoll.IsZero())
	service.recordPoll(false)
	require.False(t, service.Status().PollOK)
	service.recordJob(1, false, nil)
	require.Equal(t, "Running", service.Status().Jobs[1].State)
	service.recordJob(1, true, errors.New("upstream failed"))
	failed := service.Status().Jobs[1]
	require.Equal(t, "Failed", failed.State)
	require.True(t, failed.LastSuccess.IsZero())
	require.False(t, failed.FinishedAt.IsZero())
	service.recordJob(1, false, nil)
	service.recordJob(1, true, nil)
	success := service.Status().Jobs[1]
	require.Equal(t, "Succeeded", success.State)
	require.False(t, success.LastSuccess.IsZero())
	service.recordJob(1, false, nil)
	require.Equal(t, success.LastSuccess, service.Status().Jobs[1].LastSuccess)
	copy := service.Status()
	delete(copy.Jobs, 1)
	require.Contains(t, service.Status().Jobs, int64(1))
}
