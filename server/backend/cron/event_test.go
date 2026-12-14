package cron

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestEventImport(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	icon := model.File{Name: "source.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	source := model.NewsSource{Title: "Mixed", FileID: icon.File, URL: null.StringFrom("https://example.org/feed")}
	require.NoError(t, db.Omit("File").Create(&source).Error)
	const link = "https://example.org/talk"
	manual := model.Event{Title: "Manual", StartsAt: time.Now(), Link: null.StringFrom(link), Published: true}
	require.NoError(t, db.Create(&manual).Error)

	body := `<rss version="2.0"><channel><title>Mixed</title>
		<item><title>Talk</title><link>` + link + `</link><eventId>7</eventId>
			<pubDate>Tue, 15 Dec 2026 17:00:00 +0100</pubDate>
			<eventEnd>Tue, 15 Dec 2026 18:30:00 +0100</eventEnd></item>
		<item><title>Events report</title><link>https://example.org/news</link></item>
	</channel></rss>`
	service := New(db)
	service.client = &http.Client{Transport: newsTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	job := &model.Crontab{ID: null.IntFrom(source.Source)}
	require.NoError(t, service.newsCron(job))
	var event model.Event
	require.NoError(t, db.Where("source_id = ?", source.Source).First(&event).Error)
	require.True(t, event.Published)
	require.Equal(t, "2026-12-15T16:00:00Z", event.StartsAt.UTC().Format(time.RFC3339))
	require.Equal(t, "2026-12-15T17:30:00Z", event.EndsAt.Time.UTC().Format(time.RFC3339))
	require.NoError(t, db.Model(&event).Update("published", false).Error)
	body = strings.ReplaceAll(body, "17:00:00", "17:30:00")
	require.NoError(t, service.newsCron(job))
	var events []model.Event
	require.NoError(t, db.Order("id").Find(&events).Error)
	require.Len(t, events, 2)
	require.Equal(t, "Manual", events[0].Title)
	require.False(t, events[0].SourceID.Valid)
	require.Equal(t, event.ID, events[1].ID)
	require.False(t, events[1].Published)
	require.Equal(t, "2026-12-15T16:30:00Z", events[1].StartsAt.UTC().Format(time.RFC3339))

	// A dedicated calendar needs no per-item marker. Missing dates must
	// neither create a fake start time nor send the item to news.
	require.NoError(t, db.Model(&source).Update("events_only", true).Error)
	body = `<rss version="2.0"><channel><title>Calendar</title>
		<item><title>Missing date</title><link>https://example.org/missing</link></item>
		<item><title>Workshop</title><link>https://example.org/workshop</link>
			<pubDate>Wed, 16 Dec 2026 10:00:00 +0100</pubDate></item>
	</channel></rss>`
	require.ErrorContains(t, service.newsCron(job), "https://example.org/missing")
	require.NoError(t, db.Order("id").Find(&events).Error)
	require.Len(t, events, 3)
	require.Equal(t, "Workshop", events[2].Title)
	var articles []model.News
	require.NoError(t, db.Find(&articles).Error)
	require.Len(t, articles, 1)
	require.Equal(t, "Events report", articles[0].Title)
}
