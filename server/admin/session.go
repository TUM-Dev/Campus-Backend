package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	sessionCookie   = "__Host-campus-admin"
	sessionLifetime = time.Hour
	// passwordSubject is recorded for every password session; the password is shared.
	passwordSubject = "admin"
	// revokeBatchSize bounds how many sessions revokeRejected loads and deletes per statement.
	revokeBatchSize = 500
)

var (
	// errNoSession means the request has no usable session: no cookie, an unknown token, or an expired session.
	errNoSession = errors.New("no admin session")
	// errSessionRevoked means the policy no longer accepts the request's session; it has been deleted.
	errSessionRevoked = errors.New("admin session revoked")
	// errSubjectRejected means the configured sign-in method does not let the subject hold a session.
	errSubjectRejected = errors.New("subject may not hold an admin session")
	// errSessionExpired means the session would already have ended when it started.
	errSessionExpired = errors.New("admin session already expired")
)

// sessionPolicy decides which admin sessions are valid for the one configured sign-in method.
// It owns the session cookie, the stored sessions and their expiry.
type sessionPolicy struct {
	db   *gorm.DB
	mode sessionMode
}

// sessionMode is what the password and SAML sign-in methods decide differently.
type sessionMode interface {
	// issuer is stored on every session the mode starts. Sessions with any other issuer belong to
	// another password, another IdP or the other sign-in method, and are rejected.
	issuer() string
	// holder reports whether subject may hold a session, and the name to show for it.
	holder(db *gorm.DB, subject string) (displayName string, ok bool, err error)
	// signedIn records that subject started a session, reporting displayName.
	signedIn(tx *gorm.DB, subject, displayName string) error
}

// newPasswordSessions returns the policy for the shared password with the given hex SHA-256 digest.
// Only passwordSubject may hold a session, and only until the password changes.
func newPasswordSessions(db *gorm.DB, passwordSHA256 string) *sessionPolicy {
	fingerprint := sha256.Sum256([]byte("campus-admin-password\x00" + passwordSHA256))
	return &sessionPolicy{db: db, mode: passwordMode{fingerprint: "password:" + hex.EncodeToString(fingerprint[:8])}}
}

// newSAMLSessions returns the policy for SAML sign-in through the IdP with the given entity ID.
// Only allowlisted subjects may hold a session.
func newSAMLSessions(db *gorm.DB, idpEntityID string) *sessionPolicy {
	return &sessionPolicy{db: db, mode: samlMode{idpEntityID: idpEntityID}}
}

// start begins a session for subject and sets its cookie, replacing the browser's previous session.
// The session lasts sessionLifetime, or until the earliest notAfter.
// It returns errSubjectRejected if subject may not hold a session, and errSessionExpired if the session would already be over.
func (p *sessionPolicy) start(w http.ResponseWriter, r *http.Request, subject, displayName string, notAfter ...time.Time) error {
	token := secret()
	var expires time.Time
	err := p.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		// Lock the holder's allowlist row until the session is stored, so a concurrent removal
		// either rejects this sign-in or runs after it and revokes the new session.
		if _, ok, err := p.mode.holder(tx.Clauses(clause.Locking{Strength: "UPDATE"}), subject); err != nil || !ok {
			if err != nil {
				return err
			}
			return errSubjectRejected
		}
		// Read the clock after the lookup, which may have waited for that lock.
		now := time.Now()
		expires = now.Add(sessionLifetime)
		for _, limit := range notAfter {
			if limit.Before(expires) {
				expires = limit
			}
		}
		if expires.Unix() <= now.Unix() {
			return errSessionExpired
		}
		session := model.AdminSession{
			TokenHash: digest(token), Issuer: p.mode.issuer(), Subject: subject,
			CSRFToken: secret(), ExpiresAt: expires.Unix(),
		}
		if err := p.mode.signedIn(tx, subject, displayName); err != nil {
			return err
		}
		if old, err := r.Cookie(sessionCookie); err == nil {
			if err := tx.Delete(&model.AdminSession{}, "token_hash = ?", digest(old.Value)).Error; err != nil {
				return err
			}
		}
		if err := tx.Delete(&model.AdminSession{}, "expires_at <= ?", now.Unix()).Error; err != nil {
			return err
		}
		return tx.Create(&session).Error
	})
	if err != nil {
		return err
	}
	setCookie(w, sessionCookie, token, time.Until(expires), http.SameSiteLaxMode)
	return nil
}

// validate returns the request's session and the name to show for its holder.
// It returns errNoSession if there is no usable session, and errSessionRevoked if the policy
// no longer accepts it; in both cases it clears the cookie, and a revoked session is deleted.
func (p *sessionPolicy) validate(w http.ResponseWriter, r *http.Request) (model.AdminSession, string, error) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || len(cookie.Value) != 64 {
		clearCookie(w, sessionCookie, http.SameSiteLaxMode)
		return model.AdminSession{}, "", errNoSession
	}
	db := p.db.WithContext(r.Context())
	now := time.Now()
	// An expired session asks for a new sign-in instead of counting as revoked.
	var session model.AdminSession
	err = db.Where("token_hash = ? AND expires_at > ?", digest(cookie.Value), now.Unix()).First(&session).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		clearCookie(w, sessionCookie, http.SameSiteLaxMode)
		return model.AdminSession{}, "", errNoSession
	}
	if err != nil {
		return model.AdminSession{}, "", err
	}
	displayName, ok, err := p.accepts(session, now, func(subject string) (string, bool, error) {
		return p.mode.holder(db, subject)
	})
	if err != nil {
		return model.AdminSession{}, "", err
	}
	if !ok {
		if err := db.Delete(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error; err != nil {
			return model.AdminSession{}, "", err
		}
		clearCookie(w, sessionCookie, http.SameSiteLaxMode)
		return model.AdminSession{}, "", errSessionRevoked
	}
	return session, displayName, nil
}

