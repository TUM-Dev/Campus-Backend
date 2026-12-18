package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/backend"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
)

func TestAdminFeedEditing(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	source := model.NewsSource{Title: "<script>unsafe</script>", URL: null.StringFrom("https://example.com/rss"), FileID: icon.File, Hook: null.StringFrom("newspread")}
	require.NoError(t, db.Omit("File").Create(&source).Error)
	job := model.Crontab{Type: null.StringFrom(cron.NewsType), ID: null.IntFrom(source.Source), Interval: 7200, LastRun: 1234567}
	require.NoError(t, db.Create(&job).Error)
	cookie, session := signIn(t, db, handler, cfg)

	t.Run("feed and history pages escape source data", func(t *testing.T) {
		for _, path := range []string{"/admin/feeds", "/admin/audit"} {
			response := adminRequest(handler, http.MethodGet, path, nil, cookie)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		}
		page := adminRequest(handler, http.MethodGet, "/admin/feeds", nil, cookie)
		require.NotContains(t, page.Body.String(), "<script>unsafe</script>")
		require.Contains(t, page.Body.String(), "&lt;script&gt;unsafe&lt;/script&gt;")
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/feeds", nil, nil).Code)
	})

	form := url.Values{
		"id": {strconv.FormatInt(source.Source, 10)}, "title": {"Updated feed"},
		"url": {"https://example.com/updated"}, "icon": {strconv.FormatInt(icon.File, 10)},
		"interval": {"3600"}, "enabled": {"on"}, "csrf": {session.CSRFToken},
	}
	t.Run("mutations require the session CSRF token and correct origin", func(t *testing.T) {
		invalid := url.Values{}
		for key, values := range form {
			invalid[key] = values
		}
		invalid.Set("csrf", "wrong")
		require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodPost, "/admin/feeds", invalid, cookie).Code)
		require.Equal(t, http.StatusUnauthorized, adminRequest(handler, http.MethodPost, "/admin/feeds", form, nil).Code)
		request := httptest.NewRequest(http.MethodPost, "/admin/feeds", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "https://evil.example")
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, http.StatusForbidden, response.Code)
	})
	t.Run("invalid feed configuration is rejected", func(t *testing.T) {
		for _, test := range []struct{ key, value string }{
			{"events_only", "invalid"}, {"url", "http://example.com/rss"}, {"url", "https://user:secret@example.com/rss"},
			{"url", "javascript:alert(1)"}, {"icon", "0"}, {"interval", "4294967296"},
		} {
			invalid := url.Values{}
			for key, values := range form {
				invalid[key] = values
			}
			invalid.Set(test.key, test.value)
			require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodPost, "/admin/feeds", invalid, cookie).Code)
		}
	})
	t.Run("private files cannot become source icons", func(t *testing.T) {
		for _, file := range []model.File{
			{Name: "feedback.jpg", Path: "feedback/", Downloaded: null.BoolFrom(true)},
			{Name: "pending.png", Path: "news/sources/", Downloaded: null.BoolFrom(false)},
		} {
			require.NoError(t, db.Create(&file).Error)
			invalid := url.Values{}
			for key, values := range form {
				invalid[key] = values
			}
			invalid.Set("icon", strconv.FormatInt(file.File, 10))
			require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodPost, "/admin/feeds", invalid, cookie).Code, file.Path)
			var unchanged model.NewsSource
			require.NoError(t, db.First(&unchanged, source.Source).Error)
			require.Equal(t, icon.File, unchanged.FileID)
		}
	})
	t.Run("feed editing preserves hooks and last start time", func(t *testing.T) {
		response := adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
		require.NoError(t, db.First(&source, source.Source).Error)
		require.NoError(t, db.First(&job, job.Cron).Error)
		require.Equal(t, "Updated feed", source.Title)
		require.Equal(t, "newspread", source.Hook.String)
		require.EqualValues(t, 1234567, job.LastRun)
		require.EqualValues(t, 3600, job.Interval)
		var audit model.AdminAudit
		require.NoError(t, db.Order("id DESC").First(&audit).Error)
		require.Equal(t, session.Subject, audit.Subject)
		require.Contains(t, audit.Details, "Updated feed")
		require.NotContains(t, audit.Details, session.CSRFToken)
		history := adminRequest(handler, http.MethodGet, "/admin/audit", nil, cookie)
		require.Equal(t, http.StatusOK, history.Code)
		require.Contains(t, history.Body.String(), "<del>2 hours</del>")
		require.Contains(t, history.Body.String(), "<ins>1 hour</ins>")
		require.Contains(t, history.Body.String(), "1 hour")
		require.Contains(t, history.Body.String(), "2 hours")
		require.Contains(t, history.Body.String(), "&lt;script&gt;unsafe&lt;/script&gt;")
		require.NotContains(t, history.Body.String(), "<pre>")
	})
	t.Run("malformed audit data is reported without hiding valid changes", func(t *testing.T) {
		entry := model.AdminAudit{Subject: session.Subject, Action: "feed.update", SourceID: null.IntFrom(source.Source), Details: "{invalid"}
		require.NoError(t, db.Create(&entry).Error)
		response := adminRequest(handler, http.MethodGet, "/admin/audit", nil, cookie)
		require.Equal(t, http.StatusOK, response.Code)
		require.Contains(t, response.Body.String(), "Details unavailable")
		require.Contains(t, response.Body.String(), "Updated feed")
		require.NotContains(t, response.Body.String(), "{invalid")
	})
	t.Run("ambiguous duplicate schedules cannot be changed", func(t *testing.T) {
		duplicate := model.Crontab{Type: null.StringFrom(cron.NewsType), ID: null.IntFrom(source.Source), Interval: 7200}
		require.NoError(t, db.Create(&duplicate).Error)
		t.Cleanup(func() { require.NoError(t, db.Delete(&duplicate).Error) })
		require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie).Code)
	})
	t.Run("new disabled feed does not inherit the GORM enabled default", func(t *testing.T) {
		form.Set("id", "0")
		form.Set("title", "Disabled new feed")
		form.Set("events_only", "on")
		form.Del("enabled")
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie).Code)
		var created model.NewsSource
		require.NoError(t, db.Where("title = ?", "Disabled new feed").First(&created).Error)
		var schedule model.Crontab
		require.NoError(t, db.Where("type = ? AND id = ?", cron.NewsType, created.Source).First(&schedule).Error)
		require.Zero(t, schedule.Interval)
		require.False(t, created.Hook.Valid)
		require.True(t, created.EventsOnly)
		page := adminRequest(handler, http.MethodGet, "/admin/feeds", nil, cookie)
		require.Contains(t, page.Body.String(), `name="events_only" type="checkbox" checked`)

		form.Del("events_only")
		form.Set("id", strconv.FormatInt(created.Source, 10))
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie).Code)
		require.NoError(t, db.First(&created, created.Source).Error)
		require.False(t, created.EventsOnly)
		history := adminRequest(handler, http.MethodGet, "/admin/audit", nil, cookie)
		require.Contains(t, history.Body.String(), "Feed type")
		require.Contains(t, history.Body.String(), "Events only")
		require.Contains(t, history.Body.String(), "News and mixed")
		form.Set("id", "0")
	})
	t.Run("audit failure rolls back the source and schedule", func(t *testing.T) {
		var schedulesBefore int64
		require.NoError(t, db.Model(&model.Crontab{}).Count(&schedulesBefore).Error)
		var versionBefore model.NewsCacheVersion
		require.NoError(t, db.First(&versionBefore, 1).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER reject_admin_audit BEFORE INSERT ON admin_audits FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'audit unavailable'").Error)
		t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER reject_admin_audit").Error) })
		form.Set("title", "Must roll back")
		response := adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
		require.Equal(t, http.StatusInternalServerError, response.Code)
		require.NotContains(t, response.Body.String(), "audit unavailable")
		var count int64
		require.NoError(t, db.Model(&model.NewsSource{}).Where("title = ?", "Must roll back").Count(&count).Error)
		require.Zero(t, count)
		require.NoError(t, db.Model(&model.Crontab{}).Count(&count).Error)
		require.Equal(t, schedulesBefore, count)
		var versionAfter model.NewsCacheVersion
		require.NoError(t, db.First(&versionAfter, 1).Error)
		require.Equal(t, versionBefore.Version, versionAfter.Version)
	})
	t.Run("missing cache version rolls back feed changes", func(t *testing.T) {
		var version model.NewsCacheVersion
		require.NoError(t, db.First(&version, 1).Error)
		require.NoError(t, db.Delete(&version).Error)
		t.Cleanup(func() { require.NoError(t, db.Create(&version).Error) })
		form.Set("title", "Missing version must roll back")
		response := adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
		require.Equal(t, http.StatusInternalServerError, response.Code)
		var count int64
		require.NoError(t, db.Model(&model.NewsSource{}).Where("title = ?", "Missing version must roll back").Count(&count).Error)
		require.Zero(t, count)
	})
}

