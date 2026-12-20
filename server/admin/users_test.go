package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/stretchr/testify/require"
)

func TestAdminUsersManagement(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "root@tum.de")

	rootCookie, rootSession := startSession(t, db, sessions, "root@tum.de", "")

	// 1. The seeded admin is listed.
	listResp := adminRequest(handler, http.MethodGet, "/admin/users", nil, rootCookie)
	require.Equal(t, http.StatusOK, listResp.Code)
	require.Contains(t, listResp.Body.String(), "root@tum.de")

	// 2. Rejects invalid subject (whitespace / empty).
	badResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":    {rootSession.CSRFToken},
		"subject": {"has space@tum.de"},
	}, rootCookie)
	require.Equal(t, http.StatusBadRequest, badResp.Code)

	// 3. Add a user via the admin interface with optional email.
	addResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":         {rootSession.CSRFToken},
		"subject":      {"ab12cde@tum.de"},
		"display_name": {"Initial Name"},
		"email":        {"erika@tum.de"},
	}, rootCookie)
	require.Equal(t, http.StatusSeeOther, addResp.Code, addResp.Body.String())
	require.Equal(t, "/admin/users", addResp.Header().Get("Location"))

	badEmailResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":    {rootSession.CSRFToken},
		"subject": {"bad@tum.de"},
		"email":   {"not-an-email"},
	}, rootCookie)
	require.Equal(t, http.StatusBadRequest, badEmailResp.Code)

	// Duplicate subject returns 409 Conflict.
	dupResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":    {rootSession.CSRFToken},
		"subject": {"ab12cde@tum.de"},
	}, rootCookie)
	require.Equal(t, http.StatusConflict, dupResp.Code)

	// 4. Newly added user can sign in and the name the IdP reports replaces the entered one.
	samlSessionCookie, samlSession := startSession(t, db, sessions, "ab12cde@tum.de", "Erika Musterfrau")

	var user model.AdminUser
	require.NoError(t, db.First(&user, "subject = ?", "ab12cde@tum.de").Error)
	require.Equal(t, "Erika Musterfrau", user.DisplayName)
	require.True(t, user.LastLoginAt.Valid)

	// 5. User cannot remove their own account.
	selfDelResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/users/%d/delete", user.ID), url.Values{
		"csrf": {samlSession.CSRFToken},
	}, samlSessionCookie)
	require.Equal(t, http.StatusConflict, selfDelResp.Code)

	// 6. Users page shows the user's SAML name, subject, and digest preference; user can deactivate digest reception.
	usersPageResp := adminRequest(handler, http.MethodGet, "/admin/users", nil, samlSessionCookie)
	require.Equal(t, http.StatusOK, usersPageResp.Code)
	require.Contains(t, usersPageResp.Body.String(), "Erika Musterfrau")
	require.Contains(t, usersPageResp.Body.String(), "ab12cde@tum.de")
	require.Contains(t, usersPageResp.Body.String(), "Current session")
	require.Contains(t, usersPageResp.Body.String(), "Digest on")

	prefResp := adminRequest(handler, http.MethodPost, "/admin/users/me/notifications", url.Values{
		"csrf":  {samlSession.CSRFToken},
		"email": {"erika.new@tum.de"},
	}, samlSessionCookie)
	require.Equal(t, http.StatusSeeOther, prefResp.Code, prefResp.Body.String())
	require.NoError(t, db.First(&user, "subject = ?", "ab12cde@tum.de").Error)
	require.Equal(t, "erika.new@tum.de", user.Email)
	require.False(t, user.NotifyModerationDigest)

	prefPage := adminRequest(handler, http.MethodGet, "/admin/users", nil, samlSessionCookie)
	require.Contains(t, prefPage.Body.String(), "Digest off")

	// 7. SAML user adds a second user; audit page shows their DisplayName alongside their subject.
	addSecond := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":    {samlSession.CSRFToken},
		"subject": {"cd34efg@tum.de"},
	}, samlSessionCookie)
	require.Equal(t, http.StatusSeeOther, addSecond.Code)

	auditResp := adminRequest(handler, http.MethodGet, "/admin/audit", nil, rootCookie)
	require.Equal(t, http.StatusOK, auditResp.Code)
	require.Contains(t, auditResp.Body.String(), "Admin user added")
	require.Contains(t, auditResp.Body.String(), "Erika Musterfrau")
	require.Contains(t, auditResp.Body.String(), "cd34efg@tum.de")

	// 8. Removing the SAML user via another admin immediately revokes their SAML session.
	delResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/users/%d/delete", user.ID), url.Values{
		"csrf": {rootSession.CSRFToken},
	}, rootCookie)
	require.Equal(t, http.StatusSeeOther, delResp.Code, delResp.Body.String())

	afterDelResp := adminRequest(handler, http.MethodGet, "/admin/", nil, samlSessionCookie)
	require.Equal(t, http.StatusSeeOther, afterDelResp.Code)
	require.Equal(t, "/admin/login", afterDelResp.Header().Get("Location"))

	// Audit history records the removal including the admin's email address.
	auditAfterDel := adminRequest(handler, http.MethodGet, "/admin/audit", nil, rootCookie)
	require.Equal(t, http.StatusOK, auditAfterDel.Code)
	require.Contains(t, auditAfterDel.Body.String(), "Admin user removed")
	require.Contains(t, auditAfterDel.Body.String(), "erika.new@tum.de")
}

