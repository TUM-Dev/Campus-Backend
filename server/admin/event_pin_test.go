package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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

func TestParsePinReadsAMapClick(t *testing.T) {
	lat, lon, err := parsePin("48.262908, 11.669102")

	require.NoError(t, err)
	require.Equal(t, 48.262908, lat)
	require.Equal(t, 11.669102, lon)
}

func TestParsePinRoundsCoordinatesCopiedFromGoogleMaps(t *testing.T) {
	lat, lon, err := parsePin("48.26290844148405, 11.669102310421455")

	require.NoError(t, err)
	require.Equal(t, 48.262908, lat)
	require.Equal(t, 11.669102, lon)
}

func TestParsePinAcceptsASpaceBetweenTheCoordinates(t *testing.T) {
	lat, lon, err := parsePin("48.149030 11.567350")

	require.NoError(t, err)
	require.Equal(t, 48.14903, lat)
	require.Equal(t, 11.56735, lon)
}

func TestParsePinRejectsTextThatIsNotCoordinates(t *testing.T) {
	_, _, latitudeOnly := parsePin("48.262908")
	_, _, decimalCommas := parsePin("48,262908, 11,669102")
	_, _, placeName := parsePin("Maschinenwesen, Garching")
	_, _, latitudeOutOfRange := parsePin("482.62908, 11.669102")

	require.Error(t, latitudeOnly)
	require.Error(t, decimalCommas)
	require.Error(t, placeName)
	require.Error(t, latitudeOutOfRange)
}

func TestAdminSavesEventPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)

	saved := adminRequest(handler, http.MethodPost, "/events/new", url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "end_time": {"23:00"},
		"navigatum": {"on"}, "pin": {"48.26290844148405, 11.669102310421455"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var event model.Event
	require.NoError(t, db.First(&event, "title = ?", "GARNIX Open Air").Error)
	require.Equal(t, null.FloatFrom(48.262908), event.Latitude)
	require.Equal(t, null.FloatFrom(11.669102), event.Longitude)

	editor, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, saved.Header().Get("Location"), nil, cookie).Body)
	require.NoError(t, err)
	require.Equal(t, "48.262908, 11.669102", editor.Find("#pin").AttrOr("value", ""))

	reply, err := backend.New(db).ListEvents(metadata.NewIncomingContext(t.Context(), metadata.MD{}), &pb.ListEventsRequest{From: timestamppb.New(time.Unix(0, 0))})
	require.NoError(t, err)
	require.Len(t, reply.Events, 1)
	require.Equal(t, 48.262908, reply.Events[0].GetCoordinate().GetLatitude())
	require.Equal(t, 11.669102, reply.Events[0].GetCoordinate().GetLongitude())
}

func TestAdminEventPinWithoutLongitudeIsRejected(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)

	rejected := adminRequest(handler, http.MethodPost, "/events/new", url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "navigatum": {"on"}, "pin": {"48.262908"},
	}, cookie)
	require.Equal(t, http.StatusBadRequest, rejected.Code)

	page, err := goquery.NewDocumentFromReader(rejected.Body)
	require.NoError(t, err)
	require.Contains(t, page.Find("[role=alert]").Text(), "enter coordinates as latitude, longitude")
	require.Equal(t, "48.262908", page.Find("#pin").AttrOr("value", ""))
	var events int64
	require.NoError(t, db.Model(&model.Event{}).Count(&events).Error)
	require.Zero(t, events)
}

func TestAdminRemovesEventPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		Latitude: null.FloatFrom(48.262908), Longitude: null.FloatFrom(11.669102),
	}
	require.NoError(t, db.Create(&event).Error)
	editor, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/events/%d", event.ID), nil, cookie).Body)
	require.NoError(t, err)

	saved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d", event.ID), url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "pin": {""},
		"revision": {editor.Find("input[name=revision]").AttrOr("value", "")},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var cleared model.Event
	require.NoError(t, db.First(&cleared, event.ID).Error)
	require.False(t, cleared.Latitude.Valid)
	require.False(t, cleared.Longitude.Valid)
	reply, err := backend.New(db).ListEvents(metadata.NewIncomingContext(t.Context(), metadata.MD{}), &pb.ListEventsRequest{From: timestamppb.New(time.Unix(0, 0))})
	require.NoError(t, err)
	require.Len(t, reply.Events, 1)
	require.Nil(t, reply.Events[0].GetCoordinate())

	history := adminRequest(handler, http.MethodGet, "/audit", nil, cookie).Body.String()
	require.Contains(t, history, "Map pin")
	require.Contains(t, history, "48.262908, 11.669102")

	var entry model.AdminAudit
	require.NoError(t, db.Where("action = ?", "event.update").Last(&entry).Error)
	var stored struct{ Before, After map[string]any }
	require.NoError(t, json.Unmarshal([]byte(entry.Details), &stored))
	require.Equal(t, 48.262908, stored.Before["latitude"])
	require.Equal(t, 11.669102, stored.Before["longitude"])
	require.NotContains(t, stored.After, "latitude")
	require.NotContains(t, stored.After, "longitude")
}

func TestAdminEventForNavigaTUMNeedsPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)

	rejected := adminRequest(handler, http.MethodPost, "/events/new", url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "navigatum": {"on"}, "pin": {""},
	}, cookie)
	require.Equal(t, http.StatusBadRequest, rejected.Code)

	page, err := goquery.NewDocumentFromReader(rejected.Body)
	require.NoError(t, err)
	require.Contains(t, page.Find("[role=alert]").Text(), "place the map pin, or untick “Publish to NavigaTUM”")
	require.Equal(t, 1, page.Find("input[name=navigatum][checked]").Length())
}

func TestAdminUnticksNavigaTUM(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		Latitude: null.FloatFrom(48.262908), Longitude: null.FloatFrom(11.669102),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(1000), ImageAuthor: null.StringFrom("Studentische Vertretung der TUM"),
	}
	require.NoError(t, db.Create(&event).Error)
	editor, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/events/%d", event.ID), nil, cookie).Body)
	require.NoError(t, err)
	require.Equal(t, 1, editor.Find("input[name=navigatum][checked]").Length())
	require.Contains(t, editor.Find(".event-publish-off").Text(), "removes its map pin")

	saved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d", event.ID), url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "pin": {"48.262908, 11.669102"},
		"image": {photo.Image}, "image_author": {"Studentische Vertretung der TUM"},
		"revision": {editor.Find("input[name=revision]").AttrOr("value", "")},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var unticked model.Event
	require.NoError(t, db.First(&unticked, event.ID).Error)
	require.False(t, unticked.Latitude.Valid)
	require.False(t, unticked.Longitude.Valid)
	require.Equal(t, event.FileID, unticked.FileID)
	require.Equal(t, event.ImageFocus, unticked.ImageFocus)
	editor, err = goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/events/%d", event.ID), nil, cookie).Body)
	require.NoError(t, err)
	require.Zero(t, editor.Find("input[name=navigatum][checked]").Length())
}

func TestClubSubmitsEventPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")

	submitted := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", club.ID), url.Values{
		"csrf": {repSession.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "navigatum": {"on"}, "pin": {"48.262908, 11.669102"},
	}, repCookie)
	require.Equal(t, http.StatusSeeOther, submitted.Code, submitted.Body.String())
	var request model.ModerationRequest
	require.NoError(t, db.First(&request, "club_id = ?", club.ID).Error)
	require.Contains(t, request.Payload, `"latitude":48.262908,"longitude":11.669102`)

	review := adminRequest(handler, http.MethodGet, fmt.Sprintf("/moderation/%d", request.ID), nil, adminCookie)
	require.Equal(t, eventMapCSP, review.Header().Get("Content-Security-Policy"))
	reviewPage, err := goquery.NewDocumentFromReader(review.Body)
	require.NoError(t, err)
	require.Equal(t, "48.262908, 11.669102", reviewPage.Find("[data-pin-map]").AttrOr("data-pin", ""))
	require.Equal(t, mapLibrePath, reviewPage.Find(`script[src="/event-map.js"]`).AttrOr("data-maplibre", ""))

	approved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/moderation/%d/approve", request.ID), url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, approved.Code, approved.Body.String())
	var event model.Event
	require.NoError(t, db.First(&event, "title = ?", "GARNIX Open Air").Error)
	require.Equal(t, null.FloatFrom(48.262908), event.Latitude)
	require.Equal(t, null.FloatFrom(11.669102), event.Longitude)
}

func TestClubMovesEventPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		ClubID: null.IntFrom(int64(club.ID)), Latitude: null.FloatFrom(48.262908), Longitude: null.FloatFrom(11.669102),
	}
	require.NoError(t, db.Create(&event).Error)

	proposed := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/%d", club.ID, event.ID), url.Values{
		"csrf": {repSession.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "navigatum": {"on"}, "pin": {"48.149030, 11.567350"},
	}, repCookie)
	require.Equal(t, http.StatusSeeOther, proposed.Code, proposed.Body.String())
	var edit model.ModerationRequest
	require.NoError(t, db.First(&edit, "target_event_id = ?", event.ID).Error)

	review, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/moderation/%d", edit.ID), nil, adminCookie).Body)
	require.NoError(t, err)
	pinRow := review.Find("tbody tr").FilterFunction(func(_ int, row *goquery.Selection) bool {
		return strings.TrimSpace(row.Find("th").Text()) == "Map pin"
	})
	require.Equal(t, []string{"48.262908, 11.669102", "48.149030, 11.567350"}, pinRow.Find("td").Map(func(_ int, cell *goquery.Selection) string {
		return strings.TrimSpace(cell.Text())
	}))

	approved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/moderation/%d/approve", edit.ID), url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, approved.Code, approved.Body.String())
	var moved model.Event
	require.NoError(t, db.First(&moved, event.ID).Error)
	require.Equal(t, null.FloatFrom(48.14903), moved.Latitude)
	require.Equal(t, null.FloatFrom(11.56735), moved.Longitude)
}

func TestEventEditorsLoadMapLibre(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, _ := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")

	adminEditor := adminRequest(handler, http.MethodGet, "/events/new", nil, adminCookie)
	clubEditor := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", club.ID), nil, repCookie)
	eventList := adminRequest(handler, http.MethodGet, "/events", nil, adminCookie)

	require.Equal(t, eventMapCSP, adminEditor.Header().Get("Content-Security-Policy"))
	require.Equal(t, eventMapCSP, clubEditor.Header().Get("Content-Security-Policy"))
	require.Equal(t, defaultCSP, eventList.Header().Get("Content-Security-Policy"))
	adminPage, err := goquery.NewDocumentFromReader(adminEditor.Body)
	require.NoError(t, err)
	require.Equal(t, mapLibrePath, adminPage.Find(`script[src="/event-map.js"]`).AttrOr("data-maplibre", ""))
	clubPage, err := goquery.NewDocumentFromReader(clubEditor.Body)
	require.NoError(t, err)
	require.Equal(t, mapLibrePath, clubPage.Find(`script[src="/event-map.js"]`).AttrOr("data-maplibre", ""))
}

func TestMapLibre(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, err := newHandler(db, cron.New(db), "test", testConfig(t))
	require.NoError(t, err)

	t.Run("is served from the version package.json pins", func(t *testing.T) {
		raw, err := os.ReadFile("package.json")
		require.NoError(t, err)
		var pkg struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		require.NoError(t, json.Unmarshal(raw, &pkg))

		require.Equal(t, "/third_party/maplibre-gl-"+pkg.Dependencies["maplibre-gl"]+"/", mapLibrePath)
	})
	t.Run("serves the browser build with its license", func(t *testing.T) {
		module := adminRequest(handler, http.MethodGet, mapLibrePath+"maplibre-gl.mjs", nil, nil)
		worker := adminRequest(handler, http.MethodGet, mapLibrePath+"maplibre-gl-worker.mjs", nil, nil)
		stylesheet := adminRequest(handler, http.MethodGet, mapLibrePath+"maplibre-gl.css", nil, nil)
		license := adminRequest(handler, http.MethodGet, mapLibrePath+"LICENSE.txt", nil, nil)

		require.Equal(t, http.StatusOK, module.Code)
		require.Equal(t, "text/javascript; charset=utf-8", module.Header().Get("Content-Type"))
		require.Equal(t, http.StatusOK, worker.Code)
		require.Equal(t, "text/javascript; charset=utf-8", worker.Header().Get("Content-Type"))
		require.Equal(t, http.StatusOK, stylesheet.Code)
		require.Equal(t, "text/css; charset=utf-8", stylesheet.Header().Get("Content-Type"))
		require.Equal(t, http.StatusOK, license.Code)
		require.Equal(t, "text/plain; charset=utf-8", license.Header().Get("Content-Type"))
	})
	t.Run("serves the worker for good under the map policy", func(t *testing.T) {
		worker := adminRequest(handler, http.MethodGet, mapLibrePath+"maplibre-gl-worker.mjs", nil, nil)

		require.Equal(t, "public, max-age=31536000, immutable", worker.Header().Get("Cache-Control"))
		require.Equal(t, eventMapCSP, worker.Header().Get("Content-Security-Policy"))
	})
	t.Run("serves the club portal too", func(t *testing.T) {
		require.Equal(t, http.StatusOK, clubsRequest(handler, http.MethodGet, mapLibrePath+"maplibre-gl.mjs", nil, nil).Code)
	})
	t.Run("does not serve the rest of the package", func(t *testing.T) {
		require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, mapLibrePath+"package.json", nil, nil).Code)
	})
}

