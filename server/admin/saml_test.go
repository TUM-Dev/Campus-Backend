package admin

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/crewjam/saml"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func generateTestCertAndKey(t *testing.T, commonName string) (*x509.Certificate, *rsa.PrivateKey, string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return cert, key, certPEM, keyPEM
}

type fakeSAMLIdP struct {
	idp      *saml.IdentityProvider
	metadata *saml.EntityDescriptor
}

func newFakeSAMLIdP(t *testing.T) *fakeSAMLIdP {
	t.Helper()
	idpCert, idpKey, _, _ := generateTestCertAndKey(t, "idp.example")
	metaURL, err := url.Parse("https://idp.example/idp/shibboleth")
	require.NoError(t, err)
	ssoURL, err := url.Parse("https://idp.example/idp/profile/SAML2/Redirect/SSO")
	require.NoError(t, err)
	idp := &saml.IdentityProvider{
		Key:         idpKey,
		Certificate: idpCert,
		MetadataURL: *metaURL,
		SSOURL:      *ssoURL,
	}
	return &fakeSAMLIdP{idp: idp, metadata: idp.Metadata()}
}

func (f *fakeSAMLIdP) signResponse(t *testing.T, spMetadata *saml.EntityDescriptor, authnReq *saml.AuthnRequest, subject string, sessionExpiry *time.Time, extraAttrs ...saml.Attribute) string {
	t.Helper()
	now := time.Now().UTC()
	req := &saml.IdpAuthnRequest{
		IDP:                     f.idp,
		Now:                     now,
		Request:                 *authnReq,
		ServiceProviderMetadata: spMetadata,
		SPSSODescriptor:         &spMetadata.SPSSODescriptors[0],
		ACSEndpoint:             &spMetadata.SPSSODescriptors[0].AssertionConsumerServices[0],
	}
	attrs := append([]saml.Attribute{
		{
			FriendlyName: "eduPersonPrincipalName",
			Name:         oidEduPersonPN,
			NameFormat:   samlAttrNameFormat,
			Values:       []saml.AttributeValue{{Type: "xs:string", Value: subject}},
		},
	}, extraAttrs...)
	assertion := &saml.Assertion{
		ID:           "id-" + secret(),
		IssueInstant: now,
		Version:      "2.0",
		Issuer: saml.Issuer{
			Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:entity",
			Value:  f.metadata.EntityID,
		},
		Subject: &saml.Subject{
			NameID: &saml.NameID{
				Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:transient",
				Value:  "transient-" + secret(),
			},
			SubjectConfirmations: []saml.SubjectConfirmation{
				{
					Method: "urn:oasis:names:tc:SAML:2.0:cm:bearer",
					SubjectConfirmationData: &saml.SubjectConfirmationData{
						InResponseTo: authnReq.ID,
						NotOnOrAfter: now.Add(5 * time.Minute),
						Recipient:    req.ACSEndpoint.Location,
					},
				},
			},
		},
		Conditions: &saml.Conditions{
			NotBefore:    now.Add(-time.Minute),
			NotOnOrAfter: now.Add(5 * time.Minute),
			AudienceRestrictions: []saml.AudienceRestriction{
				{
					Audience: saml.Audience{Value: spMetadata.EntityID},
				},
			},
		},
		AuthnStatements: []saml.AuthnStatement{
			{
				AuthnInstant:        now,
				SessionNotOnOrAfter: sessionExpiry,
				SessionIndex:        "sess-" + secret(),
				AuthnContext: saml.AuthnContext{
					AuthnContextClassRef: &saml.AuthnContextClassRef{
						Value: "urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport",
					},
				},
			},
		},
		AttributeStatements: []saml.AttributeStatement{
			{
				Attributes: attrs,
			},
		},
	}
	req.Assertion = assertion
	require.NoError(t, req.MakeAssertionEl())
	require.NoError(t, req.MakeResponse())
	form, err := req.PostBinding()
	require.NoError(t, err)
	return form.SAMLResponse
}

func decodeRedirectAuthnRequest(t *testing.T, location string) (*saml.AuthnRequest, string) {
	t.Helper()
	parsed, err := url.Parse(location)
	require.NoError(t, err)
	rawReq := parsed.Query().Get("SAMLRequest")
	require.NotEmpty(t, rawReq)
	compressed, err := base64.StdEncoding.DecodeString(rawReq)
	require.NoError(t, err)
	xmlBytes, err := io.ReadAll(flate.NewReader(bytes.NewReader(compressed)))
	require.NoError(t, err)
	var authnReq saml.AuthnRequest
	require.NoError(t, xml.Unmarshal(xmlBytes, &authnReq))
	return &authnReq, parsed.Query().Get("RelayState")
}

