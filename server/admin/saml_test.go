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
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/crewjam/saml"
	"github.com/stretchr/testify/require"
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
	var acsEndpoint *saml.IndexedEndpoint
	for i := range spMetadata.SPSSODescriptors[0].AssertionConsumerServices {
		ep := &spMetadata.SPSSODescriptors[0].AssertionConsumerServices[i]
		if ep.Location == authnReq.AssertionConsumerServiceURL {
			acsEndpoint = ep
			break
		}
	}
	require.NotNil(t, acsEndpoint, "SP metadata missing ACS URL %s", authnReq.AssertionConsumerServiceURL)
	req := &saml.IdpAuthnRequest{
		IDP:                     f.idp,
		Now:                     now,
		Request:                 *authnReq,
		ServiceProviderMetadata: spMetadata,
		SPSSODescriptor:         &spMetadata.SPSSODescriptors[0],
		ACSEndpoint:             acsEndpoint,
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
						Address:      "203.0.113.42",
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
		require.Equal(t, "https://admin.example/saml/metadata", cfg.samlEntityID())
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
		ClubsBaseURL:    "https://clubs.example",
		AllowedSubjects: []string{"ab12cde@tum.de"},
		SAML: SAMLConfig{
			CertPEM:     spCertPEM,
			KeyPEM:      spKeyPEM,
			idpMetadata: fakeIdP.metadata,
		},
	}
	handler, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)

	// 1. Metadata endpoint serves valid SAML 2.0 SP EntityDescriptor with both admin and clubs ACS URLs.
	metaResp := adminRequest(handler, http.MethodGet, "/saml/metadata", nil, nil)
	require.Equal(t, http.StatusOK, metaResp.Code)
	require.Contains(t, metaResp.Header().Get("Content-Type"), "application/samlmetadata+xml")
	var spMeta saml.EntityDescriptor
	require.NoError(t, xml.Unmarshal(metaResp.Body.Bytes(), &spMeta))
	require.Equal(t, "https://admin.example/saml/metadata", spMeta.EntityID)
	require.Len(t, spMeta.SPSSODescriptors, 1)
	require.Len(t, spMeta.SPSSODescriptors[0].AssertionConsumerServices, 2)
	require.Equal(t, "https://admin.example/saml/acs", spMeta.SPSSODescriptors[0].AssertionConsumerServices[0].Location)
	require.Equal(t, saml.HTTPPostBinding, spMeta.SPSSODescriptors[0].AssertionConsumerServices[0].Binding)
	require.NotNil(t, spMeta.SPSSODescriptors[0].AssertionConsumerServices[0].IsDefault)
	require.True(t, *spMeta.SPSSODescriptors[0].AssertionConsumerServices[0].IsDefault)
	require.Equal(t, "https://clubs.example/saml/acs", spMeta.SPSSODescriptors[0].AssertionConsumerServices[1].Location)
	require.Equal(t, saml.HTTPPostBinding, spMeta.SPSSODescriptors[0].AssertionConsumerServices[1].Binding)
	require.Len(t, spMeta.SPSSODescriptors[0].AttributeConsumingServices, 1)
	attrs := spMeta.SPSSODescriptors[0].AttributeConsumingServices[0].RequestedAttributes
	requested := make([]string, 0, len(attrs))
	for _, attr := range attrs {
		requested = append(requested, attr.Name)
	}
	require.Equal(t, []string{oidUID, oidDisplayName, oidGivenName, oidSurname, oidMail}, requested)
	require.NotNil(t, attrs[0].IsRequired)
	require.True(t, *attrs[0].IsRequired)
	require.NotNil(t, attrs[1].IsRequired)
	require.True(t, *attrs[1].IsRequired)
	require.NotNil(t, attrs[4].IsRequired)
	require.False(t, *attrs[4].IsRequired)

	// 2. Login page offers SAML only; the password form and endpoint are absent.
	loginPageResp := adminRequest(handler, http.MethodGet, "/login", nil, nil)
	require.Equal(t, http.StatusOK, loginPageResp.Code)
	require.Contains(t, loginPageResp.Body.String(), "/saml/login")
	require.NotContains(t, loginPageResp.Body.String(), `name="password"`)
	pwPost := adminRequest(handler, http.MethodPost, "/login", url.Values{"password": {testPassword}}, nil)
	require.Equal(t, http.StatusMethodNotAllowed, pwPost.Code)

	// 3. SP-initiated SAML login sets SameSite=None cookie and redirects to IdP.
	startResp := adminRequest(handler, http.MethodGet, "/saml/login", nil, nil)
	require.Equal(t, http.StatusSeeOther, startResp.Code)
	samlCookie := findCookie(t, startResp, samlLoginCookie)
	require.Equal(t, http.SameSiteNoneMode, samlCookie.SameSite)
	require.True(t, samlCookie.Secure)
	require.True(t, samlCookie.HttpOnly)

	authnReq, relayState := decodeRedirectAuthnRequest(t, startResp.Header().Get("Location"))
	require.NotEmpty(t, authnReq.ID)
	require.Equal(t, "https://admin.example/saml/acs", authnReq.AssertionConsumerServiceURL)
	require.Len(t, relayState, 64)

	// 4. Rejects wrong RelayState.
	badRelayResp := adminRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {"invalid"},
		"RelayState":   {secret()},
	}, samlCookie)
	require.Equal(t, http.StatusBadRequest, badRelayResp.Code)
	requireNoSession(t, badRelayResp)

	// 5. Rejects non-allowlisted subject with 403.
	deniedSAML := fakeIdP.signResponse(t, &spMeta, authnReq, "intruder@tum.de", nil)
	deniedResp := adminRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {deniedSAML},
		"RelayState":   {relayState},
	}, samlCookie)
	require.Equal(t, http.StatusForbidden, deniedResp.Code)
	requireNoSession(t, deniedResp)

	// 6. Accepts allowlisted subject, saves SAML display name and email, and starts an authenticated admin session.
	startResp2 := adminRequest(handler, http.MethodGet, "/saml/login", nil, nil)
	samlCookie2 := findCookie(t, startResp2, samlLoginCookie)
	authnReq2, relayState2 := decodeRedirectAuthnRequest(t, startResp2.Header().Get("Location"))
	validSAML := fakeIdP.signResponse(t, &spMeta, authnReq2, "ab12cde@tum.de", nil,
		saml.Attribute{
			FriendlyName: "displayName",
			Name:         oidDisplayName,
			NameFormat:   samlAttrNameFormat,
			Values:       []saml.AttributeValue{{Type: "xs:string", Value: "Max Mustermann"}},
		},
		saml.Attribute{
			FriendlyName: "mail",
			Name:         oidMail,
			NameFormat:   samlAttrNameFormat,
			Values:       []saml.AttributeValue{{Type: "xs:string", Value: "max.mustermann@tum.de"}},
		},
	)

	acsResp := adminRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {validSAML},
		"RelayState":   {relayState2},
	}, samlCookie2)
	require.Equal(t, http.StatusSeeOther, acsResp.Code, acsResp.Body.String())
	require.Equal(t, "/", acsResp.Header().Get("Location"))

	sessionC := findCookie(t, acsResp, sessionCookie)
	var session model.AdminSession
	require.NoError(t, db.First(&session, "token_hash = ?", digest(sessionC.Value)).Error)
	require.Equal(t, fakeIdP.metadata.EntityID, session.Issuer)
	require.Equal(t, "ab12cde@tum.de", session.Subject)

	var adminUser model.AdminUser
	require.NoError(t, db.First(&adminUser, "subject = ?", "ab12cde@tum.de").Error)
	require.Equal(t, "Max Mustermann", adminUser.DisplayName)
	require.Equal(t, "max.mustermann@tum.de", adminUser.Email)
	require.True(t, adminUser.LastLoginAt.Valid)

	dashResp := adminRequest(handler, http.MethodGet, "/", nil, sessionC)
	require.Equal(t, http.StatusOK, dashResp.Code)
	require.Contains(t, dashResp.Body.String(), "ab12cde@tum.de")
	require.Contains(t, dashResp.Body.String(), "Max Mustermann")

	// 7. Club-portal login uses clubs.example ACS and starts a session on clubs.example.
	club := model.ClubAccount{Name: "TUM Boring", AddedBy: "ab12cde@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "clubrep@tum.de"}).Error)
	clubStart := clubsRequest(handler, http.MethodGet, "/saml/login", nil, nil)
	require.Equal(t, http.StatusSeeOther, clubStart.Code)
	clubSAMLCookie := findCookie(t, clubStart, samlLoginCookie)
	clubReq, clubRelay := decodeRedirectAuthnRequest(t, clubStart.Header().Get("Location"))
	require.Equal(t, "https://clubs.example/saml/acs", clubReq.AssertionConsumerServiceURL)
	clubSAML := fakeIdP.signResponse(t, &spMeta, clubReq, "clubrep@tum.de", nil)

	// Replaying a clubs login flow against admin ACS is rejected.
	crossPortal := adminRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {clubSAML},
		"RelayState":   {clubRelay},
	}, clubSAMLCookie)
	require.Equal(t, http.StatusBadRequest, crossPortal.Code)
	requireNoSession(t, crossPortal)

	clubACS := clubsRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {clubSAML},
		"RelayState":   {clubRelay},
	}, clubSAMLCookie)
	require.Equal(t, http.StatusSeeOther, clubACS.Code, clubACS.Body.String())
	require.Equal(t, "/", clubACS.Header().Get("Location"))
	clubSessionC := findCookie(t, clubACS, sessionCookie)
	clubHome := clubsRequest(handler, http.MethodGet, "/", nil, clubSessionC)
	require.Equal(t, http.StatusSeeOther, clubHome.Code)
	require.Equal(t, "/1/events", clubHome.Header().Get("Location"))

	// 8. Wrong-portal sign-ins redirect to the user's actual portal without minting a cookie on the wrong host.
	clubOnAdminStart := adminRequest(handler, http.MethodGet, "/saml/login", nil, nil)
	clubOnAdminCookie := findCookie(t, clubOnAdminStart, samlLoginCookie)
	clubOnAdminReq, clubOnAdminRelay := decodeRedirectAuthnRequest(t, clubOnAdminStart.Header().Get("Location"))
	clubOnAdminSAML := fakeIdP.signResponse(t, &spMeta, clubOnAdminReq, "clubrep@tum.de", nil)
	clubOnAdminACS := adminRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {clubOnAdminSAML},
		"RelayState":   {clubOnAdminRelay},
	}, clubOnAdminCookie)
	require.Equal(t, http.StatusSeeOther, clubOnAdminACS.Code)
	require.Equal(t, "https://clubs.example/", clubOnAdminACS.Header().Get("Location"))
	requireNoSession(t, clubOnAdminACS)

	adminOnClubsStart := clubsRequest(handler, http.MethodGet, "/saml/login", nil, nil)
	adminOnClubsCookie := findCookie(t, adminOnClubsStart, samlLoginCookie)
	adminOnClubsReq, adminOnClubsRelay := decodeRedirectAuthnRequest(t, adminOnClubsStart.Header().Get("Location"))
	adminOnClubsSAML := fakeIdP.signResponse(t, &spMeta, adminOnClubsReq, "ab12cde@tum.de", nil)
	adminOnClubsACS := clubsRequest(handler, http.MethodPost, "/saml/acs", url.Values{
		"SAMLResponse": {adminOnClubsSAML},
		"RelayState":   {adminOnClubsRelay},
	}, adminOnClubsCookie)
	require.Equal(t, http.StatusSeeOther, adminOnClubsACS.Code)
	require.Equal(t, "https://admin.example/", adminOnClubsACS.Header().Get("Location"))
	requireNoSession(t, adminOnClubsACS)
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

