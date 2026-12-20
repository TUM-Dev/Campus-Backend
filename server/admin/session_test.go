package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/crewjam/saml"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const testIdPEntityID = "https://idp.example/idp/shibboleth"

// samlModeHandler serves the admin with SAML sign-in through an IdP that is never contacted.
// It also returns a session policy equivalent to the handler's, for starting sessions directly.
func samlModeHandler(t *testing.T, db *gorm.DB, allowed ...string) (http.Handler, *sessionPolicy) {
	t.Helper()
	_, _, certPEM, keyPEM := generateTestCertAndKey(t, "admin.example")
	idp := &saml.EntityDescriptor{
		EntityID: testIdPEntityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{{
			SingleSignOnServices: []saml.Endpoint{{Binding: saml.HTTPRedirectBinding, Location: "https://idp.example/sso"}},
		}},
	}
	cfg := Config{
		BaseURL:         "https://admin.example",
		AllowedSubjects: allowed,
		SAML:            SAMLConfig{CertPEM: certPEM, KeyPEM: keyPEM, idpMetadata: idp},
	}
	handler, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	return handler, newSAMLSessions(db, testIdPEntityID)
}

// startSession signs subject in through policy and returns the session cookie and the stored session.
func startSession(t *testing.T, db *gorm.DB, policy *sessionPolicy, subject, displayName string) (*http.Cookie, model.AdminSession) {
	t.Helper()
	response := httptest.NewRecorder()
	require.NoError(t, policy.start(response, httptest.NewRequest(http.MethodGet, "https://admin.example/admin/login", nil), subject, displayName))
	cookie := findCookie(t, response, sessionCookie)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(cookie.Value)).Error)
	return cookie, session
}

// seedSession stores a session without going through start and returns its cookie.
func seedSession(t *testing.T, db *gorm.DB, issuer, subject string, expires time.Time) *http.Cookie {
	t.Helper()
	token := secret()
	require.NoError(t, db.Create(&model.AdminSession{
		TokenHash: digest(token), Issuer: issuer, Subject: subject, CSRFToken: secret(), ExpiresAt: expires.Unix(),
	}).Error)
	return &http.Cookie{Name: sessionCookie, Value: token}
}

func validateCookie(policy *sessionPolicy, cookie *http.Cookie) (model.AdminSession, string, *httptest.ResponseRecorder, error) {
	request := httptest.NewRequest(http.MethodGet, "https://admin.example/admin/", nil)
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	session, displayName, err := policy.validate(response, request)
	return session, displayName, response, err
}

func TestPasswordSessionIssuerIsStable(t *testing.T) {
	// Stored sessions carry this issuer; encoding it differently would sign out every password session.
	require.Equal(t, "password:7dde9f22fdf90b32", newPasswordSessions(nil, passwordHash(testPassword)).mode.issuer())
}

func TestPasswordSessions(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	policy := newPasswordSessions(db, passwordHash(testPassword))
	require.NoError(t, db.Create(&[]model.AdminUser{
		{Subject: "ada@tum.de"},
		{Subject: passwordSubject, DisplayName: "Allowlisted admin"},
	}).Error)

	t.Run("only the password subject can hold a session", func(t *testing.T) {
		response := httptest.NewRecorder()
		err := policy.start(response, httptest.NewRequest(http.MethodGet, "https://admin.example/admin/login", nil), "ada@tum.de", "Ada")
		require.ErrorIs(t, err, errSubjectRejected)
		require.Empty(t, response.Result().Cookies())
	})

	t.Run("the allowlist neither names nor revokes password sessions", func(t *testing.T) {
		cookie, _ := startSession(t, db, policy, passwordSubject, "")
		session, displayName, _, err := validateCookie(policy, cookie)
		require.NoError(t, err)
		require.Equal(t, passwordSubject, session.Subject)
		require.Empty(t, displayName)
		require.NoError(t, db.Delete(&model.AdminUser{}, "subject = ?", passwordSubject).Error)
		require.NoError(t, policy.revokeRejected(db, passwordSubject))
		_, _, _, err = validateCookie(policy, cookie)
		require.NoError(t, err)
	})
}

