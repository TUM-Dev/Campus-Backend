package cron

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

type recordingFCMSender struct {
	sent      []fcm.Message
	failToken string
}

func (r *recordingFCMSender) Send(_ context.Context, msg fcm.Message) error {
	r.sent = append(r.sent, msg)
	if msg.Token == r.failToken {
		return errors.New("FCM rejected token")
	}
	return nil
}

func (r *recordingFCMSender) enabledPush() scheduledPush {
	return scheduledPush{sender: r, switches: pushSwitches{enabled: true, mensa: true, itStatus: true, itRecovery: true}}
}

func TestParseTrackedServiceStatusesAndTransitions(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)

	require.NoError(t, db.Create(&model.PushDevice{
		DeviceID: "dev-it", DeviceType: "ios", FCMToken: "tok-it",
	}).Error)
	require.NoError(t, db.Create(&model.PushPreference{
		DeviceID: "dev-it", CanteenIDs: "[]", FavoriteDishes: "[]", DietaryLabels: "[]",
		NotifyITStatus: true, Language: "en",
	}).Error)

	const outageHTML = `
	<html><body>
		<h2>Aktuelle Meldungen</h2>
		<div>
			<div class="table-headers"></div>
			<a class="table-entry">
				<span class="entry-service"><span class="mobile-bold">Moodle</span></span>
				<span class="entry-problemtype">Login Störung</span>
			</a>
			<a class="table-entry">
				<span class="entry-service"><span class="mobile-bold">eduroam WLAN</span></span>
				<span class="entry-problemtype">Wartungsarbeiten</span>
			</a>
		</div>
		<h2>Angekündigte Meldungen</h2>
		<h2>Beendete Meldungen ↑</h2>
	</body></html>`

	statuses, err := parseTrackedServiceStatuses(strings.NewReader(outageHTML))
	require.NoError(t, err)

	require.Equal(t, model.ServiceStatusMaintenance, statuses[2].Status)
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	sender := &recordingFCMSender{}
	poll := func(minute int, states []parsedServiceStatus) {
		t.Helper()
		require.NoError(t, syncAndNotifyServiceStatuses(ctx, db, sender.enabledPush(), states, start.Add(time.Duration(minute)*time.Minute)))
	}
	const allClearHTML = `
	<html><body>
		<h2>Aktuelle Meldungen</h2>
		<div><div class="table-headers"></div></div>
		<h2>Angekündigte Meldungen</h2>
		<h2>Beendete Meldungen ↑</h2>
	</body></html>`
	recovered, err := parseTrackedServiceStatuses(strings.NewReader(allClearHTML))
	require.NoError(t, err)
	// A short outage is silent, including its recovery. The next one starts fresh.
	poll(0, statuses)
	poll(5, recovered)
	poll(10, statuses)
	poll(15, statuses)
	poll(19, statuses)
	require.Empty(t, sender.sent)
	poll(20, statuses)
	poll(25, statuses)
	require.Len(t, sender.sent, 1)
	require.Equal(t, "moodle", sender.sent[0].Data["service"])
	require.Equal(t, model.ServiceStatusDegraded, sender.sent[0].Data["status"])
	// Recovery is off by default. Planned maintenance stays silent throughout.
	poll(30, recovered)
	require.Len(t, sender.sent, 1)

	_, err = parseTrackedServiceStatuses(strings.NewReader(strings.Replace(outageHTML, "Login Störung", "", 1)))
	require.Error(t, err, "a malformed incident must not be interpreted as a recovery")
}

