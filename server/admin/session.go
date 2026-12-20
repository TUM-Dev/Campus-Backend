package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
	// errWrongPortal means the subject may sign in, but lacks the role for the requested portal host.
	errWrongPortal = errors.New("subject does not have access to this portal")
	// errSessionExpired means the session would already have ended when it started.
	errSessionExpired = errors.New("admin session already expired")
)

type portalKind string

const (
	portalAny   portalKind = ""
	portalAdmin portalKind = "admin"
	portalClub  portalKind = "club"
)

// sessionPolicy decides which admin sessions are valid for the one configured sign-in method.
// It owns the session cookie, the stored sessions and their expiry.
type sessionPolicy struct {
	db   *gorm.DB
	mode sessionMode
}

// sessionPrincipal describes the roles a subject holds for the current request.
type sessionPrincipal struct {
	DisplayName string
	IsAdmin     bool
	ClubIDs     []uint64
}

func (p sessionPrincipal) allowed() bool {
	return p.IsAdmin || len(p.ClubIDs) > 0
}

func hasClub(session model.AdminSession, clubID uint64) bool {
	return slices.Contains(session.ClubIDs, clubID)
}

// sessionMode is what the password and SAML sign-in methods decide differently.
type sessionMode interface {
	// issuer is stored on every session the mode starts. Sessions with any other issuer belong to
	// another password, another IdP or the other sign-in method, and are rejected.
	issuer() string
	// holder returns the roles subject may hold and the name to show for it.
	holder(db *gorm.DB, subject string) (sessionPrincipal, error)
	// signedIn records that subject started a session, reporting displayName and optional email.
	signedIn(tx *gorm.DB, subject, displayName, email string) error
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
	_, err := p.startWithEmail(w, r, subject, displayName, "", notAfter...)
	return err
}

// withSubjectLock serializes sign-in and role removals for the same exact subject across connections.
func withSubjectLock(ctx context.Context, db *gorm.DB, subject string, fn func(tx *gorm.DB) error) error {
	return withSubjectLocks(ctx, db, []string{subject}, fn)
}

// withSubjectLocks acquires per-subject advisory locks in canonical sorted order on one pinned connection,
// preventing deadlocks against single-subject sign-in and removal locks.
func withSubjectLocks(ctx context.Context, db *gorm.DB, subjects []string, fn func(tx *gorm.DB) error) error {
	unique := make([]string, 0, len(subjects))
	for _, subject := range subjects {
		if subject != "" {
			unique = append(unique, subject)
		}
	}
	slices.Sort(unique)
	unique = slices.Compact(unique)
	if len(unique) == 0 {
		return db.WithContext(ctx).Transaction(fn)
	}
	return db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		acquiredKeys := make([]string, 0, len(unique))
		defer func() {
			releaseConn := conn.Session(&gorm.Session{NewDB: true, Context: context.WithoutCancel(ctx)})
			for i := len(acquiredKeys) - 1; i >= 0; i-- {
				releaseConn.Exec("SELECT RELEASE_LOCK(?)", acquiredKeys[i])
			}
		}()
		for _, subject := range unique {
			key := "campus_subj:" + digest(subject)[:40]
			var acquired null.Int
			if err := conn.Session(&gorm.Session{NewDB: true}).Raw("SELECT GET_LOCK(?, 10)", key).Scan(&acquired).Error; err != nil {
				return err
			}
			if !acquired.Valid || acquired.Int64 != 1 {
				return fmt.Errorf("could not acquire subject lock for %s", subject)
			}
			acquiredKeys = append(acquiredKeys, key)
		}
		return conn.Session(&gorm.Session{NewDB: true}).Transaction(func(tx *gorm.DB) error {
			return fn(tx.Session(&gorm.Session{NewDB: true}))
		})
	})
}

func (p *sessionPolicy) startWithEmail(w http.ResponseWriter, r *http.Request, subject, displayName, email string, notAfter ...time.Time) (sessionPrincipal, error) {
	return p.startForPortal(w, r, subject, displayName, email, portalAny, notAfter...)
}

