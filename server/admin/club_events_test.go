package admin

import (
	"context"
	"encoding/json"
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

	eventsPageResp := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events", clubA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, eventsPageResp.Code, eventsPageResp.Body.String())
	eventsPage := eventsPageResp.Body.String()
	require.Contains(t, eventsPage, `<svg class="icon" aria-hidden="true" viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>New event`)
	require.Contains(t, eventsPage, `<path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/><path d="m14.5 5.5 3 3"/></svg>Edit`)
	require.Contains(t, eventsPage, `<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>Clone`)
	require.Contains(t, eventsPage, `<path d="M9 14 4 9l5-5"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg>Withdraw`)
	require.Contains(t, eventsPage, `<path d="M3 3l18 18"/></svg>Unpublish`)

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

func TestClubPortalCloneEvent(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")

	clubA := model.ClubAccount{Name: "Club Alpha", AddedBy: "admin@tum.de"}
	clubB := model.ClubAccount{Name: "Club Beta", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&clubB).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubB.ID, Subject: "beta@tum.de"}).Error)

	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")

	// Live club event with DE/EN fields, times, and details.
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	liveA := model.Event{
		Title:         "Stammtisch",
		Description:   "Treffen im Hof",
		Organizer:     null.StringFrom("Club Alpha"),
		Location:      null.StringFrom("MI Foyer"),
		Link:          null.StringFrom("https://club-alpha.example/stammtisch"),
		TitleEN:       null.StringFrom("Meetup"),
		DescriptionEN: null.StringFrom("Hangout in the courtyard"),
		StartsAt:      time.Date(2027, 5, 10, 18, 30, 0, 0, berlin),
		EndsAt:        null.TimeFrom(time.Date(2027, 5, 11, 0, 15, 0, 0, berlin)),
		Published:     true,
		ClubID:        null.IntFrom(int64(clubA.ID)),
	}
	require.NoError(t, db.Create(&liveA).Error)

	// Event update submission with non-zero ID and Published=true in payload.
	updatePayload, err := json.Marshal(eventInput{
		ID: liveA.ID,
		EventText: model.EventText{
			Title:       "Stammtisch Special",
			Description: "Sonderausgabe",
			Organizer:   "Club Alpha",
			Location:    "MI HS1",
			Link:        "https://club-alpha.example/special",
		},
		English: model.EventText{
			Title:       "Meetup Special",
			Description: "Special edition",
		},
		StartDate: "2027-05-10",
		StartTime: "19:00",
		EndDate:   "2027-05-10",
		EndTime:   "22:00",
		Published: true,
	})
	require.NoError(t, err)
	subA := model.ModerationRequest{
		ClubID:        clubA.ID,
		Kind:          model.ModerationKindEventUpdate,
		Status:        model.ModerationStatusPending,
		TargetEventID: null.IntFrom(liveA.ID),
		Payload:       string(updatePayload),
		SubmittedBy:   "alpha@tum.de",
	}
	require.NoError(t, db.Create(&subA).Error)

	// Other club, admin-only, imported, and feed fixtures for isolation checks.
	liveB := model.Event{
		Title:     "Beta Party",
		StartsAt:  time.Date(2027, 5, 12, 20, 0, 0, 0, berlin),
		Published: true,
		ClubID:    null.IntFrom(int64(clubB.ID)),
	}
	adminOnly := model.Event{
		Title:     "Admin Event",
		StartsAt:  time.Date(2027, 5, 13, 12, 0, 0, 0, berlin),
		Published: true,
	}
	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	src := model.NewsSource{
		Title:    "Imported Feed",
		URL:      null.StringFrom("https://feed.example/rss"),
		FileID:   icon.File,
		Language: model.FeedGerman,
	}
	require.NoError(t, db.Omit("File").Create(&src).Error)
	imported := model.Event{
		Title:     "Imported Event",
		StartsAt:  time.Date(2027, 5, 14, 15, 0, 0, 0, berlin),
		Published: true,
		ClubID:    null.IntFrom(int64(clubA.ID)),
		SourceID:  null.IntFrom(src.Source),
	}
	require.NoError(t, db.Create(&liveB).Error)
	require.NoError(t, db.Create(&adminOnly).Error)
	require.NoError(t, db.Create(&imported).Error)

	subB := model.ModerationRequest{
		ClubID:      clubB.ID,
		Kind:        model.ModerationKindEventCreate,
		Status:      model.ModerationStatusDraft,
		Payload:     string(updatePayload),
		SubmittedBy: "beta@tum.de",
	}
	feedSubA := model.ModerationRequest{
		ClubID:      clubA.ID,
		Kind:        model.ModerationKindFeedCreate,
		Status:      model.ModerationStatusPending,
		Payload:     `{"title":"Alpha Feed","url":"https://alpha.example/feed"}`,
		SubmittedBy: "alpha@tum.de",
	}
	require.NoError(t, db.Create(&subB).Error)
	require.NoError(t, db.Create(&feedSubA).Error)

	// 1. Events listing shows Clone links for both events and submissions.
	eventsResp := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events", clubA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, eventsResp.Code)
	eventsHTML := eventsResp.Body.String()
	require.Contains(t, eventsHTML, fmt.Sprintf(`href="/%d/events/new?from_event=%d"><svg class="icon" aria-hidden="true" viewBox="0 0 24 24"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>Clone</a>`, clubA.ID, liveA.ID))
	require.Contains(t, eventsHTML, fmt.Sprintf(`href="/%d/events/new?from_submission=%d"><svg class="icon" aria-hidden="true" viewBox="0 0 24 24"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>Clone</a>`, clubA.ID, subA.ID))

	// 2. Cloning a live club event pre-fills fields and times, clears dates, and posts to /events/new.
	cloneEventResp := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d", clubA.ID, liveA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, cloneEventResp.Code)
	cloneEventHTML := cloneEventResp.Body.String()
	require.Contains(t, cloneEventHTML, fmt.Sprintf(`action="/%d/events/new"`, clubA.ID))
	require.Contains(t, cloneEventHTML, `Cloned from "Stammtisch". Pick a new date and review the details before saving or submitting.`)
	require.Contains(t, cloneEventHTML, `value="Stammtisch"`)
	require.Contains(t, cloneEventHTML, `>Treffen im Hof</textarea>`)
	require.Contains(t, cloneEventHTML, `value="Meetup"`)
	require.Contains(t, cloneEventHTML, `>Hangout in the courtyard</textarea>`)
	require.Contains(t, cloneEventHTML, `value="Club Alpha"`)
	require.Contains(t, cloneEventHTML, `value="MI Foyer"`)
	require.Contains(t, cloneEventHTML, `value="https://club-alpha.example/stammtisch"`)
	require.Contains(t, cloneEventHTML, `value="18:30"`)
	require.Contains(t, cloneEventHTML, `value="00:15"`)
	require.Contains(t, cloneEventHTML, `id="start_date" name="start_date" value="" required`)
	require.Contains(t, cloneEventHTML, `id="end_date" name="end_date" value=""`)

	submitClone := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", clubA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"},
		"title": {"Stammtisch"}, "description": {"Treffen im Hof"},
		"title_en": {"Meetup"}, "description_en": {"Hangout in the courtyard"},
		"organizer": {"Club Alpha"}, "location": {"MI Foyer"},
		"link":       {"https://club-alpha.example/stammtisch"},
		"start_date": {"2027-06-10"}, "start_time": {"18:30"},
		"end_date": {"2027-06-11"}, "end_time": {"00:15"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, submitClone.Code, submitClone.Body.String())

	var createdReq model.ModerationRequest
	require.NoError(t, db.Order("id DESC").First(&createdReq, "club_id = ? AND kind = ?", clubA.ID, model.ModerationKindEventCreate).Error)
	require.Equal(t, model.ModerationStatusPending, createdReq.Status)
	require.False(t, createdReq.TargetEventID.Valid)
	var reloadedLive model.Event
	require.NoError(t, db.First(&reloadedLive, liveA.ID).Error)
	require.Equal(t, "Stammtisch", reloadedLive.Title)
	require.Equal(t, 5, int(reloadedLive.StartsAt.In(berlin).Month()))

	// 3. Cloning an event_update submission clears ID, Published, and dates.
	cloneSubResp := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_submission=%d", clubA.ID, subA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, cloneSubResp.Code)
	cloneSubHTML := cloneSubResp.Body.String()
	require.Contains(t, cloneSubHTML, `Cloned from "Stammtisch Special".`)
	require.Contains(t, cloneSubHTML, `value="Stammtisch Special"`)
	require.Contains(t, cloneSubHTML, `>Sonderausgabe</textarea>`)
	require.Contains(t, cloneSubHTML, `value="Meetup Special"`)
	require.Contains(t, cloneSubHTML, `>Special edition</textarea>`)
	require.Contains(t, cloneSubHTML, `value="MI HS1"`)
	require.Contains(t, cloneSubHTML, `value="https://club-alpha.example/special"`)
	require.Contains(t, cloneSubHTML, `value="19:00"`)
	require.Contains(t, cloneSubHTML, `value="22:00"`)
	require.Contains(t, cloneSubHTML, `id="start_date" name="start_date" value="" required`)
	require.Contains(t, cloneSubHTML, `id="end_date" name="end_date" value=""`)

	draftClone := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", clubA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"draft"},
		"title": {"Stammtisch Special"}, "location": {"MI HS1"},
		"start_date": {"2027-07-10"}, "start_time": {"19:00"},
		"end_date": {"2027-07-10"}, "end_time": {"22:00"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, draftClone.Code, draftClone.Body.String())

	var draftReq model.ModerationRequest
	require.NoError(t, db.Order("id DESC").First(&draftReq, "club_id = ? AND status = ?", clubA.ID, model.ModerationStatusDraft).Error)
	require.Equal(t, model.ModerationKindEventCreate, draftReq.Kind)
	var draftInput eventInput
	require.NoError(t, json.Unmarshal([]byte(draftReq.Payload), &draftInput))
	require.Zero(t, draftInput.ID)
	require.False(t, draftInput.Published)
	var reloadedSub model.ModerationRequest
	require.NoError(t, db.First(&reloadedSub, subA.ID).Error)
	require.Equal(t, model.ModerationStatusPending, reloadedSub.Status)
	require.Equal(t, model.ModerationKindEventUpdate, reloadedSub.Kind)

	// 4. Isolation and validation checks.
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d", clubA.ID, liveB.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d", clubA.ID, adminOnly.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d", clubA.ID, imported.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_submission=%d", clubA.ID, subB.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_submission=%d", clubA.ID, feedSubA.ID), nil, alphaCookie).Code)

	require.Equal(t, http.StatusBadRequest, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=abc", clubA.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusBadRequest, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=0", clubA.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusBadRequest, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_submission=abc", clubA.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusBadRequest, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_submission=0", clubA.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusBadRequest, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d&from_submission=%d", clubA.ID, liveA.ID, subA.ID), nil, alphaCookie).Code)
}

