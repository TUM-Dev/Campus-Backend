package admin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/stretchr/testify/require"
)

func testOIDCConfig(t *testing.T) Config {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var usedCodes sync.Map
	mux := http.NewServeMux()
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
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
		BaseURL:         "https://admin.example",
		AllowedSubjects: []string{"approved-subject"},
		OIDC: OIDCConfig{
			ClientID:         "test-client",
			ClientSecret:     "test-secret",
			Issuer:           "https://issuer.example/shibboleth",
			AuthorizationURL: idp.URL + "/authorize",
			TokenURL:         idp.URL + "/token",
			JWKSURL:          idp.URL + "/keys",
		},
		httpClient: idp.Client(),
	}
}

func oidcLoginRequest(t *testing.T, handler http.Handler, cfg Config, alter func(map[string]any)) (*httptest.ResponseRecorder, string, *http.Cookie) {
	t.Helper()
	start := adminRequest(handler, http.MethodGet, "/admin/oidc/login", nil, nil)
	require.Equal(t, http.StatusSeeOther, start.Code)
	authURL, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	query := authURL.Query()
	require.Equal(t, "code", query.Get("response_type"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.Equal(t, "openid", query.Get("scope"))
	require.Equal(t, cfg.BaseURL+"/admin/callback", query.Get("redirect_uri"))
	claims := map[string]any{
		"iss": cfg.oidcIssuer(), "aud": cfg.OIDC.ClientID, "sub": "approved-subject",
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
	cookie := findCookie(t, start, oidcLoginCookie)
	return adminRequest(handler, http.MethodGet, callback, nil, cookie), callback, cookie
}

func TestOIDCConfigValidation(t *testing.T) {
	t.Run("OIDC stays disabled when unset", func(t *testing.T) {
		cfg := Config{BaseURL: "https://admin.example", PasswordSHA256: passwordHash(testPassword)}
		require.NoError(t, cfg.validate())
		require.False(t, cfg.oidcEnabled())
	})

	t.Run("OIDC requires client credentials and allowlist", func(t *testing.T) {
		cfg := Config{
			BaseURL: "https://admin.example",
			OIDC:    OIDCConfig{ClientID: "only-id"},
		}
		require.ErrorContains(t, cfg.validate(), "ADMIN_ALLOWED_SUBJECTS")
	})

	t.Run("OIDC defaults TUM endpoints", func(t *testing.T) {
		cfg := Config{
			BaseURL:         "https://admin.example",
			AllowedSubjects: []string{"approved-subject"},
			OIDC:            OIDCConfig{ClientID: "client", ClientSecret: "secret"},
		}
		require.NoError(t, cfg.validate())
		require.Equal(t, defaultOIDCIssuer, cfg.oidcIssuer())
		require.Equal(t, defaultOIDCAuthURL, cfg.oidcAuthURL())
	})
}

func TestAdminOIDCLogin(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	cfg := testOIDCConfig(t)
	handler, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	loginPage := adminRequest(handler, http.MethodGet, "/admin/login", nil, nil)
	require.Equal(t, http.StatusOK, loginPage.Code)
	require.Contains(t, loginPage.Body.String(), "/admin/oidc/login")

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
			{"multiple audiences", func(c map[string]any) { c["aud"] = []string{cfg.OIDC.ClientID, "another-client"} }, http.StatusUnauthorized},
			{"signature", func(c map[string]any) { c["_bad_signature"] = true }, http.StatusUnauthorized},
			{"missing ID token", func(c map[string]any) { c["_missing_id_token"] = true }, http.StatusBadGateway},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				response, _, _ := oidcLoginRequest(t, handler, cfg, test.alter)
				require.Equal(t, test.status, response.Code, response.Body.String())
				requireNoSession(t, response)
			})
		}
	})

	response, callback, flowCookie := oidcLoginRequest(t, handler, cfg, nil)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	cookie := findCookie(t, response, sessionCookie)
	require.True(t, cookie.Secure)
	require.True(t, cookie.HttpOnly)
	require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)

	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(cookie.Value)).Error)
	require.Equal(t, cfg.oidcIssuer(), session.Issuer)
	require.Equal(t, "approved-subject", session.Subject)

	// Replaying the same callback code is rejected.
	replay := adminRequest(handler, http.MethodGet, callback, nil, flowCookie)
	require.Equal(t, http.StatusBadRequest, replay.Code)
	requireNoSession(t, replay)

	// Authenticated request succeeds.
	dash := adminRequest(handler, http.MethodGet, "/admin/", nil, cookie)
	require.Equal(t, http.StatusOK, dash.Code)
	require.Contains(t, dash.Body.String(), "approved-subject")
}
