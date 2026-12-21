package backend

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestEventsMigrationAndGateway(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	sources := []model.NewsSource{
		{Title: "Calendar", FileID: icon.File, URL: null.StringFrom("https://www.tum.de/en/events.rss")},
		{Title: "Newsroom", FileID: icon.File, URL: null.StringFrom("https://chn.tum.de/news-events/newsroom")},
	}
	require.NoError(t, db.Omit("File").Create(&sources).Error)
	start := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	rows := []model.News{
		{NewsSourceID: sources[0].Source, Title: "Talk", Date: start, Link: "https://example.org/talk", FileID: null.IntFrom(icon.File)},
		{NewsSourceID: sources[1].Source, Title: "Event recap", Date: start, Link: "https://example.org/news"},
	}
	require.NoError(t, db.Omit("NewsSource", "File").Create(&rows).Error)

	heilbronn := model.NewsSource{Title: "Heilbronn", FileID: icon.File, URL: null.StringFrom("https://chn.tum.de/news-events/events")}
	require.NoError(t, db.Omit("File").Create(&heilbronn).Error)
	// The old HTML parser read date-only strings at UTC midnight.
	dates := []string{"2027-03-28", "2027-03-29", "2027-10-31", "2027-11-01"}
	for _, date := range dates {
		midnight, err := time.Parse(time.DateOnly, date)
		require.NoError(t, err)
		row := model.News{NewsSourceID: heilbronn.Source, Title: date, Date: midnight, Link: "https://example.org/" + date}
		require.NoError(t, db.Omit("NewsSource", "File").Create(&row).Error)
	}

	// Replay the data migration over existing news as on an upgrade.
	data, err := os.ReadFile("migration/sql/20261214102225_move_event_feeds.sql")
	require.NoError(t, err)
	for stmt := range strings.SplitSeq(string(data), ";") {
		if strings.TrimSpace(stmt) != "" {
			require.NoError(t, db.Exec(stmt).Error)
		}
	}

	manual := []model.Event{
		{Title: "Vereinsmesse", TitleEN: null.StringFrom("Club fair"), StartsAt: start.Add(time.Hour),
			Description: "Besucht uns", DescriptionEN: null.StringFrom("Come visit"),
			Organizer: null.StringFrom("Schachclub"), OrganizerEN: null.StringFrom("Chess Club"),
			Location: null.StringFrom("Garching"), LinkEN: null.StringFrom("https://example.org/signup"), Published: true},
		{Title: "Draft", StartsAt: start},
		{Title: "Ongoing", StartsAt: start.Add(-time.Hour), EndsAt: null.TimeFrom(start.Add(time.Hour)), Published: true},
		{Title: "Ended", StartsAt: start.Add(-time.Hour), EndsAt: null.TimeFrom(start), Published: true},
		{Title: "Later", StartsAt: start.Add(2 * time.Hour), Published: true},
	}
	require.NoError(t, db.Create(&manual).Error)
	mux := runtime.NewServeMux()
	require.NoError(t, pb.RegisterCampusHandlerServer(t.Context(), mux, New(db)))
	get := func(path string, code int) []map[string]any {
		t.Helper()
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, code, resp.Code, resp.Body.String())
		var items []map[string]any
		if code == http.StatusOK {
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &items))
		}
		return items
	}
	calendars := get("/events/sources", http.StatusOK)
	require.Len(t, calendars, 2)
	require.Equal(t, "Calendar", calendars[0]["title"])
	require.Equal(t, icon.FullExternalUrl(), calendars[0]["iconUrl"])
	calendarID := calendars[0]["source"].(string)
	filtered := get("/events?from=2027-01-10T12:00:00Z&source_id="+calendarID, http.StatusOK)
	require.Len(t, filtered, 1)
	require.Equal(t, "Talk", filtered[0]["title"])
	require.Equal(t, calendarID, filtered[0]["sourceId"])
	get("/events?sourceId=bad", http.StatusBadRequest)
	get("/events?source_id=0", http.StatusBadRequest)
	require.Empty(t, get("/events?source_id=999999", http.StatusOK))

	news := get("/news", http.StatusOK)
	require.Len(t, news, 1)
	require.Equal(t, "Event recap", news[0]["title"])
	visibleSources := get("/news/sources", http.StatusOK)
	require.Len(t, visibleSources, 1)
	require.Equal(t, "Newsroom", visibleSources[0]["title"])

	const window = "/events?from=2027-01-10T12:00:00Z&until=2027-01-10T14:00:00Z"
	events := get(window, http.StatusOK)
	require.Len(t, events, 3)
	require.Equal(t, "Ongoing", events[0]["title"])
	require.Equal(t, "2027-01-10T13:00:00Z", events[0]["endsAt"])
	require.Equal(t, "Talk", events[1]["title"])
	require.Equal(t, "2027-01-10T12:00:00Z", events[1]["startsAt"])
	require.Equal(t, "Calendar", events[1]["sourceTitle"])
	require.Equal(t, icon.FullExternalUrl(), events[1]["imageUrl"])
	require.Equal(t, "Vereinsmesse", events[2]["title"])
	require.Equal(t, "Schachclub", events[2]["organizer"])
	require.Equal(t, "Besucht uns", events[2]["description"])
	require.Equal(t, "Garching", events[2]["location"])
	require.Empty(t, events[2]["sourceId"])
	require.Equal(t, "https://example.org/signup", events[2]["link"])
	require.Equal(t, events, get(window+"&language=German", http.StatusOK))
	english := get(window+"&language=English", http.StatusOK)
	require.Len(t, english, len(events))
	require.Equal(t, events[1], english[1], "feed text is unchanged")
	require.Equal(t, events[2]["id"], english[2]["id"])
	require.Equal(t, "Club fair", english[2]["title"])
	require.Equal(t, "Chess Club", english[2]["organizer"])
	require.Equal(t, "Come visit", english[2]["description"])
	require.Equal(t, "Garching", english[2]["location"])
	get(window+"&language=99", http.StatusBadRequest)
	get("/events?from=2027-01-10T12:00:00Z&until=2027-01-10T12:00:00Z", http.StatusBadRequest)

	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	for _, date := range dates {
		midnight, err := time.ParseInLocation(time.DateOnly, date, berlin)
		require.NoError(t, err)
		window := "/events?from=" + midnight.UTC().Format(time.RFC3339) + "&until=" + midnight.Add(time.Minute).UTC().Format(time.RFC3339)
		day := get(window, http.StatusOK)
		require.Len(t, day, 1, date)
		require.Equal(t, date, day[0]["title"])
		require.Equal(t, true, day[0]["dateOnly"])
	}
	y, m, d := time.Now().In(berlin).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, berlin)
	require.NoError(t, db.Create(&[]model.Event{
		{Title: "Yesterday", StartsAt: today.Add(-time.Hour), Published: true},
		{Title: "Today", StartsAt: today, DateOnly: true, Published: true},
	}).Error)
	defaultEvents := get("/events", http.StatusOK)
	var titles []string
	for _, event := range defaultEvents {
		titles = append(titles, event["title"].(string))
	}
	require.Contains(t, titles, "Today")
	require.NotContains(t, titles, "Yesterday")

	// A mixed feed becomes discoverable only with a public event.
	mixed := model.Event{Title: "Seminar", SourceID: null.IntFrom(sources[1].Source), StartsAt: start}
	require.NoError(t, db.Create(&mixed).Error)
	require.Len(t, get("/events/sources", http.StatusOK), 2)
	require.NoError(t, db.Model(&mixed).Update("published", true).Error)
	calendars = get("/events/sources", http.StatusOK)
	require.Len(t, calendars, 3)
	require.Equal(t, "Newsroom", calendars[1]["title"])
}

