package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/crewjam/saml"
)

const (
	defaultSAMLIDPMetadataURL = "https://tumidp.lrz.de/idp/shibboleth"
	defaultOIDCIssuer         = "https://tumidp.lrz.de/idp/shibboleth"
	defaultOIDCAuthURL        = "https://login.tum.de/idp/profile/oidc/authorize"
	defaultOIDCTokenURL       = "https://login.tum.de/idp/profile/oidc/token"
	defaultOIDCJWKSURL        = "https://login.tum.de/idp/profile/oidc/keyset"
)

type OIDCConfig struct {
	ClientID         string
	ClientSecret     string
	Issuer           string
	AuthorizationURL string
	TokenURL         string
	JWKSURL          string
}

type SAMLConfig struct {
	EntityID         string
	IDPMetadataURL   string
	CertPEM          string
	KeyPEM           string
	SubjectAttribute string
	// idpMetadata overrides remote IdP metadata fetching in tests.
	idpMetadata *saml.EntityDescriptor
}

type Config struct {
	BaseURL string
	// PasswordSHA256 is the hex SHA-256 digest of the shared admin password.
	// An unsalted digest is only safe for a long, randomly generated password.
	PasswordSHA256  string
	SAML            SAMLConfig
	OIDC            OIDCConfig
	AllowedSubjects []string
	// httpClient overrides the client used for SAML metadata and OIDC token/JWKS requests in tests.
	httpClient *http.Client
}

func ConfigFromEnv() (Config, error) {
	certPEM, err := envOrFile("ADMIN_SAML_CERT_PEM", "ADMIN_SAML_CERT_FILE")
	if err != nil {
		return Config{}, err
	}
	keyPEM, err := envOrFile("ADMIN_SAML_KEY_PEM", "ADMIN_SAML_KEY_FILE")
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		BaseURL:        os.Getenv("ADMIN_BASE_URL"),
		PasswordSHA256: strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_SHA256"))),
		SAML: SAMLConfig{
			EntityID:         strings.TrimSpace(os.Getenv("ADMIN_SAML_ENTITY_ID")),
			IDPMetadataURL:   strings.TrimSpace(os.Getenv("ADMIN_SAML_IDP_METADATA_URL")),
			CertPEM:          certPEM,
			KeyPEM:           keyPEM,
			SubjectAttribute: strings.TrimSpace(os.Getenv("ADMIN_SAML_SUBJECT_ATTRIBUTE")),
		},
		OIDC: OIDCConfig{
			ClientID:         strings.TrimSpace(os.Getenv("ADMIN_OIDC_CLIENT_ID")),
			ClientSecret:     strings.TrimSpace(os.Getenv("ADMIN_OIDC_CLIENT_SECRET")),
			Issuer:           strings.TrimSpace(os.Getenv("ADMIN_OIDC_ISSUER")),
			AuthorizationURL: strings.TrimSpace(os.Getenv("ADMIN_OIDC_AUTH_URL")),
			TokenURL:         strings.TrimSpace(os.Getenv("ADMIN_OIDC_TOKEN_URL")),
			JWKSURL:          strings.TrimSpace(os.Getenv("ADMIN_OIDC_JWKS_URL")),
		},
	}
	for subject := range strings.SplitSeq(os.Getenv("ADMIN_ALLOWED_SUBJECTS"), ",") {
		if subject = strings.TrimSpace(subject); subject != "" {
			cfg.AllowedSubjects = append(cfg.AllowedSubjects, subject)
		}
	}
	return cfg, cfg.validate()
}

func envOrFile(valueKey, fileKey string) (string, error) {
	if value := strings.TrimSpace(os.Getenv(valueKey)); value != "" {
		return value, nil
	}
	path := strings.TrimSpace(os.Getenv(fileKey))
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", fileKey, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func (c Config) passwordEnabled() bool {
	return c.PasswordSHA256 != ""
}

func (c Config) samlEnabled() bool {
	return c.SAML.EntityID != "" || c.SAML.IDPMetadataURL != "" ||
		c.SAML.CertPEM != "" || c.SAML.KeyPEM != "" ||
		c.SAML.SubjectAttribute != "" || c.SAML.idpMetadata != nil
}

func (c Config) oidcEnabled() bool {
	return c.OIDC.ClientID != "" || c.OIDC.ClientSecret != "" ||
		c.OIDC.Issuer != "" || c.OIDC.AuthorizationURL != "" ||
		c.OIDC.TokenURL != "" || c.OIDC.JWKSURL != ""
}

func (c Config) oidcIssuer() string {
	if c.OIDC.Issuer != "" {
		return c.OIDC.Issuer
	}
	return defaultOIDCIssuer
}

func (c Config) oidcAuthURL() string {
	if c.OIDC.AuthorizationURL != "" {
		return c.OIDC.AuthorizationURL
	}
	return defaultOIDCAuthURL
}

func (c Config) oidcTokenURL() string {
	if c.OIDC.TokenURL != "" {
		return c.OIDC.TokenURL
	}
	return defaultOIDCTokenURL
}

func (c Config) oidcJWKSURL() string {
	if c.OIDC.JWKSURL != "" {
		return c.OIDC.JWKSURL
	}
	return defaultOIDCJWKSURL
}

