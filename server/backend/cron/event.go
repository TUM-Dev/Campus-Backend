package cron

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"github.com/microcosm-cc/bluemonday"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm/clause"
)

const maxEventLinkRunes = 512

func (c *CronService) importEvent(source model.NewsSource, item *feedItem, sanitizer *bluemonday.Policy) error {
	// Never substitute the time of import for a missing event start.
	if item.Link == "" || utf8.RuneCountInString(item.Link) > maxEventLinkRunes || !isValidMySQLDateTime(item.Published) {
		return errors.New("missing or invalid link or start time")
	}

	description := item.Description
	if strings.TrimSpace(description) == "" {
		description = extractHTMLDescriptionFallback(item.Content, item.Title)
	}
	event := model.Event{
		SourceID:    null.IntFrom(source.Source),
		Link:        null.StringFrom(item.Link),
		Title:       truncateUTF8Bytes(item.Title, maxNewsDescriptionBytes),
		Description: truncateUTF8Bytes(sanitizer.Sanitize(description), maxNewsDescriptionBytes),
		StartsAt:    item.Published,
		DateOnly:    item.dateOnly,
		Location:    null.NewString(item.location, item.location != ""),
		Published:   true,
	}
	if item.dateOnly {
		// Heilbronn publishes calendar dates without a time or offset.
		berlin, err := time.LoadLocation("Europe/Berlin")
		if err != nil {
			return err
		}
		y, m, d := item.Published.Date()
		event.StartsAt = time.Date(y, m, d, 0, 0, 0, 0, berlin)
	}
	if end, err := time.Parse(time.RFC1123Z, item.Extensions.Value("", "eventEnd")); err == nil && end.After(event.StartsAt) && isValidMySQLDateTime(end) {
		event.EndsAt = null.TimeFrom(end)
	}
	if imageURL := pickNewsImageURL(&item.Item, source.Hook.String); imageURL != "" {
		file, err := c.saveImage(imageURL)
		if err != nil {
			log.WithError(err).WithField("url", imageURL).Warn("could not save event image")
		} else {
			event.FileID = null.IntFrom(file.File)
		}
	}

	// Update rescheduled events in place. Preserve the ID, publication decision
	// and organizer across imports. Manual rows never match (source_id IS NULL).
	return c.db.Omit(clause.Associations).Clauses(clause.OnConflict{
		DoUpdates: clause.AssignmentColumns([]string{"title", "description", "starts_at", "ends_at", "date_only", "location", "file"}),
	}).Create(&event).Error
}
