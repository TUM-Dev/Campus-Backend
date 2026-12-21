package admin

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// readChange reads the entry with the given ID through the change history's filter.
func readChange(t *testing.T, db *gorm.DB, id uint64, query url.Values) auditEntry {
	t.Helper()
	query.Set("id", fmt.Sprint(id))
	filter, err := parseAuditFilter(query, time.UTC)
	require.NoError(t, err)
	entries, total, err := queryChanges(db, filter, 0, 10)
	require.NoError(t, err)
	require.EqualValues(t, 1, total, query.Encode())
	require.Len(t, entries, 1)
	return entries[0]
}

// The stored action names, ID columns and JSON payloads are pinned literally:
// production keeps entries in these formats.
func TestAuditLogRoundTrip(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)

	feed := feedInput{ID: 12, Title: "Campus news", URL: "https://example.com/rss", IconID: 3, Interval: 3600, Language: "Mixed"}
	renamed := feed
	renamed.Title, renamed.EventsOnly, renamed.Interval = "Campus events", true, 7200
	fair := eventInput{ID: 42, EventText: model.EventText{Title: "Clubmesse", Location: "Garching"}, English: model.EventText{Title: "Club fair"},
		StartDate: "2026-12-18", StartTime: "18:00", Published: true}
	moved := fair
	moved.StartTime, moved.English.Link = "17:30", "https://example.com/fair"
	talk := eventInput{ID: 7, EventText: model.EventText{Title: "Imported talk"}, StartDate: "2026-12-20", Published: true}
	hiddenTalk := talk
	hiddenTalk.Published = false
	long := strings.Repeat("ä", auditCommentLimit+1)
	shortened := strings.Repeat("ä", auditCommentLimit) + "…"

	const (
		emptyFeedJSON  = `{"id":0,"title":"","url":"","icon_id":0,"interval":0,"events_only":false,"language":"","feed_group":""}`
		feedJSON       = `{"id":12,"title":"Campus news","url":"https://example.com/rss","icon_id":3,"interval":3600,"events_only":false,"language":"Mixed","feed_group":""}`
		renamedJSON    = `{"id":12,"title":"Campus events","url":"https://example.com/rss","icon_id":3,"interval":7200,"events_only":true,"language":"Mixed","feed_group":""}`
		archivedJSON   = `{"id":12,"title":"Campus news","url":"https://example.com/rss","icon_id":3,"interval":0,"events_only":false,"language":"Mixed","feed_group":"","archived":true}`
		restoredJSON   = `{"id":12,"title":"Campus news","url":"https://example.com/rss","icon_id":3,"interval":0,"events_only":false,"language":"Mixed","feed_group":""}`
		emptyText      = `{"title":"","description":"","location":"","organizer":"","link":""}`
		emptyEventJSON = `{"id":0,"title":"","description":"","location":"","organizer":"","link":"","english":` + emptyText + `,"start_date":"","start_time":"","end_date":"","end_time":"","published":false}`
		fairJSON       = `{"id":42,"title":"Clubmesse","description":"","location":"Garching","organizer":"","link":"","english":{"title":"Club fair","description":"","location":"","organizer":"","link":""},"start_date":"2026-12-18","start_time":"18:00","end_date":"","end_time":"","published":true}`
		movedJSON      = `{"id":42,"title":"Clubmesse","description":"","location":"Garching","organizer":"","link":"","english":{"title":"Club fair","description":"","location":"","organizer":"","link":"https://example.com/fair"},"start_date":"2026-12-18","start_time":"17:30","end_date":"","end_time":"","published":true}`
		talkJSON       = `{"id":7,"title":"Imported talk","description":"","location":"","organizer":"","link":"","english":` + emptyText + `,"start_date":"2026-12-20","start_time":"","end_date":"","end_time":"","published":true}`
		hiddenTalkJSON = `{"id":7,"title":"Imported talk","description":"","location":"","organizer":"","link":"","english":` + emptyText + `,"start_date":"2026-12-20","start_time":"","end_date":"","end_time":"","published":false}`
		canteenRatings = `[{"id":8,"place":"Mensa","points":5,"comment":"Great","device_hash":null,"reports":["spam"]},{"id":9,"place":"Mensa","points":4,"comment":"","device_hash":null}]`
		feedHistory    = "/audit?source=12"
		fairHistory    = "/audit?event=42"
		talkHistory    = "/audit?event=7"
		fairEditor     = "/events/42"
	)
	restored := []ratingAuditItem{{ID: 8, Place: "Mensa", Points: 5, Comment: "Great", Reports: []string{"spam"}}, {ID: 9, Place: "Mensa", Points: 4}}

	for _, test := range []struct {
		record          func(tx *gorm.DB) error
		action, details string
		sourceID, event null.Int
		item            string
		want            auditEntry
	}{
		{
			record: func(tx *gorm.DB) error { return recordChange(tx, "editor", feedCreated, feedChange{After: feed}) },
			action: "feed.create", sourceID: null.IntFrom(12), item: "source 12",
			details: `{"before":` + emptyFeedJSON + `,"after":` + feedJSON + `}`,
			want: auditEntry{Title: "Campus news", ActionLabel: "Source added", Target: "Source #12", Effect: "added", Created: true, HistoryURL: feedHistory,
				Changes: []auditChange{{"Title", "", "Campus news"}, {"Feed URL", "", "https://example.com/rss"}, {"Feed type", "News and mixed", "News and mixed"},
					{"Language", "", "Mixed"}, {"Icon", "File #0", "File #3"}, {"Imports", "Paused", "Enabled"}, {"Import interval", "Not scheduled", "1 hour"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", feedUpdated, feedChange{Before: feed, After: renamed})
			},
			action: "feed.update", sourceID: null.IntFrom(12), item: "Source #12",
			details: `{"before":` + feedJSON + `,"after":` + renamedJSON + `}`,
			want: auditEntry{Title: "Campus events", ActionLabel: "Source edited", Target: "Source #12", Effect: "edited", HistoryURL: feedHistory,
				Changes: []auditChange{{"Title", "Campus news", "Campus events"}, {"Feed type", "News and mixed", "Events only"}, {"Import interval", "1 hour", "2 hours"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				archived := feed
				archived.Interval, archived.Archived = 0, true
				return recordChange(tx, "editor", feedArchived, feedChange{Before: feed, After: archived})
			},
			action: "feed.archive", sourceID: null.IntFrom(12), item: "source 12",
			details: `{"before":` + feedJSON + `,"after":` + archivedJSON + `}`,
			want: auditEntry{Title: "Campus news", ActionLabel: "Source archived", Target: "Source #12", Effect: "hidden", HistoryURL: feedHistory,
				Changes: []auditChange{{"Imports", "Enabled", "Paused"}, {"Import interval", "1 hour", "Not scheduled"}, {"Status", "Active", "Archived"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				archived := feed
				archived.Interval, archived.Archived = 0, true
				restored := feed
				restored.Interval, restored.Archived = 0, false
				return recordChange(tx, "editor", feedRestored, feedChange{Before: archived, After: restored})
			},
			action: "feed.restore", sourceID: null.IntFrom(12), item: "source 12",
			details: `{"before":` + archivedJSON + `,"after":` + restoredJSON + `}`,
			want: auditEntry{Title: "Campus news", ActionLabel: "Source restored", Target: "Source #12", Effect: "restored", HistoryURL: feedHistory,
				Changes: []auditChange{{"Status", "Archived", "Active"}}},
		},
		{
			record: func(tx *gorm.DB) error { return recordChange(tx, "editor", eventCreated, eventChange{After: fair}) },
			action: "event.create", event: null.IntFrom(42), item: "event 42",
			details: `{"before":` + emptyEventJSON + `,"after":` + fairJSON + `}`,
			want: auditEntry{Title: "Clubmesse", ActionLabel: "Event added", Target: "Event #42", Effect: "added", Created: true, HistoryURL: fairHistory, OpenURL: fairEditor,
				Changes: []auditChange{{"Publication", "Unpublished", "Published"}, {"Start date", "", "2026-12-18"}, {"Start time", "", "18:00"},
					{"Title (DE)", "", "Clubmesse"}, {"Location (DE)", "", "Garching"}, {"Title (EN)", "", "Club fair"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", eventUpdated, eventChange{Before: fair, After: moved})
			},
			action: "event.update", event: null.IntFrom(42), item: "event 42",
			details: `{"before":` + fairJSON + `,"after":` + movedJSON + `}`,
			want: auditEntry{Title: "Clubmesse", ActionLabel: "Event edited", Target: "Event #42", Effect: "edited", HistoryURL: fairHistory, OpenURL: fairEditor,
				Changes: []auditChange{{"Start time", "18:00", "17:30"}, {"Link (EN)", "", "https://example.com/fair"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", eventHidden, eventChange{Before: talk, After: hiddenTalk})
			},
			action: "event.hide", event: null.IntFrom(7), item: "event 7",
			details: `{"before":` + talkJSON + `,"after":` + hiddenTalkJSON + `}`,
			want: auditEntry{Title: "Imported talk", ActionLabel: "Imported event hidden", Target: "Event #7", Effect: "hidden", HistoryURL: talkHistory,
				Changes: []auditChange{{"Publication", "Published", "Unpublished"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", eventRestored, eventChange{Before: hiddenTalk, After: talk})
			},
			action: "event.restore", event: null.IntFrom(7), item: "event 7",
			details: `{"before":` + hiddenTalkJSON + `,"after":` + talkJSON + `}`,
			want: auditEntry{Title: "Imported talk", ActionLabel: "Imported event restored", Target: "Event #7", Effect: "restored", HistoryURL: talkHistory,
				Changes: []auditChange{{"Publication", "Unpublished", "Published"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", userAdded, userChange{Subject: "ab12cde", DisplayName: "Erika Musterfrau"})
			},
			action:  "user.add",
			details: `{"subject":"ab12cde","display_name":"Erika Musterfrau"}`,
			want: auditEntry{Title: "Erika Musterfrau", ActionLabel: "Admin user added", Target: "Admin user", Effect: "added", Created: true,
				Changes: []auditChange{{"Subject", "", "ab12cde"}, {"Name", "", "Erika Musterfrau"}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", userRemoved, userChange{Subject: "ab12cde"})
			},
			action:  "user.remove",
			details: `{"subject":"ab12cde"}`,
			want: auditEntry{Title: "ab12cde", ActionLabel: "Admin user removed", Target: "Admin user", Effect: "removed", Removed: true,
				Changes: []auditChange{{"Subject", "ab12cde", ""}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", ratingsHidden, newRatingModeration("dish",
					[]ratingAuditItem{{ID: 5, Place: "Pasta · Mensa", Points: 1, Comment: long, DeviceHash: null.StringFrom("hash")}}))
			},
			action:  "rating.hide",
			details: `{"kind":"dish","ratings":[{"id":5,"place":"Pasta · Mensa","points":1,"comment":"` + shortened + `","device_hash":"hash"}]}`,
			want: auditEntry{Title: "1 dish rating", ActionLabel: "Ratings hidden", Target: "Dish ratings", Effect: "hidden",
				Ratings: []ratingAuditItem{{ID: 5, Place: "Pasta · Mensa", Points: 1, Comment: shortened, DeviceHash: null.StringFrom("hash")}}},
		},
		{
			record: func(tx *gorm.DB) error {
				return recordChange(tx, "editor", ratingsRestored, newRatingModeration("canteen", restored))
			},
			action:  "rating.restore",
			details: `{"kind":"canteen","ratings":` + canteenRatings + `}`,
			want:    auditEntry{Title: "2 cafeteria ratings", ActionLabel: "Ratings restored", Target: "Cafeteria ratings", Effect: "restored", Ratings: restored},
		},
	} {
		require.NoError(t, test.record(db), test.action)
		var stored model.AdminAudit
		require.NoError(t, db.Last(&stored).Error)
		require.Equal(t, "editor", stored.Subject)
		require.Equal(t, test.action, stored.Action)
		require.Equal(t, test.sourceID, stored.SourceID, test.action)
		require.Equal(t, test.event, stored.EventID, test.action)
		require.JSONEq(t, test.details, stored.Details, test.action)

		key, _, _ := strings.Cut(test.action, ".")
		query := url.Values{"kind": {key}}
		if test.item != "" {
			query.Set("item", test.item)
		}
		got := readChange(t, db, stored.ID, query)
		require.Equal(t, stored.ID, got.ID)
		got.AdminAudit = model.AdminAudit{}
		require.Equal(t, test.want, got, test.action)

		// The type filter finds the entry only under its own kind.
		for _, option := range auditKindOptions() {
			filter, err := parseAuditFilter(url.Values{"kind": {option.Key}, "id": {fmt.Sprint(stored.ID)}}, time.UTC)
			require.NoError(t, err)
			_, total, err := queryChanges(db, filter, 0, 1)
			require.NoError(t, err)
			require.Equal(t, option.Key == key, total == 1, test.action+" under "+option.Key)
		}
	}
}

func TestAuditLogReadsStoredEntries(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	const event7 = `{"id":7,"title":"Talk","start_date":"2026-12-18"}`
	for _, test := range []struct {
		name  string
		entry model.AdminAudit
		want  auditEntry
	}{
		{
			name: "feed edit written before feed types, languages and groups",
			entry: model.AdminAudit{Action: "feed.update", SourceID: null.IntFrom(42),
				Details: `{"before":{"id":42,"title":"Old","url":"https://example.com/rss","icon_id":1,"interval":3600},"after":{"id":42,"title":"New","url":"https://example.com/rss","icon_id":1,"interval":3600}}`},
			want: auditEntry{Title: "New", ActionLabel: "Source edited", Target: "Source #42", Effect: "edited", HistoryURL: "/audit?source=42",
				Changes: []auditChange{{"Title", "Old", "New"}}},
		},
		{
			name: "event edit written before English texts",
			entry: model.AdminAudit{Action: "event.update", EventID: null.IntFrom(7),
				Details: `{"before":{"id":7,"title":"Talk","description":"","organizer":"","location":"","link":"","start_date":"2026-12-18","start_time":"","end_date":"","end_time":"","published":false},` +
					`"after":{"id":7,"title":"Talk","description":"","organizer":"Chess club","location":"","link":"","start_date":"2026-12-18","start_time":"","end_date":"","end_time":"","published":true}}`},
			want: auditEntry{Title: "Talk", ActionLabel: "Event edited", Target: "Event #7", Effect: "edited", HistoryURL: "/audit?event=7", OpenURL: "/events/7",
				Changes: []auditChange{{"Publication", "Unpublished", "Published"}, {"Organizer (DE)", "", "Chess club"}}},
		},
		{
			name:  "event with only an English title",
			entry: model.AdminAudit{Action: "event.hide", EventID: null.IntFrom(7), Details: `{"before":{"id":7,"english":{"title":"Talk"},"published":true},"after":{"id":7,"english":{"title":"Talk"}}}`},
			want: auditEntry{Title: "Talk", ActionLabel: "Imported event hidden", Target: "Event #7", Effect: "hidden", HistoryURL: "/audit?event=7",
				Changes: []auditChange{{"Publication", "Published", "Unpublished"}}},
		},
		// Entries that cannot be described still name and link their item.
		{
			name:  "malformed details",
			entry: model.AdminAudit{Action: "feed.update", SourceID: null.IntFrom(12), Details: "{invalid"},
			want:  auditEntry{InvalidDetails: true, Target: "Source #12", HistoryURL: "/audit?source=12"},
		},
		{
			name:  "feed change without a source",
			entry: model.AdminAudit{Action: "feed.update", Details: `{"before":{"id":12,"title":"News"},"after":{"id":12,"title":"News"}}`},
			want:  auditEntry{InvalidDetails: true, Target: "Source #0"},
		},
		{
			name:  "event change of another event",
			entry: model.AdminAudit{Action: "event.update", EventID: null.IntFrom(43), Details: `{"before":` + event7 + `,"after":` + event7 + `}`},
			want:  auditEntry{InvalidDetails: true, Target: "Event #43", HistoryURL: "/audit?event=43", OpenURL: "/events/43"},
		},
		{
			name:  "event change with a source",
			entry: model.AdminAudit{Action: "event.hide", EventID: null.IntFrom(7), SourceID: null.IntFrom(3), Details: `{"before":` + event7 + `,"after":` + event7 + `}`},
			want:  auditEntry{InvalidDetails: true, Target: "Event #7", HistoryURL: "/audit?event=7"},
		},
		{
			name:  "event without a title",
			entry: model.AdminAudit{Action: "event.create", EventID: null.IntFrom(7), Details: `{"before":{},"after":{"id":7}}`},
			want:  auditEntry{InvalidDetails: true, Target: "Event #7", HistoryURL: "/audit?event=7", OpenURL: "/events/7"},
		},
		{
			name:  "unknown event action",
			entry: model.AdminAudit{Action: "event.archive", EventID: null.IntFrom(7), Details: `{"before":` + event7 + `,"after":` + event7 + `}`},
			want:  auditEntry{InvalidDetails: true, Target: "Event #7", HistoryURL: "/audit?event=7"},
		},
		{
			name:  "user without a subject",
			entry: model.AdminAudit{Action: "user.add", Details: `{"display_name":"Erika"}`},
			want:  auditEntry{InvalidDetails: true, Target: "Admin user"},
		},
		{
			name:  "unknown rating kind",
			entry: model.AdminAudit{Action: "rating.hide", Details: `{"kind":"drink","ratings":[{"id":1}]}`},
			want:  auditEntry{InvalidDetails: true, Target: "Ratings"},
		},
		{
			name:  "moderation without ratings",
			entry: model.AdminAudit{Action: "rating.restore", Details: `{"kind":"dish","ratings":[]}`},
			want:  auditEntry{InvalidDetails: true, Target: "Ratings"},
		},
		{
			name:  "moderation with an item ID",
			entry: model.AdminAudit{Action: "rating.hide", SourceID: null.IntFrom(1), Details: `{"kind":"dish","ratings":[{"id":1}]}`},
			want:  auditEntry{InvalidDetails: true, Target: "Ratings"},
		},
		{
			name:  "unknown kind",
			entry: model.AdminAudit{Action: "source.update", SourceID: null.IntFrom(12), Details: `{}`},
			want:  auditEntry{InvalidDetails: true, Target: "source.update"},
		},
	} {
		test.entry.Subject = "editor"
		require.NoError(t, db.Create(&test.entry).Error, test.name)
		got := readChange(t, db, test.entry.ID, url.Values{})
		if got.InvalidDetails {
			// Only the item is shown for entries that cannot be described.
			got = auditEntry{InvalidDetails: true, Title: got.Title, Target: got.Target, HistoryURL: got.HistoryURL, OpenURL: got.OpenURL, Changes: got.Changes, Ratings: got.Ratings}
		}
		got.AdminAudit = model.AdminAudit{}
		require.Equal(t, test.want, got, test.name)
	}
}

func TestParseAuditFilter(t *testing.T) {
	require.Equal(t, []auditKindOption{{"event", "Events"}, {"feed", "Feeds"}, {"club", "Clubs"}, {"moderation", "Moderation"}, {"user", "Admin users"}, {"rating", "Ratings"}}, auditKindOptions())

	for query, want := range map[string][2]string{
		"item=Event+%234412": {"event 4412", "Event #4412"},
		"item=source12":      {"source 12", "Source #12"},
		"source=12":          {"source 12", "Source #12"},
		"event=4412&kind=event&actor=alice%40example.com&from=2026-12-01&to=2026-12-02": {"event 4412", "Event #4412"},
		"kind=user": {"", ""},
	} {
		values, err := url.ParseQuery(query)
		require.NoError(t, err)
		filter, err := parseAuditFilter(values, time.UTC)
		require.NoError(t, err, query)
		require.Equal(t, want[0], filter.Item, query)
		require.Equal(t, want[1], filter.itemLabel(), query)
		require.True(t, filter.Active(), query)
		if values.Has("item") {
			require.Len(t, values, 1, "the query must not be changed")
		}
	}

	for _, query := range []string{
		"kind=other", "item=4412", "item=user+5", "event=-1", "source=x", "id=0", "from=yesterday", "to=2026-13-01", "event=1&source=2",
	} {
		values, err := url.ParseQuery(query)
		require.NoError(t, err)
		_, err = parseAuditFilter(values, time.UTC)
		require.Error(t, err, query)
	}
}

// TestAuditItemFilterMatchesOnlyItsKind checks that an item filter alone selects only entries of
// the item's kind, even if an entry of another kind stores the same ID in that column.
func TestAuditItemFilterMatchesOnlyItsKind(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	const feed12 = `{"id":12,"title":"Campus news","url":"https://example.com/rss","icon_id":3,"interval":3600}`
	feed := model.AdminAudit{Subject: "editor", Action: "feed.update", SourceID: null.IntFrom(12), Details: `{"before":` + feed12 + `,"after":` + feed12 + `}`}
	for _, entry := range []*model.AdminAudit{
		&feed,
		{Subject: "editor", Action: "user.add", SourceID: null.IntFrom(12), Details: `{"subject":"ab12cde"}`},
		{Subject: "editor", Action: "feed.update", EventID: null.IntFrom(12), Details: `{"before":` + feed12 + `,"after":` + feed12 + `}`},
	} {
		require.NoError(t, db.Create(entry).Error)
	}
	for _, query := range []url.Values{{"source": {"12"}}, {"item": {"source 12"}}} {
		filter, err := parseAuditFilter(query, time.UTC)
		require.NoError(t, err)
		entries, total, err := queryChanges(db, filter, 0, 10)
		require.NoError(t, err)
		require.EqualValues(t, 1, total, query.Encode())
		require.Len(t, entries, 1)
		require.Equal(t, feed.ID, entries[0].ID)
	}
	filter, err := parseAuditFilter(url.Values{"event": {"12"}}, time.UTC)
	require.NoError(t, err)
	_, total, err := queryChanges(db, filter, 0, 10)
	require.NoError(t, err)
	require.Zero(t, total)
}

func TestRecordChangeRejectsUnregisteredKinds(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	unregistered := &auditKind[userChange]{Key: "user", Plural: "Admin users", Target: "Admin user"}
	err := recordChange(db, "editor", unregistered.action("user.add", "Admin user added", "added"), userChange{Subject: "ab12cde"})
	require.ErrorIs(t, err, errUnregisteredAuditKind)
	var count int64
	require.NoError(t, db.Model(&model.AdminAudit{}).Count(&count).Error)
	require.Zero(t, count)
}
