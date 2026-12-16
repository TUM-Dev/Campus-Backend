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

const defaultSAMLIDPMetadataURL = "https://tumidp.lrz.de/idp/shibboleth"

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
	AllowedSubjects []string
	// httpClient overrides the client used to fetch SAML IdP metadata in tests.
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
		c.SAML.SubjectAttribute != "" || c.SAML.idpMetadata != nil ||
		len(c.AllowedSubjects) > 0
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
	return c.BaseURL != "" || c.passwordEnabled() || c.samlEnabled()
}

func (c Config) validate() error {
	if !c.configured() {
		return nil
	}
	if !c.passwordEnabled() && !c.samlEnabled() {
		return fmt.Errorf("admin requires ADMIN_PASSWORD_SHA256 and/or SAML settings when ADMIN_BASE_URL is set")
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
