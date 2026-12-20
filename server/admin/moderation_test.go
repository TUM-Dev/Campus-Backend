package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestAdminModerationQueue(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSess := startSession(t, db, sessions, "admin@tum.de", "Admin")

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	var startVer model.NewsCacheVersion
	require.NoError(t, db.First(&startVer, 1).Error)
	club := model.ClubAccount{Name: "TUM Robotics", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)

	// 1. Approve event_create -> publishes Event with club_id; double approve returns 409.
	evPayload, _ := json.Marshal(eventInput{EventText: model.EventText{Title: "Launch Party", Organizer: "TUM Robotics"}, StartDate: "2027-07-01", StartTime: "19:00"})
	evReq := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindEventCreate, Status: model.ModerationStatusPending, Payload: string(evPayload), SubmittedBy: "rep@tum.de", SubmittedAt: null.TimeFrom(time.Now().UTC())}
	require.NoError(t, db.Create(&evReq).Error)
	require.Contains(t, adminRequest(handler, http.MethodGet, "/admin/moderation", nil, adminCookie).Body.String(), "Launch Party")
	require.Contains(t, adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/moderation/%d", evReq.ID), nil, adminCookie).Body.String(), "Launch Party")

	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/approve", evReq.ID), url.Values{"csrf": {adminSess.CSRFToken}}, adminCookie).Code)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/approve", evReq.ID), url.Values{"csrf": {adminSess.CSRFToken}}, adminCookie).Code)
	var live model.Event
	require.NoError(t, db.First(&live, "title = ?", "Launch Party").Error)
	require.True(t, live.Published)
	require.EqualValues(t, club.ID, live.ClubID.Int64)

	// 2. Stale event_update returns 409; valid update applies cleanly.
	updPayload, _ := json.Marshal(eventInput{EventText: model.EventText{Title: "Launch Party v2"}, StartDate: "2027-07-01", StartTime: "20:00"})
	staleReq := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindEventUpdate, Status: model.ModerationStatusPending, TargetEventID: null.IntFrom(live.ID), TargetRevision: "outdated", Payload: string(updPayload), SubmittedBy: "rep@tum.de"}
	require.NoError(t, db.Create(&staleReq).Error)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/approve", staleReq.ID), url.Values{"csrf": {adminSess.CSRFToken}}, adminCookie).Code)

	freshReq := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindEventUpdate, Status: model.ModerationStatusPending, TargetEventID: null.IntFrom(live.ID), TargetRevision: (&server{eventZone: time.UTC}).eventInput(live).revision(), Payload: string(updPayload), SubmittedBy: "rep@tum.de"}
	require.NoError(t, db.Create(&freshReq).Error)
	// Revision uses Europe/Berlin wall time.
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	require.NoError(t, db.Model(&freshReq).Update("target_revision", (&server{eventZone: berlin}).eventInput(live).revision()).Error)
	detailBody := adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/moderation/%d", freshReq.ID), nil, adminCookie).Body.String()
	require.Contains(t, detailBody, "Launch Party v2")
	require.NotContains(t, detailBody, "Unpublished")
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/approve", freshReq.ID), url.Values{"csrf": {adminSess.CSRFToken}}, adminCookie).Code)
	require.NoError(t, db.First(&live, live.ID).Error)
	require.Equal(t, "Launch Party v2", live.Title)

	// 3. Reject leaves no new event and stores review note.
	rejReq := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindEventCreate, Status: model.ModerationStatusPending, Payload: string(evPayload), SubmittedBy: "rep@tum.de"}
	require.NoError(t, db.Create(&rejReq).Error)
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/reject", rejReq.ID), url.Values{"csrf": {adminSess.CSRFToken}, "review_note": {"Missing room"}}, adminCookie).Code)
	var rejected model.ModerationRequest
	require.NoError(t, db.First(&rejected, rejReq.ID).Error)
	require.Equal(t, model.ModerationStatusRejected, rejected.Status)
	require.Equal(t, "Missing room", rejected.ReviewNote)

	// 4. Approve feed_create & feed_update -> creates/updates NewsSource, Crontab, ClubNewsSource, bumps cache version.
	feedPayload, _ := json.Marshal(clubFeedProposal{Title: "Robotics RSS", URL: "https://robotics.example/rss", Language: model.FeedMixed, Enabled: true})
	feedReq := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindFeedCreate, Status: model.ModerationStatusPending, Payload: string(feedPayload), SubmittedBy: "rep@tum.de"}
	require.NoError(t, db.Create(&feedReq).Error)
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/approve", feedReq.ID),
		url.Values{"csrf": {adminSess.CSRFToken}, "icon": {fmt.Sprintf("%d", icon.File)}, "interval": {"3600"}}, adminCookie).Code)
	var src model.NewsSource
	require.NoError(t, db.First(&src, "title = ?", "Robotics RSS").Error)
	var link model.ClubNewsSource
	require.NoError(t, db.First(&link, "club_id = ? AND source_id = ?", club.ID, src.Source).Error)
	var job model.Crontab
	require.NoError(t, db.First(&job, "type = ? AND id = ?", cron.NewsType, src.Source).Error)
	require.EqualValues(t, 3600, job.Interval)

	updFeedPayload, _ := json.Marshal(clubFeedProposal{Title: "Robotics RSS v2", URL: "https://robotics.example/atom.xml", Language: model.FeedEnglish, Enabled: false})
	feedUpdReq := model.ModerationRequest{ClubID: club.ID, Kind: model.ModerationKindFeedUpdate, Status: model.ModerationStatusPending, TargetSourceID: null.IntFrom(src.Source), Payload: string(updFeedPayload), SubmittedBy: "rep@tum.de"}
	require.NoError(t, db.Create(&feedUpdReq).Error)
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/moderation/%d/approve", feedUpdReq.ID),
		url.Values{"csrf": {adminSess.CSRFToken}, "icon": {fmt.Sprintf("%d", icon.File)}, "interval": {"3600"}}, adminCookie).Code)
	require.NoError(t, db.First(&src, src.Source).Error)
	require.Equal(t, "Robotics RSS v2", src.Title)
	var ver model.NewsCacheVersion
	require.NoError(t, db.First(&ver, 1).Error)
	require.Equal(t, startVer.Version+2, ver.Version)

	auditBody := adminRequest(handler, http.MethodGet, "/admin/audit?kind=moderation", nil, adminCookie).Body.String()
	require.Contains(t, auditBody, "Club submission approved")
	require.Contains(t, auditBody, "Club submission rejected")
}
