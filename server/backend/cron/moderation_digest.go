package cron

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	htmlTemplate "html/template"
	"os"
	"strings"
	textTemplate "text/template"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	log "github.com/sirupsen/logrus"
	"gopkg.in/gomail.v2"
	"gorm.io/gorm"
)

//go:embed email_templates/moderation_digest.gohtml
var htmlModerationDigestBody string

//go:embed email_templates/moderation_digest.txt.tmpl
var txtModerationDigestBody string

var moderationDigestLocation, moderationDigestLocationErr = time.LoadLocation("Europe/Berlin")

type moderationDigestItem struct {
	ID          uint64
	ClubName    string
	KindLabel   string
	Title       string
	SubmittedBy string
	SubmittedAt string
	ReviewURL   string
}

type moderationDigestData struct {
	TotalNew       int
	Events         []moderationDigestItem
	Feeds          []moderationDigestItem
	OlderPending   int64
	QueueURL       string
	PreferencesURL string
}

type mailSender func(*gomail.Message) error

func smtpConfigured() bool {
	return strings.TrimSpace(os.Getenv("SMTP_URL")) != ""
}

// moderationDigestDue runs once daily at or after 15:00 Europe/Berlin, with catch-up until 19:00.
func moderationDigestDue(now time.Time, lastRun int32) bool {
	if moderationDigestLocationErr != nil {
		log.WithError(moderationDigestLocationErr).Error("could not load time zone for moderation digest")
		return false
	}
	local := now.In(moderationDigestLocation)
	y, m, d := local.Date()
	start := time.Date(y, m, d, 15, 0, 0, 0, moderationDigestLocation)
	return !local.Before(start) && local.Hour() < 19 && int64(lastRun) < start.Unix()
}

func (c *CronService) moderationDigestCron() error {
	dialer, err := setupSMTPDialer()
	if err != nil {
		return err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("ADMIN_BASE_URL")), "/")
	return sendModerationDigest(c.db, time.Now().UTC(), baseURL, os.Getenv("SMTP_FROM"), func(m *gomail.Message) error {
		return dialer.DialAndSend(m)
	})
}

func moderationItemTitle(req model.ModerationRequest) string {
	var payload struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		English struct {
			Title string `json:"title"`
		} `json:"english"`
	}
	if err := json.Unmarshal([]byte(req.Payload), &payload); err != nil {
		return fmt.Sprintf("Request #%d", req.ID)
	}
	return cmp.Or(payload.Title, payload.English.Title, payload.URL, fmt.Sprintf("Request #%d", req.ID))
}

func moderationKindLabel(kind string) string {
	switch kind {
	case model.ModerationKindEventCreate:
		return "New event"
	case model.ModerationKindEventUpdate:
		return "Event edit"
	case model.ModerationKindFeedCreate:
		return "New feed"
	case model.ModerationKindFeedUpdate:
		return "Feed edit"
	default:
		return kind
	}
}

func sendModerationDigest(db *gorm.DB, now time.Time, baseURL, from string, send mailSender) error {
	var pending []model.ModerationRequest
	if err := db.Preload("Club").
		Where("status = ? AND notified_at IS NULL", model.ModerationStatusPending).
		Order("submitted_at ASC, id ASC").
		Find(&pending).Error; err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	var recipients []string
	if err := db.Model(&model.AdminUser{}).
		Distinct("email").
		Where("notify_moderation_digest = ? AND email <> ''", true).
		Order("email ASC").
		Pluck("email", &recipients).Error; err != nil {
		return err
	}
	if len(recipients) == 0 {
		log.Warn("moderation digest skipped: no admins have an email address and digest enabled")
		return nil
	}
	var olderPending int64
	if err := db.Model(&model.ModerationRequest{}).
		Where("status = ? AND notified_at IS NOT NULL", model.ModerationStatusPending).
		Count(&olderPending).Error; err != nil {
		return err
	}

	data := moderationDigestData{TotalNew: len(pending), OlderPending: olderPending}
	if baseURL != "" {
		data.QueueURL = baseURL + "/admin/moderation"
		data.PreferencesURL = baseURL + "/admin/users"
	}
	ids := make([]uint64, 0, len(pending))
	for _, req := range pending {
		ids = append(ids, req.ID)
		item := moderationDigestItem{
			ID: req.ID, ClubName: req.Club.Name, KindLabel: moderationKindLabel(req.Kind),
			Title: moderationItemTitle(req), SubmittedBy: req.SubmittedBy,
		}
		if req.SubmittedAt.Valid && moderationDigestLocation != nil {
			item.SubmittedAt = req.SubmittedAt.Time.In(moderationDigestLocation).Format("02 Jan 15:04")
		}
		if baseURL != "" {
			item.ReviewURL = fmt.Sprintf("%s/admin/moderation/%d", baseURL, req.ID)
		}
		if req.Kind == model.ModerationKindEventCreate || req.Kind == model.ModerationKindEventUpdate {
			data.Events = append(data.Events, item)
		} else {
			data.Feeds = append(data.Feeds, item)
		}
	}

	htmlTmpl, err := htmlTemplate.New("moderationDigestHTML").Parse(htmlModerationDigestBody)
	if err != nil {
		return err
	}
	txtTmpl, err := textTemplate.New("moderationDigestTXT").Parse(txtModerationDigestBody)
	if err != nil {
		return err
	}
	var htmlBuf, txtBuf bytes.Buffer
	if err := htmlTmpl.Execute(&htmlBuf, data); err != nil {
		return err
	}
	if err := txtTmpl.Execute(&txtBuf, data); err != nil {
		return err
	}

	noun := "submissions"
	if len(pending) == 1 {
		noun = "submission"
	}
	subject := fmt.Sprintf("[Campus Admin] %d new club %s awaiting moderation", len(pending), noun)
	senderAddr := cmp.Or(strings.TrimSpace(from), "noreply@tum.app")

	var sent int
	var failures []error
	for _, recipient := range recipients {
		m := gomail.NewMessage()
		m.SetAddressHeader("From", senderAddr, "TUM Campus App")
		m.SetHeader("To", recipient)
		m.SetDateHeader("Date", now)
		m.SetHeader("Subject", subject)
		m.SetBody("text/plain", txtBuf.String())
		m.AddAlternative("text/html", htmlBuf.String())
		if err := send(m); err != nil {
			log.WithError(err).WithField("recipient", recipient).Error("failed to send moderation digest email")
			failures = append(failures, err)
			continue
		}
		sent++
	}
	if sent == 0 {
		return errors.Join(failures...)
	}
	return db.Model(&model.ModerationRequest{}).
		Where("id IN ? AND status = ? AND notified_at IS NULL", ids, model.ModerationStatusPending).
		Update("notified_at", now).Error
}
