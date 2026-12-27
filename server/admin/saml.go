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
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
	log "github.com/sirupsen/logrus"
)

const (
	samlLoginCookie    = "__Host-campus-admin-saml"
	samlLoginLifetime  = 10 * time.Minute
	maxIDPMetadataLen  = 4 << 20
	samlAttrNameFormat = "urn:oasis:names:tc:SAML:2.0:attrname-format:uri"
	oidEduPersonPN     = "urn:oid:1.3.6.1.4.1.5923.1.1.1.6"
	oidUID             = "urn:oid:0.9.2342.19200300.100.1.1"
	oidMail            = "urn:oid:0.9.2342.19200300.100.1.3"
	oidDisplayName     = "urn:oid:2.16.840.1.113730.3.1.241"
	oidGivenName       = "urn:oid:2.5.4.42"
	oidSurname         = "urn:oid:2.5.4.4"
	oidCommonName      = "urn:oid:2.5.4.3"
)

var defaultSAMLSubjectAttributes = []string{
	oidUID, // uid
	"uid",
	oidEduPersonPN, // eduPersonPrincipalName
	"eduPersonPrincipalName",
}

type samlLoginFlow struct {
	RequestID  string    `json:"request_id"`
	RelayState string    `json:"relay_state"`
	Portal     string    `json:"portal,omitempty"`
	Expires    time.Time `json:"expires"`
}

