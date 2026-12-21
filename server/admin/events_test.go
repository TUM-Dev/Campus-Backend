package admin

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/backend"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
)

func TestAdminEventListAndVisibility(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	get := func(path string) string {
		t.Helper()
		response := adminRequest(handler, http.MethodGet, path, nil, cookie)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		return response.Body.String()
	}
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/events", nil, nil).Code)
	require.Contains(t, get("/events"), "No matching events")
	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	source := model.NewsSource{Title: "Campus calendar", FileID: icon.File, EventsOnly: true}
	require.NoError(t, db.Omit("File").Create(&source).Error)
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	y, m, d := time.Now().In(berlin).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, berlin)
	rows := []model.Event{
		{Title: "<script>Talk</script>", StartsAt: today.Add(-48 * time.Hour), EndsAt: null.TimeFrom(today.Add(25 * time.Hour)), Published: true, SourceID: null.IntFrom(source.Source), Link: null.StringFrom("https://example.org/talk")},
		{Title: "Later ongoing exhibition", StartsAt: today.Add(-72 * time.Hour), EndsAt: null.TimeFrom(today.Add(72 * time.Hour)), Published: true},
		{Title: "Today talk", StartsAt: today, Published: true, SourceID: null.IntFrom(source.Source), Link: null.StringFrom("https://example.org/today-talk")},
		{Title: "Manual draft", StartsAt: today.Add(2 * time.Hour)},
		{Title: "Past talk", StartsAt: today.Add(-72 * time.Hour), Published: true},
		{Title: "Ended at midnight", StartsAt: today.Add(-96 * time.Hour), EndsAt: null.TimeFrom(today), Published: true},
	}
	require.NoError(t, db.Create(&rows).Error)

	ongoingFiltered := get("/events?period=ongoing&status=published&origin=feed")
	require.Contains(t, ongoingFiltered, `<option value="ongoing" selected>Ongoing</option>`)
	require.Contains(t, ongoingFiltered, "&lt;script&gt;Talk&lt;/script&gt;")
	require.Contains(t, ongoingFiltered, "/visibility?origin=feed&amp;period=ongoing&amp;status=published")
	require.NotContains(t, ongoingFiltered, "Later ongoing exhibition")
	require.NotContains(t, ongoingFiltered, "Today talk")
	require.NotContains(t, ongoingFiltered, "Manual draft")
	require.NotContains(t, ongoingFiltered, "Past talk")
	require.NotContains(t, ongoingFiltered, "Ended at midnight")

	ongoing := get("/events?period=ongoing")
	require.Contains(t, ongoing, "&lt;script&gt;Talk&lt;/script&gt;")
	require.Contains(t, ongoing, "Later ongoing exhibition")
	require.Less(t, strings.Index(ongoing, "&lt;script&gt;Talk&lt;/script&gt;"), strings.Index(ongoing, "Later ongoing exhibition"))
	require.NotContains(t, ongoing, "Today talk")
	require.NotContains(t, ongoing, "Manual draft")
	require.NotContains(t, ongoing, "Past talk")
	require.NotContains(t, ongoing, "Ended at midnight")

	for _, path := range []string{"/events", "/events?period=upcoming"} {
		upcoming := get(path)
		require.Contains(t, upcoming, "Today talk")
		require.Contains(t, upcoming, "Manual draft")
		require.NotContains(t, upcoming, "&lt;script&gt;Talk&lt;/script&gt;")
		require.NotContains(t, upcoming, "Later ongoing exhibition")
		require.NotContains(t, upcoming, "Past talk")
		require.NotContains(t, upcoming, "Ended at midnight")
	}

	upcomingPublishedFeed := get("/events?status=published&origin=feed")
	require.Contains(t, upcomingPublishedFeed, "Today talk")
	require.NotContains(t, upcomingPublishedFeed, "&lt;script&gt;Talk&lt;/script&gt;")
	require.NotContains(t, upcomingPublishedFeed, "Manual draft")
	require.NotContains(t, upcomingPublishedFeed, "Past talk")

	all := get("/events?period=all")
	require.Contains(t, all, "&lt;script&gt;Talk&lt;/script&gt;")
	require.Contains(t, all, "Today talk")
	require.Contains(t, all, "Past talk")
	require.Contains(t, all, "Ended at midnight")

	past := get("/events?period=past")
	require.Contains(t, past, "Past talk")
	require.Contains(t, past, "Ended at midnight")
	require.NotContains(t, past, "&lt;script&gt;Talk&lt;/script&gt;")
	require.NotContains(t, past, "Later ongoing exhibition")
	require.NotContains(t, past, "Today talk")

	require.Contains(t, get("/events?status=draft"), "Manual draft")
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/events?period=bogus", nil, cookie).Code)
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/events?status=bogus", nil, cookie).Code)

	form := url.Values{"csrf": {session.CSRFToken}, "action": {"hide"}, "title": {"Tampered"}}
	path := fmt.Sprintf("/events/%d/visibility?origin=feed&period=ongoing", rows[0].ID)
	require.Equal(t, http.StatusUnauthorized, adminRequest(handler, http.MethodPost, path, form, nil).Code)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/visibility", rows[3].ID), form, cookie).Code)
	api := backend.New(db)
	ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{})
	for _, action := range []string{"hide", "restore"} {
		form.Set("action", action)
		response := adminRequest(handler, http.MethodPost, path, form, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
		require.Equal(t, "/events?origin=feed&period=ongoing", response.Header().Get("Location"))
		public, err := api.ListEvents(ctx, &pb.ListEventsRequest{})
		require.NoError(t, err)
		var titles []string
		for _, event := range public.Events {
			titles = append(titles, event.Title)
		}
		if action == "hide" {
			require.NotContains(t, titles, rows[0].Title)
			require.Contains(t, titles, rows[1].Title)
			require.Contains(t, titles, rows[2].Title)
			require.Contains(t, get("/events?period=ongoing&status=hidden"), "Restore")
		} else {
			require.Contains(t, titles, rows[0].Title)
			require.Contains(t, titles, rows[1].Title)
			require.Contains(t, titles, rows[2].Title)
		}
	}
	history := get("/audit")
	require.Contains(t, history, "Imported event hidden")
	require.Contains(t, history, "Imported event restored")
	require.NotContains(t, history, "<script>")

	more := make([]model.Event, pageSize)
	for i := range more {
		more[i] = model.Event{Title: fmt.Sprintf("Draft %02d", i), StartsAt: today.Add(24 * time.Hour)}
	}
	require.NoError(t, db.Create(&more).Error)
	require.Contains(t, get("/events?status=draft"), "page=2&amp;status=draft")
	second := get("/events?page=2&status=draft")
	require.Equal(t, 1, strings.Count(second, `class="event-card"`))
}
