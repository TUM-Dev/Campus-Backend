package admin

import (
	"cmp"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type usersPage struct {
	page
	pagination
	Users []model.AdminUser
}

type userAuditDetails struct {
	Subject     string `json:"subject"`
	DisplayName string `json:"display_name,omitempty"`
}

var (
	errDuplicateAdminUser = errors.New("this subject is already allowlisted")
	errCannotRemoveSelf   = errors.New("you cannot remove your own account")
)

func (s *server) users(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var users []model.AdminUser
	if err := s.db.WithContext(r.Context()).
		Order("created_at ASC, id ASC").
		Offset((paging.Number - 1) * pageSize).
		Limit(pageSize + 1).
		Find(&users).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(users) > pageSize
	if paging.HasNext {
		users = users[:pageSize]
	}
	data := usersPage{
		page:       basePage("Admin users", "users", session),
		pagination: paging,
		Users:      users,
	}
	s.render(w, "users", data)
}

func (s *server) addUser(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	subject := strings.TrimSpace(r.PostForm.Get("subject"))
	if subject == "" || len(subject) > 255 || strings.ContainsAny(subject, " \t\r\n") {
		http.Error(w, "Subject must be 1 to 255 characters without whitespace.", http.StatusBadRequest)
		return
	}
	displayName := strings.TrimSpace(r.PostForm.Get("display_name"))
	if len(displayName) > 255 {
		http.Error(w, "Name must be at most 255 bytes.", http.StatusBadRequest)
		return
	}
	err := s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var existing model.AdminUser
		err := tx.Where("subject = ?", subject).First(&existing).Error
		if err == nil {
			return errDuplicateAdminUser
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		user := model.AdminUser{
			Subject:     subject,
			DisplayName: displayName,
			AddedBy:     session.Subject,
		}
		if err := tx.Create(&user).Error; err != nil {
			return err
		}
		details, err := json.Marshal(userAuditDetails{Subject: subject, DisplayName: displayName})
		if err != nil {
			return err
		}
		return tx.Create(&model.AdminAudit{
			Subject: session.Subject,
			Action:  "user.add",
			Details: string(details),
		}).Error
	})
	if errors.Is(err, errDuplicateAdminUser) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func (s *server) deleteUser(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "Invalid user ID.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var user model.AdminUser
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, id).Error; err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(user.Subject), []byte(session.Subject)) == 1 {
			return errCannotRemoveSelf
		}
		if err := tx.Delete(&user).Error; err != nil {
			return err
		}
		if err := tx.Where("subject = ? AND issuer NOT LIKE ?", user.Subject, "password:%").Delete(&model.AdminSession{}).Error; err != nil {
			return err
		}
		details, err := json.Marshal(userAuditDetails{Subject: user.Subject, DisplayName: user.DisplayName})
		if err != nil {
			return err
		}
		return tx.Create(&model.AdminAudit{
			Subject: session.Subject,
			Action:  "user.remove",
			Details: string(details),
		}).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "User not found.", http.StatusNotFound)
		return
	}
	if errors.Is(err, errCannotRemoveSelf) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func userAuditView(entry model.AdminAudit) auditEntry {
	view := auditEntry{
		AdminAudit: entry,
		Target:     "Admin user",
		Created:    entry.Action == "user.add",
	}
	switch entry.Action {
	case "user.add":
		view.ActionLabel = "Admin user added"
	case "user.remove":
		view.ActionLabel = "Admin user removed"
	}
	var details userAuditDetails
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil || view.ActionLabel == "" || details.Subject == "" {
		log.WithField("audit_id", entry.ID).Error("invalid user change details")
		view.InvalidDetails = true
		return view
	}
	view.Title = cmp.Or(details.DisplayName, details.Subject)
	if view.Created {
		changes := []auditChange{{"Subject", "", details.Subject}}
		if details.DisplayName != "" {
			changes = append(changes, auditChange{"Name", "", details.DisplayName})
		}
		view.addChanges(changes)
	} else {
		changes := []auditChange{{"Subject", details.Subject, "Removed"}}
		if details.DisplayName != "" {
			changes = append(changes, auditChange{"Name", details.DisplayName, "Removed"})
		}
		view.addChanges(changes)
	}
	return view
}
