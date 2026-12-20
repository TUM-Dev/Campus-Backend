package admin

import "cmp"

// userChange records an admin user addition, removal, or notification update.
type userChange struct {
	Subject      string `json:"subject"`
	DisplayName  string `json:"display_name,omitempty"`
	Email        string `json:"email,omitempty"`
	BeforeEmail  string `json:"before_email,omitempty"`
	BeforeDigest *bool  `json:"before_digest,omitempty"`
	AfterDigest  *bool  `json:"after_digest,omitempty"`
}

var userChanges = &auditKind[userChange]{Key: "user", Plural: "Admin users", Target: "Admin user"}

var (
	userAdded   = userChanges.action("user.add", "Admin user added", "added")
	userUpdated = userChanges.action("user.update", "Admin notifications updated", "edited")
	userRemoved = userChanges.action("user.remove", "Admin user removed", "removed")
)

func digestLabel(enabled *bool) string {
	if enabled == nil {
		return ""
	}
	if *enabled {
		return "Enabled"
	}
	return "Disabled"
}

func (change userChange) describe(view *auditEntry) bool {
	if change.Subject == "" {
		return false
	}
	view.Title = cmp.Or(change.DisplayName, change.Subject)
	switch view.Action {
	case userUpdated.name:
		view.addChanges([]auditChange{
			{"Email", change.BeforeEmail, change.Email},
			{"Moderation digest", digestLabel(change.BeforeDigest), digestLabel(change.AfterDigest)},
		})
	default:
		if view.Created {
			view.addChanges([]auditChange{{"Subject", "", change.Subject}, {"Name", "", change.DisplayName}, {"Email", "", change.Email}})
		} else {
			view.addChanges([]auditChange{{"Subject", change.Subject, ""}, {"Name", change.DisplayName, ""}, {"Email", change.Email, ""}})
		}
	}
	return true
}