func TestSAMLSessions(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	policy := newSAMLSessions(db, testIdPEntityID)
	require.NoError(t, db.Create(&[]model.AdminUser{{Subject: "ada@tum.de", DisplayName: "Ada"}, {Subject: "grace@tum.de"}}).Error)
	loginRequest := func() *http.Request {
		return httptest.NewRequest(http.MethodPost, "https://admin.example/admin/saml/acs", nil)
	}
	storedUser := func(subject string) model.AdminUser {
		var user model.AdminUser
		require.NoError(t, db.First(&user, "subject = ?", subject).Error)
		return user
	}

	t.Run("subjects off the allowlist cannot start a session", func(t *testing.T) {
		for _, subject := range []string{"eve@tum.de", "ADA@tum.de", "ada@tum.de ", "", passwordSubject} {
			response := httptest.NewRecorder()
			require.ErrorIs(t, policy.start(response, loginRequest(), subject, "Eve"), errSubjectRejected, subject)
			require.Empty(t, response.Result().Cookies(), subject)
		}
		var count int64
		require.NoError(t, db.Model(&model.AdminSession{}).Count(&count).Error)
		require.Zero(t, count)
	})

	t.Run("an IdP session that already ended starts nothing", func(t *testing.T) {
		response := httptest.NewRecorder()
		err := policy.start(response, loginRequest(), "ada@tum.de", "Ada Lovelace", time.Now().Add(time.Hour), time.Now().Add(-time.Second))
		require.ErrorIs(t, err, errSessionExpired)
		require.Empty(t, response.Result().Cookies())
		require.Equal(t, "Ada", storedUser("ada@tum.de").DisplayName)
		require.False(t, storedUser("ada@tum.de").LastLoginAt.Valid)
	})

	response := httptest.NewRecorder()
	idpSessionEnd := time.Now().Add(10 * time.Minute)
	require.NoError(t, policy.start(response, loginRequest(), "ada@tum.de", "Ada Lovelace", idpSessionEnd, time.Now().Add(2*time.Hour)))
	cookie := findCookie(t, response, sessionCookie)

	t.Run("a session ends with the IdP session and shows the allowlisted name", func(t *testing.T) {
		require.True(t, cookie.Secure)
		require.True(t, cookie.HttpOnly)
		require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
		require.Equal(t, "/", cookie.Path)
		require.Empty(t, cookie.Domain)
		require.Greater(t, cookie.MaxAge, 0)
		require.LessOrEqual(t, cookie.MaxAge, 600)
		session, displayName, _, err := validateCookie(policy, cookie)
		require.NoError(t, err)
		require.Equal(t, testIdPEntityID, session.Issuer)
		require.Equal(t, "ada@tum.de", session.Subject)
		require.Equal(t, idpSessionEnd.Unix(), session.ExpiresAt)
		require.Equal(t, "Ada Lovelace", displayName)
		require.True(t, storedUser("ada@tum.de").LastLoginAt.Valid)

		require.NoError(t, db.Model(&model.AdminUser{}).Where("subject = ?", "ada@tum.de").Update("display_name", "Countess of Lovelace").Error)
		_, displayName, _, err = validateCookie(policy, cookie)
		require.NoError(t, err)
		require.Equal(t, "Countess of Lovelace", displayName)
	})

	t.Run("signing in without a reported name keeps the stored one", func(t *testing.T) {
		startSession(t, db, policy, "ada@tum.de", "")
		require.Equal(t, "Countess of Lovelace", storedUser("ada@tum.de").DisplayName)
	})

	t.Run("removing a subject from the allowlist revokes only its sessions", func(t *testing.T) {
		graceCookie, _ := startSession(t, db, policy, "grace@tum.de", "")
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Delete(&model.AdminUser{}, "subject = ?", "ada@tum.de").Error; err != nil {
				return err
			}
			return policy.revokeRejected(tx, "ada@tum.de")
		}))
		var remaining int64
		require.NoError(t, db.Model(&model.AdminSession{}).Where("subject = ?", "ada@tum.de").Count(&remaining).Error)
		require.Zero(t, remaining)
		_, _, response, err := validateCookie(policy, cookie)
		require.ErrorIs(t, err, errNoSession)
		require.Equal(t, -1, findCookie(t, response, sessionCookie).MaxAge)
		_, _, _, err = validateCookie(policy, graceCookie)
		require.NoError(t, err)
	})
}