// samlSignIn completes an SP-initiated SAML login for subject and returns the session.
func samlSignIn(t *testing.T, db *gorm.DB, handler http.Handler, idp *fakeSAMLIdP, subject string, attrs ...saml.Attribute) (*http.Cookie, model.AdminSession) {
	t.Helper()
	metaResp := adminRequest(handler, http.MethodGet, "/admin/saml/metadata", nil, nil)
	var spMeta saml.EntityDescriptor
	require.NoError(t, xml.Unmarshal(metaResp.Body.Bytes(), &spMeta))
	startResp := adminRequest(handler, http.MethodGet, "/admin/saml/login", nil, nil)
	loginCookie := findCookie(t, startResp, samlLoginCookie)
	authnReq, relayState := decodeRedirectAuthnRequest(t, startResp.Header().Get("Location"))
	acsResp := adminRequest(handler, http.MethodPost, "/admin/saml/acs", url.Values{
		"SAMLResponse": {idp.signResponse(t, &spMeta, authnReq, subject, nil, attrs...)},
		"RelayState":   {relayState},
	}, loginCookie)
	require.Equal(t, http.StatusSeeOther, acsResp.Code, acsResp.Body.String())
	cookie := findCookie(t, acsResp, sessionCookie)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(cookie.Value)).Error)
	return cookie, session
}

func TestSAMLConfigValidation(t *testing.T) {
	_, _, certPEM, keyPEM := generateTestCertAndKey(t, "admin.example")
	_, _, otherCertPEM, _ := generateTestCertAndKey(t, "other.example")

	t.Run("valid SAML only", func(t *testing.T) {
		cfg := Config{
			BaseURL:         "https://admin.example",
			AllowedSubjects: []string{"ab12cde@tum.de"},
			SAML: SAMLConfig{
				CertPEM: certPEM,
				KeyPEM:  keyPEM,
			},
		}
		require.NoError(t, cfg.validate())
		require.Equal(t, "https://admin.example/admin/saml/metadata", cfg.samlEntityID())
		require.Equal(t, defaultSAMLIDPMetadataURL, cfg.samlIDPMetadataURL())
	})

	t.Run("SAML without env allowlist is valid", func(t *testing.T) {
		cfg := Config{
			BaseURL: "https://admin.example",
			SAML: SAMLConfig{
				CertPEM: certPEM,
				KeyPEM:  keyPEM,
			},
		}
		require.NoError(t, cfg.validate())
	})

	t.Run("SAML with password rejected", func(t *testing.T) {
		cfg := Config{
			BaseURL:        "https://admin.example",
			PasswordSHA256: passwordHash(testPassword),
			SAML: SAMLConfig{
				CertPEM: certPEM,
				KeyPEM:  keyPEM,
			},
		}
		require.ErrorContains(t, cfg.validate(), "not both")
	})

	t.Run("mismatched cert and key rejected", func(t *testing.T) {
		cfg := Config{
			BaseURL:         "https://admin.example",
			AllowedSubjects: []string{"ab12cde@tum.de"},
			SAML: SAMLConfig{
				CertPEM: otherCertPEM,
				KeyPEM:  keyPEM,
			},
		}
		require.ErrorContains(t, cfg.validate(), "does not match certificate")
	})

	t.Run("non-HTTPS metadata URL rejected", func(t *testing.T) {
		cfg := Config{
			BaseURL:         "https://admin.example",
			AllowedSubjects: []string{"ab12cde@tum.de"},
			SAML: SAMLConfig{
				CertPEM:        certPEM,
				KeyPEM:         keyPEM,
				IDPMetadataURL: "http://idp.example/metadata",
			},
		}
		require.ErrorContains(t, cfg.validate(), "ADMIN_SAML_IDP_METADATA_URL")
	})
}

func TestExtractSAMLSubject(t *testing.T) {
	assertion := &saml.Assertion{
		Subject: &saml.Subject{NameID: &saml.NameID{Value: "fallback-nameid"}},
		AttributeStatements: []saml.AttributeStatement{
			{
				Attributes: []saml.Attribute{
					{
						Name:   "urn:oid:1.3.6.1.4.1.5923.1.1.1.6",
						Values: []saml.AttributeValue{{Value: "ge12tum@tum.de"}},
					},
					{
						Name:   "custom_attr",
						Values: []saml.AttributeValue{{Value: "custom-user"}},
					},
				},
			},
		},
	}
	require.Equal(t, "ge12tum@tum.de", extractSAMLSubject(assertion, ""))
	require.Equal(t, "custom-user", extractSAMLSubject(assertion, "custom_attr"))
	require.Equal(t, "fallback-nameid", extractSAMLSubject(&saml.Assertion{
		Subject: &saml.Subject{NameID: &saml.NameID{Value: "fallback-nameid"}},
	}, ""))
}

