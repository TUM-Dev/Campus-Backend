package cron

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/go-sql-driver/mysql"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var dishDigestLocation, dishDigestLocationErr = time.LoadLocation("Europe/Berlin")

func dishDigestWeekday(local time.Time) bool {
	return local.Weekday() != time.Saturday && local.Weekday() != time.Sunday
}

// Allow the first weekday poll at or after 09:30 Berlin time, with catch-up until noon.
func dailyDishDigestDue(now time.Time, lastRun int32) bool {
	if dishDigestLocationErr != nil {
		log.WithError(dishDigestLocationErr).Error("could not load time zone for daily dish digest")
		return false
	}
	local := now.In(dishDigestLocation)
	y, m, d := local.Date()
	start := time.Date(y, m, d, 9, 30, 0, 0, dishDigestLocation)
	return dishDigestWeekday(local) && !local.Before(start) && local.Hour() < 12 && int64(lastRun) < start.Unix()
}

func (c *CronService) dailyDishDigestCron() error {
	if dishDigestLocationErr != nil {
		return dishDigestLocationErr
	}
	ctx := context.Background()
	push, err := loadScheduledPush(ctx)
	if err != nil {
		return err
	}
	return notifyDailyDishDigest(ctx, c.db, push, time.Now())
}

type dishDigestRecipient struct {
	DeviceID       string `gorm:"column:device_id"`
	FCMToken       string `gorm:"column:fcm_token"`
	Language       string `gorm:"column:language"`
	CanteenIDs     string `gorm:"column:canteen_ids"`
	FavoriteDishes string `gorm:"column:favorite_dishes"`
	DietaryLabels  string `gorm:"column:dietary_labels"`
}

type dailyMenuDish struct {
	DishName    string `gorm:"column:dishName"`
	DishLabels  string `gorm:"column:labels"`
	CanteenName string `gorm:"column:canteenName"`
}

func notifyDailyDishDigest(ctx context.Context, db *gorm.DB, push scheduledPush, now time.Time) error {
	if push.sender == nil || !push.switches.allowsMensa() {
		return nil
	}
	today := now.In(dishDigestLocation)
	if !dishDigestWeekday(today) {
		return nil
	}
	date := today.Format(time.DateOnly)
	year, week := today.ISOWeek()
	day := (int(today.Weekday()) + 6) % 7 // 0=Monday .. 6=Sunday

	var menu []dailyMenuDish
	if err := db.WithContext(ctx).
		Table("dishes_of_the_weeks w").
		Joins("JOIN dishes d ON d.dish = w.dishID").
		Joins("JOIN canteens c ON c.cafeteria = d.cafeteriaID").
		Select("DISTINCT d.name AS dishName, COALESCE(d.labels, '') AS labels, c.name AS canteenName").
		Where("w.year = ? AND w.week = ? AND w.day = ?", year, week, day).
		Order("dishName, canteenName, labels").
		Scan(&menu).Error; err != nil || len(menu) == 0 {
		return err
	}

	var recipients []dishDigestRecipient
	if err := db.WithContext(ctx).
		Table("push_preferences p").
		Joins("JOIN push_devices d ON d.device_id = p.device_id").
		Select("p.device_id, d.fcm_token, p.canteen_ids, p.favorite_dishes, p.dietary_labels, p.language").
		Where("p.notify_favorite_dishes = 1 AND d.fcm_token <> ''").
		Scan(&recipients).Error; err != nil {
		return err
	}

	var deliveryErrors []error
	for _, recipient := range recipients {
		matches := matchingDigestDishes(menu, recipient)
		if len(matches) == 0 {
			continue
		}

		// Claim the date before contacting FCM so even concurrent runs or
		// ambiguous network failures cannot lead to another send attempt.
		entry := model.PushDeliveryLog{DeviceID: recipient.DeviceID, DedupKey: "fav-dish-digest:" + date}
		if err := db.WithContext(ctx).Create(&entry).Error; err != nil {
			var mysqlErr *mysql.MySQLError
			if errors.Is(err, gorm.ErrDuplicatedKey) || (errors.As(err, &mysqlErr) && mysqlErr.Number == 1062) {
				continue
			}
			deliveryErrors = append(deliveryErrors, fmt.Errorf("claiming dish digest for device %s: %w", recipient.DeviceID, err))
			continue
		}
		title, body := buildDishDigest(matches, recipient.Language)
		if err := push.sender.Send(ctx, fcm.Message{
			Token: recipient.FCMToken,
			Title: title,
			Body:  body,
			Data: map[string]string{
				"type":        "favorite_dish_digest",
				"date":        date,
				"match_count": strconv.Itoa(len(matches)),
			},
		}); err != nil {
			log.WithError(err).WithField("device_id", recipient.DeviceID).Warn("failed to send daily dish digest")
		}
	}
	return errors.Join(deliveryErrors...)
}

func matchingDigestDishes(menu []dailyMenuDish, recipient dishDigestRecipient) []string {
	favorites := decodeJSONList(recipient.FavoriteDishes)
	if len(favorites) == 0 {
		return nil
	}
	canteens := make(map[string]bool)
	for _, canteen := range decodeJSONList(recipient.CanteenIDs) {
		if id := model.CanteenEatAPIID(canteen); id != "" {
			canteens[id] = true
		}
	}
	// Older preferences may have used an empty list for all canteens.
	if len(canteens) == 0 {
		return nil
	}
	requiredLabels := decodeJSONList(recipient.DietaryLabels)

	var matches []string
	seen := make(map[string]bool)
	for _, dish := range menu {
		if !canteens[model.CanteenEatAPIID(dish.CanteenName)] {
			continue
		}
		if seen[dish.DishName] || !matchesFavoriteDish(dish.DishName, favorites) ||
			!matchesAllDietaryLabels(dish.DishLabels, requiredLabels) {
			continue
		}
		seen[dish.DishName] = true
		matches = append(matches, dish.DishName)
	}
	return matches
}

func buildDishDigest(matches []string, language string) (string, string) {
	const previewCount = 2
	const maxNameRunes = 80
	names := make([]string, 0, previewCount)
	for _, name := range matches[:min(previewCount, len(matches))] {
		if runes := []rune(name); len(runes) > maxNameRunes {
			name = string(runes[:maxNameRunes]) + "…"
		}
		names = append(names, name)
	}
	preview := strings.Join(names, ", ")
	if more := len(matches) - len(names); more > 0 {
		preview += fmt.Sprintf(" (+%d)", more)
	}
	if language == "de" {
		return "Deine Lieblingsgerichte heute", preview
	}
	return "Your favorite dishes today", preview
}

func decodeJSONList(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func matchesFavoriteDish(dishName string, favorites []string) bool {
	lower := strings.ToLower(dishName)
	for _, fav := range favorites {
		f := strings.ToLower(strings.TrimSpace(fav))
		if f != "" && strings.Contains(lower, f) {
			return true
		}
	}
	return false
}

func matchesAllDietaryLabels(rawLabels string, required []string) bool {
	if len(required) == 0 {
		return true
	}
	have := make(map[string]bool)
	for _, part := range strings.Split(rawLabels, ",") {
		if t := strings.ToUpper(strings.TrimSpace(part)); t != "" {
			have[t] = true
		}
	}
	for _, req := range required {
		r := strings.ToUpper(strings.TrimSpace(req))
		if r != "" && !have[r] {
			return false
		}
	}
	return true
}