func TestDeleteDualRoleAdminRevokesSession(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "root@tum.de")
	rootCookie, rootSession := startSession(t, db, sessions, "root@tum.de", "Root")

	club := model.ClubAccount{Name: "TUM Robotics", AddedBy: "root@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	dualUser := model.AdminUser{Subject: "dual@tum.de", Email: "dual@tum.de", NotifyModerationDigest: true, AddedBy: "root@tum.de"}
	require.NoError(t, db.Create(&dualUser).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "dual@tum.de", AddedBy: "root@tum.de"}).Error)

	dualCookie, _ := startSession(t, db, sessions, "dual@tum.de", "Dual")

	delResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/users/%d/delete", dualUser.ID), url.Values{
		"csrf": {rootSession.CSRFToken},
	}, rootCookie)
	require.Equal(t, http.StatusSeeOther, delResp.Code, delResp.Body.String())

	_, _, _, err := validateCookie(sessions, dualCookie)
	require.ErrorIs(t, err, errNoSession)

	// Re-adding admin access before cookie expiry must not revive the revoked cookie.
	reAddResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":    {rootSession.CSRFToken},
		"subject": {"dual@tum.de"},
	}, rootCookie)
	require.Equal(t, http.StatusSeeOther, reAddResp.Code, reAddResp.Body.String())

	_, _, _, err = validateCookie(sessions, dualCookie)
	require.ErrorIs(t, err, errNoSession)
	afterReAdd := adminRequest(handler, http.MethodGet, "/admin/", nil, dualCookie)
	require.Equal(t, http.StatusSeeOther, afterReAdd.Code)
	require.Equal(t, "/admin/login", afterReAdd.Header().Get("Location"))
}

func TestSeedAllowedSubjectsOnlyWhenEmpty(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := Config{
		BaseURL:         "https://admin.example",
		PasswordSHA256:  passwordHash(testPassword),
		AllowedSubjects: []string{"first@tum.de", "second@tum.de", "first@tum.de"},
	}
	_, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	var users []model.AdminUser
	require.NoError(t, db.Order("subject ASC").Find(&users).Error)
	require.Len(t, users, 2)
	require.Equal(t, "first@tum.de", users[0].Subject)
	require.Equal(t, "env", users[0].AddedBy)
	require.Equal(t, "second@tum.de", users[1].Subject)

	// Remove second@tum.de and restart with the same env var: it must NOT be re-added.
	require.NoError(t, db.Delete(&model.AdminUser{}, "subject = ?", "second@tum.de").Error)
	_, err = New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	users = nil
	require.NoError(t, db.Order("subject ASC").Find(&users).Error)
	require.Len(t, users, 1)
	require.Equal(t, "first@tum.de", users[0].Subject)
}