func TestExtractSAMLName(t *testing.T) {
	t.Run("prefers displayName", func(t *testing.T) {
		assertion := &saml.Assertion{
			AttributeStatements: []saml.AttributeStatement{
				{
					Attributes: []saml.Attribute{
						{Name: oidDisplayName, Values: []saml.AttributeValue{{Value: "Ada Lovelace"}}},
						{Name: oidGivenName, Values: []saml.AttributeValue{{Value: "Augusta"}}},
						{Name: oidSurname, Values: []saml.AttributeValue{{Value: "King"}}},
					},
				},
			},
		}
		require.Equal(t, "Ada Lovelace", extractSAMLName(assertion))
	})

	t.Run("falls back to givenName and sn", func(t *testing.T) {
		assertion := &saml.Assertion{
			AttributeStatements: []saml.AttributeStatement{
				{
					Attributes: []saml.Attribute{
						{Name: oidGivenName, Values: []saml.AttributeValue{{Value: "Max"}}},
						{Name: oidSurname, Values: []saml.AttributeValue{{Value: "Mustermann"}}},
					},
				},
			},
		}
		require.Equal(t, "Max Mustermann", extractSAMLName(assertion))
	})

	t.Run("falls back to cn", func(t *testing.T) {
		assertion := &saml.Assertion{
			AttributeStatements: []saml.AttributeStatement{
				{
					Attributes: []saml.Attribute{
						{FriendlyName: "cn", Values: []saml.AttributeValue{{Value: "Erika Musterfrau"}}},
					},
				},
			},
		}
		require.Equal(t, "Erika Musterfrau", extractSAMLName(assertion))
	})

	t.Run("returns empty when absent", func(t *testing.T) {
		require.Equal(t, "", extractSAMLName(&saml.Assertion{}))
		require.Equal(t, "", extractSAMLName(nil))
	})
}

