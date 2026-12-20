package admin

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type usersPage struct {
	page
	pagination
	Users       []model.AdminUser
	CurrentUser *model.AdminUser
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
	if s.saml != nil {
		var current model.AdminUser
		if err := s.db.WithContext(r.Context()).Where("subject = ?", session.Subject).First(&current).Error; err == nil &&
			subtle.ConstantTimeCompare([]byte(current.Subject), []byte(session.Subject)) == 1 {
			data.CurrentUser = &current
		}
	}
	s.render(w, "users", data)
}

func parseOptionalEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if email == "" {
		return "", nil
	}
	if len(email) > 255 || strings.ContainsAny(email, " \t\r\n") {
		return "", errors.New("email must be at most 255 bytes without whitespace")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Name != "" || addr.Address != email {
		return "", errors.New("enter a valid email address")
	}
	return addr.Address, nil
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
	email, err := parseOptionalEmail(r.PostForm.Get("email"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var existing model.AdminUser
		err := tx.Where("subject = ?", subject).First(&existing).Error
		if err == nil {
			return errDuplicateAdminUser
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		user := model.AdminUser{
			Subject:                subject,
			DisplayName:            displayName,
			Email:                  email,
			NotifyModerationDigest: true,
			AddedBy:                session.Subject,
		}
		if err := tx.Create(&user).Error; err != nil {
			return err
		}
		return recordChange(tx, session.Subject, userAdded, userChange{Subject: subject, DisplayName: displayName, Email: email})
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

func (s *server) updateOwnNotifications(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	if s.saml == nil {
		http.Error(w, "No individual admin account for this session.", http.StatusNotFound)
		return
	}
	email, err := parseOptionalEmail(r.PostForm.Get("email"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var notify bool
	switch r.PostForm.Get("notify_moderation_digest") {
	case "on":
		notify = true
	case "":
		notify = false
	default:
		http.Error(w, "Invalid notification preference.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var user model.AdminUser
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("subject = ?", session.Subject).First(&user).Error; err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(user.Subject), []byte(session.Subject)) != 1 {
			return gorm.ErrRecordNotFound
		}
		if user.Email == email && user.NotifyModerationDigest == notify {
			return nil
		}
		beforeEmail, beforeDigest := user.Email, user.NotifyModerationDigest
		if err := tx.Model(&user).Updates(map[string]any{
			"email": email, "notify_moderation_digest": notify,
		}).Error; err != nil {
			return err
		}
		return recordChange(tx, session.Subject, userUpdated, userChange{
			Subject: user.Subject, DisplayName: user.DisplayName,
			BeforeEmail: beforeEmail, Email: email,
			BeforeDigest: &beforeDigest, AfterDigest: &notify,
		})
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "No individual admin account for this session.", http.StatusNotFound)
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
	var target model.AdminUser
	if err := s.db.WithContext(r.Context()).First(&target, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			http.Error(w, "User not found.", http.StatusNotFound)
			return
		}
		s.internalError(w, err)
		return
	}
	err = withSubjectLock(r.Context(), s.db, target.Subject, func(tx *gorm.DB) error {
		var user model.AdminUser
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, id).Error; err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(user.Subject), []byte(target.Subject)) != 1 {
			return gorm.ErrRecordNotFound
		}
		if subtle.ConstantTimeCompare([]byte(user.Subject), []byte(session.Subject)) == 1 {
			return errCannotRemoveSelf
		}
		if err := tx.Delete(&user).Error; err != nil {
			return err
		}
		if err := s.sessions.revokeSubject(tx, user.Subject); err != nil {
			return err
		}
		return recordChange(tx, session.Subject, userRemoved, userChange{Subject: user.Subject, DisplayName: user.DisplayName, Email: user.Email})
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