func TestAdminFeedEditorReviewRegressions(t *testing.T) {
	cfg := testConfig(t)
	for _, scenario := range []string{"first feed", "shared icon"} {
		t.Run(scenario, func(t *testing.T) {
			db := utils.SetupTestContainer(context.Background(), t)
			handler, err := newHandler(db, cron.New(db), "test", cfg)
			require.NoError(t, err)
			icon := model.File{Name: "bootstrap.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
			require.NoError(t, db.Create(&icon).Error)
			if scenario == "shared icon" {
				sources := make([]model.NewsSource, 501)
				for i := range sources {
					sources[i] = model.NewsSource{Title: fmt.Sprintf("Source %03d", i), FileID: icon.File}
				}
				require.NoError(t, db.Omit("File").Create(&sources).Error)
			} else {
				require.NoError(t, db.Create(&[]model.File{
					{Name: "private.png", Path: "feedback/", Downloaded: null.BoolFrom(true)},
					{Name: "pending.png", Path: "news/sources/", Downloaded: null.BoolFrom(false)},
				}).Error)
			}
			cookie, session := signIn(t, db, handler, cfg)
			response := adminRequest(handler, http.MethodGet, "/admin/feeds", nil, cookie)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.True(t, strings.Contains(response.Body.String(), fmt.Sprintf(`<option value="%d">`, icon.File)), "bootstrap icon missing from the feed form")
			if scenario == "first feed" {
				require.Contains(t, response.Body.String(), "bootstrap.png")
				require.NotContains(t, response.Body.String(), "private.png")
				require.NotContains(t, response.Body.String(), "pending.png")
				form := url.Values{
					"id": {"0"}, "title": {"First feed"}, "url": {"https://example.com/rss"},
					"icon": {strconv.FormatInt(icon.File, 10)}, "interval": {"7200"}, "csrf": {session.CSRFToken},
				}
				save := adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
				require.Equal(t, http.StatusSeeOther, save.Code, save.Body.String())
				var source model.NewsSource
				require.NoError(t, db.First(&source).Error)
				require.Equal(t, icon.File, source.FileID)
			}
		})
	}
}

func TestAdminFeedSaveRefreshesPublicNewsCaches(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	oldIcon := model.File{Name: "old.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	newIcon := model.File{Name: "new.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&oldIcon).Error)
	require.NoError(t, db.Create(&newIcon).Error)
	source := model.NewsSource{Title: "Old title", FileID: oldIcon.File}
	require.NoError(t, db.Omit("File").Create(&source).Error)
	article := model.News{Title: "Article", NewsSourceID: source.Source, Link: "https://example.com/article", Date: time.Now(), Created: time.Now()}
	require.NoError(t, db.Omit("File", "NewsSource").Create(&article).Error)
	cookie, session := signIn(t, db, handler, cfg)

	replicas := []*backend.CampusServer{backend.New(db), backend.New(db)}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{})
	assertPublicView := func(title, iconURL string, count int) {
		t.Helper()
		for _, replica := range replicas {
			sources, err := replica.ListNewsSources(ctx, &pb.ListNewsSourcesRequest{})
			require.NoError(t, err)
			assert.Len(t, sources.Sources, count)
			assert.Contains(t, sources.Sources, &pb.NewsSource{
				Source: strconv.FormatInt(source.Source, 10), Title: title, IconUrl: iconURL,
			})
			news, err := replica.ListNews(ctx, &pb.ListNewsRequest{})
			require.NoError(t, err)
			require.Len(t, news.News, 1)
			assert.Equal(t, title, news.News[0].SourceTitle)
			assert.Equal(t, iconURL, news.News[0].SourceIconUrl)
		}
	}
	assertPublicView("Old title", oldIcon.FullExternalUrl(), 1)
	form := url.Values{
		"id": {strconv.FormatInt(source.Source, 10)}, "title": {"New title"},
		"url": {"https://example.com/rss"}, "icon": {strconv.FormatInt(newIcon.File, 10)},
		"interval": {"7200"}, "csrf": {session.CSRFToken},
	}
	save := adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
	require.Equal(t, http.StatusSeeOther, save.Code, save.Body.String())
	assertPublicView("New title", newIcon.FullExternalUrl(), 1)
	form.Set("id", "0")
	form.Set("title", "Added feed")
	save = adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
	require.Equal(t, http.StatusSeeOther, save.Code, save.Body.String())
	assertPublicView("New title", newIcon.FullExternalUrl(), 2)
}

