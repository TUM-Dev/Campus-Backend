package admin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func testOIDC(t *testing.T) (Config, *http.Client) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var usedCodes sync.Map
	mux := http.NewServeMux()
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
			"kty": "RSA", "kid": "test", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		id, password, ok := r.BasicAuth()
		if !ok || id != "test-client" || password != "test-secret" || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" {
			http.Error(w, "invalid client request", http.StatusBadRequest)
			return
		}
		payload, err := base64.RawURLEncoding.DecodeString(r.PostForm.Get("code"))
		var claims map[string]any
		if err != nil || json.Unmarshal(payload, &claims) != nil {
			http.Error(w, "invalid code", http.StatusBadRequest)
			return
		}
		challenge := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if claims["_challenge"] != base64.RawURLEncoding.EncodeToString(challenge[:]) {
			http.Error(w, "invalid PKCE verifier", http.StatusBadRequest)
			return
		}
		if _, used := usedCodes.LoadOrStore(r.PostForm.Get("code"), true); used {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		delete(claims, "_challenge")
		if claims["_missing_id_token"] == true {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "test-access-token", "token_type": "Bearer"})
			return
		}
		badSignature := claims["_bad_signature"] == true
		delete(claims, "_bad_signature")
		payload, err = json.Marshal(claims)
		if err != nil {
			http.Error(w, "invalid claims", http.StatusBadRequest)
			return
		}
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`))
		signingInput := header + "." + base64.RawURLEncoding.EncodeToString(payload)
		hash := sha256.Sum256([]byte(signingInput))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
		if err != nil {
			http.Error(w, "signing failed", http.StatusInternalServerError)
			return
		}
		if badSignature {
			signature[0] ^= 1
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "test-access-token", "token_type": "Bearer", "expires_in": 3600,
			"id_token": signingInput + "." + base64.RawURLEncoding.EncodeToString(signature),
		})
	})
	idp := httptest.NewTLSServer(mux)
	t.Cleanup(idp.Close)
	return Config{
		BaseURL: "https://admin.example", ClientID: "test-client", ClientSecret: "test-secret",
		Issuer: "https://issuer.example/shibboleth", AuthorizationURL: idp.URL + "/authorize",
		TokenURL: idp.URL + "/token", JWKSURL: idp.URL + "/keys", AllowedSubjects: []string{"approved-subject"},
	}, idp.Client()
}

func testConfig(t *testing.T) Config {
	t.Helper()
	cfg, client := testOIDC(t)
	cfg.httpClient = client
	return cfg
}

func adminRequest(handler http.Handler, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "https://admin.example"+path, strings.NewReader(form.Encode()))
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

func loginRequest(t *testing.T, handler http.Handler, cfg Config, alter func(map[string]any)) (*httptest.ResponseRecorder, string, *http.Cookie) {
	t.Helper()
	start := adminRequest(handler, http.MethodGet, "/admin/login", nil, nil)
	require.Equal(t, http.StatusSeeOther, start.Code)
	authURL, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	query := authURL.Query()
	require.Equal(t, "code", query.Get("response_type"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.Equal(t, "openid", query.Get("scope"))
	require.Equal(t, cfg.BaseURL+"/admin/callback", query.Get("redirect_uri"))
	claims := map[string]any{
		"iss": cfg.Issuer, "aud": cfg.ClientID, "sub": "approved-subject",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"nonce": query.Get("nonce"), "_challenge": query.Get("code_challenge"),
	}
	if alter != nil {
		alter(claims)
	}
	code, err := json.Marshal(claims)
	require.NoError(t, err)
	callback := "/admin/callback?" + url.Values{
		"code": {base64.RawURLEncoding.EncodeToString(code)}, "state": {query.Get("state")},
	}.Encode()
	cookie := findCookie(t, start, loginCookie)
	return adminRequest(handler, http.MethodGet, callback, nil, cookie), callback, cookie
}

// signIn logs in through the configured login method and returns the session cookie and row.
func signIn(t *testing.T, db *gorm.DB, handler http.Handler, cfg Config) (*http.Cookie, model.AdminSession) {
	t.Helper()
	response, _, _ := loginRequest(t, handler, cfg, nil)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	cookie := findCookie(t, response, sessionCookie)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(cookie.Value)).Error)
	return cookie, session
}

func TestAdminOIDCLogin(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	t.Run("invalid identity tokens fail closed", func(t *testing.T) {
		cases := []struct {
			name   string
			alter  func(map[string]any)
			status int
		}{
			{"issuer", func(c map[string]any) { c["iss"] = "https://wrong.example" }, http.StatusUnauthorized},
			{"audience", func(c map[string]any) { c["aud"] = "wrong-client" }, http.StatusUnauthorized},
			{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }, http.StatusUnauthorized},
			{"nonce", func(c map[string]any) { c["nonce"] = "wrong-nonce" }, http.StatusUnauthorized},
			{"unauthorized", func(c map[string]any) { c["sub"] = "other-user"; c["email"] = "admin@tum.de" }, http.StatusForbidden},
			{"case-sensitive subject", func(c map[string]any) { c["sub"] = "Approved-Subject" }, http.StatusForbidden},
			{"authorized party", func(c map[string]any) { c["azp"] = "other-client" }, http.StatusUnauthorized},
			{"multiple audiences", func(c map[string]any) { c["aud"] = []string{cfg.ClientID, "another-client"} }, http.StatusUnauthorized},
			{"signature", func(c map[string]any) { c["_bad_signature"] = true }, http.StatusUnauthorized},
			{"missing ID token", func(c map[string]any) { c["_missing_id_token"] = true }, http.StatusBadGateway},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				response, _, _ := loginRequest(t, handler, cfg, test.alter)
				require.Equal(t, test.status, response.Code, response.Body.String())
				requireNoSession(t, response)
			})
		}
	})

	response, callback, flowCookie := loginRequest(t, handler, cfg, nil)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	cookie := findCookie(t, response, sessionCookie)
	require.True(t, cookie.Secure)
	require.True(t, cookie.HttpOnly)
	require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	require.Equal(t, "/", cookie.Path)
	require.Empty(t, cookie.Domain)
	require.Greater(t, cookie.MaxAge, 0)
	require.LessOrEqual(t, cookie.MaxAge, 3600)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(cookie.Value)).Error)
	require.NotEqual(t, cookie.Value, session.TokenHash)
	require.Equal(t, "approved-subject", session.Subject)
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, callback, nil, flowCookie).Code)
	mismatch := *flowCookie
	mismatch.Value = secret()
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, callback, nil, &mismatch).Code)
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
		req := httptest.NewRequest(http.MethodGet, "/admin/", nil)
		req.Header.Set("Remote-User", "approved-subject")
		req.Header.Set("X-Device-Id", "approved-subject")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		require.Equal(t, http.StatusSeeOther, response.Code)
		require.Equal(t, "/admin/login", response.Header().Get("Location"))
		require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
		require.Contains(t, response.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
		require.Equal(t, "same-origin", response.Header().Get("Referrer-Policy"))
	})

	cookie, session := signIn(t, db, handler, cfg)

	t.Run("dashboard and escaped read-only pages", func(t *testing.T) {
		for _, path := range []string{"/admin/", "/admin/groups", "/admin/councils"} {
			response := adminRequest(handler, http.MethodGet, path, nil, cookie)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		}
		require.Contains(t, adminRequest(handler, http.MethodGet, "/admin/", nil, cookie).Body.String(), "test-build")
		require.Equal(t, http.StatusMethodNotAllowed, adminRequest(handler, http.MethodPost, "/admin/groups", nil, cookie).Code)
		require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/admin/groups?page=-1", nil, cookie).Code)
	})
	t.Run("directory displays downloaded images and councils without leaking remote URLs", func(t *testing.T) {
		groups := adminRequest(handler, http.MethodGet, "/admin/groups", nil, cookie)
		require.Contains(t, groups.Body.String(), `src="/files/student_club/group%20logo.png"`)
		require.Contains(t, groups.Body.String(), `alt="Club &lt;script&gt;"`)
		require.Contains(t, groups.Body.String(), "Credit &lt;photo&gt;")
		require.Contains(t, groups.Body.String(), "No image")
		require.NotContains(t, groups.Body.String(), "pending.png")
		require.Contains(t, groups.Body.String(), `href="/admin/councils"`)
		require.Contains(t, groups.Header().Get("Content-Security-Policy"), "img-src 'self'")
		councils := adminRequest(handler, http.MethodGet, "/admin/councils", nil, cookie)
		require.Contains(t, councils.Body.String(), "Engineering council")
		require.Contains(t, councils.Body.String(), "Fachschaften")
		require.Contains(t, councils.Body.String(), "Council description")
		require.Contains(t, councils.Body.String(), `src="/files/student_council/council.svg"`)
		require.Contains(t, councils.Body.String(), "Council image credit")
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/councils", nil, nil).Code)
		require.Equal(t, http.StatusMethodNotAllowed, adminRequest(handler, http.MethodPost, "/admin/councils", nil, cookie).Code)
		require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/admin/councils?page=-1", nil, cookie).Code)
	})
	t.Run("council pagination is independent of clubs", func(t *testing.T) {
		var extra []model.StudentCouncil
		for i := range pageSize {
			extra = append(extra, model.StudentCouncil{Name: fmt.Sprintf("Z council %02d", i), Language: "English", StudentCouncilCollectionID: councilCollection.ID})
		}
		require.NoError(t, db.Omit("Image", "StudentCouncilCollection").Create(&extra).Error)
		first := adminRequest(handler, http.MethodGet, "/admin/councils", nil, cookie)
		require.Contains(t, first.Body.String(), `href="?page=2"`)
		second := adminRequest(handler, http.MethodGet, "/admin/councils?page=2", nil, cookie)
		require.Equal(t, http.StatusOK, second.Code)
		require.Contains(t, second.Body.String(), "Z council 49")
		require.NotContains(t, second.Body.String(), "Engineering council")
		groups := adminRequest(handler, http.MethodGet, "/admin/groups", nil, cookie)
		require.NotContains(t, groups.Body.String(), `href="?page=2"`)
	})
	t.Run("expired sessions cannot view admin data", func(t *testing.T) {
		require.NoError(t, db.Model(&session).UpdateColumn("expires_at", time.Now().Add(-time.Minute).Unix()).Error)
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/", nil, cookie).Code)
		require.NoError(t, db.Model(&session).UpdateColumn("expires_at", time.Now().Add(time.Hour).Unix()).Error)
	})
	t.Run("logout requires CSRF and revokes the database session", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, adminRequest(handler, http.MethodPost, "/admin/logout", url.Values{"csrf": {"wrong"}}, cookie).Code)
		request := httptest.NewRequest(http.MethodPost, "https://admin.example/admin/logout", strings.NewReader(url.Values{"csrf": {session.CSRFToken}}.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "https://evil.example")
		request.AddCookie(cookie)
		crossOrigin := httptest.NewRecorder()
		handler.ServeHTTP(crossOrigin, request)
		require.Equal(t, http.StatusForbidden, crossOrigin.Code)
		sameOrigin := httptest.NewRequest(http.MethodPost, "https://admin.example/admin/logout", strings.NewReader(url.Values{"csrf": {session.CSRFToken}}.Encode()))
		sameOrigin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		sameOrigin.Header.Set("Origin", cfg.BaseURL)
		sameOrigin.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sameOrigin)
		require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
		require.Equal(t, "/admin/signed-out", response.Header().Get("Location"))
		signedOut := adminRequest(handler, http.MethodGet, "/admin/signed-out", nil, nil)
		require.Equal(t, http.StatusOK, signedOut.Code)
		require.Contains(t, signedOut.Body.String(), "Sign in with TUM Login")
		require.Equal(t, -1, findCookie(t, response, sessionCookie).MaxAge)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
		require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/", nil, cookie).Code)
	})
}

func TestAdminLoginFloodDoesNotBlockOtherClients(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, nil, "test", cfg)
	require.NoError(t, err)
	for range 1024 {
		adminRequest(handler, http.MethodGet, "/admin/login", nil, nil)
	}
	request := httptest.NewRequest(http.MethodGet, "https://admin.example/admin/login", nil)
	request.RemoteAddr = "192.0.2.2:5678"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
}

func TestAdminLoginFlowRejectsTamperingAndExpiry(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, nil, "test", cfg)
	require.NoError(t, err)
	start := adminRequest(handler, http.MethodGet, "/admin/login", nil, nil)
	cookie := findCookie(t, start, loginCookie)
	authURL, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	state := authURL.Query().Get("state")
	loginCipher, err := newLoginCipher(cfg)
	require.NoError(t, err)
	s := &server{loginCipher: loginCipher}
	flow, err := s.openLoginFlow(cookie.Value)
	require.NoError(t, err)
	flow.Expires = time.Now().Add(-time.Minute)
	expired, err := s.sealLoginFlow(flow)
	require.NoError(t, err)
	tampered, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	require.NoError(t, err)
	tampered[len(tampered)-1] ^= 1
	for _, test := range []struct {
		name, value, state string
		alter              func(*Config)
	}{
		{name: "tampered", value: base64.RawURLEncoding.EncodeToString(tampered), state: state},
		{name: "expired", value: expired, state: state},
		{name: "mismatched state", value: cookie.Value, state: secret()},
		{name: "different client", value: cookie.Value, state: state, alter: func(c *Config) { c.ClientID = "another-client" }},
		{name: "different origin", value: cookie.Value, state: state, alter: func(c *Config) { c.BaseURL = "https://another.example" }},
		{name: "different issuer", value: cookie.Value, state: state, alter: func(c *Config) { c.Issuer = "https://another-issuer.example" }},
		{name: "rotated secret", value: cookie.Value, state: state, alter: func(c *Config) { c.ClientSecret = "rotated-test-secret" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			otherConfig := cfg
			if test.alter != nil {
				test.alter(&otherConfig)
			}
			other, err := newHandler(db, nil, "test", otherConfig)
			require.NoError(t, err)
			callback := "/admin/callback?" + url.Values{"state": {test.state}, "code": {"unused"}}.Encode()
			response := adminRequest(other, http.MethodGet, callback, nil, &http.Cookie{Name: loginCookie, Value: test.value})
			require.Equal(t, http.StatusBadRequest, response.Code)
			requireNoSession(t, response)
		})
	}
}

func TestAdminLoginFlowsWorkAcrossReplicas(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	first, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	second, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	split := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/login" {
			first.ServeHTTP(w, r)
		} else {
			second.ServeHTTP(w, r)
		}
	})
	response, callback, flowCookie := loginRequest(t, split, cfg, nil)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	cookie := findCookie(t, response, sessionCookie)
	require.Equal(t, http.StatusOK, adminRequest(first, http.MethodGet, "/admin/feeds", nil, cookie).Code)
	require.Equal(t, http.StatusBadRequest, adminRequest(first, http.MethodGet, callback, nil, flowCookie).Code)
	var sessions int64
	require.NoError(t, db.Model(&model.AdminSession{}).Count(&sessions).Error)
	require.EqualValues(t, 1, sessions)
}

func TestAdminDisabledAndConfiguration(t *testing.T) {
	handler, err := New(nil, nil, "", Config{})
	require.NoError(t, err)
	for _, path := range []string{"/admin", "/admin/", "/admin/login", "/admin/feeds", "/admin/style.css"} {
		require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, path, nil, nil).Code)
	}
	_, err = New(nil, nil, "", Config{ClientID: "test-client"})
	require.Error(t, err)
	cfg := testConfig(t)
	require.NoError(t, cfg.validate())
	for _, valid := range []string{"https://admin.example:8443", "https://xn--bcher-kva.example", "https://[::1]:8443"} {
		other := cfg
		other.BaseURL = valid
		require.NoError(t, other.validate(), valid)
	}
	for _, invalid := range []string{
		"http://admin.example", "https://admin.example/",
		// browsers send these as https://admin.example, which sameOrigin would reject
		"https://admin.example:443", "https://admin.example:", "https://admin.example:0443", "https://admin.example:08443",
		"https://ADMIN.example", "HTTPS://admin.example", "https://bücher.example",
	} {
		other := cfg
		other.BaseURL = invalid
		require.Error(t, other.validate(), invalid)
	}
}

func TestAdminConfigurationFromEnv(t *testing.T) {
	settings := map[string]string{
		"ADMIN_BASE_URL":           "https://admin.example",
		"ADMIN_OIDC_CLIENT_ID":     "test-client",
		"ADMIN_OIDC_CLIENT_SECRET": "test-secret",
		"ADMIN_ALLOWED_SUBJECTS":   "approved-subject",
	}
	for key := range settings {
		t.Setenv(key, "")
	}
	t.Setenv("ADMIN_PASSWORD_SHA256", "")
	for _, key := range []string{"ADMIN_OIDC_ISSUER", "ADMIN_OIDC_AUTH_URL", "ADMIN_OIDC_TOKEN_URL", "ADMIN_OIDC_JWKS_URL"} {
		t.Setenv(key, "")
	}
	t.Run("leftover password setting fails startup", func(t *testing.T) {
		t.Setenv("ADMIN_PASSWORD_SHA256", strings.Repeat("a", 64))
		_, err := ConfigFromEnv()
		require.Error(t, err)
	})
	t.Run("unconfigured", func(t *testing.T) {
		cfg, err := ConfigFromEnv()
		require.NoError(t, err)
		handler, err := New(nil, nil, "", cfg)
		require.NoError(t, err)
		require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, "/admin/login", nil, nil).Code)
	})
	for _, missing := range []string{"", "ADMIN_BASE_URL", "ADMIN_OIDC_CLIENT_ID", "ADMIN_OIDC_CLIENT_SECRET", "ADMIN_ALLOWED_SUBJECTS"} {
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
			handler, err := New(utils.SetupTestContainer(context.Background(), t), nil, "", cfg)
			require.NoError(t, err)
			require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/login", nil, nil).Code)
		})
	}
}

func TestAdminRevokedSubjectsStayRevoked(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testConfig(t)
	jobs := cron.New(db)
	handler, err := newHandler(db, jobs, "test", cfg)
	require.NoError(t, err)
	revoked := cfg
	revoked.AllowedSubjects = []string{"someone-else"}

	t.Run("a running server rejects and deletes sessions of revoked subjects", func(t *testing.T) {
		other, err := newHandler(db, jobs, "test", revoked)
		require.NoError(t, err)
		// signed in after the revoking server started, e.g. on a replica that still allows the subject
		cookie, session := signIn(t, db, handler, cfg)
		response := adminRequest(other, http.MethodGet, "/admin/", nil, cookie)
		require.Equal(t, http.StatusForbidden, response.Code)
		require.Equal(t, -1, findCookie(t, response, sessionCookie).MaxAge)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
	})
	t.Run("allowing the subject again does not restore old sessions", func(t *testing.T) {
		cookie, session := signIn(t, db, handler, cfg)
		_, err := newHandler(db, jobs, "test", revoked)
		require.NoError(t, err)
		restored, err := newHandler(db, jobs, "test", cfg)
		require.NoError(t, err)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
		response := adminRequest(restored, http.MethodGet, "/admin/", nil, cookie)
		require.Equal(t, http.StatusSeeOther, response.Code)
		require.Equal(t, "/admin/login", response.Header().Get("Location"))
	})
	t.Run("a different issuer revokes every session", func(t *testing.T) {
		_, session := signIn(t, db, handler, cfg)
		otherIssuer := cfg
		otherIssuer.Issuer = "https://other-idp.example"
		_, err := newHandler(db, jobs, "test", otherIssuer)
		require.NoError(t, err)
		require.ErrorIs(t, db.First(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error, gorm.ErrRecordNotFound)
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

	response := adminRequest(handler, http.MethodGet, "/admin/", nil, cookie)
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	body := response.Body.String()
	require.Contains(t, body, "test-build")
	require.Contains(t, body, "Unavailable")
	require.Contains(t, body, "Cron jobs unavailable")
	require.NotContains(t, body, "News sources", "counts read before the failure must not be shown")
	require.NotContains(t, body, "database unavailable")
}
