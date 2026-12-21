package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/stretchr/testify/require"
)

func TestClubPortalMembersManagementAndIsolation(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, _ := startSession(t, db, sessions, "admin@tum.de", "Admin")

	clubA := model.ClubAccount{Name: "Club Alpha", AddedBy: "admin@tum.de"}
	clubB := model.ClubAccount{Name: "Club Beta", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&clubB).Error)

	alphaMember := model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de", DisplayName: "Alpha Lead", AddedBy: "admin@tum.de"}
	betaMember := model.ClubMember{ClubID: clubB.ID, Subject: "beta@tum.de", DisplayName: "Beta Lead", AddedBy: "admin@tum.de"}
	multiMemberA := model.ClubMember{ClubID: clubA.ID, Subject: "both@tum.de", DisplayName: "Both User", AddedBy: "admin@tum.de"}
	multiMemberB := model.ClubMember{ClubID: clubB.ID, Subject: "both@tum.de", DisplayName: "Both User", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&alphaMember).Error)
	require.NoError(t, db.Create(&betaMember).Error)
	require.NoError(t, db.Create(&multiMemberA).Error)
	require.NoError(t, db.Create(&multiMemberB).Error)

	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha Lead")
	bothCookie, _ := startSession(t, db, sessions, "both@tum.de", "Both User")

	// Members page renders nav link, list, Current session badge, Remove button for other members, and Invite form.
	page := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members", clubA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, page.Code)
	body := page.Body.String()
	require.Contains(t, body, fmt.Sprintf(`href="/%d/members" aria-current="page"`, clubA.ID))
	require.Contains(t, body, "Alpha Lead")
	require.Contains(t, body, "both@tum.de")
	require.Contains(t, body, "Current session")
	require.Contains(t, body, fmt.Sprintf(`action="/%d/members/%d/delete"`, clubA.ID, multiMemberA.ID))
	require.NotContains(t, body, fmt.Sprintf(`action="/%d/members/%d/delete"`, clubA.ID, alphaMember.ID))
	require.Contains(t, body, "Invite member")
	require.NotContains(t, body, "beta@tum.de")

	// Strict cross-club isolation.
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members", clubB.ID), nil, alphaCookie).Code)
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members", clubB.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "subject": {"intruder@tum.de"},
	}, alphaCookie).Code)
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", clubB.ID, betaMember.ID), url.Values{
		"csrf": {alphaSess.CSRFToken},
	}, alphaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", clubA.ID, betaMember.ID), url.Values{
		"csrf": {alphaSess.CSRFToken},
	}, alphaCookie).Code)

	// Input validation.
	for _, tc := range []struct {
		subject     string
		displayName string
	}{
		{"", "Empty"},
		{"   ", "Spaces"},
		{"bad subject", "Space in subject"},
		{"bad\tsubject", "Tab in subject"},
		{strings.Repeat("a", 256), "Too long subject"},
		{"ok12abc", strings.Repeat("b", 256)},
	} {
		resp := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members", clubA.ID), url.Values{
			"csrf": {alphaSess.CSRFToken}, "subject": {tc.subject}, "display_name": {tc.displayName},
		}, alphaCookie)
		require.Equal(t, http.StatusBadRequest, resp.Code, tc.displayName)
	}

	// Invite new member: immediate access, added_by set, duplicate rejected.
	inviteResp := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members", clubA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "subject": {"new12ab"}, "display_name": {"New Member"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, inviteResp.Code, inviteResp.Body.String())
	require.Equal(t, fmt.Sprintf("/%d/members?added=1", clubA.ID), inviteResp.Header().Get("Location"))

	addedPage := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members?added=1", clubA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, addedPage.Code)
	require.Contains(t, addedPage.Body.String(), "Member added. They can now sign in with TUM Login.")

	var invited model.ClubMember
	require.NoError(t, db.First(&invited, "club_id = ? AND subject = ?", clubA.ID, "new12ab").Error)
	require.Equal(t, "alpha@tum.de", invited.AddedBy)
	require.Equal(t, "New Member", invited.DisplayName)

	dupResp := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members", clubA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken}, "subject": {"new12ab"}, "display_name": {"Again"},
	}, alphaCookie)
	require.Equal(t, http.StatusConflict, dupResp.Code)

	invitedCookie, _ := startSession(t, db, sessions, "new12ab", "New Member")
	require.Equal(t, http.StatusOK, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members", clubA.ID), nil, invitedCookie).Code)
	require.Equal(t, http.StatusOK, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events", clubA.ID), nil, invitedCookie).Code)

	// Self-removal is rejected with 409 and preserves member + session.
	selfDel := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", clubA.ID, alphaMember.ID), url.Values{
		"csrf": {alphaSess.CSRFToken},
	}, alphaCookie)
	require.Equal(t, http.StatusConflict, selfDel.Code)
	var selfCount int64
	require.NoError(t, db.Model(&model.ClubMember{}).Where("id = ?", alphaMember.ID).Count(&selfCount).Error)
	require.EqualValues(t, 1, selfCount)
	_, _, _, err := validateCookie(sessions, alphaCookie)
	require.NoError(t, err)

	// Removing solo member revokes their session immediately.
	remSolo := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", clubA.ID, invited.ID), url.Values{
		"csrf": {alphaSess.CSRFToken},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, remSolo.Code, remSolo.Body.String())
	require.Equal(t, fmt.Sprintf("/%d/members?removed=1", clubA.ID), remSolo.Header().Get("Location"))
	removedPage := clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members?removed=1", clubA.ID), nil, alphaCookie)
	require.Equal(t, http.StatusOK, removedPage.Code)
	require.Contains(t, removedPage.Body.String(), "Member removed.")
	_, _, _, err = validateCookie(sessions, invitedCookie)
	require.ErrorIs(t, err, errNoSession)

	// Removing multi-club member from Club A keeps their session for Club B while revoking Club A access.
	remMulti := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", clubA.ID, multiMemberA.ID), url.Values{
		"csrf": {alphaSess.CSRFToken},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, remMulti.Code, remMulti.Body.String())
	bothSess, _, _, err := validateCookie(sessions, bothCookie)
	require.NoError(t, err)
	require.Equal(t, []uint64{clubB.ID}, bothSess.ClubIDs)
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members", clubA.ID), nil, bothCookie).Code)
	require.Equal(t, http.StatusOK, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/members", clubB.ID), nil, bothCookie).Code)

	// Admin audit history records both actions attributed to the club member with resolved display name.
	auditResp := adminRequest(handler, http.MethodGet, "/audit?kind=club", nil, adminCookie)
	require.Equal(t, http.StatusOK, auditResp.Code)
	auditBody := auditResp.Body.String()
	require.Contains(t, auditBody, "Club member allowlisted")
	require.Contains(t, auditBody, "Club member removed")
	require.Contains(t, auditBody, "Alpha Lead")
	require.Contains(t, auditBody, "alpha@tum.de")
	require.Contains(t, auditBody, "new12ab")
	require.Contains(t, auditBody, "both@tum.de")
}

