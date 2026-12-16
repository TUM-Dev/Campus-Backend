package admin

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	log "github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
)

const (
	oidcLoginCookie   = "__Host-campus-admin-login"
	oidcLoginLifetime = 10 * time.Minute
)

type oidcLoginFlow struct {
	State    string    `json:"state"`
	Nonce    string    `json:"nonce"`
	Verifier string    `json:"verifier"`
	Expires  time.Time `json:"expires"`
}

type oidcProvider struct {
	issuer      string
	clientID    string
	oauth       oauth2.Config
	verifier    *oidc.IDTokenVerifier
	client      *http.Client
	loginCipher cipher.AEAD
}

func newOIDCProvider(cfg Config, client *http.Client) (*oidcProvider, error) {
	loginCipher, err := newOIDCLoginCipher(cfg)
	if err != nil {
		return nil, err
	}
	issuer := cfg.oidcIssuer()
	keyContext := context.WithValue(context.Background(), oauth2.HTTPClient, client)
	return &oidcProvider{
		issuer:      issuer,
		clientID:    cfg.OIDC.ClientID,
		client:      client,
		loginCipher: loginCipher,
		oauth: oauth2.Config{
			ClientID:     cfg.OIDC.ClientID,
			ClientSecret: cfg.OIDC.ClientSecret,
			RedirectURL:  cfg.BaseURL + "/admin/callback",
			Scopes:       []string{oidc.ScopeOpenID},
			Endpoint: oauth2.Endpoint{
				AuthURL:   cfg.oidcAuthURL(),
				TokenURL:  cfg.oidcTokenURL(),
				AuthStyle: oauth2.AuthStyleInHeader,
			},
		},
		verifier: oidc.NewVerifier(issuer, oidc.NewRemoteKeySet(keyContext, cfg.oidcJWKSURL()), &oidc.Config{
			ClientID:             cfg.OIDC.ClientID,
			SupportedSigningAlgs: []string{oidc.RS256},
		}),
	}, nil
}

func newOIDCLoginCipher(cfg Config) (cipher.AEAD, error) {
	// Domain separation and configuration binding keep sealed flows specific
	// to this admin deployment, with the same key on every replica.
	key := sha256.Sum256([]byte("campus-admin-login-state\x00" + cfg.OIDC.ClientSecret + "\x00" + cfg.OIDC.ClientID + "\x00" + cfg.oidcIssuer() + "\x00" + cfg.BaseURL))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("create admin login cipher: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("create admin login cipher: %w", err)
	}
	return aead, nil
}

func (p *oidcProvider) sealLoginFlow(flow oidcLoginFlow) (string, error) {
	data, err := json.Marshal(flow)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(p.loginCipher.Seal(nil, nil, data, nil)), nil
}

func (p *oidcProvider) openLoginFlow(value string) (oidcLoginFlow, error) {
	if len(value) > 1024 {
		return oidcLoginFlow{}, errors.New("login cookie too long")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return oidcLoginFlow{}, err
	}
	data, err = p.loginCipher.Open(nil, nil, data, nil)
	if err != nil {
		return oidcLoginFlow{}, err
	}
	var flow oidcLoginFlow
	if err := json.Unmarshal(data, &flow); err != nil {
		return oidcLoginFlow{}, err
	}
	return flow, nil
}

func (s *server) oidcLogin(w http.ResponseWriter, r *http.Request) {
	flow := oidcLoginFlow{State: secret(), Nonce: secret(), Verifier: oauth2.GenerateVerifier(), Expires: time.Now().Add(oidcLoginLifetime)}
	cookie, err := s.oidc.sealLoginFlow(flow)
	if err != nil {
		s.internalError(w, err)
		return
	}
	setCookie(w, oidcLoginCookie, cookie, oidcLoginLifetime)
	http.Redirect(w, r, s.oidc.oauth.AuthCodeURL(flow.State, oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier)), http.StatusSeeOther)
}

func (s *server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(oidcLoginCookie)
	state := r.URL.Query().Get("state")
	if err != nil {
		http.Error(w, "Invalid login state.", http.StatusBadRequest)
		return
	}
	flow, err := s.oidc.openLoginFlow(cookie.Value)
	if err != nil || len(state) != 64 || subtle.ConstantTimeCompare([]byte(flow.State), []byte(state)) != 1 {
		http.Error(w, "Invalid login state.", http.StatusBadRequest)
		return
	}
	clearCookie(w, oidcLoginCookie)
	if !time.Now().Before(flow.Expires) || r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
		http.Error(w, "Login expired or was declined. Start a new login.", http.StatusBadRequest)
		return
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, s.oidc.client)
	token, err := s.oidc.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		log.Warn("admin OIDC code exchange failed")
		var retrieveError *oauth2.RetrieveError
		if errors.As(err, &retrieveError) && retrieveError.ErrorCode == "invalid_grant" {
			http.Error(w, "Login expired or was declined. Start a new login.", http.StatusBadRequest)
			return
		}
		http.Error(w, "SSO login failed.", http.StatusBadGateway)
		return
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		log.Warn("admin OIDC response did not contain an ID token")
		http.Error(w, "SSO login failed.", http.StatusBadGateway)
		return
	}
	idToken, err := s.oidc.verifier.Verify(ctx, rawIDToken)
	if err != nil || subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		log.Warn("admin OIDC ID token validation failed")
		http.Error(w, "SSO login failed.", http.StatusUnauthorized)
		return
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
		Name            string `json:"name"`
		GivenName       string `json:"given_name"`
		FamilyName      string `json:"family_name"`
	}
	if err := idToken.Claims(&claims); err != nil || (len(idToken.Audience) > 1 && claims.AuthorizedParty != s.oidc.clientID) ||
		(claims.AuthorizedParty != "" && claims.AuthorizedParty != s.oidc.clientID) {
		log.Warn("admin OIDC authorized party validation failed")
		http.Error(w, "SSO login failed.", http.StatusUnauthorized)
		return
	}
	_, allowed, err := s.allowedSubject(r.Context(), idToken.Subject)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if !allowed {
		log.Warn("admin login denied by subject allowlist")
		http.Error(w, "This account does not have admin access.", http.StatusForbidden)
		return
	}
	displayName := strings.TrimSpace(claims.Name)
	if displayName == "" {
		displayName = strings.TrimSpace(claims.GivenName + " " + claims.FamilyName)
	}
	if err := s.recordUserLogin(r.Context(), idToken.Subject, truncateUTF8(displayName, 255)); err != nil {
		s.internalError(w, err)
		return
	}
	expires := minTime(time.Now().Add(sessionLifetime), idToken.Expiry)
	if err := s.startSession(w, r, s.oidc.issuer, idToken.Subject, expires); err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
