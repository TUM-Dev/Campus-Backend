package admin

import (
	"testing"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestEventAudit(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	before := eventInput{ID: 42, EventText: model.EventText{Title: "Club fair"}}
	after := before
	after.Published = true
	require.NoError(t, recordEventChange(db, "editor", "event.update", before, after))
	var entry model.AdminAudit
	require.NoError(t, db.First(&entry).Error)
	require.False(t, entry.SourceID.Valid)
	require.Equal(t, "editor", entry.Subject)
	view := auditView(entry)
	require.Equal(t, "Event #42", view.Target)
	require.Equal(t, after.Title, view.Title)
	require.Equal(t, []auditChange{{"Publication", "Unpublished", "Published"}}, view.Changes)
	entry.EventID = null.IntFrom(43)
	require.True(t, auditView(entry).InvalidDetails)

	// Feed edits written before the calendar checkbox was added remain readable.
	legacy := model.AdminAudit{Action: "feed.update", SourceID: null.IntFrom(42),
		Details: `{"before":{"id":42,"title":"Old"},"after":{"id":42,"title":"New"}}`}
	require.Equal(t, []auditChange{{"Title", "Old", "New"}}, auditView(legacy).Changes)
}
