package admin

import "fmt"

// feedInput holds a feed's settings as edited and as recorded in the audit
// log. Its JSON field names are stored, so keep them.
type feedInput struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	IconID     int64  `json:"icon_id"`
	Interval   int32  `json:"interval"`
	EventsOnly bool   `json:"events_only"`
	Language   string `json:"language"`
	FeedGroup  string `json:"feed_group"`
	Archived   bool   `json:"archived,omitempty"`
}

// feedChange records a feed's settings before and after a change. Entries
// written before feed types, languages and groups existed lack those fields.
type feedChange struct {
	Before feedInput `json:"before"`
	After  feedInput `json:"after"`
}

var feedChanges = &auditKind[feedChange]{
	Key: "feed", Plural: "Feeds",
	Item:   &auditItem{Column: auditSourceID, Name: "source", Label: "Source #%d"},
	ItemID: func(change feedChange) int64 { return change.After.ID },
}

var (
	feedCreated  = feedChanges.action("feed.create", "Source added", "added")
	feedUpdated  = feedChanges.action("feed.update", "Source edited", "edited")
	feedArchived = feedChanges.action("feed.archive", "Source archived", "hidden")
	feedRestored = feedChanges.action("feed.restore", "Source restored", "restored")
)

func (change feedChange) describe(view *auditEntry) bool {
	before, after := change.Before, change.After
	if after.Title == "" {
		return false
	}
	view.Title = after.Title
	state := func(interval int32) string {
		if interval > 0 {
			return "Enabled"
		}
		return "Paused"
	}
	feedType := func(eventsOnly bool) string {
		if eventsOnly {
			return "Events only"
		}
		return "News and mixed"
	}
	changes := []auditChange{
		{"Title", before.Title, after.Title},
		{"Feed URL", before.URL, after.URL},
		{"Feed type", feedType(before.EventsOnly), feedType(after.EventsOnly)},
		{"Language", before.Language, after.Language},
		{"Feed group", before.FeedGroup, after.FeedGroup},
		{"Icon", fmt.Sprintf("File #%d", before.IconID), fmt.Sprintf("File #%d", after.IconID)},
		{"Imports", state(before.Interval), state(after.Interval)},
		{"Import interval", intervalLabel(before.Interval), intervalLabel(after.Interval)},
	}
	if before.Archived != after.Archived {
		archiveState := func(archived bool) string {
			if archived {
				return "Archived"
			}
			return "Active"
		}
		changes = append(changes, auditChange{"Status", archiveState(before.Archived), archiveState(after.Archived)})
	}
	view.addChanges(changes)
	return true
}
