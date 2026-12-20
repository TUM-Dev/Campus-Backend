package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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

	// Unauthenticated user redirects to /clubs/login.
	unauth := adminRequest(handler, http.MethodGet, "/clubs/", nil, nil)
	require.Equal(t, http.StatusSeeOther, unauth.Code)
	require.Equal(t, "/clubs/login", unauth.Header().Get("Location"))
	require.Contains(t, adminRequest(handler, http.MethodGet, "/clubs/login", nil, nil).Body.String(), "/admin/saml/login?portal=club")

	// Single-club member redirects directly; multi-club member sees picker.
	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")
	bothCookie, _ := startSession(t, db, sessions, "both@tum.de", "Both")
	homeA := adminRequest(handler, http.MethodGet, "/clubs/", nil, alphaCookie)
	require.Equal(t, http.StatusSeeOther, homeA.Code)
	require.Equal(t, fmt.Sprintf("/clubs/%d/events", clubA.ID), homeA.Header().Get("Location"))
	picker := adminRequest(handler, http.MethodGet, "/clubs/", nil, bothCookie)
	require.Equal(t, http.StatusOK, picker.Code)
	require.Contains(t, picker.Body.String(), "Club Alpha")
	require.Contains(t, picker.Body.String(), "Club Beta")

	// Strict isolation: Club A cannot access Club B or /admin/clubs.
	require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d/events", clubB.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodGet, "/admin/clubs", nil, alphaCookie).Code)

	// Save draft -> submit for review (does not create a live event).
	newPage := adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d/events/new", clubA.ID), nil, alphaCookie).Body.String()
	require.Contains(t, newPage, `src="/admin/event-editor.js"`)
	require.Contains(t, newPage, `id="link"`)
	require.NotContains(t, newPage, `id="link_en"`)
	require.NotContains(t, newPage, `id="organizer_en"`)
	require.NotContains(t, newPage, `id="location_en"`)
	newResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/events/new", clubA.ID), url.Values{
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
	require.Contains(t, adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d/events", clubA.ID), nil, alphaCookie).Body.String(), "Add location")

	resubmit := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/event-submissions/%d", clubA.ID, req.ID), url.Values{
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
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/event-submissions/%d/withdraw", clubA.ID, req.ID),
		url.Values{"csrf": {alphaSess.CSRFToken}}, alphaCookie).Code)
	require.NoError(t, db.First(&req, req.ID).Error)
	require.Equal(t, model.ModerationStatusWithdrawn, req.Status)

	// Live club event: proposing an edit leaves live row unchanged; unpublish hides it immediately & withdraws pending edit.
	live := model.Event{Title: "Original Live", Description: "d", StartsAt: time.Date(2027, 6, 1, 18, 0, 0, 0, time.UTC), Published: true, ClubID: null.IntFrom(int64(clubA.ID))}
	require.NoError(t, db.Create(&live).Error)
	propose := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/events/%d", clubA.ID, live.ID), url.Values{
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

	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/events/%d/unpublish", clubA.ID, live.ID),
		url.Values{"csrf": {alphaSess.CSRFToken}}, alphaCookie).Code)
	require.NoError(t, db.First(&live, live.ID).Error)
	require.False(t, live.Published)
	require.NoError(t, db.First(&editReq, editReq.ID).Error)
	require.Equal(t, model.ModerationStatusWithdrawn, editReq.Status)
	var auditCount int64
	require.NoError(t, db.Model(&model.AdminAudit{}).Where("event_id = ? AND subject = ?", live.ID, "alpha@tum.de").Count(&auditCount).Error)
	require.EqualValues(t, 1, auditCount)
}