func TestSAMLAcceptsProxiedClientAddress(t *testing.T) {
	_, _, spCertPEM, spKeyPEM := generateTestCertAndKey(t, "admin.example")
	fakeIdP := newFakeSAMLIdP(t)
	provider, err := newSAMLProvider(Config{
		BaseURL:      "https://admin.example",
		ClubsBaseURL: "https://clubs.example",
		SAML: SAMLConfig{
			CertPEM:     spCertPEM,
			KeyPEM:      spKeyPEM,
			idpMetadata: fakeIdP.metadata,
		},
	}, nil)
	require.NoError(t, err)

	spMeta := provider.metadata()
	for _, tc := range []struct {
		name   string
		portal portalKind
		acsURL string
	}{
		{name: "admin", portal: portalAdmin, acsURL: "https://admin.example/saml/acs"},
		{name: "clubs", portal: portalClub, acsURL: "https://clubs.example/saml/acs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := provider.spFor(tc.portal)
			require.NotNil(t, sp)

			authReq, err := sp.MakeAuthenticationRequest(
				sp.GetSSOBindingLocation(saml.HTTPRedirectBinding),
				saml.HTTPRedirectBinding,
				saml.HTTPPostBinding,
			)
			require.NoError(t, err)

			// fakeSAMLIdP sets SubjectConfirmationData.Address to 203.0.113.42 while
			// RemoteAddr simulates a reverse proxy (Traefik) on a Docker bridge IP.
			samlResponse := fakeIdP.signResponse(t, spMeta, authReq, "ab12cde@tum.de", nil)
			form := url.Values{"SAMLResponse": {samlResponse}}
			req := httptest.NewRequest(http.MethodPost, tc.acsURL, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.RemoteAddr = "172.18.0.2:54321"
			require.NoError(t, req.ParseForm())

			assertion, err := sp.ParseResponse(req, []string{authReq.ID})
			require.NoError(t, err)
			require.Equal(t, "ab12cde@tum.de", extractSAMLSubject(assertion, ""))
		})
	}
}

func TestSAMLValidationError(t *testing.T) {
	privateErr := errors.New("assertion SubjectConfirmationData Address mismatch")
	wrapped := &saml.InvalidResponseError{PrivateErr: privateErr}
	require.Equal(t, "Authentication failed", wrapped.Error())
	require.ErrorIs(t, samlValidationError(wrapped), privateErr)

	empty := &saml.InvalidResponseError{}
	require.Same(t, empty, samlValidationError(empty))

	other := errors.New("other error")
	require.Same(t, other, samlValidationError(other))
}
