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
	"github.com/microcosm-cc/bluemonday"
	"github.com/mmcdole/gofeed/v2"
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

func TestEventLinkValidation(t *testing.T) {
	service := &CronService{}
	item := feedItem{Item: gofeed.Item{Published: time.Now()}}
	for _, link := range []string{"", "not-a-url", "/talk", "javascript:alert(1)", "ftp://example.org/talk", "https:///talk", "https://:443/talk", "https://example.org/" + strings.Repeat("x", 513)} {
		item.Link = link
		require.ErrorContains(t, service.importEvent(model.NewsSource{}, &item, nil), "invalid event link", link)
	}
	item.Link = "http://example.org/talk"
	item.Published = time.Time{}
	require.ErrorContains(t, service.importEvent(model.NewsSource{}, &item, nil), "invalid event start time")
}

func TestEventRefresh(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	icon := model.File{Name: "icon.png", Path: "news/sources/"}
	require.NoError(t, db.Create(&icon).Error)
	sources := []model.NewsSource{{Title: "Mixed", FileID: icon.File}, {Title: "Other", FileID: icon.File}}
	require.NoError(t, db.Omit("File").Create(&sources).Error)
	const link = "https://example.org/Talk"
	legacy := model.News{Title: "Legacy", Date: time.Now(), NewsSourceID: sources[0].Source, Link: link}
	require.NoError(t, db.Omit("NewsSource", "File").Create(&legacy).Error)
	service := New(db)
	sanitizer := bluemonday.StrictPolicy()
	item := feedItem{Item: gofeed.Item{Title: "Talk", Link: link, Published: time.Now()}}
	importItem := func(index int) error { return service.importEvent(sources[index], &item, sanitizer) }
	require.NoError(t, importItem(1))
	item.Link = "https://example.org/talk"
	require.NoError(t, importItem(0))
	require.NoError(t, db.First(&model.News{}, legacy.News).Error, "only remove an exact source and link match")

	item.Link = link
	item.Image.URL = "https://example.org/image.jpg"
	require.NoError(t, importItem(0))
	var count int64
	require.NoError(t, db.Model(&model.News{}).Count(&count).Error)
	require.Zero(t, count)
	require.NoError(t, db.Model(&model.Event{}).Count(&count).Error)
	require.EqualValues(t, 3, count)
	image := func() int64 {
		t.Helper()
		var event model.Event
		require.NoError(t, db.Where("source_id = ? AND link = ?", sources[0].Source, link).First(&event).Error)
		require.True(t, event.FileID.Valid)
		return event.FileID.Int64
	}
	original := image()
	item.Image.URL = ""
	require.NoError(t, importItem(0))
	require.Equal(t, original, image())
	require.NoError(t, db.Exec("CREATE TRIGGER reject_file BEFORE INSERT ON files FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'image unavailable'").Error)
	item.Image.URL = "https://example.org/new.jpg"
	require.NoError(t, importItem(0))
	require.Equal(t, original, image())
	require.NoError(t, db.Exec("DROP TRIGGER reject_file").Error)
	require.NoError(t, importItem(0))
	require.NotEqual(t, original, image())

	item.Link = "https://example.org/failure"
	article := model.News{Title: "Keep me", Date: time.Now(), NewsSourceID: sources[0].Source, Link: item.Link}
	require.NoError(t, db.Omit("NewsSource", "File").Create(&article).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER reject_event BEFORE INSERT ON events FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'event unavailable'").Error)
	require.ErrorContains(t, importItem(0), "event unavailable")
	require.NoError(t, db.First(&model.News{}, article.News).Error)
}
