package admin

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
	log "github.com/sirupsen/logrus"
)

const (
	samlLoginCookie   = "__Host-campus-admin-saml"
	samlLoginLifetime = 10 * time.Minute
	maxIDPMetadataLen = 4 << 20
)

var defaultSAMLSubjectAttributes = []string{
	"urn:oid:1.3.6.1.4.1.5923.1.1.1.6", // eduPersonPrincipalName
	"eduPersonPrincipalName",
	"urn:oid:0.9.2342.19200300.100.1.1", // uid
	"uid",
}

type samlLoginFlow struct {
	RequestID  string    `json:"request_id"`
	RelayState string    `json:"relay_state"`
	Expires    time.Time `json:"expires"`
}

type samlProvider struct {
	sp          saml.ServiceProvider
	idpEntityID string
	loginCipher cipher.AEAD
}

func parseSAMLKeyPair(certPEM, keyPEM string) (*x509.Certificate, *rsa.PrivateKey, error) {
	certBlock, _ := pem.Decode([]byte(certPEM))
	if certBlock == nil {
		return nil, nil, fmt.Errorf("admin SAML certificate must be valid PEM")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse admin SAML certificate: %w", err)
	}
	keyBlock, _ := pem.Decode([]byte(keyPEM))
	if keyBlock == nil {
		return nil, nil, fmt.Errorf("admin SAML private key must be valid PEM")
	}
	var rsaKey *rsa.PrivateKey
	if parsed, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes); err == nil {
		rsaKey = parsed
	} else if parsedAny, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes); err == nil {
		var ok bool
		rsaKey, ok = parsedAny.(*rsa.PrivateKey)
		if !ok {
			return nil, nil, fmt.Errorf("admin SAML private key must be an RSA key")
		}
	} else {
		return nil, nil, fmt.Errorf("parse admin SAML private key: %w", err)
	}
	if !rsaKey.PublicKey.Equal(cert.PublicKey) {
		return nil, nil, fmt.Errorf("admin SAML private key does not match certificate")
	}
	return cert, rsaKey, nil
}

func newSAMLProvider(cfg Config, client *http.Client) (*samlProvider, error) {
	cert, key, err := parseSAMLKeyPair(cfg.SAML.CertPEM, cfg.SAML.KeyPEM)
	if err != nil {
		return nil, err
	}
	idpMetadata := cfg.SAML.idpMetadata
	if idpMetadata == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		idpMetadata, err = fetchIDPMetadata(ctx, client, cfg.samlIDPMetadataURL())
		if err != nil {
			return nil, fmt.Errorf("fetch SAML IdP metadata: %w", err)
		}
	}
	if idpMetadata.EntityID == "" || len(idpMetadata.EntityID) > 255 {
		return nil, fmt.Errorf("SAML IdP metadata has an invalid EntityID")
	}
	metadataURL, err := url.Parse(cfg.BaseURL + "/admin/saml/metadata")
	if err != nil {
		return nil, err
	}
	acsURL, err := url.Parse(cfg.BaseURL + "/admin/saml/acs")
	if err != nil {
		return nil, err
	}
	loginCipher, err := newSAMLLoginCipher(cfg)
	if err != nil {
		return nil, err
	}
	sp := saml.ServiceProvider{
		EntityID:          cfg.samlEntityID(),
		Key:               key,
		Certificate:       cert,
		MetadataURL:       *metadataURL,
		AcsURL:            *acsURL,
		IDPMetadata:       idpMetadata,
		AllowIDPInitiated: false,
	}
	if sp.GetSSOBindingLocation(saml.HTTPRedirectBinding) == "" {
		return nil, fmt.Errorf("SAML IdP metadata does not advertise an HTTP-Redirect SSO endpoint")
	}
	return &samlProvider{
		sp:          sp,
		idpEntityID: idpMetadata.EntityID,
		loginCipher: loginCipher,
	}, nil
}

func fetchIDPMetadata(ctx context.Context, client *http.Client, metadataURL string) (*saml.EntityDescriptor, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIDPMetadataLen+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIDPMetadataLen {
		return nil, fmt.Errorf("IdP metadata exceeds %d bytes", maxIDPMetadataLen)
	}
	return samlsp.ParseMetadata(data)
}

func newSAMLLoginCipher(cfg Config) (cipher.AEAD, error) {
	key := sha256.Sum256([]byte("campus-admin-saml-state\x00" + cfg.SAML.KeyPEM + "\x00" + cfg.samlEntityID() + "\x00" + cfg.BaseURL))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("create admin SAML login cipher: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("create admin SAML login cipher: %w", err)
	}
	return aead, nil
}

func (p *samlProvider) sealLoginFlow(flow samlLoginFlow) (string, error) {
	data, err := json.Marshal(flow)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(p.loginCipher.Seal(nil, nil, data, nil)), nil
}