func TestRecoveryRequiresOptInAndSuccessfulAlertForSameIncident(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	register := func(id string) {
		t.Helper()
		require.NoError(t, db.Create(&model.PushDevice{
			DeviceID: id, DeviceType: "ios", FCMToken: id,
		}).Error)
		require.NoError(t, db.Create(&model.PushPreference{
			DeviceID: id, CanteenIDs: "[]", FavoriteDishes: "[]", DietaryLabels: "[]",
			NotifyITStatus: true, NotifyITRecovery: true, Language: "de",
		}).Error)
	}
	register("subscriber")
	register("failed")
	register("disabled")
	sender := &recordingFCMSender{failToken: "failed"}
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	poll := func(minute int, status string) {
		t.Helper()
		states := []parsedServiceStatus{{Key: "moodle", Status: status}}
		require.NoError(t, syncAndNotifyServiceStatuses(ctx, db, sender.enabledPush(), states, start.Add(time.Duration(minute)*time.Minute)))
	}
	poll(0, model.ServiceStatusDegraded)
	poll(10, model.ServiceStatusDegraded)
	require.Len(t, sender.sent, 3)
	sender.sent = nil
	sender.failToken = ""
	register("late")
	require.NoError(t, db.Model(&model.PushPreference{}).Where("device_id = ?", "disabled").Update("notify_it_status", false).Error)
	poll(15, model.ServiceStatusMaintenance)
	require.Empty(t, sender.sent)
	poll(20, model.ServiceStatusOK)
	poll(25, model.ServiceStatusOK)
	require.Len(t, sender.sent, 1)
	require.Equal(t, "subscriber", sender.sent[0].Token)
	require.Equal(t, model.ServiceStatusOK, sender.sent[0].Data["status"])
	require.Contains(t, sender.sent[0].Title, "wieder verfügbar")

	// A previous success never qualifies a device for a different incident.
	sender.failToken = "subscriber"
	poll(30, model.ServiceStatusDegraded)
	poll(45, model.ServiceStatusDegraded) // long polling gap resets pending confirmation
	require.Len(t, sender.sent, 1)
	poll(55, model.ServiceStatusDegraded)
	require.Len(t, sender.sent, 4)
	sender.sent = nil
	sender.failToken = ""
	poll(60, model.ServiceStatusOK)
	var tokens []string
	for _, msg := range sender.sent {
		tokens = append(tokens, msg.Token)
	}
	require.ElementsMatch(t, []string{"late", "failed"}, tokens)
}

func TestDailyDishDigestSendsOnePushPerDeviceAndBerlinDate(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)

	garching := model.Canteen{Name: "MENSA_GARCHING"}
	require.NoError(t, db.Create(&garching).Error)
	arcis := model.Canteen{Name: "MENSA_ARCISSTR"}
	require.NoError(t, db.Create(&arcis).Error)
	other := model.Canteen{Name: "MENSA_LOTHSTR"}
	require.NoError(t, db.Create(&other).Error)

	addDish := func(name, label string, canteenID int64, week, day int32) {
		t.Helper()
		dish := model.Dish{Name: name, Type: "main", CanteenID: canteenID}
		require.NoError(t, db.Create(&dish).Error)
		require.NoError(t, db.Create(&model.DishesOfTheWeek{
			DishID: dish.Dish, Year: 2026, Week: week, Day: day, Labels: null.StringFrom(label),
		}).Error)
	}
	addDish("Veganes Thai Curry", "VEGAN", garching.CanteenID, 46, 1)
	addDish("Kichererbsen-Curry", "VEGAN", arcis.CanteenID, 46, 1)
	addDish("Wirsing-Curry", "VEGAN", arcis.CanteenID, 46, 1)
	addDish("Veganes Thai Curry", "VEGAN", arcis.CanteenID, 46, 1)
	addDish("Hähnchen Curry", "MEAT", garching.CanteenID, 46, 1)
	addDish("Linsen-Curry", "VEGAN", other.CanteenID, 46, 1)
	addDish("Pasta", "VEGAN", arcis.CanteenID, 46, 1)
	addDish("Kürbis-Curry", "VEGAN", garching.CanteenID, 46, 0)
	addDish("Kokos-Curry", "VEGAN", garching.CanteenID, 46, 2)
	addDish("Kartoffel-Curry", "VEGAN", garching.CanteenID, 47, 1)
	addDish("Samstags-Curry", "VEGAN", garching.CanteenID, 46, 5)
	addDish("Sonntags-Curry", "VEGAN", garching.CanteenID, 46, 6)

	require.NoError(t, db.Create(&model.PushDevice{
		DeviceID: "dev-vegan", DeviceType: "android", FCMToken: "tok-vegan",
	}).Error)
	require.NoError(t, db.Create(&model.PushPreference{
		DeviceID:             "dev-vegan",
		CanteenIDs:           `["mensa-garching","mensa-arcisstr"]`,
		FavoriteDishes:       `["curry"]`,
		DietaryLabels:        `["VEGAN"]`,
		NotifyFavoriteDishes: true,
		Language:             "de",
	}).Error)
	require.NoError(t, db.Create(&model.PushDevice{
		DeviceID: "dev-opt-out", DeviceType: "android", FCMToken: "tok-opt-out",
	}).Error)
	require.NoError(t, db.Create(&model.PushPreference{
		DeviceID: "dev-opt-out", CanteenIDs: `["mensa-garching"]`, FavoriteDishes: `["curry"]`, DietaryLabels: "[]", Language: "de",
	}).Error)

	now := time.Date(2026, time.November, 10, 8, 30, 0, 0, time.UTC)
	sender := &recordingFCMSender{}
	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), now))
	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), now.Add(10*time.Minute)))
	require.Len(t, sender.sent, 1)
	require.Equal(t, "tok-vegan", sender.sent[0].Token)
	require.Equal(t, "Deine Lieblingsgerichte heute", sender.sent[0].Title)
	require.Equal(t, "Kichererbsen-Curry, Veganes Thai Curry (+1)", sender.sent[0].Body)
	require.Equal(t, map[string]string{
		"type": "favorite_dish_digest", "date": "2026-11-10", "match_count": "3",
	}, sender.sent[0].Data)

	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), now.AddDate(0, 0, 1)))
	require.Len(t, sender.sent, 2)
	require.Equal(t, "Kokos-Curry", sender.sent[1].Body)
	require.Equal(t, "2026-11-11", sender.sent[1].Data["date"])

	// No matches Thursday. Skip the weekend even when the menu has matches.
	for _, offset := range []int{2, 4, 5} {
		require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), now.AddDate(0, 0, offset)))
	}
	require.Len(t, sender.sent, 2)
}

