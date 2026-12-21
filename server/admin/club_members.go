package admin

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"gorm.io/gorm"
)

type clubMembersPage struct {
	clubPage
	Members []model.ClubMember
	Notice  string
}

func (s *server) clubMembers(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, clubs, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	var members []model.ClubMember
	if err := s.db.WithContext(r.Context()).
		Where("club_id = ?", club.ID).
		Order("created_at ASC, id ASC").
		Find(&members).Error; err != nil {
		s.internalError(w, err)
		return
	}
	var notice string
	switch {
	case r.URL.Query().Get("added") == "1":
		notice = "Member added. They can now sign in with TUM Login."
	case r.URL.Query().Get("removed") == "1":
		notice = "Member removed."
	}
	s.render(w, "club-members", clubMembersPage{
		clubPage: s.newClubPage(club.Name+" members", "members", session, club, clubs),
		Members:  members,
		Notice:   notice,
	})
}

func (s *server) clubAddMember(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	subject, displayName, err := parseClubMemberForm(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.insertClubMember(r.Context(), club.ID, session.Subject, subject, displayName, true)
	switch {
	case errors.Is(err, errClubAccessDenied):
		http.Error(w, "Club access denied.", http.StatusForbidden)
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Club not found.", http.StatusNotFound)
	case errors.Is(err, errDuplicateClubMember):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/%d/members?added=1", club.ID), http.StatusSeeOther)
	}
}

func (s *server) clubDeleteMember(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	club, _, ok := s.resolveClub(w, r, session)
	if !ok {
		return
	}
	memberID, err := strconv.ParseUint(r.PathValue("memberID"), 10, 64)
	if err != nil || memberID == 0 {
		http.Error(w, "Invalid member ID.", http.StatusBadRequest)
		return
	}
	err = s.removeClubMember(r.Context(), club.ID, memberID, session.Subject, true, true)
	switch {
	case errors.Is(err, errClubAccessDenied):
		http.Error(w, "Club access denied.", http.StatusForbidden)
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Member not found.", http.StatusNotFound)
	case errors.Is(err, errCannotRemoveSelf):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/%d/members?removed=1", club.ID), http.StatusSeeOther)
	}
}
