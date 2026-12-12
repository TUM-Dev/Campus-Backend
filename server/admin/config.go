package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
)

type Config struct {
	BaseURL string
	// PasswordSHA256 is the hex SHA-256 digest of the shared admin password.
	// An unsalted digest is only safe for a long, randomly generated password.
	PasswordSHA256 string
}

func ConfigFromEnv() (Config, error) {
	cfg := Config{
		BaseURL:        os.Getenv("ADMIN_BASE_URL"),
		PasswordSHA256: strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_SHA256"))),
	}
	return cfg, cfg.validate()
}

func (c Config) configured() bool {
	return c.BaseURL != "" || c.PasswordSHA256 != ""
}

func (c Config) validate() error {
	if !c.configured() {
		return nil
	}
	if _, err := c.passwordDigest(); err != nil {
		return err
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
