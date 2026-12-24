package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/TUM-Dev/Campus-Backend/server/internal/newsspread"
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
	BaseURL      string
	ClubsBaseURL string
	// PasswordSHA256 is the hex SHA-256 digest of the shared admin password.
	// An unsalted digest is only safe for a long, randomly generated password.
	PasswordSHA256  string
	SAML            SAMLConfig
	NewsSpread      newsspread.Config
	AllowedSubjects []string
	// httpClient overrides the client used for SAML metadata requests in tests.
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
		ClubsBaseURL:   os.Getenv("CLUBS_BASE_URL"),
		PasswordSHA256: strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_SHA256"))),
		SAML: SAMLConfig{
			EntityID:         strings.TrimSpace(os.Getenv("ADMIN_SAML_ENTITY_ID")),
			IDPMetadataURL:   strings.TrimSpace(os.Getenv("ADMIN_SAML_IDP_METADATA_URL")),
			CertPEM:          certPEM,
			KeyPEM:           keyPEM,
			SubjectAttribute: strings.TrimSpace(os.Getenv("ADMIN_SAML_SUBJECT_ATTRIBUTE")),
		},
		NewsSpread: newsspread.ConfigFromEnv(),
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

func (c Config) samlEntityID() string {
	if c.SAML.EntityID != "" {
		return c.SAML.EntityID
	}
	return c.BaseURL + "/saml/metadata"
}

// AdminHost returns the canonical host[:port] of ADMIN_BASE_URL, or "" if unset or invalid.
func (c Config) AdminHost() string {
	return originHost(c.BaseURL)
}

// ClubsHost returns the canonical host[:port] of CLUBS_BASE_URL, or "" if unset or invalid.
func (c Config) ClubsHost() string {
	return originHost(c.ClubsBaseURL)
}

// NormalizeHost canonicalizes an HTTP Host header for matching against configured origins.
// It lowercases the hostname, brackets IPv6 literals, and strips the default HTTPS port (:443).
func NormalizeHost(hostport string) string {
	if hostport == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port == "" {
		return strings.ToLower(hostport)
	}
	host = strings.ToLower(host)
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "443" {
		return host
	}
	return host + ":" + port
}

func originHost(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return ""
	}
	return strings.TrimPrefix(canonicalOrigin(u), "https://")
}

func (c Config) samlIDPMetadataURL() string {
	if c.SAML.IDPMetadataURL != "" {
		return c.SAML.IDPMetadataURL
	}
	return defaultSAMLIDPMetadataURL
}

func (c Config) configured() bool {
	return c.BaseURL != "" || c.ClubsBaseURL != "" || c.passwordEnabled() || c.samlEnabled() || len(c.AllowedSubjects) > 0
}

func (c Config) validate() error {
	if err := c.NewsSpread.Validate(); err != nil {
		return err
	}
	if !c.configured() {
		return nil
	}
	if c.passwordEnabled() == c.samlEnabled() {
		return fmt.Errorf("admin requires either ADMIN_PASSWORD_SHA256 or SAML settings, not both")
	}
	if c.passwordEnabled() {
		if _, err := c.passwordDigest(); err != nil {
			return err
		}
	}
	if err := validateOrigin("ADMIN_BASE_URL", c.BaseURL); err != nil {
		return err
	}
	if c.ClubsBaseURL != "" {
		if err := validateOrigin("CLUBS_BASE_URL", c.ClubsBaseURL); err != nil {
			return err
		}
		if c.ClubsBaseURL == c.BaseURL {
			return fmt.Errorf("CLUBS_BASE_URL must use a different host than ADMIN_BASE_URL")
		}
	}
	for _, subject := range c.AllowedSubjects {
		if subject == "" || len(subject) > 255 {
			return fmt.Errorf("invalid admin allowlisted subject")
		}
	}
	if c.samlEnabled() {
		if err := c.validateSAML(); err != nil {
			return err
		}
	}
	return nil
}

func validateOrigin(envName, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s must be an absolute HTTPS URL without credentials, query or fragment", envName)
	}
	if u.Path != "" || u.RawPath != "" {
		return fmt.Errorf("%s must be an origin without a path or trailing slash", envName)
	}
	if !isASCII(u.Host) {
		return fmt.Errorf("%s must write an internationalized host in its punycode (xn--) form", envName)
	}
	// Browsers send the origin lowercased, in ASCII and without the default port; sameOrigin compares it verbatim.
	if canonical := canonicalOrigin(u); raw != canonical {
		return fmt.Errorf("%s must be written as browsers send it in the Origin header, e.g. %q", envName, canonical)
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

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
