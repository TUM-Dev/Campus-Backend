package admin

import (
	"cmp"
	"fmt"

	"github.com/TUM-Dev/Campus-Backend/server/model"
)

// clubChange records a club workspace creation, allowlist update, directory link, or feed link change.
type clubChange struct {
	ClubID        uint64 `json:"club_id"`
	ClubName      string `json:"club_name"`
	Subject       string `json:"subject,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	SourceID      int64  `json:"source_id,omitempty"`
	SourceTitle   string `json:"source_title,omitempty"`
	DirectoryKind string `json:"directory_kind,omitempty"`
	DirectoryName string `json:"directory_name,omitempty"`
	DirectoryKey  string `json:"directory_key,omitempty"`
}

var clubChanges = &auditKind[clubChange]{Key: "club", Plural: "Clubs", Target: "Student club"}

var (
	clubCreated           = clubChanges.action("club.create", "Club workspace added", "added")
	clubDeleted           = clubChanges.action("club.delete", "Club workspace deleted", "removed")
	clubMemberAdded       = clubChanges.action("club.member_add", "Club member allowlisted", "added")
	clubMemberRemoved     = clubChanges.action("club.member_remove", "Club member removed", "removed")
	clubSourceLinked      = clubChanges.action("club.source_link", "Club feed linked", "added")
	clubSourceUnlinked    = clubChanges.action("club.source_unlink", "Club feed unlinked", "removed")
	clubDirectoryLinked   = clubChanges.action("club.directory_link", "Club directory entry linked", "added")
	clubDirectoryUnlinked = clubChanges.action("club.directory_unlink", "Club directory entry unlinked", "removed")
)

func directoryKindLabel(kind string) string {
	if kind == model.DirectoryKindCouncil {
		return "Student council"
	}
	return "Student club"
}

func (change clubChange) describe(view *auditEntry) bool {
	if change.ClubID == 0 || change.ClubName == "" {
		return false
	}
	view.Title = change.ClubName
	if view.Action != clubDeleted.name {
		view.OpenURL = fmt.Sprintf("/clubs/%d", change.ClubID)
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
	case clubDirectoryLinked.name:
		view.addChanges([]auditChange{
			{directoryKindLabel(change.DirectoryKind), "", change.DirectoryName},
			{"Match key", "", change.DirectoryKey},
		})
	case clubDirectoryUnlinked.name:
		view.addChanges([]auditChange{
			{directoryKindLabel(change.DirectoryKind), change.DirectoryName, ""},
			{"Match key", change.DirectoryKey, ""},
		})
	default:
		return false
	}
	return true
}
