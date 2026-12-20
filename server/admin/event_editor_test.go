package admin

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/backend"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestAdminEventEditor(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	require.NoError(t, db.Exec("INSERT INTO student_clubs (name) VALUES ('Chess Club')").Error)
	require.NoError(t, db.Exec("INSERT INTO student_councils (name) VALUES ('Student Council')").Error)
	const create = "/admin/events/new"
	get := func(path string) *goquery.Document {
		t.Helper()
		resp := adminRequest(handler, http.MethodGet, path, nil, cookie)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		doc, err := goquery.NewDocumentFromReader(resp.Body)
		require.NoError(t, err)
		return doc
	}
	doc := get(create)
	require.Equal(t, create, doc.Find(".event-editor form").AttrOr("action", ""))
	require.Equal(t, 2, doc.Find("#organizations option").Length())
	form := url.Values{
		"csrf": {"invalid"}, "action": {"preview"}, "title": {"  Chess night  "}, "organizer": {"Chess Club"},
		"description": {"Bring a board.\r\n<script>hi</script>"}, "location": {"Room 123"},
		"start_date": {"2032-07-14"}, "start_time": {"19:00"}, "end_time": {"21:00"},
		"link": {"https://example.org/signup"},
	}
	post := func(path string, code int) string {
		t.Helper()
		resp := adminRequest(handler, http.MethodPost, path, form, cookie)
		require.Equal(t, code, resp.Code, resp.Body.String())
		if code == http.StatusSeeOther {
			return resp.Header().Get("Location")
		}
		return resp.Body.String()
	}
	post(create, http.StatusForbidden)
	form.Set("csrf", session.CSRFToken)
	preview := post(create, http.StatusOK)
	require.Contains(t, preview, "19:00 – 21:00")
	require.NotContains(t, preview, "<script>hi</script>")
	require.Contains(t, preview, "&lt;script&gt;hi&lt;/script&gt;")
	for _, table := range []string{"events", "admin_audits"} {
		var n int64
		require.NoError(t, db.Table(table).Count(&n).Error)
		require.Zero(t, n)
	}

	form.Set("action", "publish")
	form.Set("end_time", "18:00")
	invalid := post(create, http.StatusBadRequest)
	require.Contains(t, invalid, "choose an end after the start")
	require.Contains(t, invalid, `value="Chess Club"`)
	form.Set("end_time", "21:00")
	form.Set("action", "draft")
	redirect := post(create, http.StatusSeeOther)
	var event model.Event
	require.NoError(t, db.First(&event).Error)
	require.False(t, event.SourceID.Valid)
	require.False(t, event.Published)
	require.Equal(t, "Chess Club", event.Organizer.String)
	require.Equal(t, "2032-07-14T17:00:00Z", event.StartsAt.UTC().Format(time.RFC3339))
	require.Equal(t, "2032-07-14T19:00:00Z", event.EndsAt.Time.UTC().Format(time.RFC3339))
	edit := fmt.Sprintf("/admin/events/%d", event.ID)
	require.Equal(t, edit+"?saved=1", redirect)
	refresh := func() {
		doc := get(redirect)
		require.Equal(t, edit, doc.Find(".event-editor form").AttrOr("action", ""))
		revision := doc.Find("input[name=revision]").AttrOr("value", "")
		require.NotEmpty(t, revision)
		form.Set("revision", revision)
	}
	refresh()
	api := backend.New(db)
	ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{})
	public := func() []*pb.Event {
		t.Helper()
		res, err := api.ListEvents(ctx, &pb.ListEventsRequest{From: timestamppb.New(event.StartsAt.Add(-24 * time.Hour))})
		require.NoError(t, err)
		return res.Events
	}
	require.Empty(t, public())
	form.Set("action", "publish")
	form.Set("organizer", "Independent group")
	form.Del("link")
	form.Del("start_time")
	form.Del("end_time")
	require.Equal(t, redirect, post(edit, http.StatusSeeOther))
	items := public()
	require.Len(t, items, 1)
	require.Equal(t, "Independent group", items[0].Organizer)
	require.Empty(t, items[0].Link)
	require.True(t, items[0].DateOnly)
	require.Nil(t, items[0].EndsAt)
	require.Equal(t, "Chess night", items[0].Title)
	require.Equal(t, "2032-07-13T22:00:00Z", items[0].StartsAt.AsTime().Format(time.RFC3339))
	form.Set("action", "draft")
	post(edit, http.StatusConflict)
	refresh()
	post(edit, http.StatusSeeOther)
	require.Empty(t, public())
	var changes []model.AdminAudit
	require.NoError(t, db.Order("id").Find(&changes).Error)
	require.Len(t, changes, 3)
	for _, change := range changes {
		require.Equal(t, session.Subject, change.Subject)
		require.Equal(t, event.ID, change.EventID.Int64)
		require.NotContains(t, change.Details, session.CSRFToken)
	}
	require.Contains(t, get("/admin/audit").Text(), "Independent group")

	refresh()
	form.Set("action", "publish")
	require.NoError(t, db.Exec("CREATE TRIGGER reject_event_audit BEFORE INSERT ON admin_audits FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'audit unavailable'").Error)
	require.NotContains(t, post(edit, http.StatusInternalServerError), "audit unavailable")
	require.Empty(t, public())

	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	source := model.NewsSource{Title: "Calendar", FileID: icon.File}
	require.NoError(t, db.Omit("File").Create(&source).Error)
	imported := model.Event{Title: "Imported", StartsAt: time.Now(), SourceID: null.IntFrom(source.Source)}
	require.NoError(t, db.Create(&imported).Error)
	path := fmt.Sprintf("/admin/events/%d", imported.ID)
	post(path, http.StatusConflict)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodGet, path, nil, cookie).Code)
}