func TestAdminFeedLanguages(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	icon := model.File{Name: "feed.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	form := url.Values{
		"id": {"0"}, "title": {"Nachrichten"}, "url": {"https://example.org/de"},
		"icon": {strconv.FormatInt(icon.File, 10)}, "csrf": {session.CSRFToken},
		"interval": {"3600"}, "language": {"German"}, "feed_group": {" Campus-News "},
	}
	save := func(code int) {
		t.Helper()
		resp := adminRequest(handler, http.MethodPost, "/admin/feeds", form, cookie)
		require.Equal(t, code, resp.Code, resp.Body.String())
	}
	save(http.StatusSeeOther)
	var de model.NewsSource
	require.NoError(t, db.First(&de).Error)
	require.Equal(t, model.FeedGerman, de.Language)
	require.Equal(t, "campus-news", de.FeedGroup.String)
	form.Set("title", "News")
	form.Set("url", "https://example.org/en")
	for _, test := range []struct{ language, group string }{
		{"Mixed", "campus-news"}, {"Spanish", ""}, {"", ""}, {"English", "no spaces"}, {"English", strings.Repeat("x", 65)},
	} {
		form.Set("language", test.language)
		form.Set("feed_group", test.group)
		save(http.StatusBadRequest)
	}
	form.Set("language", "German")
	form.Set("feed_group", "campus-news")
	save(http.StatusConflict)
	form.Set("language", "English")
	form.Set("events_only", "on")
	save(http.StatusConflict)
	form.Del("events_only")
	save(http.StatusSeeOther)
	var en model.NewsSource
	require.NoError(t, db.Last(&en).Error)
	require.Equal(t, model.FeedEnglish, en.Language)
	page := adminRequest(handler, http.MethodGet, "/admin/feeds", nil, cookie)
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), `<option value="English" selected>`)
	require.Contains(t, page.Body.String(), `<option value="campus-news"></option>`)
	require.Contains(t, page.Body.String(), `value="campus-news" aria-describedby`)
	for _, source := range []model.NewsSource{de, en} {
		require.NoError(t, db.Omit("NewsSource", "File").Create(&model.News{
			NewsSourceID: source.Source, Date: time.Now(), Title: source.Title, Link: source.URL.String + "/article",
		}).Error)
	}
	api := backend.New(db)
	ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{})
	check := func(count int) {
		t.Helper()
		sources, err := api.ListNewsSources(ctx, &pb.ListNewsSourcesRequest{Language: pb.Language_English.Enum()})
		require.NoError(t, err)
		require.Len(t, sources.Sources, count)
		news, err := api.ListNews(ctx, &pb.ListNewsRequest{Language: pb.Language_English.Enum()})
		require.NoError(t, err)
		require.Len(t, news.News, count)
		if count == 1 {
			require.Equal(t, en.Title, sources.Sources[0].Title)
			require.Equal(t, en.Title, news.News[0].Title)
		}
	}
	check(1)
	form.Set("id", strconv.FormatInt(en.Source, 10))
	form.Del("language")
	form.Del("feed_group")
	save(http.StatusSeeOther) // An older form must not silently unpair the editions.
	check(1)
	form.Set("language", "Mixed")
	form.Set("feed_group", "")
	save(http.StatusSeeOther)
	check(2)
	var updated model.NewsSource
	require.NoError(t, db.First(&updated, en.Source).Error)
	require.False(t, updated.FeedGroup.Valid)
	require.Equal(t, model.FeedMixed, updated.Language)
	latest, _, err := queryChanges(db, auditFilter{}, 0, 1)
	require.NoError(t, err)
	require.Equal(t, []auditChange{{"Language", "English", "Mixed"}, {"Feed group", "campus-news", ""}}, latest[0].Changes)
}
