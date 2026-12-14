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
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/events", nil, nil).Code)
	require.Contains(t, get("/admin/events"), "No matching events")
	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	source := model.NewsSource{Title: "Campus calendar", FileID: icon.File, EventsOnly: true}
	require.NoError(t, db.Omit("File").Create(&source).Error)
	now := time.Now().Truncate(time.Second)
	rows := []model.Event{
		{Title: "<script>Talk</script>", StartsAt: now.Add(-48 * time.Hour), EndsAt: null.TimeFrom(now.Add(time.Hour)), Published: true, SourceID: null.IntFrom(source.Source), Link: null.StringFrom("https://example.org/talk")},
		{Title: "Manual draft", StartsAt: now.Add(time.Hour)},
		{Title: "Past talk", StartsAt: now.Add(-72 * time.Hour), Published: true},
	}
	require.NoError(t, db.Create(&rows).Error)
	page := get("/admin/events?status=published&origin=feed")
	require.Contains(t, page, "&lt;script&gt;Talk&lt;/script&gt;")
	require.Contains(t, page, "/visibility?origin=feed&amp;status=published")
	require.NotContains(t, page, "Manual draft")
	require.NotContains(t, page, "Past talk")
	require.Contains(t, get("/admin/events?period=past"), "Past talk")
	require.Contains(t, get("/admin/events?status=draft"), "Manual draft")
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/admin/events?status=bogus", nil, cookie).Code)

	form := url.Values{"csrf": {session.CSRFToken}, "action": {"hide"}, "title": {"Tampered"}}
	path := fmt.Sprintf("/admin/events/%d/visibility?origin=feed", rows[0].ID)
	require.Equal(t, http.StatusUnauthorized, adminRequest(handler, http.MethodPost, path, form, nil).Code)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/events/%d/visibility", rows[1].ID), form, cookie).Code)
	api := backend.New(db)
	ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{})
	for _, action := range []string{"hide", "restore"} {
		form.Set("action", action)
		response := adminRequest(handler, http.MethodPost, path, form, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
		require.Equal(t, "/admin/events?origin=feed", response.Header().Get("Location"))
		public, err := api.ListEvents(ctx, &pb.ListEventsRequest{})
		require.NoError(t, err)
		if action == "hide" {
			require.Empty(t, public.Events)
			require.Contains(t, get("/admin/events?status=hidden"), "Restore")
		} else {
			require.Len(t, public.Events, 1)
			require.Equal(t, rows[0].Title, public.Events[0].Title)
		}
	}
	history := get("/admin/audit")
	require.Contains(t, history, "Imported event hidden")
	require.Contains(t, history, "Imported event restored")
	require.NotContains(t, history, "<script>")

	more := make([]model.Event, pageSize)
	for i := range more {
		more[i] = model.Event{Title: fmt.Sprintf("Draft %02d", i), StartsAt: now.Add(24 * time.Hour)}
	}
	require.NoError(t, db.Create(&more).Error)
	require.Contains(t, get("/admin/events?status=draft"), "page=2&amp;status=draft")
	second := get("/admin/events?page=2&status=draft")
	require.Equal(t, 1, strings.Count(second, `class="event-card"`))
}
