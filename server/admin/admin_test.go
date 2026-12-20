package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const testPassword = "correct horse battery staple, but longer and random"

func passwordHash(password string) string {
	hash := sha256.Sum256([]byte(password))
	return hex.EncodeToString(hash[:])
}

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{BaseURL: "https://admin.example", ClubsBaseURL: "https://clubs.example", PasswordSHA256: passwordHash(testPassword)}
}

func hostRequest(handler http.Handler, origin, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func adminRequest(handler http.Handler, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	return hostRequest(handler, "https://admin.example", method, path, form, cookie)
}

func clubsRequest(handler http.Handler, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	return hostRequest(handler, "https://clubs.example", method, path, form, cookie)
}

func findCookie(t *testing.T, response *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("missing cookie %s", name)
	return nil
}

func requireNoSession(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	for _, cookie := range response.Result().Cookies() {
		require.NotEqual(t, sessionCookie, cookie.Name)
	}
}

// signIn logs in through the configured login method and returns the session cookie and row.
func signIn(t *testing.T, db *gorm.DB, handler http.Handler, _ Config) (*http.Cookie, model.AdminSession) {
	t.Helper()
	response := adminRequest(handler, http.MethodPost, "/login", url.Values{"password": {testPassword}}, nil)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	cookie := findCookie(t, response, sessionCookie)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(cookie.Value)).Error)
	return cookie, session
}