func TestClubPortalMembersConcurrency(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")

	club := model.ClubAccount{Name: "Race Club", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)

	// 1. Concurrent duplicate invites -> 303 and 409, one row.
	alice := model.ClubMember{ClubID: club.ID, Subject: "alice@tum.de", DisplayName: "Alice", AddedBy: "admin@tum.de"}
	bob := model.ClubMember{ClubID: club.ID, Subject: "bob@tum.de", DisplayName: "Bob", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&alice).Error)
	require.NoError(t, db.Create(&bob).Error)

	aliceCookie, aliceSess := startSession(t, db, sessions, "alice@tum.de", "Alice")
	bobCookie, bobSess := startSession(t, db, sessions, "bob@tum.de", "Bob")

	start := make(chan struct{})
	codes := make([]int, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		codes[0] = clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members", club.ID), url.Values{
			"csrf": {aliceSess.CSRFToken}, "subject": {"dup12ab"},
		}, aliceCookie).Code
	}()
	go func() {
		defer wg.Done()
		<-start
		codes[1] = clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members", club.ID), url.Values{
			"csrf": {bobSess.CSRFToken}, "subject": {"dup12ab"},
		}, bobCookie).Code
	}()
	close(start)
	wg.Wait()
	slices.Sort(codes)
	require.Equal(t, []int{http.StatusSeeOther, http.StatusConflict}, codes)
	var dupCount int64
	require.NoError(t, db.Model(&model.ClubMember{}).Where("club_id = ? AND subject = ?", club.ID, "dup12ab").Count(&dupCount).Error)
	require.EqualValues(t, 1, dupCount)

	// Remove extra member so only Alice and Bob remain.
	require.NoError(t, db.Where("club_id = ? AND subject = ?", club.ID, "dup12ab").Delete(&model.ClubMember{}).Error)

	// 2. Concurrent mutual removal -> one 303 and one 403, leaving 1 member and 0 sessions for removed member.
	start = make(chan struct{})
	codes = make([]int, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		codes[0] = clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", club.ID, bob.ID), url.Values{
			"csrf": {aliceSess.CSRFToken},
		}, aliceCookie).Code
	}()
	go func() {
		defer wg.Done()
		<-start
		codes[1] = clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", club.ID, alice.ID), url.Values{
			"csrf": {bobSess.CSRFToken},
		}, bobCookie).Code
	}()
	close(start)
	wg.Wait()
	slices.Sort(codes)
	require.Equal(t, http.StatusSeeOther, codes[0])
	require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, codes[1])

	var remaining []model.ClubMember
	require.NoError(t, db.Where("club_id = ?", club.ID).Find(&remaining).Error)
	require.Len(t, remaining, 1)
	removedSubj := "bob@tum.de"
	if remaining[0].Subject == "bob@tum.de" {
		removedSubj = "alice@tum.de"
	}
	var sessCount int64
	require.NoError(t, db.Model(&model.AdminSession{}).Where("subject = ?", removedSubj).Count(&sessCount).Error)
	require.Zero(t, sessCount)

	// 3. Sign-in racing club-portal removal leaves zero active sessions for the removed solo member.
	actorSubj := remaining[0].Subject
	actorCookie, actorSess := startSession(t, db, sessions, actorSubj, "Survivor")
	for i := range 5 {
		subj := fmt.Sprintf("club-race-%d@tum.de", i)
		member := model.ClubMember{ClubID: club.ID, Subject: subj, AddedBy: actorSubj}
		require.NoError(t, db.Create(&member).Error)
		start = make(chan struct{})
		var delCode int
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			delCode = clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/members/%d/delete", club.ID, member.ID), url.Values{
				"csrf": {actorSess.CSRFToken},
			}, actorCookie).Code
		}()
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodGet, "https://clubs.example/saml/acs", nil)
			_ = sessions.start(httptest.NewRecorder(), req, subj, "Race")
		}()
		close(start)
		wg.Wait()
		require.Equal(t, http.StatusSeeOther, delCode)
		var count int64
		require.NoError(t, db.Model(&model.AdminSession{}).Where("subject = ?", subj).Count(&count).Error)
		require.Zero(t, count, "iteration %d left unrevoked session", i)
	}
}