func TestDailyDishDigestUsesServingDateAfterNextWeekImport(t *testing.T) {
	ctx := t.Context()
	db := utils.SetupTestContainer(ctx, t)
	canteen := model.Canteen{Name: "MENSA_GARCHING"}
	require.NoError(t, db.Create(&canteen).Error)
	require.NoError(t, db.Create(&model.PushDevice{
		DeviceID: "device", DeviceType: "ios", FCMToken: "fake-token",
	}).Error)
	require.NoError(t, db.Create(&model.PushPreference{
		DeviceID: "device", CanteenIDs: `["mensa-garching"]`, FavoriteDishes: `["curry"]`,
		DietaryLabels: `["VEGAN"]`, NotifyFavoriteDishes: true, Language: "en",
	}).Error)

	today := time.Date(2026, 11, 10, 8, 30, 0, 0, time.UTC)
	nextWeek := today.AddDate(0, 0, 7)
	store := func(date time.Time, labels []string, price *float64) {
		t.Helper()
		y, w := date.ISOWeek()
		entry := CanteenDish{
			Name: "Curry", DishType: "main", Labels: labels,
			Prices: &CanteenDishPrices{Students: &CanteenDishPrice{BasePrice: price}},
		}
		menu := CanteenDays{Days: []CanteenDate{{Date: date.Format(time.DateOnly), Dates: []CanteenDish{entry}}}}
		require.NoError(t, storeCanteenMenu(db, canteen.CanteenID, menu, y, w))
	}
	price := 3.40
	store(today, []string{"MEAT"}, &price)
	price = 5.20
	store(nextWeek, []string{"VEGAN"}, &price)
	sender := &recordingFCMSender{}
	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), today))
	require.Empty(t, sender.sent)

	// A correction for today must clear stale metadata and leave next week intact.
	var row model.DishesOfTheWeek
	require.NoError(t, db.First(&row, "week = ?", 46).Error)
	require.Equal(t, null.IntFrom(340), row.PriceStudentCents)
	require.Equal(t, null.StringFrom("MEAT"), row.Labels)
	store(today, nil, nil)
	var servings []model.DishesOfTheWeek
	require.NoError(t, db.Order("week").Find(&servings).Error)
	require.Len(t, servings, 2)
	require.False(t, servings[0].Labels.Valid)
	require.False(t, servings[0].PriceStudentCents.Valid)
	require.Equal(t, null.StringFrom("VEGAN"), servings[1].Labels)
	require.Equal(t, null.IntFrom(520), servings[1].PriceStudentCents)
	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), nextWeek))
	require.Len(t, sender.sent, 1)
	require.Equal(t, "2026-11-17", sender.sent[0].Data["date"])
}