func TestClubPortalEventEditorUX(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")

	clubA := model.ClubAccount{Name: "Club Alpha", AddedBy: "admin@tum.de"}
	clubB := model.ClubAccount{Name: "Club Beta", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&clubB).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de"}).Error)
	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")

	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	src := model.NewsSource{Title: "Feed", FileID: icon.File}
	require.NoError(t, db.Omit("File").Create(&src).Error)

	require.NoError(t, db.Create(&model.Event{Title: "A1", Location: null.StringFrom("MI Foyer"), StartsAt: time.Now(), ClubID: null.IntFrom(int64(clubA.ID))}).Error)
	require.NoError(t, db.Create(&model.Event{Title: "A2", LocationEN: null.StringFrom("Courtyard"), StartsAt: time.Now(), ClubID: null.IntFrom(int64(clubA.ID))}).Error)
	require.NoError(t, db.Create(&model.Event{Title: "B1", Location: null.StringFrom("Beta Hall"), StartsAt: time.Now(), ClubID: null.IntFrom(int64(clubB.ID))}).Error)
	require.NoError(t, db.Create(&model.Event{Title: "Imp", Location: null.StringFrom("Feed Room"), StartsAt: time.Now(), ClubID: null.IntFrom(int64(clubA.ID)), SourceID: null.IntFrom(src.Source)}).Error)

	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	beforeToday := time.Now().In(berlin).Format(time.DateOnly)
	resp := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", clubA.ID), nil, alphaCookie)
	afterToday := time.Now().In(berlin).Format(time.DateOnly)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	html := resp.Body.String()
	require.True(t, strings.Contains(html, fmt.Sprintf(`id="start_date" name="start_date" value="%s" required`, beforeToday)) ||
		strings.Contains(html, fmt.Sprintf(`id="start_date" name="start_date" value="%s" required`, afterToday)))
	require.NotContains(t, html, `type="time"`)
	require.Contains(t, html, `list="event-times"`)
	require.Contains(t, html, `data-schedule-shortcuts`)
	require.Contains(t, html, `Enter a title in at least one language. Blank fields use the other language when available.`)
	require.Contains(t, html, `Only the start date is required. Use 24-hour times (e.g. 18:30); leave the end date blank for a same-day event.`)
	require.Contains(t, html, `<option value="Courtyard"></option>`)
	require.Contains(t, html, `<option value="MI Foyer"></option>`)
	require.NotContains(t, html, `Beta Hall`)
	require.NotContains(t, html, `Feed Room`)

	// Flexible 24h time inputs are normalized on submit.
	create := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", clubA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"draft"},
		"title": {"Evening Talk"}, "start_date": {"2027-08-10"}, "start_time": {"1830"}, "end_time": {"8.30pm"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, create.Code, create.Body.String())
	var req model.ModerationRequest
	require.NoError(t, db.First(&req, "club_id = ?", clubA.ID).Error)
	require.Contains(t, req.Payload, `"start_time":"18:30"`)
	require.Contains(t, req.Payload, `"end_time":"20:30"`)
}
