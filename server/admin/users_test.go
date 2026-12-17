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
	"github.com/crewjam/saml"
	"github.com/stretchr/testify/require"
)

func TestAdminUsersManagement(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	_, _, spCertPEM, spKeyPEM := generateTestCertAndKey(t, "admin.example")
	fakeIdP := newFakeSAMLIdP(t)

	cfg := Config{
		BaseURL:         "https://admin.example",
		AllowedSubjects: []string{"root@tum.de"},
		SAML: SAMLConfig{
			CertPEM:     spCertPEM,
			KeyPEM:      spKeyPEM,
			idpMetadata: fakeIdP.metadata,
		},
	}
	handler, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	rootCookie, rootSession := samlSignIn(t, db, handler, fakeIdP, "root@tum.de")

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

	// 3. Add a user via the admin interface.
	addResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":         {rootSession.CSRFToken},
		"subject":      {"ab12cde@tum.de"},
		"display_name": {"Initial Name"},
	}, rootCookie)
	require.Equal(t, http.StatusSeeOther, addResp.Code, addResp.Body.String())
	require.Equal(t, "/admin/users", addResp.Header().Get("Location"))

	// Duplicate subject returns 409 Conflict.
	dupResp := adminRequest(handler, http.MethodPost, "/admin/users", url.Values{
		"csrf":    {rootSession.CSRFToken},
		"subject": {"ab12cde@tum.de"},
	}, rootCookie)
	require.Equal(t, http.StatusConflict, dupResp.Code)

	// 4. Newly added user can sign in via SAML and their display name is updated from SAML.
	samlSessionCookie, samlSession := samlSignIn(t, db, handler, fakeIdP, "ab12cde@tum.de",
		saml.Attribute{
			FriendlyName: "givenName",
			Name:         oidGivenName,
			NameFormat:   samlAttrNameFormat,
			Values:       []saml.AttributeValue{{Type: "xs:string", Value: "Erika"}},
		},
		saml.Attribute{
			FriendlyName: "sn",
			Name:         oidSurname,
			NameFormat:   samlAttrNameFormat,
			Values:       []saml.AttributeValue{{Type: "xs:string", Value: "Musterfrau"}},
		},
	)

	var user model.AdminUser
	require.NoError(t, db.First(&user, "subject = ?", "ab12cde@tum.de").Error)
	require.Equal(t, "Erika Musterfrau", user.DisplayName)
	require.True(t, user.LastLoginAt.Valid)

	// 5. User cannot remove their own account.
	selfDelResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/admin/users/%d/delete", user.ID), url.Values{
		"csrf": {samlSession.CSRFToken},
	}, samlSessionCookie)
	require.Equal(t, http.StatusConflict, selfDelResp.Code)

	// 6. Users page shows the user's SAML name and subject.
	usersPageResp := adminRequest(handler, http.MethodGet, "/admin/users", nil, samlSessionCookie)
	require.Equal(t, http.StatusOK, usersPageResp.Code)
	require.Contains(t, usersPageResp.Body.String(), "Erika Musterfrau")
	require.Contains(t, usersPageResp.Body.String(), "ab12cde@tum.de")
	require.Contains(t, usersPageResp.Body.String(), "Current session")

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

	// Audit history records the removal.
	auditAfterDel := adminRequest(handler, http.MethodGet, "/admin/audit", nil, rootCookie)
	require.Equal(t, http.StatusOK, auditAfterDel.Code)
	require.Contains(t, auditAfterDel.Body.String(), "Admin user removed")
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
