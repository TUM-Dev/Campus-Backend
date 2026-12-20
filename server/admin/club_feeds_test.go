package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestClubPortalFeedsAndIsolation(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	clubA := model.ClubAccount{Name: "Club Alpha"}
	clubB := model.ClubAccount{Name: "Club Beta"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&clubB).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de"}).Error)
	feedA := model.NewsSource{Title: "Alpha Feed", URL: null.StringFrom("https://alpha.example/rss"), FileID: icon.File, Language: model.FeedMixed}
	feedB := model.NewsSource{Title: "Beta Feed", URL: null.StringFrom("https://beta.example/rss"), FileID: icon.File, Language: model.FeedMixed}
	require.NoError(t, db.Create(&feedA).Error)
	require.NoError(t, db.Create(&feedB).Error)
	require.NoError(t, db.Create(&model.Crontab{Type: null.StringFrom(cron.NewsType), ID: null.IntFrom(feedA.Source), Interval: 3600}).Error)
	require.NoError(t, db.Create(&model.ClubNewsSource{ClubID: clubA.ID, SourceID: feedA.Source}).Error)
	require.NoError(t, db.Create(&model.ClubNewsSource{ClubID: clubB.ID, SourceID: feedB.Source}).Error)

	cookie, sess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")
	page := adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d/feeds", clubA.ID), nil, cookie)
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), "Alpha Feed")
	require.NotContains(t, page.Body.String(), "Beta Feed")
	require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d/feeds", clubB.ID), nil, cookie).Code)

	// Reject insecure URL and cross-club source edit.
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/feeds/request", clubA.ID), url.Values{
		"csrf": {sess.CSRFToken}, "source_id": {"0"}, "title": {"Bad"}, "url": {"http://insecure.example/rss"}, "language": {"Mixed"},
	}, cookie).Code)
	require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/feeds/request", clubA.ID), url.Values{
		"csrf": {sess.CSRFToken}, "source_id": {fmt.Sprintf("%d", feedB.Source)}, "title": {"Hijack"}, "url": {"https://evil.example/rss"}, "language": {"Mixed"},
	}, cookie).Code)

	// Propose update to linked feed without modifying live row.
	updResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/feeds/request", clubA.ID), url.Values{
		"csrf": {sess.CSRFToken}, "source_id": {fmt.Sprintf("%d", feedA.Source)},
		"title": {"Alpha Feed v2"}, "url": {"https://alpha.example/new.xml"}, "language": {"English"}, "feed_group": {"alpha"}, "enabled": {"on"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, updResp.Code, updResp.Body.String())
	var live model.NewsSource
	require.NoError(t, db.First(&live, feedA.Source).Error)
	require.Equal(t, "Alpha Feed", live.Title)

	// Request new feed and withdraw it.
	createResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/feeds/request", clubA.ID), url.Values{
		"csrf": {sess.CSRFToken}, "source_id": {"0"},
		"title": {"Alpha Events"}, "url": {"https://alpha.example/events.ics"}, "language": {"Mixed"}, "events_only": {"on"}, "enabled": {"on"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, createResp.Code, createResp.Body.String())
	var req model.ModerationRequest
	require.NoError(t, db.First(&req, "club_id = ? AND kind = ?", clubA.ID, model.ModerationKindFeedCreate).Error)
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/feed-submissions/%d/withdraw", clubA.ID, req.ID),
		url.Values{"csrf": {sess.CSRFToken}}, cookie).Code)
	var reloaded model.ModerationRequest
	require.NoError(t, db.First(&reloaded, req.ID).Error)
	require.Equal(t, model.ModerationStatusWithdrawn, reloaded.Status)
}
