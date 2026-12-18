package admin

import "cmp"

// userChange records the admin user that was added or removed.
type userChange struct {
	Subject     string `json:"subject"`
	DisplayName string `json:"display_name,omitempty"`
}

var userChanges = &auditKind[userChange]{Key: "user", Plural: "Admin users", Target: "Admin user"}

var (
	userAdded   = userChanges.action("user.add", "Admin user added", "added")
	userRemoved = userChanges.action("user.remove", "Admin user removed", "removed")
)

func (change userChange) describe(view *auditEntry) bool {
	if change.Subject == "" {
		return false
	}
	view.Title = cmp.Or(change.DisplayName, change.Subject)
	if view.Created {
		view.addChanges([]auditChange{{"Subject", "", change.Subject}, {"Name", "", change.DisplayName}})
	} else {
		view.addChanges([]auditChange{{"Subject", change.Subject, ""}, {"Name", change.DisplayName, ""}})
	}
	return true
}
