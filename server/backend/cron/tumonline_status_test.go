package cron

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/stretchr/testify/require"
)

func statusPage(current, future string) string {
	return `<h2>Aktuelle Meldungen</h2><div class="outer-grid"><div class="table-headers"></div>` + current +
		`</div><h2>Angekündigte Meldungen</h2>` + future + `<h2>Beendete Meldungen ↑</h2>`
}

func statusEntry(service, title string) string {
	return `<a class="table-entry"><div class="entry-service"><span class="mobile-bold">` + service +
		`</span></div><div class="entry-problemtype">` + title + `</div></a>`
}

func TestParseTUMOnlineStatus(t *testing.T) {
	for _, tc := range []struct {
		name, current, future string
		want                  tumonlineStatus
	}{
		{name: "all clear"},
		{name: "unrelated service", current: statusEntry("EduVPN", "Wartung")},
		{name: "title only is not affected service", current: statusEntry("EduVPN", "TUMonline Wartung")},
		{name: "upcoming ignored", future: statusEntry("TUMonline", "Wartung")},
		{name: "maintenance", current: statusEntry("TUMonline", "Wartungsarbeiten"), want: tumonlineStatus{Maintenance: true}},
		{name: "English maintenance", current: statusEntry("campus.tum.de", "Maintenance"), want: tumonlineStatus{Maintenance: true}},
		{name: "degradation", current: statusEntry("TUMonline", "Performance eingeschränkt"), want: tumonlineStatus{Degraded: true}},
		{name: "outage", current: statusEntry("TUMonline &amp; angeschlossene Systeme", "Nicht erreichbar"), want: tumonlineStatus{Degraded: true}},
		{name: "maintenance priority", current: statusEntry("TUMonline", "Wartung") + statusEntry("TUMonline", "Ausfall"), want: tumonlineStatus{Maintenance: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTUMOnlineStatus(strings.NewReader(statusPage(tc.current, tc.future)))
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestParseTUMOnlineStatusRealPage(t *testing.T) {
	body, err := os.ReadFile("testdata/tumonline_status.html")
	require.NoError(t, err)
	got, err := parseTUMOnlineStatusAt(strings.NewReader(string(body)), time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, tumonlineStatus{
		Degraded:  true,
		MessageDE: "Die Dienste von TUMonline sind derzeit beeinträchtigt. Voraussichtliches Ende: 08.11.2026, 09:55 CET.",
		MessageEN: "TUMonline services are currently degraded. Estimated end: 8 Nov 2026, 09:55 CET.",
	}, got)
	// An elapsed estimate clears custom text while retaining the published warning.
	got, err = parseTUMOnlineStatusAt(strings.NewReader(string(body)), time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, tumonlineStatus{Degraded: true}, got)
}

func TestTUMOnlineStatusCollapsiblePastNotices(t *testing.T) {
	// Reduced from the 20 December 2026 status page.
	const page = `<h2>Aktuelle Meldungen</h2>
	<div class="outer-grid"><div class="table-headers"></div>
		<a class="table-entry no-decoration">
			<div class="entry-problemtype mobile-bold">Wartung/Maintenance</div>
			<div class="entry-service"><span class="mobile-bold">TUMonline</span></div>
			<div class="entry-end entry-date mobile-bold"><span class="entry-day">21.12.2026</span> <span class="entry-time">12:00</span></div>
		</a>
	</div>
	<h2>Angek&#xFC;ndigte  Meldungen</h2>
	<h2><button aria-expanded="false">Beendete Meldungen
		<span class="btn-link-header__chevron" aria-hidden="true">&#x25B8;</span></button></h2>`

	state, err := parseTUMOnlineStatusAt(strings.NewReader(page), time.Date(2026, 12, 20, 11, 30, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, tumonlineStatus{
		Maintenance: true,
		MessageDE:   "TUMonline wird derzeit gewartet. Voraussichtliches Ende: 21.12.2026, 12:00 CET.",
		MessageEN:   "TUMonline is currently undergoing maintenance. Estimated end: 21 Dec 2026, 12:00 CET.",
	}, state)

	statuses, err := parseTrackedServiceStatuses(strings.NewReader(page))
	require.NoError(t, err)
	require.Equal(t, "tumonline", statuses[0].Key)
	require.Equal(t, model.ServiceStatusMaintenance, statuses[0].Status)
}

func TestTUMOnlineStatusNoCurrentNotices(t *testing.T) {
	// Reduced from the 23 December 2026 status page: an empty section has no table.
	for _, tc := range []struct{ name, current, empty, future, past string }{
		{"German", "Aktuelle Meldungen", "Keine Meldungen f&#xFC;r diesen Zeitraum", "Angek&#xFC;ndigte  Meldungen", "Beendete Meldungen"},
		{"English", "Current notifications", "No Notifications for this time period", "Future notifications", "Past notifications"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := "<h2>" + tc.current + "</h2>\n<p>" + tc.empty + "</p>\n<h2>" + tc.future + "</h2>" +
				`<div class="outer-grid"><div class="table-headers"></div>` + statusEntry("TUMonline", "Wartung") + "</div>" +
				"<h2>" + tc.past + "</h2><p></p>"

			state, err := parseTUMOnlineStatus(strings.NewReader(page))
			require.NoError(t, err)
			require.Equal(t, tumonlineStatus{}, state)

			statuses, err := parseTrackedServiceStatuses(strings.NewReader(page))
			require.NoError(t, err)
			require.Len(t, statuses, len(trackedITServices))
			for _, status := range statuses {
				require.Equal(t, model.ServiceStatusOK, status.Status, status.Key)
			}
		})
	}
}

func TestStatusHeadingDecorations(t *testing.T) {
	for _, tc := range []struct {
		name, current, future, past string
	}{
		{"unmarked icons", "⚠️ Aktuelle Meldungen (1)", "Angekündigte Meldungen 📅", "▾Beendete Meldungen"},
		{"nested labels", "<span>Aktuelle</span> &nbsp; Meldungen", "Angekündigte Meldungen", "<button>Beendete Meldungen<span>⮟</span></button>"},
		{"English with SVG", "<svg><title>Warning</title></svg>Current notifications", "Future notifications:", "Past notifications <span aria-hidden='true'>expand_more</span>"},
		{"English with accessible icon", "Current notifications", "Future notifications", "<span role='img'>Toggle</span> Past notifications"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := "<h2>" + tc.current + "</h2><div><div class='table-headers'></div>" +
				statusEntry("TUMonline", "Outage") + "</div><h2>" + tc.future + "</h2>" +
				statusEntry("TUMonline", "Maintenance") + "<h2>" + tc.past + "</h2>" +
				statusEntry("TUMonline", "Maintenance")
			state, err := parseTUMOnlineStatus(strings.NewReader(page))
			require.NoError(t, err)
			require.Equal(t, tumonlineStatus{Degraded: true}, state)
		})
	}
}

func TestTUMOnlineStatusMessageEstimates(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	entry := func(title, end string) string {
		return strings.Replace(statusEntry("TUMonline", title), "</a>", `<div class="entry-end entry-date">`+end+`</div></a>`, 1)
	}
	for _, tc := range []struct {
		name, entries, wantDE, wantEN string
	}{
		{"summer time", entry("Wartung", "06.07.2026 18:00"),
			"TUMonline wird derzeit gewartet. Voraussichtliches Ende: 06.07.2026, 18:00 CEST.",
			"TUMonline is currently undergoing maintenance. Estimated end: 6 Jul 2026, 18:00 CEST."},
		{"English date", entry("Maintenance", "7/6/2026 6:00\u202fPM"),
			"TUMonline wird derzeit gewartet. Voraussichtliches Ende: 06.07.2026, 18:00 CEST.",
			"TUMonline is currently undergoing maintenance. Estimated end: 6 Jul 2026, 18:00 CEST."},
		{"elapsed estimate", entry("Wartung", "06.07.2026 13:00"),
			"", ""},
		{"unrecognized estimate", entry("Wartung", "unknown"),
			"", ""},
		{"multiple notices", entry("Wartung", "06.07.2026 18:00") + entry("Maintenance", "07.07.2026 08:00"),
			"TUMonline wird derzeit gewartet. Voraussichtliches Ende: 07.07.2026, 08:00 CEST.",
			"TUMonline is currently undergoing maintenance. Estimated end: 7 Jul 2026, 08:00 CEST."},
		{"one unknown end", entry("Wartung", "06.07.2026 18:00") + entry("Maintenance", "unknown"),
			"", ""},
		{"maintenance priority uses maintenance estimate", entry("Ausfall", "07.07.2026 08:00") + entry("Wartung", "06.07.2026 18:00"),
			"TUMonline wird derzeit gewartet. Voraussichtliches Ende: 06.07.2026, 18:00 CEST.",
			"TUMonline is currently undergoing maintenance. Estimated end: 6 Jul 2026, 18:00 CEST."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTUMOnlineStatusAt(strings.NewReader(statusPage(tc.entries, "")), now)
			require.NoError(t, err)
			require.True(t, got.Maintenance)
			require.False(t, got.Degraded)
			require.Equal(t, tc.wantDE, got.MessageDE)
			require.Equal(t, tc.wantEN, got.MessageEN)
		})
	}
}

func TestParseTUMOnlineStatusRejectsChangedMarkup(t *testing.T) {
	for _, body := range []string{
		"<html>Sign in</html>",
		"<h2>Aktuelle Meldungen</h2>",
		"<h2>Aktuelle Meldungen</h2><p></p><h2>Angekündigte Meldungen</h2><h2>Beendete Meldungen</h2>",
		"<h2>Aktuelle Meldungen</h2><p>Meldungen konnten nicht geladen werden</p><h2>Angekündigte Meldungen</h2><h2>Beendete Meldungen</h2>",
		statusPage(`<a class="table-entry">changed markup</a>`, ""),
		strings.ReplaceAll(statusPage("", ""), "Aktuelle Meldungen", "Keine aktuellen Meldungen"),
		strings.ReplaceAll(statusPage("", ""), "Beendete Meldungen ↑", "Noch nicht Beendete Meldungen"),
		strings.ReplaceAll(statusPage("", ""), "Beendete Meldungen ↑", "Unknown section"),
		strings.ReplaceAll(statusPage("", ""), "table-headers", "changed"),
	} {
		_, err := parseTUMOnlineStatus(strings.NewReader(body))
		require.Error(t, err)
	}
}

func TestTUMOnlineStatusCronDisabled(t *testing.T) {
	t.Setenv("FCM_ENABLED", "false")
	t.Setenv("FIREBASE_PROJECT_ID", "example")
	t.Setenv("TUMONLINE_STATUS_SYNC_ENABLED", "false")
	require.NoError(t, (&CronService{}).tumonlineStatusCron())
	t.Setenv("TUMONLINE_STATUS_SYNC_ENABLED", "true")
	t.Setenv("FIREBASE_PROJECT_ID", "")
	require.NoError(t, (&CronService{}).tumonlineStatusCron())
}

func TestTUMOnlineStatusFetchFailures(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		err  error
	}{
		{code: 503, body: "unavailable"},
		{code: 200, body: "<html>Sign in</html>"},
		{code: 200, body: strings.Repeat("x", (2<<20)+1)},
		{err: errors.New("network failure")},
	} {
		client := &http.Client{Transport: httpTestTransport(func(*http.Request) (*http.Response, error) {
			if tc.err != nil {
				return nil, tc.err
			}
			return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		_, err := fetchTUMOnlineStatus(context.Background(), client)
		require.Error(t, err)
	}
}
