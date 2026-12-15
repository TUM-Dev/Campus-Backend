package cron

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/stretchr/testify/require"
)

func TestPushSwitchCombinations(t *testing.T) {
	// Exercise every combination, including recovery enabled without IT status.
	const (
		global = 1 << iota
		mensa
		status
		recovery
	)
	for mask := range 16 {
		param := func(bit int) string {
			return fmt.Sprintf(`{"valueType":"BOOLEAN","defaultValue":{"value":"%t"}}`, mask&bit != 0)
		}
		template := configObject{
			"parameters":      json.RawMessage(fmt.Sprintf(`{"push_notifications_enabled":%s,"push_mensa_enabled":%s}`, param(global), param(mensa))),
			"parameterGroups": json.RawMessage(fmt.Sprintf(`{"IT":{"parameters":{"push_it_status_enabled":%s,"push_it_recovery_enabled":%s}}}`, param(status), param(recovery))),
		}
		s, err := parsePushSwitches(template)
		require.NoError(t, err)
		require.Equal(t, mask&global != 0 && mask&mensa != 0, s.allowsMensa(), "mask %04b", mask)
		require.Equal(t, mask&global != 0 && mask&status != 0, s.allowsIT(false), "mask %04b", mask)
		require.Equal(t, mask&global != 0 && mask&status != 0 && mask&recovery != 0, s.allowsIT(true), "mask %04b", mask)
	}
}

func TestPushSwitchRequiresExplicitBooleanDefault(t *testing.T) {
	for name, value := range map[string]string{
		"missing":         `{}`,
		"string":          `{"valueType":"STRING","defaultValue":{"value":"true"}}`,
		"invalid boolean": `{"valueType":"BOOLEAN","defaultValue":{"value":"yes"}}`,
		"in-app default":  `{"valueType":"BOOLEAN","defaultValue":{"useInAppDefault":true}}`,
		"conditional":     `{"valueType":"BOOLEAN","defaultValue":{"value":"true"},"conditionalValues":{"test":{"value":"false"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, err := parsePushSwitches(configObject{"parameters": json.RawMessage(`{
				"push_notifications_enabled":{"valueType":"BOOLEAN","defaultValue":{"value":"true"}},
				"push_it_status_enabled":{"valueType":"BOOLEAN","defaultValue":{"value":"true"}},
				"push_mensa_enabled":` + value + `}`)})
			require.NoError(t, err)
			require.False(t, s.allowsMensa())
			require.True(t, s.allowsIT(false))
			require.False(t, s.allowsIT(true))
		})
	}
}

func TestFetchPushSwitchesReadsServerTemplateAndFailsClosed(t *testing.T) {
	code := http.StatusOK
	body := `{"parameters":{"push_notifications_enabled":{"valueType":"BOOLEAN","defaultValue":{"value":"true"}},"push_mensa_enabled":{"valueType":"BOOLEAN","defaultValue":{"value":"true"}}}}`
	client := &http.Client{Transport: httpTestTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "https://firebaseremoteconfig.googleapis.com/v1/projects/test-project/namespaces/firebase-server/remoteConfig", req.URL.String())
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	fetch := func() (pushSwitches, error) { return fetchPushSwitches(t.Context(), client, "test-project") }
	s, err := fetch()
	require.NoError(t, err)
	require.True(t, s.allowsMensa())
	code = http.StatusForbidden
	s, err = fetch()
	require.ErrorContains(t, err, "403")
	require.Zero(t, s)
	code = http.StatusOK
	for _, invalid := range []string{
		`{"parameters":`, `{"parameters":null}`, `{"parameterGroups":[]}`,
		`{"parameters":{"push_mensa_enabled":{}},"parameterGroups":{"push":{"parameters":{"push_mensa_enabled":{}}}}}`,
	} {
		body = invalid
		s, err = fetch()
		require.Error(t, err)
		require.Zero(t, s)
	}
	body = `{}`
	s, err = fetch()
	require.NoError(t, err)
	require.Zero(t, s)
}

func TestScheduledPushNeedsLocalOptIn(t *testing.T) {
	t.Setenv("FIREBASE_PROJECT_ID", "project")
	t.Setenv("FCM_ENABLED", "false")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", t.TempDir()+"/missing.json")
	push, err := loadScheduledPush(t.Context())
	require.NoError(t, err)
	require.Zero(t, push)
	t.Setenv("FCM_ENABLED", "true")
	push, err = loadScheduledPush(t.Context())
	require.Error(t, err)
	require.Zero(t, push)
}

func TestFirebaseJobsWithEmptyCredentialDirectory(t *testing.T) {
	// Compose creates a directory at the JSON path when the bind source is missing.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", t.TempDir())
	t.Setenv("FIREBASE_PROJECT_ID", "project")
	t.Setenv("FCM_ENABLED", "true")
	t.Setenv("TUMONLINE_STATUS_SYNC_ENABLED", "true")

	push, err := loadScheduledPush(t.Context())
	require.Error(t, err)
	require.Zero(t, push)

	service := &CronService{client: &http.Client{Transport: httpTestTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, tumonlineStatusURL, req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(statusPage("", "")))}, nil
	})}}
	require.ErrorContains(t, service.dailyDishDigestCron(), "loading push switches")
	require.ErrorContains(t, service.tumonlineStatusCron(), "remote config credentials")
}

func TestITPushSwitchesDoNotReplayMutedTransitions(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	require.NoError(t, db.Create(&model.PushDevice{DeviceID: "it", DeviceType: "ios", FCMToken: "it"}).Error)
	require.NoError(t, db.Create(&model.PushPreference{
		DeviceID: "it", CanteenIDs: "[]", FavoriteDishes: "[]", DietaryLabels: "[]", NotifyITStatus: true, NotifyITRecovery: true,
	}).Error)
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	sender := &recordingFCMSender{}
	push := sender.enabledPush()
	poll := func(minute int, status string) {
		t.Helper()
		states := []parsedServiceStatus{{Key: "moodle", Status: status}}
		require.NoError(t, syncAndNotifyServiceStatuses(ctx, db, push, states, start.Add(time.Duration(minute)*time.Minute)))
	}
	// The global switch is off at confirmation. Neither a late outage nor an
	// unmatched recovery should be sent when it comes back on.
	poll(0, model.ServiceStatusDegraded)
	push.switches.enabled = false
	poll(10, model.ServiceStatusDegraded)
	push.switches.enabled = true
	poll(15, model.ServiceStatusDegraded)
	poll(20, model.ServiceStatusOK)
	require.Empty(t, sender.sent)

	push.switches.itStatus = false
	poll(25, model.ServiceStatusDegraded)
	poll(35, model.ServiceStatusDegraded)
	poll(40, model.ServiceStatusOK)
	require.Empty(t, sender.sent)

	push.switches.itStatus = true
	push.switches.itRecovery = false
	poll(45, model.ServiceStatusDegraded)
	poll(55, model.ServiceStatusDegraded)
	require.Len(t, sender.sent, 1)
	require.Equal(t, model.ServiceStatusDegraded, sender.sent[0].Data["status"])
	poll(60, model.ServiceStatusOK)
	push.switches.itRecovery = true
	poll(65, model.ServiceStatusOK)
	require.Len(t, sender.sent, 1)
}