func TestAdminPasswordLogin(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	page := adminRequest(handler, http.MethodGet, "/login", nil, nil)
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), `type="password"`)

	t.Run("wrong passwords fail closed", func(t *testing.T) {
		for _, password := range []string{"", "wrong", strings.ToUpper(testPassword), testPassword + " ", passwordHash(testPassword)} {
			response := adminRequest(handler, http.MethodPost, "/login", url.Values{"password": {password}}, nil)
			require.Equal(t, http.StatusUnauthorized, response.Code)
			require.Contains(t, response.Body.String(), "Incorrect password.")
			requireNoSession(t, response)
		}
	})
	t.Run("cross-origin and oversized logins are rejected", func(t *testing.T) {
		for _, badOrigin := range []string{"https://evil.example", cfg.ClubsBaseURL} {
			request := httptest.NewRequest(http.MethodPost, "https://admin.example/login", strings.NewReader(url.Values{"password": {testPassword}}.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Origin", badOrigin)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, http.StatusForbidden, response.Code, badOrigin)
			requireNoSession(t, response)
		}
		oversized := adminRequest(handler, http.MethodPost, "/login", url.Values{"password": {strings.Repeat("a", 8<<10)}}, nil)
		require.Equal(t, http.StatusBadRequest, oversized.Code)
		requireNoSession(t, oversized)
	})

	t.Run("same-origin logins are accepted", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "https://admin.example/login", strings.NewReader(url.Values{"password": {testPassword}}.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", cfg.BaseURL)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
		require.Equal(t, "/", response.Header().Get("Location"))
		findCookie(t, response, sessionCookie)
	})

	cookie, session := signIn(t, db, handler, cfg)
	require.True(t, cookie.Secure)
	require.True(t, cookie.HttpOnly)
	require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	require.Equal(t, "/", cookie.Path)
	require.Empty(t, cookie.Domain)
	require.Greater(t, cookie.MaxAge, 0)
	require.LessOrEqual(t, cookie.MaxAge, 3600)
	require.NotEqual(t, cookie.Value, session.TokenHash)
	require.Equal(t, passwordSubject, session.Subject)
	require.NotContains(t, session.Issuer, cfg.PasswordSHA256)

	t.Run("signing in again replaces the browser's previous session", func(t *testing.T) {
		response := adminRequest(handler, http.MethodPost, "/login", url.Values{"password": {testPassword}}, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
	})
}

func TestAdminSessionsAndReadOnlyPages(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	jobs := cron.New(db)
	handler, err := newHandler(db, jobs, "test-build", cfg)
	require.NoError(t, err)
	groupImage := model.File{Name: "group logo.png", Path: "student_club/", Downloaded: null.BoolFrom(true)}
	pendingImage := model.File{Name: "pending.png", Path: "student_club/", Downloaded: null.BoolFrom(false)}
	councilImage := model.File{Name: "council.svg", Path: "student_council/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&groupImage).Error)
	require.NoError(t, db.Create(&pendingImage).Error)
	require.NoError(t, db.Create(&councilImage).Error)
	groupCollection := model.StudentClubCollection{Name: "University initiatives", Language: "English"}
	councilCollection := model.StudentCouncilCollection{Name: "Fachschaften", Language: "English"}
	require.NoError(t, db.Create(&groupCollection).Error)
	require.NoError(t, db.Create(&councilCollection).Error)
	require.NoError(t, db.Omit("Image", "StudentClubCollection").Create(&[]model.StudentClub{
		{Name: "Club <script>", Language: "English", ImageID: null.IntFrom(groupImage.File), ImageCaption: null.StringFrom("Credit <photo>"), StudentClubCollectionID: groupCollection.ID},
		{Name: "Missing image club", Language: "English", StudentClubCollectionID: groupCollection.ID},
		{Name: "Pending image club", Language: "English", ImageID: null.IntFrom(pendingImage.File), StudentClubCollectionID: groupCollection.ID},
	}).Error)
	council := model.StudentCouncil{
		Name: "Engineering council", Language: "English", Description: null.StringFrom("Council description"),
		LinkUrl: null.StringFrom("https://example.com/council"), ImageID: null.IntFrom(councilImage.File),
		ImageCaption: null.StringFrom("Council image credit"), StudentCouncilCollectionID: councilCollection.ID,
	}
	require.NoError(t, db.Omit("Image", "StudentCouncilCollection").Create(&council).Error)

	t.Run("identity headers do not authenticate", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://admin.example/", nil)
		req.Header.Set("Remote-User", "admin")
		req.Header.Set("X-Device-Id", "admin")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		require.Equal(t, http.StatusSeeOther, response.Code)
		require.Equal(t, "/login", response.Header().Get("Location"))
		require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
		require.Contains(t, response.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
		require.Equal(t, "same-origin", response.Header().Get("Referrer-Policy"))
	})

	t.Run("unknown host returns 404", func(t *testing.T) {
		for _, path := range []string{"/", "/login", "/admin/", "/clubs/"} {
			require.Equal(t, http.StatusNotFound, hostRequest(handler, "https://api.example", http.MethodGet, path, nil, nil).Code, path)
		}
	})

	cookie, session := signIn(t, db, handler, cfg)

	t.Run("dashboard and escaped read-only pages", func(t *testing.T) {
		for _, path := range []string{"/", "/groups", "/councils"} {
			response := adminRequest(handler, http.MethodGet, path, nil, cookie)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		}
		require.Contains(t, adminRequest(handler, http.MethodGet, "/", nil, cookie).Body.String(), "test-build")
		require.Equal(t, http.StatusMethodNotAllowed, adminRequest(handler, http.MethodPost, "/groups", nil, cookie).Code)
		require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/groups?page=-1", nil, cookie).Code)
	})
	t.Run("directory displays downloaded images and councils without leaking remote URLs", func(t *testing.T) {
		groups := adminRequest(handler, http.MethodGet, "/groups", nil, cookie)
		require.Contains(t, groups.Body.String(), `src="/files/student_club/group%20logo.png"`)
		require.Contains(t, groups.Body.String(), `alt="Club &lt;script&gt;"`)
		require.Contains(t, groups.Body.String(), "Credit &lt;photo&gt;")
		require.Contains(t, groups.Body.String(), "No image")
		require.NotContains(t, groups.Body.String(), "pending.png")
		require.Contains(t, groups.Body.String(), `href="/councils"`)
		require.Contains(t, groups.Header().Get("Content-Security-Policy"), "img-src 'self'")
		councils := adminRequest(handler, http.MethodGet, "/councils", nil, cookie)
		require.Contains(t, councils.Body.String(), "Engineering council")
		require.Contains(t, councils.Body.String(), "Fachschaften")
		require.Contains(t, councils.Body.String(), "Council description")
		require.Contains(t, councils.Body.String(), `src="/files/student_council/council.svg"`)
		require.Contains(t, councils.Body.String(), "Council image credit")
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/councils", nil, nil).Code)
		require.Equal(t, http.StatusMethodNotAllowed, adminRequest(handler, http.MethodPost, "/councils", nil, cookie).Code)
		require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/councils?page=-1", nil, cookie).Code)
	})
	t.Run("council pagination is independent of clubs", func(t *testing.T) {
		var extra []model.StudentCouncil
		for i := range pageSize {
			extra = append(extra, model.StudentCouncil{Name: fmt.Sprintf("Z council %02d", i), Language: "English", StudentCouncilCollectionID: councilCollection.ID})
		}
		require.NoError(t, db.Omit("Image", "StudentCouncilCollection").Create(&extra).Error)
		first := adminRequest(handler, http.MethodGet, "/councils", nil, cookie)
		require.Contains(t, first.Body.String(), `href="?page=2"`)
		second := adminRequest(handler, http.MethodGet, "/councils?page=2", nil, cookie)
		require.Equal(t, http.StatusOK, second.Code)
		require.Contains(t, second.Body.String(), "Z council 49")
		require.NotContains(t, second.Body.String(), "Engineering council")
		groups := adminRequest(handler, http.MethodGet, "/groups", nil, cookie)
		require.NotContains(t, groups.Body.String(), `href="?page=2"`)
	})
	t.Run("expired sessions cannot view admin data", func(t *testing.T) {
		require.NoError(t, db.Model(&session).UpdateColumn("expires_at", time.Now().Add(-time.Minute).Unix()).Error)
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/", nil, cookie).Code)
		require.NoError(t, db.Model(&session).UpdateColumn("expires_at", time.Now().Add(time.Hour).Unix()).Error)
	})
	t.Run("logout requires CSRF and revokes the database session", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodPost, "/logout", url.Values{"csrf": {"wrong"}}, cookie).Code)
		request := httptest.NewRequest(http.MethodPost, "https://admin.example/logout", strings.NewReader(url.Values{"csrf": {session.CSRFToken}}.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "https://evil.example")
		request.AddCookie(cookie)
		crossOrigin := httptest.NewRecorder()
		handler.ServeHTTP(crossOrigin, request)
		require.Equal(t, http.StatusForbidden, crossOrigin.Code)
		response := adminRequest(handler, http.MethodPost, "/logout", url.Values{"csrf": {session.CSRFToken}}, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code)
		require.Equal(t, "/signed-out", response.Header().Get("Location"))
		signedOut := adminRequest(handler, http.MethodGet, "/signed-out", nil, nil)
		require.Equal(t, http.StatusOK, signedOut.Code)
		require.Contains(t, signedOut.Body.String(), "Sign in again")
		require.Contains(t, signedOut.Body.String(), `href="/login"`)
		require.Equal(t, -1, findCookie(t, response, sessionCookie).MaxAge)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/", nil, cookie).Code)
	})
}

func TestAdminDisabledAndConfiguration(t *testing.T) {
	handler, err := New(nil, nil, "", Config{})
	require.NoError(t, err)
	for _, path := range []string{"/", "/login", "/groups", "/style.css"} {
		require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, path, nil, nil).Code)
	}
	_, err = New(nil, nil, "", Config{BaseURL: "https://admin.example"})
	require.Error(t, err)
	_, err = New(nil, nil, "", Config{ClubsBaseURL: "https://clubs.example"})
	require.Error(t, err)
	cfg := testConfig(t)
	require.NoError(t, cfg.validate())
	require.Equal(t, "admin.example", cfg.AdminHost())
	require.Equal(t, "clubs.example", cfg.ClubsHost())
	for _, valid := range []string{"https://admin.example:8443", "https://xn--bcher-kva.example", "https://[::1]:8443"} {
		require.NoError(t, Config{BaseURL: valid, PasswordSHA256: cfg.PasswordSHA256}.validate(), valid)
		require.NoError(t, Config{BaseURL: "https://admin.example", ClubsBaseURL: valid, PasswordSHA256: cfg.PasswordSHA256}.validate(), valid)
	}
	for _, invalid := range []func(*Config){
		func(c *Config) { c.BaseURL = "http://admin.example" },
		func(c *Config) { c.BaseURL = "https://admin.example/" },
		// browsers send these as https://admin.example, which sameOrigin would reject
		func(c *Config) { c.BaseURL = "https://admin.example:443" },
		func(c *Config) { c.BaseURL = "https://admin.example:" },
		func(c *Config) { c.BaseURL = "https://admin.example:0443" },
		func(c *Config) { c.BaseURL = "https://admin.example:08443" },
		func(c *Config) { c.BaseURL = "https://ADMIN.example" },
		func(c *Config) { c.BaseURL = "HTTPS://admin.example" },
		func(c *Config) { c.BaseURL = "https://bücher.example" },
		func(c *Config) { c.BaseURL = "" },
		func(c *Config) { c.ClubsBaseURL = "http://clubs.example" },
		func(c *Config) { c.ClubsBaseURL = "https://clubs.example/" },
		func(c *Config) { c.ClubsBaseURL = "https://clubs.example:443" },
		func(c *Config) { c.ClubsBaseURL = "https://CLUBS.example" },
		func(c *Config) { c.ClubsBaseURL = "https://admin.example" },
		func(c *Config) { c.PasswordSHA256 = testPassword },
		func(c *Config) { c.PasswordSHA256 = c.PasswordSHA256[:62] },
	} {
		other := cfg
		invalid(&other)
		require.Error(t, other.validate())
	}

	require.Equal(t, "admin.tum.app", NormalizeHost("admin.tum.app"))
	require.Equal(t, "admin.tum.app", NormalizeHost("ADMIN.TUM.APP:443"))
	require.Equal(t, "admin.tum.app:8443", NormalizeHost("ADMIN.TUM.APP:8443"))
	require.Equal(t, "admin.tum.app:0443", NormalizeHost("admin.tum.app:0443"))
	require.Equal(t, "admin.tum.app:", NormalizeHost("admin.tum.app:"))
	require.Equal(t, "[::1]", NormalizeHost("[::1]:443"))
	require.Equal(t, "[::1]:8443", NormalizeHost("[::1]:8443"))
	require.Equal(t, "", NormalizeHost(""))
}