func (p *sessionPolicy) startForPortal(w http.ResponseWriter, r *http.Request, subject, displayName, email string, portal portalKind, notAfter ...time.Time) (sessionPrincipal, error) {
	token := secret()
	var (
		expires   time.Time
		principal sessionPrincipal
	)
	err := withSubjectLock(r.Context(), p.db, subject, func(tx *gorm.DB) error {
		// Lock the holder's allowlist rows until the session is stored, so a concurrent removal
		// either rejects this sign-in or runs after it and revokes the new session.
		var err error
		if principal, err = p.mode.holder(tx.Clauses(clause.Locking{Strength: "UPDATE"}), subject); err != nil {
			return err
		}
		if !principal.allowed() {
			return errSubjectRejected
		}
		if portal == portalAdmin && !principal.IsAdmin || portal == portalClub && len(principal.ClubIDs) == 0 {
			return errWrongPortal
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
		if err := p.mode.signedIn(tx, subject, displayName, email); err != nil {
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
		if errors.Is(err, errWrongPortal) {
			return principal, err
		}
		return sessionPrincipal{}, err
	}
	setCookie(w, sessionCookie, token, time.Until(expires), http.SameSiteLaxMode)
	return principal, nil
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
	principal, err := p.accepts(session, now, func(subject string) (sessionPrincipal, error) {
		return p.mode.holder(db, subject)
	})
	if err != nil {
		return model.AdminSession{}, "", err
	}
	if !principal.allowed() {
		if err := db.Delete(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error; err != nil {
			return model.AdminSession{}, "", err
		}
		clearCookie(w, sessionCookie, http.SameSiteLaxMode)
		return model.AdminSession{}, "", errSessionRevoked
	}
	session.DisplayName = principal.DisplayName
	session.IsAdmin = principal.IsAdmin
	session.ClubIDs = principal.ClubIDs
	return session, principal.DisplayName, nil
}

// end deletes session and clears its cookie.
func (p *sessionPolicy) end(w http.ResponseWriter, r *http.Request, session model.AdminSession) error {
	if err := p.db.WithContext(r.Context()).Delete(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error; err != nil {
		return err
	}
	clearCookie(w, sessionCookie, http.SameSiteLaxMode)
	return nil
}

// revokeSubject unconditionally deletes all active sessions for subject (exact byte match)
// and cleans up expired sessions. Callers removing admin access use this so re-adding the
// subject later cannot revive a cookie kept alive by club membership.
func (p *sessionPolicy) revokeSubject(tx *gorm.DB, subject string) error {
	now := time.Now()
	if err := tx.Delete(&model.AdminSession{}, "expires_at <= ?", now.Unix()).Error; err != nil {
		return err
	}
	var stored []model.AdminSession
	result := tx.Session(&gorm.Session{NewDB: true}).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("expires_at > ? AND subject = ?", now.Unix(), subject).
		FindInBatches(&stored, revokeBatchSize, func(*gorm.DB, int) error {
			var rejected []string
			for _, session := range stored {
				if subtle.ConstantTimeCompare([]byte(session.Subject), []byte(subject)) == 1 {
					rejected = append(rejected, session.TokenHash)
				}
			}
			if len(rejected) == 0 {
				return nil
			}
			return tx.Session(&gorm.Session{NewDB: true}).Delete(&model.AdminSession{}, "token_hash IN ?", rejected).Error
		})
	return result.Error
}

// revokeRejected deletes the stored sessions the policy no longer accepts: all of them, or only those of subjects.
// db may be a transaction, so a subject removed from the allowlist loses its sessions together with the removal.
func (p *sessionPolicy) revokeRejected(db *gorm.DB, subjects ...string) error {
	now := time.Now()
	// Expiry needs no collation-sensitive comparison, so expired sessions go in one statement.
	if err := db.Delete(&model.AdminSession{}, "expires_at <= ?", now.Unix()).Error; err != nil {
		return err
	}
	query := db.Session(&gorm.Session{NewDB: true}).Model(&model.AdminSession{}).Where("expires_at > ?", now.Unix())
	holderDB := db.Session(&gorm.Session{NewDB: true})
	if len(subjects) > 0 {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"}).Where("subject IN ?", subjects)
		holderDB = holderDB.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	// Look each subject up once, however many sessions it holds.
	holders := make(map[string]sessionPrincipal)
	holder := func(subject string) (sessionPrincipal, error) {
		if principal, seen := holders[subject]; seen {
			return principal, nil
		}
		principal, err := p.mode.holder(holderDB, subject)
		if err == nil {
			holders[subject] = principal
		}
		return principal, err
	}
	var stored []model.AdminSession
	result := query.FindInBatches(&stored, revokeBatchSize, func(*gorm.DB, int) error {
		var rejected []string
		for _, session := range stored {
			principal, err := p.accepts(session, now, holder)
			if err != nil {
				return err
			}
			if !principal.allowed() {
				rejected = append(rejected, session.TokenHash)
			}
		}
		if len(rejected) == 0 {
			return nil
		}
		return db.Session(&gorm.Session{NewDB: true}).Delete(&model.AdminSession{}, "token_hash IN ?", rejected).Error
	})
	return result.Error
}

// accepts is the one rule for which stored sessions are valid, used per request and by revokeRejected.
// It compares in Go because the admin_sessions columns use a case-insensitive collation.
// holder is the mode's holder lookup; revokeRejected memoizes it.
func (p *sessionPolicy) accepts(session model.AdminSession, now time.Time, holder func(subject string) (sessionPrincipal, error)) (sessionPrincipal, error) {
	if session.ExpiresAt <= now.Unix() || session.Issuer != p.mode.issuer() {
		return sessionPrincipal{}, nil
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
func (passwordMode) holder(_ *gorm.DB, subject string) (sessionPrincipal, error) {
	return sessionPrincipal{IsAdmin: subject == passwordSubject}, nil
}

func (passwordMode) signedIn(*gorm.DB, string, string, string) error {
	return nil
}

// samlMode binds sessions to the IdP and admits allowlisted admin and club subjects.
type samlMode struct {
	idpEntityID string
}

func (m samlMode) issuer() string {
	return m.idpEntityID
}

func (samlMode) holder(db *gorm.DB, subject string) (sessionPrincipal, error) {
	if subject == "" || len(subject) > 255 {
		return sessionPrincipal{}, nil
	}
	var principal sessionPrincipal
	var user model.AdminUser
	err := db.Session(&gorm.Session{}).Where("subject = ?", subject).First(&user).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return sessionPrincipal{}, err
	}
	// utf8mb4_bin ignores trailing spaces, so the lookup also matches "subject "; only an exact match counts.
	if err == nil && subtle.ConstantTimeCompare([]byte(user.Subject), []byte(subject)) == 1 {
		principal.IsAdmin = true
		principal.DisplayName = user.DisplayName
	}
	var members []model.ClubMember
	if err := db.Session(&gorm.Session{}).Where("subject = ?", subject).Order("club_id ASC").Find(&members).Error; err != nil {
		return sessionPrincipal{}, err
	}
	for _, member := range members {
		if subtle.ConstantTimeCompare([]byte(member.Subject), []byte(subject)) != 1 {
			continue
		}
		principal.ClubIDs = append(principal.ClubIDs, member.ClubID)
		if principal.DisplayName == "" && member.DisplayName != "" {
			principal.DisplayName = member.DisplayName
		}
	}
	return principal, nil
}

// signedIn stores the sign-in time, the IdP display name, and fills empty admin email without overwriting manual edits.
func (samlMode) signedIn(tx *gorm.DB, subject, displayName, email string) error {
	updates := map[string]any{"last_login_at": null.TimeFrom(time.Now().UTC())}
	if displayName != "" {
		updates["display_name"] = displayName
	}
	if err := tx.Model(&model.AdminUser{}).Where("subject = ?", subject).Updates(updates).Error; err != nil {
		return err
	}
	if email != "" {
		if err := tx.Model(&model.AdminUser{}).Where("subject = ? AND email = ''", subject).Update("email", email).Error; err != nil {
			return err
		}
	}
	return tx.Model(&model.ClubMember{}).Where("subject = ?", subject).Updates(updates).Error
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