func TestAdminEventValidation(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	for _, input := range []eventInput{
		{StartDate: "2030-01-02"},
		{EventText: model.EventText{Title: "Talk"}, StartDate: "2030-02-30"},
		{EventText: model.EventText{Title: "Talk"}, StartDate: "2027-03-28", StartTime: "02:30"},
		{EventText: model.EventText{Title: "Talk"}, StartDate: "2030-01-02", EndTime: "13:00"},
		{EventText: model.EventText{Title: "Talk"}, StartDate: "2030-01-02", StartTime: "14:00", EndTime: "13:00"},
		{EventText: model.EventText{Title: "Talk"}, StartDate: "2030-01-02", StartTime: "14:00", EndDate: "2030-01-03"},
		{English: model.EventText{Title: "Talk", Link: "javascript:alert(1)"}, StartDate: "2030-01-02"},
		{EventText: model.EventText{Title: "Talk", Link: "https://admin:secret@example.org"}, StartDate: "2030-01-02"},
		{English: model.EventText{Title: "Talk", Link: "https://example.org/" + strings.Repeat("x", 512)}, StartDate: "2030-01-02"},
	} {
		_, err := input.event(zone)
		require.Error(t, err)
	}
}

func TestBilingualEventEditor(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	form := url.Values{
		"csrf": {session.CSRFToken}, "action": {"preview"}, "start_date": {"2031-02-01"},
		"title_en": {"Movie night"}, "description_en": {"  A film & discussion.  "},
		"location": {"Hörsaal 1"}, "organizer_en": {"Film club"}, "link_en": {"https://example.org/en"},
	}
	path := "/admin/events/new"
	request := func(code int) *goquery.Document {
		t.Helper()
		resp := adminRequest(handler, http.MethodPost, path, form, cookie)
		require.Equal(t, code, resp.Code)
		if code == http.StatusSeeOther {
			path = resp.Header().Get("Location")
			resp = adminRequest(handler, http.MethodGet, path, nil, cookie)
			require.Equal(t, http.StatusOK, resp.Code)
		}
		doc, err := goquery.NewDocumentFromReader(resp.Body)
		require.NoError(t, err)
		return doc
	}

	// Large UTF-8 form values expand beyond the default request limit.
	form.Set("description", strings.Repeat("ü", 10000))
	form.Set("description_en", strings.Repeat("é", 10000))
	request(http.StatusOK)
	form.Del("description")
	form.Set("description_en", "  A film & discussion.  ")

	doc := request(http.StatusOK)
	require.Empty(t, doc.Find("#title").AttrOr("value", ""))
	require.Equal(t, "Movie night", doc.Find(".event-preview [lang=de] h2").Text())
	require.Contains(t, doc.Find(".event-preview [lang=en]").Text(), "Hörsaal 1")
	form.Set("action", "publish")
	doc = request(http.StatusSeeOther)
	require.Empty(t, doc.Find("#title").AttrOr("value", ""))
	require.Equal(t, "Movie night", doc.Find("#title_en").AttrOr("value", ""))
	require.Equal(t, "A film & discussion.", doc.Find("#description_en").Text())
	require.Empty(t, doc.Find("#description").Text())
	require.Contains(t, adminRequest(handler, http.MethodGet, "/admin/events?period=all", nil, cookie).Body.String(), "Movie night")

	form.Set("revision", doc.Find("input[name=revision]").AttrOr("value", ""))
	form.Set("title", "Filmabend")
	form.Set("description", "Film und Gespräch")
	form.Set("description_en", "Film and discussion")
	form.Set("location", "Lecture hall 1")
	form.Set("organizer", "Film club")
	form.Set("link", "https://example.org/en")
	form.Del("location_en")
	form.Del("organizer_en")
	form.Del("link_en")
	doc = request(http.StatusSeeOther)
	require.Equal(t, 1, doc.Find("#organizer").Length())
	require.Equal(t, 1, doc.Find("#location").Length())
	require.Equal(t, 1, doc.Find("#link").Length())
	require.Zero(t, doc.Find("#organizer_en, #location_en, #link_en").Length())
	require.Equal(t, "Filmabend", doc.Find(".event-preview [lang=de] h2").Text())
	require.Equal(t, "Movie night", doc.Find(".event-preview [lang=en] h2").Text())
	require.Contains(t, doc.Find(".event-preview [lang=en]").Text(), "Lecture hall 1")
	require.Contains(t, doc.Find(`script[src="/admin/event-editor.js"]`).AttrOr("src", ""), "event-editor.js")
	api := backend.New(db)
	public := func(language pb.Language) *pb.Event {
		t.Helper()
		reply, err := api.ListEvents(metadata.NewIncomingContext(t.Context(), metadata.MD{}), &pb.ListEventsRequest{
			Language: &language, From: timestamppb.New(time.Unix(0, 0)),
		})
		require.NoError(t, err)
		require.Len(t, reply.Events, 1)
		return reply.Events[0]
	}
	de, en := public(pb.Language_German), public(pb.Language_English)
	require.Equal(t, de.Id, en.Id)
	require.Equal(t, "Film und Gespräch", de.Description)
	require.Equal(t, "Film and discussion", en.Description)
	require.Equal(t, "Film club", de.Organizer)
	require.Equal(t, "Film club", en.Organizer)
	require.Equal(t, "https://example.org/en", de.Link)
	require.Equal(t, "https://example.org/en", en.Link)
	form.Set("revision", doc.Find("input[name=revision]").AttrOr("value", ""))
	form.Del("description_en")
	form.Del("link")
	request(http.StatusSeeOther)
	request(http.StatusConflict)
	en = public(pb.Language_English)
	require.Equal(t, "Film und Gespräch", en.Description)
	require.Empty(t, en.Link)
	history := adminRequest(handler, http.MethodGet, "/admin/audit", nil, cookie).Body.String()
	require.Contains(t, history, "Description (EN)")
	require.Contains(t, history, "Title (DE)")
	require.NotContains(t, history, "Details unavailable")

	// Legacy events with only *_en organizer/location/link pre-fill the shared inputs.
	legacy := model.Event{
		Title: "Legacy talk", StartsAt: time.Date(2031, 3, 1, 10, 0, 0, 0, time.UTC),
		LinkEN: null.StringFrom("https://example.org/legacy"), Published: true,
	}
	require.NoError(t, db.Create(&legacy).Error)
	legacyResp := adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/events/%d", legacy.ID), nil, cookie)
	require.Equal(t, http.StatusOK, legacyResp.Code)
	require.Contains(t, legacyResp.Body.String(), `value="https://example.org/legacy"`)
	require.Contains(t, legacyResp.Header().Get("Content-Security-Policy"), "script-src 'self'")
	require.NotContains(t, legacyResp.Header().Get("Content-Security-Policy"), "unsafe-inline")

	jsResp := adminRequest(handler, http.MethodGet, "/admin/event-editor.js", nil, cookie)
	require.Equal(t, http.StatusOK, jsResp.Code)
	require.Contains(t, jsResp.Header().Get("Content-Type"), "javascript")
	require.Contains(t, jsResp.Body.String(), "data-live-preview")
}