func TestEventsClubLinking(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	clubA := model.ClubAccount{Name: "Club A"}
	clubB := model.ClubAccount{Name: "Club B"}
	require.NoError(t, db.Create(&[]*model.ClubAccount{&clubA, &clubB}).Error)

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	feedADE := model.NewsSource{Title: "Club A DE", FileID: icon.File, EventsOnly: true, Language: model.FeedGerman, FeedGroup: null.StringFrom("club-a")}
	feedAEN := model.NewsSource{Title: "Club A EN", FileID: icon.File, EventsOnly: true, Language: model.FeedEnglish, FeedGroup: null.StringFrom("club-a")}
	feedUnlinked := model.NewsSource{Title: "General Events", FileID: icon.File, EventsOnly: true, Language: model.FeedMixed}
	require.NoError(t, db.Omit("File").Create(&[]*model.NewsSource{&feedADE, &feedAEN, &feedUnlinked}).Error)
	require.NoError(t, db.Create(&model.ClubNewsSource{ClubID: clubA.ID, SourceID: feedADE.Source}).Error)
	require.NoError(t, db.Create(&model.ClubNewsSource{ClubID: clubA.ID, SourceID: feedAEN.Source}).Error)

	start := time.Date(2027, 2, 1, 18, 0, 0, 0, time.UTC)
	events := []model.Event{
		{Title: "Direct A", StartsAt: start, Published: true, ClubID: null.IntFrom(int64(clubA.ID))},
		{Title: "Feed A DE", StartsAt: start.Add(time.Hour), Published: true, SourceID: null.IntFrom(feedADE.Source)},
		{Title: "Feed A EN", StartsAt: start.Add(2 * time.Hour), Published: true, SourceID: null.IntFrom(feedAEN.Source)},
		{Title: "Direct B", StartsAt: start.Add(3 * time.Hour), Published: true, ClubID: null.IntFrom(int64(clubB.ID))},
		{Title: "Unlinked Event", StartsAt: start.Add(4 * time.Hour), Published: true, SourceID: null.IntFrom(feedUnlinked.Source)},
	}
	require.NoError(t, db.Omit("Source", "Club", "File").Create(&events).Error)

	mux := runtime.NewServeMux()
	require.NoError(t, pb.RegisterCampusHandlerServer(t.Context(), mux, New(db)))
	get := func(path string, code int) []map[string]any {
		t.Helper()
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, code, resp.Code, resp.Body.String())
		var items []map[string]any
		if code == http.StatusOK {
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &items))
		}
		return items
	}

	sources := get("/events/sources", http.StatusOK)
	require.Len(t, sources, 3)
	require.Equal(t, fmt.Sprintf("%d", clubA.ID), sources[0]["clubId"])
	require.Equal(t, fmt.Sprintf("%d", clubA.ID), sources[1]["clubId"])
	_, hasClub := sources[2]["clubId"]
	require.False(t, hasClub)

	all := get("/events?from=2027-02-01T00:00:00Z", http.StatusOK)
	require.Len(t, all, 5)
	require.Equal(t, fmt.Sprintf("%d", clubA.ID), all[0]["clubId"])
	require.Equal(t, fmt.Sprintf("%d", clubA.ID), all[1]["clubId"])
	require.Equal(t, fmt.Sprintf("%d", clubA.ID), all[2]["clubId"])
	require.Equal(t, fmt.Sprintf("%d", clubB.ID), all[3]["clubId"])
	_, hasClub = all[4]["clubId"]
	require.False(t, hasClub)

	filteredA := get(fmt.Sprintf("/events?from=2027-02-01T00:00:00Z&club_id=%d", clubA.ID), http.StatusOK)
	require.Len(t, filteredA, 3)
	require.Equal(t, "Direct A", filteredA[0]["title"])
	require.Equal(t, "Feed A DE", filteredA[1]["title"])
	require.Equal(t, "Feed A EN", filteredA[2]["title"])

	filteredAEN := get(fmt.Sprintf("/events?from=2027-02-01T00:00:00Z&club_id=%d&language=English", clubA.ID), http.StatusOK)
	require.Len(t, filteredAEN, 2)
	require.Equal(t, "Direct A", filteredAEN[0]["title"])
	require.Equal(t, "Feed A EN", filteredAEN[1]["title"])

	get("/events?club_id=0", http.StatusBadRequest)
	get("/events?club_id=bad", http.StatusBadRequest)

	// Archiving an event source hides it and its imported events while keeping direct events.
	require.NoError(t, db.Model(&model.NewsSource{}).Where("source = ?", feedUnlinked.Source).Update("archived", true).Error)
	sources = get("/events/sources", http.StatusOK)
	require.Len(t, sources, 2)
	all = get("/events?from=2027-02-01T00:00:00Z", http.StatusOK)
	require.Len(t, all, 4)
	for _, ev := range all {
		require.NotEqual(t, "Unlinked Event", ev["title"])
	}
}
