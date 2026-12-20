package cron

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gopkg.in/gomail.v2"
)

func TestModerationDigestDue(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	day := time.Date(2026, 12, 19, 15, 0, 0, 0, berlin) // Saturday
	require.False(t, moderationDigestDue(day.Add(-time.Second), 0))
	require.True(t, moderationDigestDue(day, 0))
	require.True(t, moderationDigestDue(day.Add(90*time.Minute), int32(day.Add(-time.Hour).Unix())))
	require.False(t, moderationDigestDue(day.Add(90*time.Minute), int32(day.Unix())))
	require.False(t, moderationDigestDue(day.Add(4*time.Hour), 0))
}

func TestSendModerationDigest(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	club := model.ClubAccount{Name: "TUM Robotics"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&[]model.AdminUser{
		{Subject: "on@tum.de", Email: "on@tum.de", NotifyModerationDigest: true},
		{Subject: "off@tum.de", Email: "off@tum.de", NotifyModerationDigest: false},
		{Subject: "empty@tum.de", Email: "", NotifyModerationDigest: true},
	}).Error)
	// Explicit false update in case DB default overrides zero value on create.
	require.NoError(t, db.Model(&model.AdminUser{}).Where("subject = ?", "off@tum.de").Update("notify_moderation_digest", false).Error)

	// Already-notified and already-approved items must NOT trigger an email.
	require.NoError(t, db.Create(&[]model.ModerationRequest{
		{ClubID: club.ID, Kind: model.ModerationKindEventCreate, Status: model.ModerationStatusPending, Payload: `{"title":"Old Event"}`, NotifiedAt: null.TimeFrom(now.Add(-24 * time.Hour)), ReviewNote: ""},
		{ClubID: club.ID, Kind: model.ModerationKindEventCreate, Status: model.ModerationStatusApproved, Payload: `{"title":"Done Event"}`, ReviewNote: ""},
	}).Error)
	var sent []*gomail.Message
	capture := func(m *gomail.Message) error { sent = append(sent, m); return nil }
	require.NoError(t, sendModerationDigest(db, now, "https://api.tum.app", "bot@tum.app", capture))
	require.Empty(t, sent)

	// New unnotified pending event + feed trigger one email ONLY to opted-in admin.
	ev := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindEventCreate, Status: model.ModerationStatusPending, Payload: `{"title":"Robot Night"}`, SubmittedBy: "rep@tum.de", SubmittedAt: null.TimeFrom(now.Add(-time.Hour)), ReviewNote: ""}
	fd := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindFeedCreate, Status: model.ModerationStatusPending, Payload: `{"title":"Robotics News","url":"https://rob.example/rss"}`, SubmittedBy: "rep@tum.de", SubmittedAt: null.TimeFrom(now.Add(-30 * time.Minute)), ReviewNote: ""}
	require.NoError(t, db.Create(&ev).Error)
	require.NoError(t, db.Create(&fd).Error)

	// Total SMTP failure leaves notified_at unset.
	require.Error(t, sendModerationDigest(db, now, "https://api.tum.app", "bot@tum.app", func(*gomail.Message) error {
		return errors.New("smtp down")
	}))
	var check model.ModerationRequest
	require.NoError(t, db.First(&check, ev.ID).Error)
	require.False(t, check.NotifiedAt.Valid)

	// Successful send delivers only to on@tum.de and marks notified_at.
	require.NoError(t, sendModerationDigest(db, now, "https://api.tum.app", "bot@tum.app", capture))
	require.Len(t, sent, 1)
	require.Equal(t, []string{"on@tum.de"}, sent[0].GetHeader("To"))
	var raw bytes.Buffer
	_, err := sent[0].WriteTo(&raw)
	require.NoError(t, err)
	body := strings.ReplaceAll(raw.String(), "=\r\n", "")
	require.Contains(t, body, "Robot Night")
	require.Contains(t, body, "Robotics News")
	require.Contains(t, body, "1 older previously-notified")
	require.Contains(t, body, "https://api.tum.app/admin/moderation")
	require.Contains(t, body, "https://api.tum.app/admin/users")

	// Second run sends zero emails.
	sent = nil
	require.NoError(t, sendModerationDigest(db, now, "https://api.tum.app", "bot@tum.app", capture))
	require.Empty(t, sent)
}