func (c Config) samlEntityID() string {
	if c.SAML.EntityID != "" {
		return c.SAML.EntityID
	}
	return c.BaseURL + "/admin/saml/metadata"
}

func (c Config) samlIDPMetadataURL() string {
	if c.SAML.IDPMetadataURL != "" {
		return c.SAML.IDPMetadataURL
	}
	return defaultSAMLIDPMetadataURL
}

func (c Config) configured() bool {
	return c.BaseURL != "" || c.passwordEnabled() || c.samlEnabled() || c.oidcEnabled() || len(c.AllowedSubjects) > 0
}

func (c Config) validate() error {
	if !c.configured() {
		return nil
	}
	if !c.passwordEnabled() && !c.samlEnabled() && !c.oidcEnabled() {
		return fmt.Errorf("admin requires ADMIN_PASSWORD_SHA256, SAML, and/or OIDC settings when ADMIN_BASE_URL or ADMIN_ALLOWED_SUBJECTS is set")
	}
	if c.passwordEnabled() {
		if _, err := c.passwordDigest(); err != nil {
			return err
		}
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("ADMIN_BASE_URL must be an absolute HTTPS URL without credentials, query or fragment")
	}
	if u.Path != "" || u.RawPath != "" {
		return fmt.Errorf("ADMIN_BASE_URL must be an origin without a path or trailing slash")
	}
	if !isASCII(u.Host) {
		return fmt.Errorf("ADMIN_BASE_URL must write an internationalized host in its punycode (xn--) form")
	}
	// Browsers send the origin lowercased, in ASCII and without the default port; sameOrigin compares it verbatim.
	if canonical := canonicalOrigin(u); c.BaseURL != canonical {
		return fmt.Errorf("ADMIN_BASE_URL must be written as browsers send it in the Origin header, e.g. %q", canonical)
	}
	if c.samlEnabled() {
		if err := c.validateSAML(); err != nil {
			return err
		}
	}
	if c.oidcEnabled() {
		if err := c.validateOIDC(); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateOIDC() error {
	if c.OIDC.ClientID == "" || c.OIDC.ClientSecret == "" || len(c.AllowedSubjects) == 0 {
		return fmt.Errorf("admin OIDC requires a client ID, client secret and explicit ADMIN_ALLOWED_SUBJECTS allowlist")
	}
	for _, subject := range c.AllowedSubjects {
		if subject == "" || len(subject) > 255 {
			return fmt.Errorf("invalid admin allowlisted subject")
		}
	}
	for name, value := range map[string]string{
		"ADMIN_OIDC_ISSUER":    c.oidcIssuer(),
		"ADMIN_OIDC_AUTH_URL":  c.oidcAuthURL(),
		"ADMIN_OIDC_TOKEN_URL": c.oidcTokenURL(),
		"ADMIN_OIDC_JWKS_URL":  c.oidcJWKSURL(),
	} {
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%s must be an absolute HTTPS URL without credentials, query or fragment", name)
		}
	}
	if len(c.oidcIssuer()) > 255 {
		return fmt.Errorf("admin OIDC issuer is too long")
	}
	return nil
}

func (c Config) validateSAML() error {
	if c.SAML.CertPEM == "" || c.SAML.KeyPEM == "" {
		return fmt.Errorf("admin SAML requires both a service provider certificate and private key")
	}
	if _, _, err := parseSAMLKeyPair(c.SAML.CertPEM, c.SAML.KeyPEM); err != nil {
		return err
	}
	if len(c.AllowedSubjects) == 0 {
		return fmt.Errorf("admin SAML requires an explicit ADMIN_ALLOWED_SUBJECTS allowlist")
	}
	for _, subject := range c.AllowedSubjects {
		if subject == "" || len(subject) > 255 {
			return fmt.Errorf("invalid admin allowlisted subject")
		}
	}
	if len(c.samlEntityID()) > 255 {
		return fmt.Errorf("ADMIN_SAML_ENTITY_ID is too long")
	}
	if c.SAML.idpMetadata == nil {
		metadataURL := c.samlIDPMetadataURL()
		u, err := url.Parse(metadataURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("ADMIN_SAML_IDP_METADATA_URL must be an absolute HTTPS URL without credentials, query or fragment")
		}
	}
	return nil
}

func canonicalOrigin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := strings.TrimLeft(u.Port(), "0"); port != "" && port != "443" {
		host += ":" + port
	}
	return "https://" + host
}

func (c Config) passwordDigest() ([]byte, error) {
	digest, err := hex.DecodeString(c.PasswordSHA256)
	if err != nil || len(digest) != sha256.Size {
		return nil, fmt.Errorf("ADMIN_PASSWORD_SHA256 must be the 64-character hex SHA-256 of the admin password")
	}
	return digest, nil
}

// sessionIssuer binds sessions to the configured password, so rotating it signs everyone out.
func (c Config) sessionIssuer() string {
	fingerprint := sha256.Sum256([]byte("campus-admin-password\x00" + c.PasswordSHA256))
	return "password:" + hex.EncodeToString(fingerprint[:8])
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