func TestAdminConfigurationFromEnv(t *testing.T) {
	settings := map[string]string{
		"ADMIN_BASE_URL":        "https://admin.example",
		"CLUBS_BASE_URL":        "https://clubs.example",
		"ADMIN_PASSWORD_SHA256": strings.ToUpper(passwordHash(testPassword)),
	}
	for key := range settings {
		t.Setenv(key, "")
	}
	t.Run("unconfigured", func(t *testing.T) {
		cfg, err := ConfigFromEnv()
		require.NoError(t, err)
		handler, err := New(nil, nil, "", cfg)
		require.NoError(t, err)
		require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, "/login", nil, nil).Code)
	})
	for _, missing := range []string{"", "ADMIN_BASE_URL", "ADMIN_PASSWORD_SHA256"} {
		name := "configured"
		if missing != "" {
			name = "missing_" + missing
		}
		t.Run(name, func(t *testing.T) {
			for key, value := range settings {
				if key == missing {
					value = ""
				}
				t.Setenv(key, value)
			}
			cfg, err := ConfigFromEnv()
			if missing != "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "https://clubs.example", cfg.ClubsBaseURL)
			require.Equal(t, passwordHash(testPassword), cfg.PasswordSHA256)
			handler, err := New(utils.SetupTestContainer(context.Background(), t), nil, "", cfg)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, adminRequest(handler, http.MethodGet, "/login", nil, nil).Code)
			require.Equal(t, http.StatusOK, clubsRequest(handler, http.MethodGet, "/login", nil, nil).Code)
		})
	}
}