func TestAdminSAMLLogin(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	_, _, spCertPEM, spKeyPEM := generateTestCertAndKey(t, "admin.example")
	fakeIdP := newFakeSAMLIdP(t)

	cfg := Config{
		BaseURL:         "https://admin.example",
		AllowedSubjects: []string{"ab12cde@tum.de"},
		SAML: SAMLConfig{
			CertPEM:     spCertPEM,
			KeyPEM:      spKeyPEM,
			idpMetadata: fakeIdP.metadata,
		},
	}
	handler, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	// 1. Metadata endpoint serves valid SAML 2.0 SP EntityDescriptor for self-service registration.
	metaResp := adminRequest(handler, http.MethodGet, "/admin/saml/metadata", nil, nil)
	require.Equal(t, http.StatusOK, metaResp.Code)
	require.Contains(t, metaResp.Header().Get("Content-Type"), "application/samlmetadata+xml")
	var spMeta saml.EntityDescriptor
	require.NoError(t, xml.Unmarshal(metaResp.Body.Bytes(), &spMeta))
	require.Equal(t, "https://admin.example/admin/saml/metadata", spMeta.EntityID)
	require.Len(t, spMeta.SPSSODescriptors, 1)
	require.Equal(t, "https://admin.example/admin/saml/acs", spMeta.SPSSODescriptors[0].AssertionConsumerServices[0].Location)
	require.Len(t, spMeta.SPSSODescriptors[0].AttributeConsumingServices, 1)
	attrs := spMeta.SPSSODescriptors[0].AttributeConsumingServices[0].RequestedAttributes
	requested := make([]string, 0, len(attrs))
	for _, attr := range attrs {
		requested = append(requested, attr.Name)
	}
	require.Equal(t, []string{oidUID, oidDisplayName, oidGivenName, oidSurname}, requested)
	require.NotNil(t, attrs[0].IsRequired)
	require.True(t, *attrs[0].IsRequired)
	require.NotNil(t, attrs[1].IsRequired)
	require.True(t, *attrs[1].IsRequired)

	// 2. Login page offers SAML only; the password form and endpoint are absent.
	loginPageResp := adminRequest(handler, http.MethodGet, "/admin/login", nil, nil)
	require.Equal(t, http.StatusOK, loginPageResp.Code)
	require.Contains(t, loginPageResp.Body.String(), "/admin/saml/login")
	require.NotContains(t, loginPageResp.Body.String(), `name="password"`)
	pwPost := adminRequest(handler, http.MethodPost, "/admin/login", url.Values{"password": {testPassword}}, nil)
	require.Equal(t, http.StatusMethodNotAllowed, pwPost.Code)

	// 3. SP-initiated SAML login sets SameSite=None cookie and redirects to IdP.
	startResp := adminRequest(handler, http.MethodGet, "/admin/saml/login", nil, nil)
	require.Equal(t, http.StatusSeeOther, startResp.Code)
	samlCookie := findCookie(t, startResp, samlLoginCookie)
	require.Equal(t, http.SameSiteNoneMode, samlCookie.SameSite)
	require.True(t, samlCookie.Secure)
	require.True(t, samlCookie.HttpOnly)

	authnReq, relayState := decodeRedirectAuthnRequest(t, startResp.Header().Get("Location"))
	require.NotEmpty(t, authnReq.ID)
	require.Len(t, relayState, 64)

	// 4. Rejects wrong RelayState.
	badRelayResp := adminRequest(handler, http.MethodPost, "/admin/saml/acs", url.Values{
		"SAMLResponse": {"invalid"},
		"RelayState":   {secret()},
	}, samlCookie)
	require.Equal(t, http.StatusBadRequest, badRelayResp.Code)
	requireNoSession(t, badRelayResp)

	// 5. Rejects non-allowlisted subject with 403.
	deniedSAML := fakeIdP.signResponse(t, &spMeta, authnReq, "intruder@tum.de", nil)
	deniedResp := adminRequest(handler, http.MethodPost, "/admin/saml/acs", url.Values{
		"SAMLResponse": {deniedSAML},
		"RelayState":   {relayState},
	}, samlCookie)
	require.Equal(t, http.StatusForbidden, deniedResp.Code)
	requireNoSession(t, deniedResp)

	// 6. Accepts allowlisted subject, saves SAML display name, and starts an authenticated admin session.
	startResp2 := adminRequest(handler, http.MethodGet, "/admin/saml/login", nil, nil)
	samlCookie2 := findCookie(t, startResp2, samlLoginCookie)
	authnReq2, relayState2 := decodeRedirectAuthnRequest(t, startResp2.Header().Get("Location"))
	validSAML := fakeIdP.signResponse(t, &spMeta, authnReq2, "ab12cde@tum.de", nil, saml.Attribute{
		FriendlyName: "displayName",
		Name:         oidDisplayName,
		NameFormat:   samlAttrNameFormat,
		Values:       []saml.AttributeValue{{Type: "xs:string", Value: "Max Mustermann"}},
	})

	acsResp := adminRequest(handler, http.MethodPost, "/admin/saml/acs", url.Values{
		"SAMLResponse": {validSAML},
		"RelayState":   {relayState2},
	}, samlCookie2)
	require.Equal(t, http.StatusSeeOther, acsResp.Code, acsResp.Body.String())
	require.Equal(t, "/admin/", acsResp.Header().Get("Location"))

	sessionC := findCookie(t, acsResp, sessionCookie)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(sessionC.Value)).Error)
	require.Equal(t, fakeIdP.metadata.EntityID, session.Issuer)
	require.Equal(t, "ab12cde@tum.de", session.Subject)

	var adminUser model.AdminUser
	require.NoError(t, db.First(&adminUser, "subject = ?", "ab12cde@tum.de").Error)
	require.Equal(t, "Max Mustermann", adminUser.DisplayName)
	require.True(t, adminUser.LastLoginAt.Valid)

	dashResp := adminRequest(handler, http.MethodGet, "/admin/", nil, sessionC)
	require.Equal(t, http.StatusOK, dashResp.Code)
	require.Contains(t, dashResp.Body.String(), "ab12cde@tum.de")
	require.Contains(t, dashResp.Body.String(), "Max Mustermann")

	// 7. Removing the SAML subject from admin_users revokes the SAML session on restart.
	require.NoError(t, db.Create(&model.AdminUser{Subject: "other@tum.de", AddedBy: "admin"}).Error)
	require.NoError(t, db.Delete(&model.AdminUser{}, "subject = ?", "ab12cde@tum.de").Error)
	handlerAfterRevoke, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	revokedDash := adminRequest(handlerAfterRevoke, http.MethodGet, "/admin/", nil, sessionC)
	require.Equal(t, http.StatusSeeOther, revokedDash.Code)
	require.Equal(t, "/admin/login", revokedDash.Header().Get("Location"))
}

func TestFetchIDPMetadata(t *testing.T) {
	fakeIdP := newFakeSAMLIdP(t)
	xmlBytes, err := xml.Marshal(fakeIdP.metadata)
	require.NoError(t, err)

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(xmlBytes)
	}))
	defer ts.Close()

	parsed, err := fetchIDPMetadata(context.Background(), ts.Client(), ts.URL)
	require.NoError(t, err)
	require.Equal(t, fakeIdP.metadata.EntityID, parsed.EntityID)
}
