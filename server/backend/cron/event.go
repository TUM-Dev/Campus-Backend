package cron

import (
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	"github.com/microcosm-cc/bluemonday"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maxEventLinkRunes = 512

func (c *CronService) importEvent(source model.NewsSource, item *feedItem, sanitizer *bluemonday.Policy) error {
	link, err := url.Parse(item.Link)
	if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Hostname() == "" || link.User != nil ||
		strings.ContainsAny(item.Link, " \t\n\r") || utf8.RuneCountInString(item.Link) > maxEventLinkRunes {
		return errors.New("invalid event link: expected an absolute HTTP(S) URL with a host and at most 512 characters")
	}
	if !isValidMySQLDateTime(item.Published) {
		return errors.New("missing or invalid event start time")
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
	updates := []string{"title", "description", "starts_at", "ends_at", "date_only", "location"}
	if imageURL := pickNewsImageURL(&item.Item, source.Hook.String); imageURL != "" {
		file, err := c.saveImage(imageURL)
		if err != nil {
			log.WithError(err).WithField("url", imageURL).Warn("could not save event image")
		} else {
			event.FileID = null.IntFrom(file.File)
			updates = append(updates, "file")
		}
	}

	// Refresh details without changing visibility or clearing the previous image.
	return c.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{
			DoUpdates: clause.AssignmentColumns(updates),
		}).Create(&event).Error; err != nil {
			return err
		}
		// Mixed feeds can still have a legacy article for this exact URL.
		// news.link itself is case-insensitive.
		return tx.Where("src = ? AND link = CAST(? AS BINARY)", source.Source, item.Link).Delete(&model.News{}).Error
	})
}