func TestSAMLStartupRevokesSessionsOfRemovedSubjects(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	// The env allowlist is imported before the cleanup runs, so seeded subjects keep their sessions.
	kept := seedSession(t, db, testIdPEntityID, "root@tum.de", time.Now().Add(time.Hour))
	removed := seedSession(t, db, testIdPEntityID, "gone@tum.de", time.Now().Add(time.Hour))
	handler, _ := samlModeHandler(t, db, "root@tum.de")
	require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", digest(removed.Value)).Error, gorm.ErrRecordNotFound)
	require.Equal(t, http.StatusOK, adminRequest(handler, http.MethodGet, "/admin/users", nil, kept).Code)
}

// TestSessionRuleParity checks that requests and the startup cleanup accept exactly the same
// stored sessions, comparing issuers and subjects exactly despite the case-insensitive columns.
func TestSessionRuleParity(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	require.NoError(t, db.Create(&model.AdminUser{Subject: "ada@tum.de"}).Error)
	password := newPasswordSessions(db, passwordHash(testPassword))
	idp := newSAMLSessions(db, testIdPEntityID)
	passwordIssuer := password.mode.issuer()
	future, past := time.Now().Add(time.Hour), time.Now().Add(-time.Minute)
	stored := map[string]struct {
		issuer, subject string
		expires         time.Time
	}{
		"password":                       {passwordIssuer, passwordSubject, future},
		"password, expired":              {passwordIssuer, passwordSubject, past},
		"password, other subject":        {passwordIssuer, "ada@tum.de", future},
		"password, case variant subject": {passwordIssuer, "Admin", future},
		"password, case variant issuer":  {strings.ToUpper(passwordIssuer), passwordSubject, future},
		"other password":                 {newPasswordSessions(nil, passwordHash("another password")).mode.issuer(), passwordSubject, future},
		"SAML":                           {testIdPEntityID, "ada@tum.de", future},
		"SAML, expired":                  {testIdPEntityID, "ada@tum.de", past},
		"SAML, not allowlisted":          {testIdPEntityID, "eve@tum.de", future},
		"SAML, case variant subject":     {testIdPEntityID, "ADA@tum.de", future},
		"SAML, trailing space":           {testIdPEntityID, "ada@tum.de ", future},
		"SAML, case variant issuer":      {strings.ToUpper(testIdPEntityID), "ada@tum.de", future},
		"other IdP":                      {"https://other-idp.example/idp", "ada@tum.de", future},
	}
	seedAll := func(t *testing.T) map[string]*http.Cookie {
		require.NoError(t, db.Exec("DELETE FROM admin_sessions").Error)
		cookies := make(map[string]*http.Cookie, len(stored))
		for name, session := range stored {
			cookies[name] = seedSession(t, db, session.issuer, session.subject, session.expires)
		}
		return cookies
	}

	for mode, policy := range map[string]*sessionPolicy{"password": password, "SAML": idp} {
		t.Run(mode, func(t *testing.T) {
			var validated []string
			for name, cookie := range seedAll(t) {
				_, _, _, err := validateCookie(policy, cookie)
				switch {
				case err == nil:
					validated = append(validated, name)
				case strings.HasSuffix(name, "expired"):
					require.ErrorIs(t, err, errNoSession, name)
				default:
					require.ErrorIs(t, err, errSessionRevoked, name)
				}
			}
			require.Equal(t, []string{mode}, validated)

			cookies := seedAll(t)
			require.NoError(t, policy.revokeRejected(db))
			var kept []string
			for name, cookie := range cookies {
				var count int64
				require.NoError(t, db.Model(&model.AdminSession{}).Where("token_hash = ?", digest(cookie.Value)).Count(&count).Error)
				if count > 0 {
					kept = append(kept, name)
				}
			}
			require.Equal(t, []string{mode}, kept)
		})
	}
}

// TestSAMLSignInSerializesWithRemoval checks that a sign-in racing a removal of the same subject
// waits for the removal and is rejected, instead of storing a session the removal never saw.
func TestSAMLSignInSerializesWithRemoval(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	require.NoError(t, db.Create(&model.AdminUser{Subject: "ada@tum.de"}).Error)
	policy := newSAMLSessions(db, testIdPEntityID)

	removal := db.Begin()
	require.NoError(t, removal.Error)
	require.NoError(t, removal.Delete(&model.AdminUser{}, "subject = ?", "ada@tum.de").Error)
	signedIn := make(chan error, 1)
	go func() {
		request := httptest.NewRequest(http.MethodGet, "https://admin.example/admin/saml/acs", nil)
		signedIn <- policy.start(httptest.NewRecorder(), request, "ada@tum.de", "")
	}()
	// Give the sign-in time to reach the allowlist lookup while the removal is uncommitted.
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, policy.revokeRejected(removal, "ada@tum.de"))
	require.NoError(t, removal.Commit().Error)

	require.ErrorIs(t, <-signedIn, errSubjectRejected)
	var sessions int64
	require.NoError(t, db.Model(&model.AdminSession{}).Count(&sessions).Error)
	require.Zero(t, sessions)
}

