package cron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type trackedServiceDef struct {
	key     string
	labelDE string
	labelEN string
	pattern *regexp.Regexp
}

var trackedITServices = []trackedServiceDef{
	{key: "tumonline", labelDE: "TUMonline", labelEN: "TUMonline", pattern: tumonlineService},
	{key: "moodle", labelDE: "Moodle", labelEN: "Moodle", pattern: regexp.MustCompile(`(?i)\bmoodle\b`)},
	{key: "eduroam", labelDE: "eduroam / WLAN", labelEN: "eduroam / Wi-Fi", pattern: regexp.MustCompile(`(?i)\b(eduroam|wlan|wi-?fi)\b`)},
}

type parsedServiceStatus struct {
	Key       string
	Status    string
	MessageDE string
	MessageEN string
}

// parseTrackedServiceStatuses extracts active outage/maintenance states for TUMonline, Moodle, and eduroam
// from the TUM IT status page HTML.
func parseTrackedServiceStatuses(r io.Reader) ([]parsedServiceStatus, error) {
	doc, err := goquery.NewDocumentFromReader(r)
	if err != nil {
		return nil, err
	}
	var current *goquery.Selection
	var future, past bool
	doc.Find("h2").Each(func(_ int, heading *goquery.Selection) {
		switch strings.Join(strings.Fields(heading.Text()), " ") {
		case "Aktuelle Meldungen", "Current notifications":
			current = heading.NextUntil("h2")
		case "Angekündigte Meldungen", "Future notifications":
			future = true
		case "Beendete Meldungen ↑", "Past notifications ↑":
			past = true
		}
	})
	if current == nil || !future || !past || current.Find(".table-headers").Length() != 1 {
		return nil, fmt.Errorf("unrecognized TUM status page structure")
	}

	byKey := make(map[string]*parsedServiceStatus, len(trackedITServices))
	for _, svc := range trackedITServices {
		byKey[svc.key] = &parsedServiceStatus{Key: svc.key, Status: model.ServiceStatusOK}
	}

	var parseErr error
	current.Find("a.table-entry").Each(func(_ int, entry *goquery.Selection) {
		serviceText := strings.TrimSpace(entry.Find(".entry-service .mobile-bold").Text())
		title := strings.TrimSpace(entry.Find(".entry-problemtype").Text())
		if serviceText == "" || title == "" {
			parseErr = errors.New("unrecognized TUM status entry")
			return
		}
		isMaint := maintenanceNotice.MatchString(title)
		for _, def := range trackedITServices {
			if !def.pattern.MatchString(serviceText) {
				continue
			}
			st := byKey[def.key]
			if isMaint && st.Status != model.ServiceStatusDegraded {
				st.Status = model.ServiceStatusMaintenance
				st.MessageDE = fmt.Sprintf("%s wird derzeit gewartet (%s).", def.labelDE, title)
				st.MessageEN = fmt.Sprintf("%s is currently under maintenance (%s).", def.labelEN, title)
			} else if !isMaint {
				st.Status = model.ServiceStatusDegraded
				st.MessageDE = fmt.Sprintf("%s ist derzeit beeinträchtigt (%s).", def.labelDE, title)
				st.MessageEN = fmt.Sprintf("%s is currently degraded (%s).", def.labelEN, title)
			}
		}
	})

	if parseErr != nil {
		return nil, parseErr
	}
	out := make([]parsedServiceStatus, 0, len(trackedITServices))
	for _, def := range trackedITServices {
		out = append(out, *byKey[def.key])
	}
	return out, nil
}

type pushRecipient struct {
	DeviceID string `gorm:"column:device_id"`
	FCMToken string `gorm:"column:fcm_token"`
	Language string `gorm:"column:language"`
}

const outageDebounce = 10 * time.Minute

