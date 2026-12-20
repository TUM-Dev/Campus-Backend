package admin

import "fmt"

// moderationChange records an admin approval or rejection of a club submission.
type moderationChange struct {
	RequestID   uint64 `json:"request_id"`
	ClubName    string `json:"club_name"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	SubmittedBy string `json:"submitted_by,omitempty"`
	Note        string `json:"note,omitempty"`
}

var moderationChanges = &auditKind[moderationChange]{Key: "moderation", Plural: "Moderation", Target: "Moderation request"}

var (
	moderationApproved = moderationChanges.action("moderation.approve", "Club submission approved", "edited")
	moderationRejected = moderationChanges.action("moderation.reject", "Club submission rejected", "edited")
)

func (change moderationChange) describe(view *auditEntry) bool {
	if change.RequestID == 0 || change.Title == "" {
		return false
	}
	view.Title = change.Title
	view.OpenURL = fmt.Sprintf("/admin/moderation/%d", change.RequestID)
	status := "Rejected"
	if view.Action == moderationApproved.name {
		status = "Approved"
	}
	view.addChanges([]auditChange{
		{"Status", "Pending", status},
		{"Club", "", change.ClubName},
		{"Submitted by", "", change.SubmittedBy},
		{"Note", "", change.Note},
	})
	return true
}