func locationSuggestions(t *testing.T, editor *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	require.Equal(t, http.StatusOK, editor.Code)
	page, err := goquery.NewDocumentFromReader(editor.Body)
	require.NoError(t, err)
	suggestions := map[string]string{}
	page.Find("#locations option").Each(func(_ int, option *goquery.Selection) {
		suggestions[option.AttrOr("value", "")] = option.AttrOr("data-pin", "")
	})
	return suggestions
}

func TestLocationSuggestionCarriesTheLatestPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	meadow := null.StringFrom("Maschinenwesen, Wiese vor dem Gebäude")
	require.NoError(t, db.Create(&[]model.Event{
		{Title: "GARNIX Open Air", Location: meadow, StartsAt: time.Date(2025, 6, 12, 16, 0, 0, 0, time.UTC), ClubID: null.IntFrom(int64(club.ID)),
			Latitude: null.FloatFrom(48.265120), Longitude: null.FloatFrom(11.670410)},
		{Title: "GARNIX Open Air", Location: meadow, StartsAt: time.Date(2026, 6, 11, 16, 0, 0, 0, time.UTC), ClubID: null.IntFrom(int64(club.ID)),
			Latitude: null.FloatFrom(48.265290), Longitude: null.FloatFrom(11.670770)},
		{Title: "Sommerfest", Location: meadow, StartsAt: time.Date(2026, 7, 3, 16, 0, 0, 0, time.UTC), ClubID: null.IntFrom(int64(club.ID))},
	}).Error)

	suggestions := locationSuggestions(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", club.ID), nil, repCookie))

	require.Equal(t, map[string]string{"Maschinenwesen, Wiese vor dem Gebäude": "48.265290, 11.670770"}, suggestions)
}

func TestLocationSuggestionWithoutPin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	require.NoError(t, db.Create(&model.Event{
		Title: "Firmenvortrag", Location: null.StringFrom("MW 0001"), StartsAt: time.Date(2026, 5, 6, 16, 0, 0, 0, time.UTC), ClubID: null.IntFrom(int64(club.ID)),
	}).Error)

	suggestions := locationSuggestions(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", club.ID), nil, repCookie))

	require.Equal(t, map[string]string{"MW 0001": ""}, suggestions)
}

func TestOtherClubsLocationsAreSuggestedToAdminsOnly(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, _ := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	other := model.ClubAccount{Name: "Fachschaft Mathematik/Physik/Informatik", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&other).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	require.NoError(t, db.Create(&model.Event{
		Title: "Spieleabend", Location: null.StringFrom("Audimax"), StartsAt: time.Date(2026, 4, 22, 16, 0, 0, 0, time.UTC), ClubID: null.IntFrom(int64(other.ID)),
		Latitude: null.FloatFrom(48.148920), Longitude: null.FloatFrom(11.567290),
	}).Error)

	require.Empty(t, locationSuggestions(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", club.ID), nil, repCookie)))
	require.Equal(t, map[string]string{"Audimax": "48.148920, 11.567290"}, locationSuggestions(t, adminRequest(handler, http.MethodGet, "/events/new", nil, adminCookie)))
}
