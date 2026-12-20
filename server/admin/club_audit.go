package admin

import (
	"cmp"
	"fmt"
)

// clubChange records a club workspace creation, allowlist update, or feed link change.
type clubChange struct {
	ClubID      uint64 `json:"club_id"`
	ClubName    string `json:"club_name"`
	Subject     string `json:"subject,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	SourceID    int64  `json:"source_id,omitempty"`
	SourceTitle string `json:"source_title,omitempty"`
}

var clubChanges = &auditKind[clubChange]{Key: "club", Plural: "Clubs", Target: "Student club"}

var (
	clubCreated        = clubChanges.action("club.create", "Club workspace added", "added")
	clubDeleted        = clubChanges.action("club.delete", "Club workspace deleted", "removed")
	clubMemberAdded    = clubChanges.action("club.member_add", "Club member allowlisted", "added")
	clubMemberRemoved  = clubChanges.action("club.member_remove", "Club member removed", "removed")
	clubSourceLinked   = clubChanges.action("club.source_link", "Club feed linked", "added")
	clubSourceUnlinked = clubChanges.action("club.source_unlink", "Club feed unlinked", "removed")
)

func (change clubChange) describe(view *auditEntry) bool {
	if change.ClubID == 0 || change.ClubName == "" {
		return false
	}
	view.Title = change.ClubName
	if view.Action != clubDeleted.name {
		view.OpenURL = fmt.Sprintf("/admin/clubs/%d", change.ClubID)
	}
	switch view.Action {
	case clubCreated.name:
		view.addChanges([]auditChange{{"Club", "", change.ClubName}})
	case clubDeleted.name:
		view.addChanges([]auditChange{{"Club", change.ClubName, ""}})
	case clubMemberAdded.name:
		view.addChanges([]auditChange{{"Member", "", cmp.Or(change.DisplayName, change.Subject)}, {"Subject", "", change.Subject}})
	case clubMemberRemoved.name:
		view.addChanges([]auditChange{{"Member", cmp.Or(change.DisplayName, change.Subject), ""}, {"Subject", change.Subject, ""}})
	case clubSourceLinked.name:
		view.addChanges([]auditChange{{"Feed", "", fmt.Sprintf("%s (#%d)", change.SourceTitle, change.SourceID)}})
	case clubSourceUnlinked.name:
		view.addChanges([]auditChange{{"Feed", fmt.Sprintf("%s (#%d)", change.SourceTitle, change.SourceID), ""}})
	default:
		return false
	}
	return true
}
