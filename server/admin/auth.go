package admin

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed templates/*.html style.css event_editor.js event_image.js event_map.js
var assets embed.FS

const defaultCSP = "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// eventMapCSP relaxes defaultCSP for the event editors and reviews: MapLibre
// needs NavigaTUM's basemap, a same-origin worker and the data: icons in its
// stylesheet, and the image picker uploads to 'self' and previews a blob: URL.
const eventMapCSP = "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self' data: blob:; connect-src 'self' https://nav.tum.de; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func withEventMap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", eventMapCSP)
		next(w, r)
	}
}

type server struct {
	db        *gorm.DB
	cfg       Config
	cron      *cron.CronService
	version   string
	started   time.Time
	templates *template.Template
	sessions  *sessionPolicy
	// passwordDigest is set when the shared password is the sign-in method, saml when SAML is.
	passwordDigest []byte
	saml           *samlProvider
	newsSpread     newsSpreadPublisher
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
	templates, err := template.New("admin").Funcs(template.FuncMap{
		"interval": intervalLabel,
		"mapLibre": func() string { return mapLibrePath },
	}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse admin templates: %w", err)
	}
	s := &server{
		db:         db,
		cfg:        cfg,
		cron:       jobs,
		version:    version,
		started:    time.Now(),
		eventZone:  eventZone,
		templates:  templates,
		newsSpread: defaultNewsSpreadPublisher{cfg: cfg.NewsSpread},
	}
	if cfg.samlEnabled() {
		client := cfg.httpClient
		if client == nil {
			client = &http.Client{Timeout: 10 * time.Second}
		}
		if s.saml, err = newSAMLProvider(cfg, client); err != nil {
			return nil, err
		}
		s.sessions = newSAMLSessions(db, s.saml.idpEntityID)
	} else {
		if s.passwordDigest, err = cfg.passwordDigest(); err != nil {
			return nil, err
		}
		s.sessions = newPasswordSessions(db, cfg.PasswordSHA256)
	}
	if err := s.seedAllowedSubjects(); err != nil {
		return nil, fmt.Errorf("seed admin allowlist: %w", err)
	}
	// Sessions of an earlier password or IdP, the other sign-in method, or a removed subject stay revoked even if restored later.
	if err := s.sessions.revokeRejected(db); err != nil {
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
				Subject:                subject,
				NotifyModerationDigest: true,
				AddedBy:                "env",
			})
		}
		if len(users) == 0 {
			return nil
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&users).Error
	})
}

func (s *server) serveAsset(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		body, err := assets.ReadFile(path)
		if err != nil {
			s.internalError(w, err)
			return
		}
		_, _ = w.Write(body)
	}
}

func (s *server) adminMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.loginPage)
	if s.saml != nil {
		mux.HandleFunc("GET /saml/metadata", s.samlMetadata)
		mux.HandleFunc("GET /saml/login", s.samlLogin(portalAdmin))
		mux.HandleFunc("POST /saml/acs", s.samlACS(portalAdmin))
	} else {
		mux.HandleFunc("POST /login", s.passwordLogin)
	}
	mux.HandleFunc("GET /signed-out", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "signed-out", nil)
	})
	mux.HandleFunc("GET /style.css", s.serveAsset("style.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /event-editor.js", s.serveAsset("event_editor.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /event-image.js", s.serveAsset("event_image.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /event-map.js", s.serveAsset("event_map.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET "+mapLibrePath+"{file}", s.serveMapLibre)
	mux.HandleFunc("GET /{$}", s.protected(s.dashboard))
	mux.HandleFunc("GET /feeds", s.protected(s.feeds))
	mux.HandleFunc("POST /feeds", s.protected(s.saveFeed))
	mux.HandleFunc("POST /feeds/{id}/archive", s.protected(s.archiveFeed))
	mux.HandleFunc("GET /events", s.protected(s.events))
	mux.HandleFunc("GET /events/{id}", withEventMap(s.protected(s.editEvent)))
	mux.HandleFunc("POST /events/{id}", withEventMap(s.protectedWithLimit(s.editEvent, maxInfoscreenFormBytes)))
	mux.HandleFunc("POST /events/{id}/newsspread", s.protectedWithLimit(s.publishEventNewsSpread, maxInfoscreenFormBytes))
	mux.HandleFunc("POST /events/{id}/visibility", s.protected(s.eventVisibility))
	mux.HandleFunc("POST /event-images", s.protectedWithLimit(s.uploadEventImage, eventImageUploadLimit))
	mux.HandleFunc("GET /events/duplicates", s.protected(s.eventDuplicates))
	mux.HandleFunc("GET /infoscreen-images/{file}", s.protected(s.adminInfoscreenImage))
	mux.HandleFunc("GET /groups", s.protected(s.groups))
	mux.HandleFunc("GET /councils", s.protected(s.councils))
	mux.HandleFunc("GET /clubs", s.protected(s.clubs))
	mux.HandleFunc("GET /moderation", s.protected(s.moderationList))
	mux.HandleFunc("GET /moderation/{id}", withEventMap(s.protected(s.moderationDetail)))
	mux.HandleFunc("POST /moderation/{id}/approve", s.protectedWithLimit(s.approveModeration, maxInfoscreenFormBytes))
	mux.HandleFunc("POST /moderation/{id}/reject", s.protected(s.rejectModeration))
	mux.HandleFunc("POST /clubs", s.protected(s.createClub))
	mux.HandleFunc("GET /clubs/{id}", s.protected(s.clubDetail))
	mux.HandleFunc("POST /clubs/{id}/delete", s.protected(s.deleteClub))
	mux.HandleFunc("POST /clubs/{id}/members", s.protected(s.addClubMember))
	mux.HandleFunc("POST /clubs/{id}/members/{memberID}/delete", s.protected(s.deleteClubMember))
	mux.HandleFunc("POST /clubs/{id}/sources", s.protected(s.linkClubSource))
	mux.HandleFunc("POST /clubs/{id}/sources/{sourceID}/unlink", s.protected(s.unlinkClubSource))
	mux.HandleFunc("POST /clubs/{id}/directory", s.protected(s.linkClubDirectory))
	mux.HandleFunc("POST /clubs/{id}/directory/{linkID}/unlink", s.protected(s.unlinkClubDirectory))
	mux.HandleFunc("GET /ratings", s.protected(s.ratings))
	mux.HandleFunc("POST /ratings/moderate", s.protected(s.moderateRatings))
	mux.HandleFunc("GET /ratings/{kind}/{id}/image", s.protected(s.ratingImage))
	mux.HandleFunc("GET /users", s.protected(s.users))
	mux.HandleFunc("POST /users", s.protected(s.addUser))
	mux.HandleFunc("POST /users/me/notifications", s.protected(s.updateOwnNotifications))
	mux.HandleFunc("POST /users/{id}/delete", s.protected(s.deleteUser))
	mux.HandleFunc("GET /audit", s.protected(s.audit))
	mux.HandleFunc("POST /logout", s.protected(s.logout))
	return mux
}

func (s *server) clubsMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.clubLoginPage)
	if s.saml != nil && s.saml.clubsSP != nil {
		mux.HandleFunc("GET /saml/login", s.samlLogin(portalClub))
		mux.HandleFunc("POST /saml/acs", s.samlACS(portalClub))
	}
	mux.HandleFunc("GET /signed-out", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "club-signed-out", nil)
	})
	mux.HandleFunc("GET /style.css", s.serveAsset("style.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /event-editor.js", s.serveAsset("event_editor.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /event-image.js", s.serveAsset("event_image.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /event-map.js", s.serveAsset("event_map.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET "+mapLibrePath+"{file}", s.serveMapLibre)
	mux.HandleFunc("GET /{$}", s.protectedClub(s.clubHome))
	mux.HandleFunc("POST /logout", s.protectedClub(s.logout))
	mux.HandleFunc("GET /{clubID}/events", s.protectedClub(s.clubEvents))
	mux.HandleFunc("GET /{clubID}/events/new", withEventMap(s.protectedClub(s.clubNewEvent)))
	mux.HandleFunc("POST /{clubID}/events/new", withEventMap(s.protectedClubWithLimit(s.clubNewEvent, maxInfoscreenFormBytes)))
	mux.HandleFunc("GET /{clubID}/event-submissions/{reqID}", withEventMap(s.protectedClub(s.clubEditSubmission)))
	mux.HandleFunc("POST /{clubID}/event-submissions/{reqID}", withEventMap(s.protectedClubWithLimit(s.clubEditSubmission, maxInfoscreenFormBytes)))
	mux.HandleFunc("POST /{clubID}/event-submissions/{reqID}/withdraw", s.protectedClub(s.clubWithdrawSubmission))
	mux.HandleFunc("GET /{clubID}/events/{eventID}", withEventMap(s.protectedClub(s.clubProposeEventEdit)))
	mux.HandleFunc("POST /{clubID}/events/{eventID}", withEventMap(s.protectedClubWithLimit(s.clubProposeEventEdit, maxInfoscreenFormBytes)))
	mux.HandleFunc("POST /{clubID}/events/{eventID}/unpublish", s.protectedClub(s.clubUnpublishEvent))
	mux.HandleFunc("POST /{clubID}/event-images", s.protectedClubWithLimit(s.clubUploadEventImage, eventImageUploadLimit))
	mux.HandleFunc("GET /{clubID}/events/duplicates", s.protectedClub(s.clubEventDuplicates))
	mux.HandleFunc("GET /{clubID}/infoscreen-images/{file}", s.protectedClub(s.clubInfoscreenImage))
	mux.HandleFunc("GET /{clubID}/feeds", s.protectedClub(s.clubFeeds))
	mux.HandleFunc("POST /{clubID}/feeds/request", s.protectedClub(s.clubRequestFeed))
	mux.HandleFunc("POST /{clubID}/feed-submissions/{reqID}/withdraw", s.protectedClub(s.clubWithdrawFeedSubmission))
	mux.HandleFunc("GET /{clubID}/members", s.protectedClub(s.clubMembers))
	mux.HandleFunc("POST /{clubID}/members", s.protectedClub(s.clubAddMember))
	mux.HandleFunc("POST /{clubID}/members/{memberID}/delete", s.protectedClub(s.clubDeleteMember))
	return mux
}

func (s *server) handler() http.Handler {
	adminHost := s.cfg.AdminHost()
	clubsHost := s.cfg.ClubsHost()
	adminMux := s.adminMux()
	var clubsMux http.Handler
	if clubsHost != "" {
		clubsMux = s.clubsMux()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := NormalizeHost(r.Host)
		var target http.Handler
		switch {
		case adminHost != "" && host == adminHost:
			target = adminMux
		case clubsHost != "" && host == clubsHost:
			target = clubsMux
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", defaultCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		timeout := 15 * time.Second
		if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/newsspread") || strings.HasSuffix(r.URL.Path, "/approve")) {
			timeout = 60 * time.Second
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		target.ServeHTTP(w, r.WithContext(ctx))
	})
}

type loginView struct {
	Failed, SAML bool
}

func (s *server) loginPage(w http.ResponseWriter, _ *http.Request) {
	s.render(w, "login", loginView{SAML: s.saml != nil})
}

func (s *server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid or oversized form.", http.StatusBadRequest)
		return
	}
	if !sameOrigin(r, s.cfg.BaseURL) {
		http.Error(w, "Invalid request origin.", http.StatusForbidden)
		return
	}
	// Both sides are SHA-256 digests, so the comparison always covers 32 bytes.
	submitted := sha256.Sum256([]byte(r.PostForm.Get("password")))
	if subtle.ConstantTimeCompare(submitted[:], s.passwordDigest) != 1 {
		log.Warn("admin password login failed")
		s.renderStatus(w, http.StatusUnauthorized, "login", loginView{Failed: true})
		return
	}
	if err := s.sessions.start(w, r, passwordSubject, ""); err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func sameOrigin(r *http.Request, expectedOrigin string) bool {
	origin := r.Header.Get("Origin")
	return origin == "" || origin == expectedOrigin
}

type adminHandler func(http.ResponseWriter, *http.Request, model.AdminSession)

func (s *server) protected(next adminHandler) http.HandlerFunc {
	return s.protectedWithLimit(next, 64<<10)
}

func (s *server) protectedWithLimit(next adminHandler, limit int64) http.HandlerFunc {
	return s.protectedRole(next, limit, false)
}

func (s *server) protectedClub(next adminHandler) http.HandlerFunc {
	return s.protectedClubWithLimit(next, 64<<10)
}

func (s *server) protectedClubWithLimit(next adminHandler, limit int64) http.HandlerFunc {
	return s.protectedRole(next, limit, true)
}

func (s *server) protectedRole(next adminHandler, limit int64, clubPortal bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, displayName, err := s.sessions.validate(w, r)
		switch {
		case errors.Is(err, errNoSession):
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "Login required.", http.StatusUnauthorized)
			return
		case errors.Is(err, errSessionRevoked):
			http.Error(w, "Access has been revoked.", http.StatusForbidden)
			return
		case err != nil:
			s.internalError(w, err)
			return
		}
		if clubPortal {
			if len(session.ClubIDs) == 0 {
				http.Error(w, "Club access required.", http.StatusForbidden)
				return
			}
		} else if !session.IsAdmin {
			if r.Method == http.MethodGet && r.URL.Path == "/" && s.cfg.ClubsBaseURL != "" && len(session.ClubIDs) > 0 {
				http.Redirect(w, r, s.cfg.ClubsBaseURL+"/", http.StatusSeeOther)
				return
			}
			http.Error(w, "Admin access required.", http.StatusForbidden)
			return
		}
		session.DisplayName = displayName
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			parse := r.ParseForm
			if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "multipart/form-data" {
				// Keep uploads in memory: the limit bounds them, and the container may lack a temp directory.
				parse = func() error { return r.ParseMultipartForm(limit) }
			}
			if err := parse(); err != nil {
				http.Error(w, "Invalid or oversized form.", http.StatusBadRequest)
				return
			}
			expectedOrigin := s.cfg.BaseURL
			if clubPortal {
				expectedOrigin = s.cfg.ClubsBaseURL
			}
			if !sameOrigin(r, expectedOrigin) {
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

func (s *server) logout(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	if err := s.sessions.end(w, r, session); err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
}

func (s *server) internalError(w http.ResponseWriter, err error) {
	log.WithError(err).Error("admin request failed")
	http.Error(w, "Admin request failed; see server logs.", http.StatusInternalServerError)
}