func TestDailyDishDigestHundredMatchesAndMissingCanteens(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	canteen := model.Canteen{Name: "MENSA_GARCHING"}
	require.NoError(t, db.Create(&canteen).Error)
	dishes := make([]model.Dish, 100)
	for i := range dishes {
		dishes[i] = model.Dish{Name: fmt.Sprintf("Curry %03d", i), Type: "main", CanteenID: canteen.CanteenID}
	}
	require.NoError(t, db.Create(&dishes).Error)
	var menu []model.DishesOfTheWeek
	for _, dish := range dishes {
		menu = append(menu, model.DishesOfTheWeek{DishID: dish.Dish, Year: 2026, Week: 46, Day: 0})
	}
	require.NoError(t, db.Create(&menu).Error)
	for id, canteens := range map[string]string{
		"selected": `["mensa-garching"]`, "legacy": "[]", "empty": `[" "]`, "invalid": "[",
	} {
		require.NoError(t, db.Create(&model.PushDevice{DeviceID: id, DeviceType: "ios", FCMToken: id}).Error)
		require.NoError(t, db.Create(&model.PushPreference{
			DeviceID: id, CanteenIDs: canteens, FavoriteDishes: `["curry"]`, DietaryLabels: "[]", NotifyFavoriteDishes: true, Language: "en",
		}).Error)
	}
	sender := &recordingFCMSender{}
	// Sunday UTC is already Monday in Berlin. A second run later on Monday is a no-op.
	now := time.Date(2026, 11, 8, 23, 30, 0, 0, time.UTC)
	// A muted digest should neither send nor claim a device's daily delivery.
	for _, switches := range []pushSwitches{{mensa: true}, {enabled: true, itStatus: true}} {
		require.NoError(t, notifyDailyDishDigest(ctx, db, scheduledPush{sender: sender, switches: switches}, now))
		require.Empty(t, sender.sent)
	}
	var claims int64
	require.NoError(t, db.Model(&model.PushDeliveryLog{}).Count(&claims).Error)
	require.Zero(t, claims)
	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), now))
	require.NoError(t, notifyDailyDishDigest(ctx, db, sender.enabledPush(), now.Add(9*time.Hour)))
	require.Len(t, sender.sent, 1)
	require.Equal(t, "selected", sender.sent[0].Token)
	require.Equal(t, "100", sender.sent[0].Data["match_count"])
	require.Equal(t, "2026-11-09", sender.sent[0].Data["date"])
	require.Equal(t, "Curry 000, Curry 001 (+98)", sender.sent[0].Body)
}

func TestDailyDishDigestScheduleUsesBerlinTime(t *testing.T) {
	friday := time.Date(2026, time.March, 27, 8, 30, 0, 0, time.UTC)
	monday := time.Date(2026, time.March, 30, 7, 30, 0, 0, time.UTC)
	for _, start := range []time.Time{friday, monday} {
		require.False(t, dailyDishDigestDue(start.Add(-time.Second), 0))
		require.True(t, dailyDishDigestDue(start, 0))
		require.True(t, dailyDishDigestDue(start.Add(time.Hour), 0))
		require.False(t, dailyDishDigestDue(start.Add(time.Hour), int32(start.Unix())))
		require.False(t, dailyDishDigestDue(start.Add(150*time.Minute), 0))
	}
	// Clocks move forward that Sunday. Neither day should run, even during catch-up.
	for _, start := range []time.Time{friday.AddDate(0, 0, 1), monday.AddDate(0, 0, -1)} {
		require.False(t, dailyDishDigestDue(start, 0))
		require.False(t, dailyDishDigestDue(start.Add(time.Hour), int32(friday.Unix())))
	}
	require.True(t, dailyDishDigestDue(monday, int32(friday.Unix())))
}