func (p *samlProvider) openLoginFlow(value string) (samlLoginFlow, error) {
	if len(value) > 1024 {
		return samlLoginFlow{}, errors.New("SAML login cookie too long")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return samlLoginFlow{}, err
	}
	data, err = p.loginCipher.Open(nil, nil, data, nil)
	if err != nil {
		return samlLoginFlow{}, err
	}
	var flow samlLoginFlow
	if err := json.Unmarshal(data, &flow); err != nil {
		return samlLoginFlow{}, err
	}
	return flow, nil
}

func setCrossSiteCookie(w http.ResponseWriter, name, value string, lifetime time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteNoneMode, MaxAge: int(lifetime.Seconds()),
	})
}

func clearCrossSiteCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteNoneMode, MaxAge: -1,
	})
}

func (s *server) samlMetadata(w http.ResponseWriter, _ *http.Request) {
	buf, err := xml.MarshalIndent(s.saml.sp.Metadata(), "", "  ")
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml; charset=utf-8")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(buf)
}

func (s *server) samlLogin(w http.ResponseWriter, r *http.Request) {
	idpSSOURL := s.saml.sp.GetSSOBindingLocation(saml.HTTPRedirectBinding)
	authReq, err := s.saml.sp.MakeAuthenticationRequest(idpSSOURL, saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		s.internalError(w, err)
		return
	}
	relayState := secret()
	redirectURL, err := authReq.Redirect(relayState, &s.saml.sp)
	if err != nil {
		s.internalError(w, err)
		return
	}
	cookie, err := s.saml.sealLoginFlow(samlLoginFlow{
		RequestID:  authReq.ID,
		RelayState: relayState,
		Expires:    time.Now().Add(samlLoginLifetime),
	})
	if err != nil {
		s.internalError(w, err)
		return
	}
	// ACS receives a cross-site POST from the IdP, so the login state cookie must use SameSite=None.
	setCrossSiteCookie(w, samlLoginCookie, cookie, samlLoginLifetime)
	http.Redirect(w, r, redirectURL.String(), http.StatusSeeOther)
}

func (s *server) samlACS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid or oversized SAML response.", http.StatusBadRequest)
		return
	}
	cookie, err := r.Cookie(samlLoginCookie)
	if err != nil {
		http.Error(w, "Invalid SAML login state.", http.StatusBadRequest)
		return
	}
	flow, err := s.saml.openLoginFlow(cookie.Value)
	relayState := r.PostForm.Get("RelayState")
	if err != nil || len(relayState) != 64 || subtle.ConstantTimeCompare([]byte(flow.RelayState), []byte(relayState)) != 1 {
		http.Error(w, "Invalid SAML login state.", http.StatusBadRequest)
		return
	}
	clearCrossSiteCookie(w, samlLoginCookie)
	if !time.Now().Before(flow.Expires) {
		http.Error(w, "SAML login expired. Start a new login.", http.StatusBadRequest)
		return
	}
	assertion, err := s.saml.sp.ParseResponse(r, []string{flow.RequestID})
	if err != nil {
		log.WithError(err).Warn("admin SAML response validation failed")
		http.Error(w, "SAML login failed.", http.StatusUnauthorized)
		return
	}
	subject := extractSAMLSubject(assertion, s.cfg.SAML.SubjectAttribute)
	if subject == "" || len(subject) > 255 {
		log.Warn("admin SAML assertion did not contain a usable subject")
		http.Error(w, "SAML login failed.", http.StatusUnauthorized)
		return
	}
	if !s.allowedSubject(subject) {
		log.WithField("subject", subject).Warn("admin SAML login denied by subject allowlist")
		http.Error(w, "This account does not have admin access.", http.StatusForbidden)
		return
	}
	expires := time.Now().Add(sessionLifetime)
	for _, stmt := range assertion.AuthnStatements {
		if stmt.SessionNotOnOrAfter != nil && stmt.SessionNotOnOrAfter.Before(expires) {
			expires = *stmt.SessionNotOnOrAfter
		}
	}
	if !expires.After(time.Now()) {
		http.Error(w, "SAML session has already expired.", http.StatusUnauthorized)
		return
	}
	if err := s.startSession(w, r, s.saml.idpEntityID, subject, expires); err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func extractSAMLSubject(assertion *saml.Assertion, preferredAttr string) string {
	if assertion == nil {
		return ""
	}
	findAttr := func(name string) string {
		for _, stmt := range assertion.AttributeStatements {
			for _, attr := range stmt.Attributes {
				if attr.Name == name || attr.FriendlyName == name {
					for _, val := range attr.Values {
						if trimmed := strings.TrimSpace(val.Value); trimmed != "" {
							return trimmed
						}
					}
				}
			}
		}
		return ""
	}
	if preferredAttr != "" {
		return findAttr(preferredAttr)
	}
	for _, attrName := range defaultSAMLSubjectAttributes {
		if val := findAttr(attrName); val != "" {
			return val
		}
	}
	if assertion.Subject != nil && assertion.Subject.NameID != nil {
		return strings.TrimSpace(assertion.Subject.NameID.Value)
	}
	return ""
}