type samlProvider struct {
	adminSP     saml.ServiceProvider
	clubsSP     *saml.ServiceProvider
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
	metadataURL, err := url.Parse(cfg.BaseURL + "/saml/metadata")
	if err != nil {
		return nil, err
	}
	adminACSURL, err := url.Parse(cfg.BaseURL + "/saml/acs")
	if err != nil {
		return nil, err
	}
	loginCipher, err := newSAMLLoginCipher(cfg)
	if err != nil {
		return nil, err
	}
	adminSP := saml.ServiceProvider{
		EntityID:                         cfg.samlEntityID(),
		Key:                              key,
		Certificate:                      cert,
		MetadataURL:                      *metadataURL,
		AcsURL:                           *adminACSURL,
		IDPMetadata:                      idpMetadata,
		AllowIDPInitiated:                false,
		AssertionConsumerServiceBindings: []string{saml.HTTPPostBinding},
		// The server runs behind a reverse proxy (Traefik), so r.RemoteAddr is the proxy's
		// IP rather than the browser's, and dual-stack or VPN clients can legitimately reach
		// the IdP and SP over different IPs. Disable SubjectConfirmationData/@Address matching;
		// the flow is already bound by the encrypted __Host- cookie, RelayState, and InResponseTo.
		ClientAddress: func(*http.Request) string { return "" },
	}
	if adminSP.GetSSOBindingLocation(saml.HTTPRedirectBinding) == "" {
		return nil, fmt.Errorf("SAML IdP metadata does not advertise an HTTP-Redirect SSO endpoint")
	}
	var clubsSP *saml.ServiceProvider
	if cfg.ClubsBaseURL != "" {
		clubsACSURL, err := url.Parse(cfg.ClubsBaseURL + "/saml/acs")
		if err != nil {
			return nil, err
		}
		spCopy := adminSP
		spCopy.AcsURL = *clubsACSURL
		clubsSP = &spCopy
	}
	return &samlProvider{
		adminSP:     adminSP,
		clubsSP:     clubsSP,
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
	key := sha256.Sum256([]byte("campus-admin-saml-state\x00" + cfg.SAML.KeyPEM + "\x00" + cfg.samlEntityID() + "\x00" + cfg.BaseURL + "\x00" + cfg.ClubsBaseURL))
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

func (p *samlProvider) spFor(portal portalKind) *saml.ServiceProvider {
	switch portal {
	case portalAdmin:
		return &p.adminSP
	case portalClub:
		return p.clubsSP
	default:
		return nil
	}
}

func (p *samlProvider) metadata() *saml.EntityDescriptor {
	meta := p.adminSP.Metadata()
	if len(meta.SPSSODescriptors) > 0 {
		isDefault := true
		isRequired := true
		isOptional := false
		acs := []saml.IndexedEndpoint{
			{
				Binding:   saml.HTTPPostBinding,
				Location:  p.adminSP.AcsURL.String(),
				Index:     1,
				IsDefault: &isDefault,
			},
		}
		if p.clubsSP != nil {
			acs = append(acs, saml.IndexedEndpoint{
				Binding:  saml.HTTPPostBinding,
				Location: p.clubsSP.AcsURL.String(),
				Index:    2,
			})
		}
		meta.SPSSODescriptors[0].AssertionConsumerServices = acs
		meta.SPSSODescriptors[0].AttributeConsumingServices = []saml.AttributeConsumingService{
			{
				Index:     0,
				IsDefault: &isDefault,
				ServiceNames: []saml.LocalizedName{
					{Lang: "en", Value: "TUM Campus Backend Admin"},
				},
				RequestedAttributes: []saml.RequestedAttribute{
					{
						Attribute: saml.Attribute{
							FriendlyName: "uid",
							Name:         oidUID,
							NameFormat:   samlAttrNameFormat,
						},
						IsRequired: &isRequired,
					},
					{
						Attribute: saml.Attribute{
							FriendlyName: "displayName",
							Name:         oidDisplayName,
							NameFormat:   samlAttrNameFormat,
						},
						IsRequired: &isRequired,
					},
					{
						Attribute: saml.Attribute{
							FriendlyName: "givenName",
							Name:         oidGivenName,
							NameFormat:   samlAttrNameFormat,
						},
						IsRequired: &isOptional,
					},
					{
						Attribute: saml.Attribute{
							FriendlyName: "sn",
							Name:         oidSurname,
							NameFormat:   samlAttrNameFormat,
						},
						IsRequired: &isOptional,
					},
					{
						Attribute: saml.Attribute{
							FriendlyName: "mail",
							Name:         oidMail,
							NameFormat:   samlAttrNameFormat,
						},
						IsRequired: &isOptional,
					},
				},
			},
		}
	}
	return meta
}

func (s *server) samlMetadata(w http.ResponseWriter, _ *http.Request) {
	buf, err := xml.MarshalIndent(s.saml.metadata(), "", "  ")
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml; charset=utf-8")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(buf)
}

func (s *server) samlLogin(portal portalKind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp := s.saml.spFor(portal)
		if sp == nil {
			http.NotFound(w, r)
			return
		}
		idpSSOURL := sp.GetSSOBindingLocation(saml.HTTPRedirectBinding)
		authReq, err := sp.MakeAuthenticationRequest(idpSSOURL, saml.HTTPRedirectBinding, saml.HTTPPostBinding)
		if err != nil {
			s.internalError(w, err)
			return
		}
		relayState := secret()
		redirectURL, err := authReq.Redirect(relayState, sp)
		if err != nil {
			s.internalError(w, err)
			return
		}
		cookie, err := s.saml.sealLoginFlow(samlLoginFlow{
			RequestID:  authReq.ID,
			RelayState: relayState,
			Portal:     string(portal),
			Expires:    time.Now().Add(samlLoginLifetime),
		})
		if err != nil {
			s.internalError(w, err)
			return
		}
		// ACS receives a cross-site POST from the IdP, so the login state cookie must use SameSite=None.
		setCookie(w, samlLoginCookie, cookie, samlLoginLifetime, http.SameSiteNoneMode)
		http.Redirect(w, r, redirectURL.String(), http.StatusSeeOther)
	}
}

func (s *server) samlACS(portal portalKind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp := s.saml.spFor(portal)
		if sp == nil {
			http.NotFound(w, r)
			return
		}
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
		if err != nil || flow.Portal != string(portal) || len(relayState) != 64 || subtle.ConstantTimeCompare([]byte(flow.RelayState), []byte(relayState)) != 1 {
			http.Error(w, "Invalid SAML login state.", http.StatusBadRequest)
			return
		}
		clearCookie(w, samlLoginCookie, http.SameSiteNoneMode)
		if !time.Now().Before(flow.Expires) {
			http.Error(w, "SAML login expired. Start a new login.", http.StatusBadRequest)
			return
		}
		assertion, err := sp.ParseResponse(r, []string{flow.RequestID})
		if err != nil {
			log.WithField("portal", portal).WithError(samlValidationError(err)).Warn("admin SAML response validation failed")
			http.Error(w, "SAML login failed.", http.StatusUnauthorized)
			return
		}
		subject := extractSAMLSubject(assertion, s.cfg.SAML.SubjectAttribute)
		if subject == "" || len(subject) > 255 {
			log.Warn("admin SAML assertion did not contain a usable subject")
			http.Error(w, "SAML login failed.", http.StatusUnauthorized)
			return
		}
		var idpSessionEnds []time.Time
		for _, stmt := range assertion.AuthnStatements {
			if stmt.SessionNotOnOrAfter != nil {
				idpSessionEnds = append(idpSessionEnds, *stmt.SessionNotOnOrAfter)
			}
		}
		principal, err := s.sessions.startForPortal(w, r, subject, extractSAMLName(assertion), extractSAMLEmail(assertion), portal, idpSessionEnds...)
		switch {
		case errors.Is(err, errSubjectRejected):
			log.WithField("subject", subject).Warn("admin SAML login denied by subject allowlist")
			http.Error(w, "This account does not have access.", http.StatusForbidden)
			return
		case errors.Is(err, errWrongPortal):
			switch {
			case portal == portalAdmin && len(principal.ClubIDs) > 0 && s.cfg.ClubsBaseURL != "":
				http.Redirect(w, r, s.cfg.ClubsBaseURL+"/", http.StatusSeeOther)
			case portal == portalClub && principal.IsAdmin:
				http.Redirect(w, r, s.cfg.BaseURL+"/", http.StatusSeeOther)
			default:
				http.Error(w, "This account does not have access.", http.StatusForbidden)
			}
			return
		case errors.Is(err, errSessionExpired):
			http.Error(w, "SAML session has already expired.", http.StatusUnauthorized)
			return
		case err != nil:
			s.internalError(w, err)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func samlValidationError(err error) error {
	var invalidResp *saml.InvalidResponseError
	if errors.As(err, &invalidResp) && invalidResp.PrivateErr != nil {
		return invalidResp.PrivateErr
	}
	return err
}

func findSAMLAttr(assertion *saml.Assertion, names ...string) string {
	if assertion == nil {
		return ""
	}
	for _, name := range names {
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
	}
	return ""
}

func extractSAMLSubject(assertion *saml.Assertion, preferredAttr string) string {
	if assertion == nil {
		return ""
	}
	if preferredAttr != "" {
		return findSAMLAttr(assertion, preferredAttr)
	}
	if val := findSAMLAttr(assertion, defaultSAMLSubjectAttributes...); val != "" {
		return val
	}
	if assertion.Subject != nil && assertion.Subject.NameID != nil {
		return strings.TrimSpace(assertion.Subject.NameID.Value)
	}
	return ""
}

func extractSAMLName(assertion *saml.Assertion) string {
	if assertion == nil {
		return ""
	}
	if displayName := findSAMLAttr(assertion, oidDisplayName, "displayName"); displayName != "" {
		return truncateUTF8(displayName, 255)
	}
	given := findSAMLAttr(assertion, oidGivenName, "givenName")
	surname := findSAMLAttr(assertion, oidSurname, "sn")
	if combined := strings.TrimSpace(given + " " + surname); combined != "" {
		return truncateUTF8(combined, 255)
	}
	if cn := findSAMLAttr(assertion, oidCommonName, "cn"); cn != "" {
		return truncateUTF8(cn, 255)
	}
	return ""
}

func extractSAMLEmail(assertion *saml.Assertion) string {
	raw := findSAMLAttr(assertion, oidMail, "mail")
	if raw == "" || len(raw) > 255 {
		return ""
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Name != "" || len(addr.Address) > 255 {
		return ""
	}
	return addr.Address
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	// Walk back from maxBytes to avoid splitting a multi-byte UTF-8 rune.
	i := maxBytes
	for i > 0 && (s[i]&0xc0) == 0x80 {
		i--
	}
	return strings.TrimSpace(s[:i])
}
