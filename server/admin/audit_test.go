package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestWordDiff(t *testing.T) {
	render := func(segments []diffSegment) string {
		var out strings.Builder
		for _, segment := range segments {
			if segment.Changed {
				out.WriteString("[" + segment.Text + "]")
			} else {
				out.WriteString(segment.Text)
			}
		}
		return out.String()
	}
	for _, test := range []struct{ before, after, wantBefore, wantAfter string }{
		{"Glühwein und Punsch.", "Glühwein, Punsch und Lebkuchen.", "Glühwein und [Punsch].", "Glühwein[, Punsch] und [Lebkuchen]."},
		{"same text", "same text", "same text", "same text"},
		{"", "new", "", "[new]"},
		{"https://example.com/a/rss", "https://example.com/b/rss", "https://example.com/[a]/rss", "https://example.com/[b]/rss"},
		{"one two", "one  two three", "one two", "one  two [three]"},
	} {
		before, after := wordDiff(test.before, test.after)
		require.Equal(t, test.wantBefore, render(before), test.before)
		require.Equal(t, test.wantAfter, render(after), test.after)
	}
	long := strings.Repeat("word ", 2000)
	before, after := wordDiff(long, long+"x")
	require.Equal(t, []diffSegment{{Text: long, Changed: true}}, before)
	require.Equal(t, []diffSegment{{Text: long + "x", Changed: true}}, after)
}

func TestAdminAuditFilters(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)

	details := func(v any) string {
		encoded, err := json.Marshal(v)
		require.NoError(t, err)
		return string(encoded)
	}
	event := func(id int64, title, start string) eventInput {
		return eventInput{ID: id, EventText: model.EventText{Title: title}, StartDate: "2026-12-18", StartTime: start}
	}
	// 23:30 UTC on 14 December is already 15 December in Berlin.
	lateEvening := time.Date(2026, 12, 14, 23, 30, 0, 0, time.UTC)
	entries := []model.AdminAudit{
		{CreatedAt: lateEvening, Subject: "alice@example.com", Action: "event.update", EventID: null.IntFrom(4412), Details: details(eventAuditDetails{event(4412, "Glühweinabend", "18:00"), event(4412, "Glühweinabend", "17:30")})},
		{CreatedAt: lateEvening.Add(time.Hour), Subject: "bob@example.com", Action: "user.add", Details: details(userAuditDetails{Subject: "new@example.com"})},
		{CreatedAt: lateEvening.Add(2 * time.Hour), Subject: "bob@example.com", Action: "feed.update", SourceID: null.IntFrom(12), Details: details(feedAuditDetails{feedInput{ID: 12, Title: "News", Interval: 3600}, feedInput{ID: 12, Title: "News", Interval: 7200}})},
	}
	require.NoError(t, db.Create(&entries).Error)

	get := func(query string) (int, string) {
		response := adminRequest(handler, http.MethodGet, "/admin/audit?"+query, nil, cookie)
		return response.Code, response.Body.String()
	}
	for _, test := range []struct {
		query     string
		want      []string
		notWanted []string
	}{
		{"", []string{"Showing 1–3 of 3 changes", "Glühweinabend", "Admin user added", "Source edited", "Tuesday, 2026-12-15", "2026-12-14 23:30:00 UTC", "<del>18:00</del>", "<ins>17:30</ins>"}, []string{"Monday, 2026-12-14"}},
		{"actor=bob%40example.com", []string{"Showing 1–2 of 2 changes", "Admin user added", "Source edited"}, []string{"Glühweinabend"}},
		{"kind=event", []string{"Showing 1–1 of 1 change", "Glühweinabend"}, []string{"Admin user added"}},
		{"item=Event+%234412", []string{"Showing the history of <strong>Glühweinabend (Event #4412)</strong>", `value="event 4412"`, `href="/admin/events/4412"`}, []string{"Source edited"}},
		{"source=12", []string{"Source edited", `value="source 12"`}, []string{"Glühweinabend"}},
		{fmt.Sprintf("id=%d", entries[1].ID), []string{"Showing change <strong>#" + fmt.Sprint(entries[1].ID), "Admin user added"}, []string{"Glühweinabend"}},
		{"from=2026-12-15&to=2026-12-15", []string{"Showing 1–3 of 3 changes"}, nil},
		{"to=2026-12-14", nil, []string{"Glühweinabend"}},
		{"actor=nobody%40example.com", []string{"No matching changes"}, nil},
	} {
		code, body := get(test.query)
		require.Equal(t, http.StatusOK, code, test.query)
		for _, want := range test.want {
			require.Contains(t, body, want, test.query)
		}
		for _, notWanted := range test.notWanted {
			require.NotContains(t, body, notWanted, test.query)
		}
	}
	for _, query := range []string{"item=4412", "kind=other", "from=yesterday", "event=-1", "id=x"} {
		code, _ := get(query)
		require.Equal(t, http.StatusBadRequest, code, query)
	}

	more := make([]model.AdminAudit, pageSize)
	for i := range more {
		more[i] = model.AdminAudit{CreatedAt: lateEvening, Subject: "bob@example.com", Action: "user.add", Details: details(userAuditDetails{Subject: fmt.Sprintf("user%d@example.com", i)})}
	}
	require.NoError(t, db.Create(&more).Error)
	_, body := get("actor=bob%40example.com")
	require.Contains(t, body, "Showing 1–50 of 52 changes")
	next := url.Values{"actor": {"bob@example.com"}, "page": {"2"}}
	require.Contains(t, body, `href="?`+strings.ReplaceAll(next.Encode(), "&", "&amp;")+`"`)
	_, body = get(next.Encode())
	require.Contains(t, body, "Showing 51–52 of 52 changes")
}

func TestExcerptCutsAtWords(t *testing.T) {
	far := strings.Repeat("Glühwein und Punsch ", 10)
	segments, shortened := excerpt([]diffSegment{{Text: far}, {Text: "neu", Changed: true}, {Text: " " + far}})
	require.True(t, shortened)
	require.Len(t, segments, 5)
	require.True(t, segments[0].Gap)
	require.True(t, segments[4].Gap)
	for _, segment := range []diffSegment{segments[1], segments[3]} {
		for _, word := range strings.Fields(segment.Text) {
			require.Contains(t, []string{"Glühwein", "und", "Punsch"}, word)
		}
	}
	short := []diffSegment{{Text: "kurz "}, {Text: "neu", Changed: true}}
	segments, shortened = excerpt(short)
	require.False(t, shortened)
	require.Equal(t, short, segments)
}
