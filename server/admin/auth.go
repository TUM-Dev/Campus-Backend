package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed templates/*.html style.css
var assets embed.FS

const (
	sessionCookie   = "__Host-campus-admin"
	sessionLifetime = time.Hour
	// passwordSubject is recorded for every password session; the password is shared.
	passwordSubject = "admin"
)

type server struct {
	db             *gorm.DB
	cfg            Config
	cron           *cron.CronService
	version        string
	started        time.Time
	templates      *template.Template
	passwordDigest []byte
	saml           *samlProvider
	oidc           *oidcProvider
	eventZone      *time.Location
}

// New returns the admin handler, or 404s when all required settings are unset.
func New(db *gorm.DB, jobs *cron.CronService, version string, cfg Config) (http.Handler, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if !cfg.configured() {
		return http.NotFoundHandler(), nil
	}
	return newHandler(db, jobs, version, cfg)
}

func newHandler(db *gorm.DB, jobs *cron.CronService, version string, cfg Config) (http.Handler, error) {
	eventZone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		return nil, fmt.Errorf("load event time zone: %w", err)
	}
	templates, err := template.New("admin").Funcs(template.FuncMap{"interval": intervalLabel}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse admin templates: %w", err)
	}
	var passwordDigest []byte
	if cfg.passwordEnabled() {
		passwordDigest, err = cfg.passwordDigest()
		if err != nil {
			return nil, err
		}
	}
	client := cfg.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	var samlAuth *samlProvider
	if cfg.samlEnabled() {
		samlAuth, err = newSAMLProvider(cfg, client)
		if err != nil {
			return nil, err
		}
	}
	var oidcAuth *oidcProvider
	if cfg.oidcEnabled() {
		oidcAuth, err = newOIDCProvider(cfg, client)
		if err != nil {
			return nil, err
		}
	}
	s := &server{
		db: db, cfg: cfg, cron: jobs, version: version, started: time.Now(), eventZone: eventZone,
		templates: templates, passwordDigest: passwordDigest, saml: samlAuth, oidc: oidcAuth,
	}
	if err := s.seedAllowedSubjects(); err != nil {
		return nil, fmt.Errorf("seed admin allowlist: %w", err)
	}
	// Sessions of an earlier password, disabled method, or removed subject stay revoked even if restored later.
	if err := s.revokeDisallowedSessions(); err != nil {
		return nil, fmt.Errorf("revoke disallowed admin sessions: %w", err)
	}
	return s.handler(), nil
}

// seedAllowedSubjects imports ADMIN_ALLOWED_SUBJECTS once when admin_users is empty.
func (s *server) seedAllowedSubjects() error {
	if len(s.cfg.AllowedSubjects) == 0 {
		return nil
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.AdminUser{}).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		seen := make(map[string]struct{}, len(s.cfg.AllowedSubjects))
		users := make([]model.AdminUser, 0, len(s.cfg.AllowedSubjects))
		for _, subject := range s.cfg.AllowedSubjects {
			if _, ok := seen[subject]; ok {
				continue
			}
			seen[subject] = struct{}{}
			users = append(users, model.AdminUser{
				Subject: subject,
				AddedBy: "env",
			})
		}
		if len(users) == 0 {
			return nil
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&users).Error
	})
}

func (s *server) revokeDisallowedSessions() error {
	var clauses []string
	args := []any{time.Now().Unix()}
	if s.cfg.passwordEnabled() {
		clauses = append(clauses, "(issuer = ? AND subject = ?)")
		args = append(args, s.cfg.sessionIssuer(), passwordSubject)
	}
	if s.saml != nil {
		clauses = append(clauses, "(issuer = ? AND subject IN (SELECT subject FROM admin_users))")
		args = append(args, s.saml.idpEntityID)
	}
	if s.oidc != nil {
		clauses = append(clauses, "(issuer = ? AND subject IN (SELECT subject FROM admin_users))")
		args = append(args, s.oidc.issuer)
	}
	return s.db.Where("expires_at <= ? OR NOT ("+strings.Join(clauses, " OR ")+")", args...).Delete(&model.AdminSession{}).Error
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/login", s.loginPage)
	if s.cfg.passwordEnabled() {
		mux.HandleFunc("POST /admin/login", s.passwordLogin)
	}
	if s.saml != nil {
		mux.HandleFunc("GET /admin/saml/metadata", s.samlMetadata)
		mux.HandleFunc("GET /admin/saml/login", s.samlLogin)
		mux.HandleFunc("POST /admin/saml/acs", s.samlACS)
	}
	if s.oidc != nil {
		mux.HandleFunc("GET /admin/oidc/login", s.oidcLogin)
		mux.HandleFunc("GET /admin/callback", s.oidcCallback)
	}
	mux.HandleFunc("GET /admin/signed-out", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "signed-out", nil)
	})
	mux.HandleFunc("GET /admin/style.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		body, err := assets.ReadFile("style.css")
		if err != nil {
			s.internalError(w, err)
			return
		}
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /admin/{$}", s.protected(s.dashboard))
	mux.HandleFunc("GET /admin/feeds", s.protected(s.feeds))
	mux.HandleFunc("POST /admin/feeds", s.protected(s.saveFeed))
	mux.HandleFunc("GET /admin/events", s.protected(s.events))
	mux.HandleFunc("GET /admin/events/{id}", s.protected(s.editEvent))
	// Two 10,000-character descriptions can expand to 240 KB when URL-encoded.
	mux.HandleFunc("POST /admin/events/{id}", s.protectedWithLimit(s.editEvent, 320<<10))
	mux.HandleFunc("POST /admin/events/{id}/visibility", s.protected(s.eventVisibility))
	mux.HandleFunc("GET /admin/groups", s.protected(s.groups))
	mux.HandleFunc("GET /admin/councils", s.protected(s.councils))
	mux.HandleFunc("GET /admin/ratings", s.protected(s.ratings))
	mux.HandleFunc("GET /admin/users", s.protected(s.users))
	mux.HandleFunc("POST /admin/users", s.protected(s.addUser))
	mux.HandleFunc("POST /admin/users/{id}/delete", s.protected(s.deleteUser))
	mux.HandleFunc("GET /admin/audit", s.protected(s.audit))
	mux.HandleFunc("POST /admin/logout", s.protected(s.logout))
	mux.Handle("GET /admin", http.RedirectHandler("/admin/", http.StatusSeeOther))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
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

func setCookie(w http.ResponseWriter, name, value string, lifetime time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(lifetime.Seconds()),
	})
}

func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

type loginView struct {
	Failed          bool
	PasswordEnabled bool
	SAMLEnabled     bool
	OIDCEnabled     bool
}

func (s *server) loginPage(w http.ResponseWriter, _ *http.Request) {
	s.render(w, "login", loginView{
		PasswordEnabled: s.cfg.passwordEnabled(),
		SAMLEnabled:     s.saml != nil,
		OIDCEnabled:     s.oidc != nil,
	})
}

func (s *server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid or oversized form.", http.StatusBadRequest)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "Invalid request origin.", http.StatusForbidden)
		return
	}
	// Both sides are SHA-256 digests, so the comparison always covers 32 bytes.
	submitted := sha256.Sum256([]byte(r.PostForm.Get("password")))
	if subtle.ConstantTimeCompare(submitted[:], s.passwordDigest) != 1 {
		log.Warn("admin password login failed")
		s.renderStatus(w, http.StatusUnauthorized, "login", loginView{
			Failed:          true,
			PasswordEnabled: s.cfg.passwordEnabled(),
			SAMLEnabled:     s.saml != nil,
			OIDCEnabled:     s.oidc != nil,
		})
		return
	}
	if err := s.startSession(w, r, s.cfg.sessionIssuer(), passwordSubject, time.Now().Add(sessionLifetime)); err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

// startSession replaces the browser's previous session and removes expired ones.
func (s *server) startSession(w http.ResponseWriter, r *http.Request, issuer, subject string, expires time.Time) error {
	sessionToken := secret()
	session := model.AdminSession{
		TokenHash: digest(sessionToken), Issuer: issuer, Subject: subject,
		CSRFToken: secret(), ExpiresAt: expires.Unix(),
	}
	err := s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		if old, err := r.Cookie(sessionCookie); err == nil {
			if err := tx.Delete(&model.AdminSession{}, "token_hash = ?", digest(old.Value)).Error; err != nil {
				return err
			}
		}
		if err := tx.Delete(&model.AdminSession{}, "expires_at <= ?", time.Now().Unix()).Error; err != nil {
			return err
		}
		return tx.Create(&session).Error
	})
	if err != nil {
		return err
	}
	setCookie(w, sessionCookie, sessionToken, time.Until(expires))
	return nil
}

func (s *server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || origin == s.cfg.BaseURL
}

func (s *server) allowedSubject(ctx context.Context, subject string) (*model.AdminUser, bool, error) {
	if subject == "" || len(subject) > 255 {
		return nil, false, nil
	}
	var user model.AdminUser
	err := s.db.WithContext(ctx).Where("subject = ?", subject).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if subtle.ConstantTimeCompare([]byte(user.Subject), []byte(subject)) != 1 {
		return nil, false, nil
	}
	return &user, true, nil
}

func (s *server) recordUserLogin(ctx context.Context, subject, displayName string) error {
	updates := map[string]any{
		"last_login_at": null.TimeFrom(time.Now().UTC()),
	}
	if displayName != "" {
		updates["display_name"] = displayName
	}
	return s.db.WithContext(ctx).Model(&model.AdminUser{}).Where("subject = ?", subject).Updates(updates).Error
}

// sessionAllowed reports whether the current configuration and allowlist still accept the session,
// and populates session.DisplayName when known.
func (s *server) sessionAllowed(ctx context.Context, session *model.AdminSession) (bool, error) {
	if s.cfg.passwordEnabled() && session.Issuer == s.cfg.sessionIssuer() && session.Subject == passwordSubject {
		return true, nil
	}
	if (s.saml != nil && session.Issuer == s.saml.idpEntityID) || (s.oidc != nil && session.Issuer == s.oidc.issuer) {
		user, ok, err := s.allowedSubject(ctx, session.Subject)
		if err != nil || !ok {
			return false, err
		}
		session.DisplayName = user.DisplayName
		return true, nil
	}
	return false, nil
}

type adminHandler func(http.ResponseWriter, *http.Request, model.AdminSession)

func (s *server) protected(next adminHandler) http.HandlerFunc {
	return s.protectedWithLimit(next, 64<<10)
}

func (s *server) protectedWithLimit(next adminHandler, limit int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || len(cookie.Value) != 64 {
			s.unauthenticated(w, r)
			return
		}
		var session model.AdminSession
		err = s.db.WithContext(r.Context()).Where("token_hash = ? AND expires_at > ?", digest(cookie.Value), time.Now().Unix()).First(&session).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			s.unauthenticated(w, r)
			return
		}
		if err != nil {
			s.internalError(w, err)
			return
		}
		allowed, err := s.sessionAllowed(r.Context(), &session)
		if err != nil {
			s.internalError(w, err)
			return
		}
		if !allowed {
			if err := s.db.WithContext(r.Context()).Delete(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error; err != nil {
				s.internalError(w, err)
				return
			}
			clearCookie(w, sessionCookie)
			http.Error(w, "Admin access has been revoked.", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid or oversized form.", http.StatusBadRequest)
				return
			}
			if !s.sameOrigin(r) {
				http.Error(w, "Invalid request origin.", http.StatusForbidden)
				return
			}
			if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(session.CSRFToken)) != 1 {
				http.Error(w, "Invalid CSRF token.", http.StatusForbidden)
				return
			}
		}
		next(w, r, session)
	}
}

func (s *server) unauthenticated(w http.ResponseWriter, r *http.Request) {
	clearCookie(w, sessionCookie)
	if r.Method == http.MethodGet {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	http.Error(w, "Admin login required.", http.StatusUnauthorized)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	if err := s.db.WithContext(r.Context()).Delete(&model.AdminSession{}, "token_hash = ?", session.TokenHash).Error; err != nil {
		s.internalError(w, err)
		return
	}
	clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/admin/signed-out", http.StatusSeeOther)
}

func (s *server) internalError(w http.ResponseWriter, err error) {
	log.WithError(err).Error("admin request failed")
	http.Error(w, "Admin request failed; see server logs.", http.StatusInternalServerError)
}