// end deletes session and clears its cookie.
func (p *sessionPolicy) end(w http.ResponseWriter, r *http.Request, session model.AdminSession) error {
	if err := p.db.WithContext(r.Context()).Delete(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error; err != nil {
		return err
	}
	clearCookie(w, sessionCookie, http.SameSiteLaxMode)
	return nil
}

// revokeRejected deletes the stored sessions the policy no longer accepts: all of them, or only those of subjects.
// db may be a transaction, so a subject removed from the allowlist loses its sessions together with the removal.
func (p *sessionPolicy) revokeRejected(db *gorm.DB, subjects ...string) error {
	now := time.Now()
	// Expiry needs no collation-sensitive comparison, so expired sessions go in one statement.
	if err := db.Delete(&model.AdminSession{}, "expires_at <= ?", now.Unix()).Error; err != nil {
		return err
	}
	query := db.Model(&model.AdminSession{}).Where("expires_at > ?", now.Unix())
	if len(subjects) > 0 {
		query = query.Where("subject IN ?", subjects)
	}
	// Look each subject up once, however many sessions it holds.
	holders := make(map[string]bool)
	holder := func(subject string) (string, bool, error) {
		if ok, seen := holders[subject]; seen {
			return "", ok, nil
		}
		_, ok, err := p.mode.holder(db, subject)
		if err == nil {
			holders[subject] = ok
		}
		return "", ok, err
	}
	var stored []model.AdminSession
	result := query.FindInBatches(&stored, revokeBatchSize, func(*gorm.DB, int) error {
		var rejected []string
		for _, session := range stored {
			_, ok, err := p.accepts(session, now, holder)
			if err != nil {
				return err
			}
			if !ok {
				rejected = append(rejected, session.TokenHash)
			}
		}
		if len(rejected) == 0 {
			return nil
		}
		return db.Delete(&model.AdminSession{}, "token_hash IN ?", rejected).Error
	})
	return result.Error
}

// accepts is the one rule for which stored sessions are valid, used per request and by revokeRejected.
// It compares in Go because the admin_sessions columns use a case-insensitive collation.
// holder is the mode's holder lookup; revokeRejected memoizes it.
func (p *sessionPolicy) accepts(session model.AdminSession, now time.Time, holder func(subject string) (string, bool, error)) (displayName string, ok bool, err error) {
	if session.ExpiresAt <= now.Unix() || session.Issuer != p.mode.issuer() {
		return "", false, nil
	}
	return holder(session.Subject)
}

// passwordMode binds sessions to the configured password, so rotating it signs everyone out.
type passwordMode struct {
	fingerprint string
}

func (m passwordMode) issuer() string {
	return m.fingerprint
}

// holder ignores the allowlist: the shared password admits only passwordSubject.
func (passwordMode) holder(_ *gorm.DB, subject string) (string, bool, error) {
	return "", subject == passwordSubject, nil
}

func (passwordMode) signedIn(*gorm.DB, string, string) error {
	return nil
}

// samlMode binds sessions to the IdP and admits allowlisted subjects.
type samlMode struct {
	idpEntityID string
}

func (m samlMode) issuer() string {
	return m.idpEntityID
}

func (samlMode) holder(db *gorm.DB, subject string) (string, bool, error) {
	if subject == "" || len(subject) > 255 {
		return "", false, nil
	}
	var user model.AdminUser
	err := db.Where("subject = ?", subject).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	// utf8mb4_bin ignores trailing spaces, so the lookup also matches "subject "; only an exact match counts.
	if subtle.ConstantTimeCompare([]byte(user.Subject), []byte(subject)) != 1 {
		return "", false, nil
	}
	return user.DisplayName, true, nil
}

// signedIn stores the sign-in time and the name the IdP reported, keeping the stored name if it reported none.
func (samlMode) signedIn(tx *gorm.DB, subject, displayName string) error {
	updates := map[string]any{
		"last_login_at": null.TimeFrom(time.Now().UTC()),
	}
	if displayName != "" {
		updates["display_name"] = displayName
	}
	return tx.Model(&model.AdminUser{}).Where("subject = ?", subject).Updates(updates).Error
}

func secret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func digest(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

// setCookie sets a host-only cookie that only HTTPS requests carry and scripts cannot read.
func setCookie(w http.ResponseWriter, name, value string, lifetime time.Duration, sameSite http.SameSite) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true,
		SameSite: sameSite, MaxAge: int(lifetime.Seconds()),
	})
}

func clearCookie(w http.ResponseWriter, name string, sameSite http.SameSite) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Path: "/", Secure: true, HttpOnly: true,
		SameSite: sameSite, MaxAge: -1,
	})
}