func TestAdminPasswordRotationRevokesSessions(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	jobs := cron.New(db)
	handler, err := newHandler(db, jobs, "test", cfg)
	require.NoError(t, err)
	rotated := cfg
	rotated.PasswordSHA256 = passwordHash("a different generated password")

	t.Run("a running server rejects and deletes sessions of another password", func(t *testing.T) {
		other, err := newHandler(db, jobs, "test", rotated)
		require.NoError(t, err)
		// signed in after the rotated server started, e.g. on a replica that still has the old password
		cookie, session := signIn(t, db, handler, cfg)
		response := adminRequest(other, http.MethodGet, "/", nil, cookie)
		require.Equal(t, http.StatusForbidden, response.Code)
		require.Equal(t, -1, findCookie(t, response, sessionCookie).MaxAge)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
	})
	t.Run("rolling the password back does not restore old sessions", func(t *testing.T) {
		cookie, session := signIn(t, db, handler, cfg)
		_, err := newHandler(db, jobs, "test", rotated)
		require.NoError(t, err)
		rolledBack, err := newHandler(db, jobs, "test", cfg)
		require.NoError(t, err)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
		response := adminRequest(rolledBack, http.MethodGet, "/", nil, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code)
		require.Equal(t, "/login", response.Header().Get("Location"))
	})
}

func TestAdminStatusPageSurvivesDatabaseErrors(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test-build", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("fail_crontab", func(tx *gorm.DB) {
		if tx.Statement.Table == "crontab" {
			_ = tx.AddError(errors.New("database unavailable"))
		}
	}))

	response := adminRequest(handler, http.MethodGet, "/", nil, cookie)
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	body := response.Body.String()
	require.Contains(t, body, "test-build")
	require.Contains(t, body, "Unavailable")
	require.Contains(t, body, "Imports and app data are hidden")
	require.NotContains(t, body, "News sources", "counts read before the failure must not be shown")
	require.NotContains(t, body, "database unavailable")
}
