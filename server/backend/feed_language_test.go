package backend

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestFeedLanguagesGateway(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	sources := []model.NewsSource{
		{Title: "News DE", Language: model.FeedGerman, FeedGroup: null.StringFrom("news")},
		{Title: "News EN", Language: model.FeedEnglish, FeedGroup: null.StringFrom("news")},
		{Title: "Mixed"},
		{Title: "Standalone", Language: model.FeedGerman},
		{Title: "Unpaired", Language: model.FeedEnglish, FeedGroup: null.StringFrom("unpaired")},
		{Title: "Calendar DE", Language: model.FeedGerman, FeedGroup: null.StringFrom("calendar"), EventsOnly: true},
		{Title: "Calendar EN", Language: model.FeedEnglish, FeedGroup: null.StringFrom("calendar"), EventsOnly: true},
	}
	for i := range sources {
		sources[i].FileID = icon.File
	}
	require.NoError(t, db.Omit("File").Create(&sources).Error)
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	var articles []model.News
	for i, source := range sources {
		link := fmt.Sprintf("https://example.org/%d", i)
		articles = append(articles, model.News{Title: source.Title, Date: start, Link: link, NewsSourceID: source.Source})
		event := model.Event{Title: source.Title, StartsAt: start, Published: true, Link: null.StringFrom(link), SourceID: null.IntFrom(source.Source)}
		require.NoError(t, db.Omit("Source").Create(&event).Error)
	}
	require.NoError(t, db.Omit("NewsSource", "File").Create(&articles).Error)
	require.NoError(t, db.Create(&model.Event{Title: "Manuell", TitleEN: null.StringFrom("Manual"), StartsAt: start, Published: true}).Error)
	mux := runtime.NewServeMux()
	require.NoError(t, pb.RegisterCampusHandlerServer(t.Context(), mux, New(db)))
	check := func(path string, want ...string) {
		t.Helper()
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, resp.Code, "%s: %s", path, resp.Body.String())
		var rows []struct{ Title string }
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &rows))
		var titles []string
		for _, row := range rows {
			titles = append(titles, row.Title)
		}
		require.ElementsMatch(t, want, titles, path)
	}
	for _, path := range []string{"/news", "/news/sources"} {
		check(path, "News DE", "News EN", "Mixed", "Standalone", "Unpaired")
		check(path+"?language=English", "News EN", "Mixed", "Standalone", "Unpaired")
		check(path+"?language=German", "News DE", "Mixed", "Standalone", "Unpaired")
		check(path, "News DE", "News EN", "Mixed", "Standalone", "Unpaired")
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path+"?language=99", nil))
		require.Equal(t, http.StatusBadRequest, resp.Code)
	}
	sourceFilter := fmt.Sprintf("/news?newsSource=%d", sources[0].Source)
	check(sourceFilter, "News DE")
	check(sourceFilter+"&language=English", "News EN")
	check(sourceFilter+"&language=German", "News DE")
	check(fmt.Sprintf("/news?news_source=%d&language=German", sources[1].Source), "News DE")
	check(fmt.Sprintf("/news?news_source=%d&language=German", sources[5].Source))
	check(fmt.Sprintf("/news?language=German&lastNewsId=%d", articles[0].News), "Mixed", "Standalone", "Unpaired")
	check("/news?language=English&oldestDateAt=2027-01-02T00:00:00Z")
	const events = "/events?from=2027-01-01T00:00:00Z"
	check(events, "News DE", "News EN", "Mixed", "Standalone", "Unpaired", "Calendar DE", "Calendar EN", "Manuell")
	check(events+"&language=English", "News EN", "Mixed", "Standalone", "Unpaired", "Calendar EN", "Manual")
	check("/events/sources?language=English", "News EN", "Mixed", "Standalone", "Unpaired", "Calendar EN")
	check("/events/sources?language=German", "News DE", "Mixed", "Standalone", "Unpaired", "Calendar DE")
	check(fmt.Sprintf("%s&source_id=%d&language=English", events, sources[5].Source), "Calendar DE")
	check(events+"&language=German", "News DE", "Mixed", "Standalone", "Unpaired", "Calendar DE", "Manuell")
	require.NoError(t, db.Model(&model.Event{}).Where("source_id = ?", sources[6].Source).Update("published", false).Error)
	check(events+"&language=English", "News EN", "Mixed", "Standalone", "Unpaired", "Manual")

	// Archiving the preferred edition must fall back to the active peer edition.
	require.NoError(t, db.Model(&model.NewsSource{}).Where("source = ?", sources[1].Source).Update("archived", true).Error)
	require.NoError(t, db.Model(&model.NewsCacheVersion{}).Where("id = ?", 1).UpdateColumn("version", 99).Error)
	check("/news/sources?language=English", "News DE", "Mixed", "Standalone", "Unpaired")
	check("/news?language=English", "News DE", "Mixed", "Standalone", "Unpaired")
	check("/events/sources?language=English", "News DE", "Mixed", "Standalone", "Unpaired", "Calendar EN")
}
