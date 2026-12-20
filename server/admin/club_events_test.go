package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestClubPortalEventsAndIsolation(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")

	clubA := model.ClubAccount{Name: "Club Alpha", AddedBy: "admin@tum.de"}
	clubB := model.ClubAccount{Name: "Club Beta", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&clubB).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubB.ID, Subject: "beta@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "both@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubB.ID, Subject: "both@tum.de"}).Error)

	// Unauthenticated user redirects to /login on clubs host.
	unauth := clubsRequest(handler, http.MethodGet, "/", nil, nil)
	require.Equal(t, http.StatusSeeOther, unauth.Code)
	require.Equal(t, "/login", unauth.Header().Get("Location"))
	require.Contains(t, clubsRequest(handler, http.MethodGet, "/login", nil, nil).Body.String(), `href="/saml/login"`)

	// Single-club member redirects directly; multi-club member sees picker.
	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")
	bothCookie, _ := startSession(t, db, sessions, "both@tum.de", "Both")
	homeA := clubsRequest(handler, http.MethodGet, "/", nil, alphaCookie)
	require.Equal(t, http.StatusSeeOther, homeA.Code)
	require.Equal(t, fmt.Sprintf("/%d/events", clubA.ID), homeA.Header().Get("Location"))
	picker := clubsRequest(handler, http.MethodGet, "/", nil, bothCookie)
	require.Equal(t, http.StatusOK, picker.Code)
	require.Contains(t, picker.Body.String(), "Club Alpha")
	require.Contains(t, picker.Body.String(), "Club Beta")

	// Strict isolation: Club A cannot access Club B, admin routes on admin host, or post from admin origin.
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events", clubB.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodGet, "/clubs", nil, alphaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, "/users", nil, alphaCookie).Code)
	wrongOriginReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("https://clubs.example/%d/events/new", clubA.ID), strings.NewReader(url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"draft"},
		"title": {"Demo Day"}, "start_date": {"2027-05-10"}, "start_time": {"18:00"},
	}.Encode()))
	wrongOriginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wrongOriginReq.Header.Set("Origin", "https://admin.example")
	wrongOriginReq.AddCookie(alphaCookie)
	wrongOriginResp := httptest.NewRecorder()
	handler.ServeHTTP(wrongOriginResp, wrongOriginReq)
	require.Equal(t, http.StatusForbidden, wrongOriginResp.Code)

	// Save draft -> submit for review (does not create a live event).
	newPage := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", clubA.ID), nil, alphaCookie).Body.String()
	require.Contains(t, newPage, `src="/event-editor.js"`)
	require.Contains(t, newPage, `id="link"`)
	require.NotContains(t, newPage, `id="link_en"`)
	require.NotContains(t, newPage, `id="organizer_en"`)
	require.NotContains(t, newPage, `id="location_en"`)
	newResp := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", clubA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"draft"},
		"title": {"Demo Day"}, "start_date": {"2027-05-10"}, "start_time": {"18:00"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, newResp.Code, newResp.Body.String())
	var req model.ModerationRequest
	require.NoError(t, db.First(&req, "club_id = ?", clubA.ID).Error)
	require.Equal(t, model.ModerationStatusDraft, req.Status)
	var eventCount int64
	require.NoError(t, db.Model(&model.Event{}).Count(&eventCount).Error)
	require.Zero(t, eventCount)

	// Simulate rejection with note and prior digest notification, then revise & resubmit.
	require.NoError(t, db.Model(&req).Updates(map[string]any{
		"status": model.ModerationStatusRejected, "review_note": "Add location", "notified_at": null.TimeFrom(time.Now()),
	}).Error)
	require.Contains(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events", clubA.ID), nil, alphaCookie).Body.String(), "Add location")

	resubmit := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/event-submissions/%d", clubA.ID, req.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"},
		"title": {"Demo Day v2"}, "location": {"MI HS1"}, "start_date": {"2027-05-10"}, "start_time": {"18:00"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, resubmit.Code)
	var reloaded model.ModerationRequest
	require.NoError(t, db.First(&reloaded, req.ID).Error)
	require.Equal(t, model.ModerationStatusPending, reloaded.Status)
	require.False(t, reloaded.NotifiedAt.Valid)
	require.Empty(t, reloaded.ReviewNote)

	// Withdraw submission.
	require.Equal(t, http.StatusSeeOther, clubsRequest(handler, http.MethodPost,
		fmt.Sprintf("/%d/event-submissions/%d/withdraw", clubA.ID, req.ID),
		url.Values{"csrf": {alphaSess.CSRFToken}}, alphaCookie).Code)
	require.NoError(t, db.First(&req, req.ID).Error)
	require.Equal(t, model.ModerationStatusWithdrawn, req.Status)

	// Live club event: proposing an edit leaves live row unchanged; unpublish hides it immediately & withdraws pending edit.
	live := model.Event{Title: "Original Live", Description: "d", StartsAt: time.Date(2027, 6, 1, 18, 0, 0, 0, time.UTC), Published: true, ClubID: null.IntFrom(int64(clubA.ID))}
	require.NoError(t, db.Create(&live).Error)
	propose := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/%d", clubA.ID, live.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"},
		"title": {"Edited Title"}, "start_date": {"2027-06-01"}, "start_time": {"20:00"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, propose.Code, propose.Body.String())
	var editReq model.ModerationRequest
	require.NoError(t, db.First(&editReq, "target_event_id = ?", live.ID).Error)
	require.Equal(t, model.ModerationKindEventUpdate, editReq.Kind)
	require.Equal(t, model.ModerationStatusPending, editReq.Status)
	require.NoError(t, db.First(&live, live.ID).Error)
	require.Equal(t, "Original Live", live.Title)

	require.Equal(t, http.StatusSeeOther, clubsRequest(handler, http.MethodPost,
		fmt.Sprintf("/%d/events/%d/unpublish", clubA.ID, live.ID),
		url.Values{"csrf": {alphaSess.CSRFToken}}, alphaCookie).Code)
	require.NoError(t, db.First(&live, live.ID).Error)
	require.False(t, live.Published)
	require.NoError(t, db.First(&editReq, editReq.ID).Error)
	require.Equal(t, model.ModerationStatusWithdrawn, editReq.Status)
	var auditCount int64
	require.NoError(t, db.Model(&model.AdminAudit{}).Where("event_id = ? AND subject = ?", live.ID, "alpha@tum.de").Count(&auditCount).Error)
	require.EqualValues(t, 1, auditCount)

	// Club logout redirects to club signed-out page linking to /login.
	logoutResp := clubsRequest(handler, http.MethodPost, "/logout", url.Values{"csrf": {alphaSess.CSRFToken}}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, logoutResp.Code)
	require.Equal(t, "/signed-out", logoutResp.Header().Get("Location"))
	signedOut := clubsRequest(handler, http.MethodGet, "/signed-out", nil, nil)
	require.Equal(t, http.StatusOK, signedOut.Code)
	require.Contains(t, signedOut.Body.String(), "Student club portal")
	require.Contains(t, signedOut.Body.String(), `href="/login"`)
}