// Track the start across polls and restarts. Only a confirmed incident can
// produce a recovery, and a maintenance notice is never an all-clear.
func observeService(state *model.ServiceStatusState, latest parsedServiceStatus, now time.Time) string {
	incidentKey := func() string {
		return fmt.Sprintf("it-outage:%s:%d", latest.Key, state.OutageStartedAt.Time.Unix())
	}
	var event string
	switch latest.Status {
	case model.ServiceStatusDegraded:
		if !state.OutageConfirmed {
			// Discard stale evidence after a gap longer than two five-minute polls
			// plus a minute of scheduler jitter.
			if !state.OutageStartedAt.Valid || now.Sub(state.UpdatedAt) > 11*time.Minute {
				state.OutageStartedAt = null.TimeFrom(now)
			} else if now.Sub(state.OutageStartedAt.Time) >= outageDebounce {
				state.OutageConfirmed = true
				event = incidentKey()
			}
		}
	case model.ServiceStatusMaintenance:
		if !state.OutageConfirmed {
			state.OutageStartedAt = null.Time{}
		}
	case model.ServiceStatusOK:
		if state.OutageConfirmed {
			event = incidentKey()
		}
		state.OutageStartedAt = null.Time{}
		state.OutageConfirmed = false
	}
	state.Status = latest.Status
	state.MessageDE = latest.MessageDE
	state.MessageEN = latest.MessageEN
	state.UpdatedAt = now
	return event
}

// Serialize observations per service, then release the lock before calling FCM.
func syncAndNotifyServiceStatuses(ctx context.Context, db *gorm.DB, push scheduledPush, statuses []parsedServiceStatus, now time.Time) error {
	db = db.WithContext(ctx)
	now = now.Truncate(time.Second) // MySQL timestamps have second precision.
	var failures []error
	for _, latest := range statuses {
		var event string
		err := db.Transaction(func(tx *gorm.DB) error {
			state := model.ServiceStatusState{ServiceKey: latest.Key, UpdatedAt: now}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&state).Error; err != nil {
				return err
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&state).Error; err != nil {
				return err
			}
			if now.Before(state.UpdatedAt) {
				return nil
			}
			event = observeService(&state, latest, now)
			return tx.Save(&state).Error
		})
		if err != nil {
			return err
		}
		if event != "" && push.sender != nil && push.switches.allowsIT(latest.Status == model.ServiceStatusOK) {
			if err := sendServiceAlert(ctx, db, push.sender, latest, event); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func sendServiceAlert(ctx context.Context, db *gorm.DB, sender fcm.Sender, latest parsedServiceStatus, incidentKey string) error {
	query := db.Table("push_preferences p").
		Joins("JOIN push_devices d ON d.device_id = p.device_id").
		Select("p.device_id, d.fcm_token, p.language").
		Where("p.notify_it_status = 1 AND d.fcm_token <> ''")
	recovery := latest.Status == model.ServiceStatusOK
	if recovery {
		query = query.Joins("JOIN push_delivery_logs l ON l.device_id = p.device_id AND l.dedup_key = ?", incidentKey).
			Where("p.notify_it_recovery = 1")
	}
	var recipients []pushRecipient
	if err := query.Scan(&recipients).Error; err != nil {
		return err
	}
	var failures []error
	for _, r := range recipients {
		title, body := buildServiceStatusNotification(latest, r.Language)
		if err := sender.Send(ctx, fcm.Message{
			Token: r.FCMToken,
			Title: title,
			Body:  body,
			Data: map[string]string{
				"type":    "it_status",
				"service": latest.Key,
				"status":  latest.Status,
			},
		}); err != nil {
			log.WithError(err).WithFields(log.Fields{"device_id": r.DeviceID, "service": latest.Key}).Warn("failed to send IT status push")
			continue
		}
		// FCM acceptance is the strongest delivery signal available to the backend.
		if !recovery {
			entry := model.PushDeliveryLog{DeviceID: r.DeviceID, DedupKey: incidentKey}
			if err := db.Create(&entry).Error; err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func buildServiceStatusNotification(latest parsedServiceStatus, lang string) (string, string) {
	label := latest.Key
	for _, def := range trackedITServices {
		if def.key == latest.Key {
			if lang == "de" {
				label = def.labelDE
			} else {
				label = def.labelEN
			}
			break
		}
	}
	if latest.Status == model.ServiceStatusOK {
		if lang == "de" {
			return label + " wieder verfügbar", label + " läuft wieder normal."
		}
		return label + " recovered", label + " is back to normal."
	}
	if lang == "de" {
		body := latest.MessageDE
		if body == "" {
			body = label + " meldet eine Störung."
		}
		return label + " Status", body
	}
	body := latest.MessageEN
	if body == "" {
		body = label + " is experiencing an issue."
	}
	return label + " Status", body
}