// TestRevokeRejectedInBatches checks that the startup cleanup handles more sessions than fit in one batch.
func TestRevokeRejectedInBatches(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	require.NoError(t, db.Create(&model.AdminUser{Subject: "ada@tum.de"}).Error)
	policy := newSAMLSessions(db, testIdPEntityID)
	kept := seedSession(t, db, testIdPEntityID, "ada@tum.de", time.Now().Add(time.Hour))
	expires := time.Now().Add(time.Hour).Unix()
	rejected := make([]model.AdminSession, 2*revokeBatchSize+1)
	for i := range rejected {
		rejected[i] = model.AdminSession{TokenHash: digest(secret()), Issuer: testIdPEntityID, Subject: "eve@tum.de", CSRFToken: secret(), ExpiresAt: expires}
	}
	require.NoError(t, db.CreateInBatches(rejected, revokeBatchSize).Error)

	require.NoError(t, policy.revokeRejected(db))
	var remaining []model.AdminSession
	require.NoError(t, db.Find(&remaining).Error)
	require.Len(t, remaining, 1)
	require.Equal(t, digest(kept.Value), remaining[0].TokenHash)
}

func TestClubMemberAndDualRoleSessions(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, policy := samlModeHandler(t, db, "admin@tum.de")

	club := model.ClubAccount{Name: "TUM Robotics", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "club@tum.de", AddedBy: "admin@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "admin@tum.de", AddedBy: "admin@tum.de"}).Error)

	// Club-only user can hold a SAML session, is redirected from /admin/, and blocked from other /admin/* routes.
	clubCookie, _ := startSession(t, db, policy, "club@tum.de", "Club Lead")
	sess, display, _, err := validateCookie(policy, clubCookie)
	require.NoError(t, err)
	require.Equal(t, "Club Lead", display)
	require.False(t, sess.IsAdmin)
	require.Equal(t, []uint64{club.ID}, sess.ClubIDs)
	require.True(t, hasClub(sess, club.ID))

	dashResp := adminRequest(handler, http.MethodGet, "/admin/", nil, clubCookie)
	require.Equal(t, http.StatusSeeOther, dashResp.Code)
	require.Equal(t, "/clubs/", dashResp.Header().Get("Location"))
	usersResp := adminRequest(handler, http.MethodGet, "/admin/users", nil, clubCookie)
	require.Equal(t, http.StatusForbidden, usersResp.Code)

	// SAML email auto-fills once when empty and does not overwrite a manual value.
	_, err = policy.startWithEmail(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "https://admin.example/admin/login", nil), "admin@tum.de", "Admin", "auto@tum.de")
	require.NoError(t, err)
	var adminUser model.AdminUser
	require.NoError(t, db.First(&adminUser, "subject = ?", "admin@tum.de").Error)
	require.Equal(t, "auto@tum.de", adminUser.Email)

	_, err = policy.startWithEmail(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "https://admin.example/admin/login", nil), "admin@tum.de", "Admin", "other@tum.de")
	require.NoError(t, err)
	require.NoError(t, db.First(&adminUser, "subject = ?", "admin@tum.de").Error)
	require.Equal(t, "auto@tum.de", adminUser.Email)

	// Removing club membership revokes the club-only session but preserves a dual admin+club session.
	dualCookie, _ := startSession(t, db, policy, "admin@tum.de", "Admin")
	require.NoError(t, db.Delete(&model.ClubMember{}, "subject IN ?", []string{"club@tum.de", "admin@tum.de"}).Error)
	require.NoError(t, policy.revokeRejected(db, "club@tum.de", "admin@tum.de"))
	_, _, _, err = validateCookie(policy, clubCookie)
	require.ErrorIs(t, err, errNoSession)
	dualSess, _, _, err := validateCookie(policy, dualCookie)
	require.NoError(t, err)
	require.True(t, dualSess.IsAdmin)
	require.Empty(t, dualSess.ClubIDs)
}
