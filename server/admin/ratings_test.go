package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAdminCafeteriaRatings(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	canteens := []model.Canteen{
		{Name: "MENSA_GARCHING", Address: "Garching"},
		{Name: "MENSA_ARCISSTR", Address: "Munich"},
		{Name: "MENSA_WEIHENSTEPHAN", Address: "Freising"},
	}
	require.NoError(t, db.Create(&canteens).Error)
	now := time.Now().UTC()
	ratings := []model.CanteenRating{
		{CanteenID: canteens[0].CanteenID, Points: 5, Comment: "<script>rating</script>", Timestamp: now},
		{CanteenID: canteens[0].CanteenID, Points: 3, Comment: "Good choice of meals.", Timestamp: now.Add(-time.Minute)},
		{CanteenID: canteens[1].CanteenID, Points: 1, Comment: "Long queue.", Timestamp: now.Add(-time.Hour)},
		{CanteenID: canteens[0].CanteenID, Points: 1, Comment: "Moderated comment", Status: "hidden", Timestamp: now.Add(-2 * time.Minute)},
	}
	require.NoError(t, db.Create(&ratings).Error)
	option := model.CanteenRatingTagOption{EN: "Cleanliness", DE: "Sauberkeit"}
	require.NoError(t, db.Create(&option).Error)
	require.NoError(t, db.Create(&model.CanteenRatingTag{
		RatingID: ratings[0].CanteenRating, TagID: option.CanteenRatingTagOption, Points: 4,
	}).Error)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, "/admin/ratings", nil, nil).Code)
	require.Equal(t, http.StatusMethodNotAllowed, adminRequest(handler, http.MethodPost, "/admin/ratings", nil, cookie).Code)

	all := adminRequest(handler, http.MethodGet, "/admin/ratings", nil, cookie)
	require.Equal(t, http.StatusOK, all.Code, all.Body.String())
	require.Contains(t, all.Body.String(), "3.00")
	require.Contains(t, all.Body.String(), "&lt;script&gt;rating&lt;/script&gt;")
	require.NotContains(t, all.Body.String(), "<script>rating</script>")
	require.Contains(t, all.Body.String(), "Cleanliness")
	// The hidden rating is listed and flagged but excluded from the average.
	require.NotContains(t, all.Body.String(), "Moderated comment", "hidden ratings are left out by default")
	withHidden := adminRequest(handler, http.MethodGet, "/admin/ratings?status=all", nil, cookie)
	require.Contains(t, withHidden.Body.String(), "Moderated comment")
	require.Contains(t, withHidden.Body.String(), "Hidden</span>")
	require.Contains(t, all.Body.String(), ">Hide selected<")
	require.NotContains(t, all.Body.String(), ">Restore selected<")
	onlyHidden := adminRequest(handler, http.MethodGet, "/admin/ratings?status=hidden", nil, cookie).Body.String()
	require.Contains(t, onlyHidden, ">Restore selected<")
	require.NotContains(t, onlyHidden, ">Hide selected<")
	require.Contains(t, onlyHidden, "Moderated comment")
	require.NotContains(t, onlyHidden, "Good choice of meals.")
	filter := fmt.Sprintf("/admin/ratings?canteen=%d", canteens[0].CanteenID)
	filtered := adminRequest(handler, http.MethodGet, filter, nil, cookie)
	require.Equal(t, http.StatusOK, filtered.Code, filtered.Body.String())
	require.Contains(t, filtered.Body.String(), "4.00")
	require.NotContains(t, filtered.Body.String(), "Long queue.")
	empty := adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/ratings?canteen=%d", canteens[2].CanteenID), nil, cookie)
	require.Equal(t, http.StatusOK, empty.Code)
	require.Contains(t, empty.Body.String(), "Nothing to moderate")
	require.NotContains(t, empty.Body.String(), "0.00")
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/admin/ratings?canteen=-1", nil, cookie).Code)
	require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, "/admin/ratings?canteen=2147483647", nil, cookie).Code)
	// canteens.cafeteria is a BIGINT, so IDs beyond 32 bits are valid filters
	large := model.Canteen{CanteenID: 1<<32 + 1, Name: "MENSA_LARGE_ID", Address: "Garching"}
	require.NoError(t, db.Create(&large).Error)
	largeFilter := adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/ratings?canteen=%d", large.CanteenID), nil, cookie)
	require.Equal(t, http.StatusOK, largeFilter.Code, largeFilter.Body.String())

	var extra []model.CanteenRating
	for i := range pageSize {
		extra = append(extra, model.CanteenRating{CanteenID: canteens[0].CanteenID, Points: 4, Comment: fmt.Sprintf("Extra rating %d", i), Timestamp: now.Add(-time.Duration(i+2) * time.Hour)})
	}
	require.NoError(t, db.Create(&extra).Error)
	first := adminRequest(handler, http.MethodGet, filter, nil, cookie)
	require.Contains(t, first.Body.String(), fmt.Sprintf(`href="?canteen=%d&amp;page=2"`, canteens[0].CanteenID))
	second := adminRequest(handler, http.MethodGet, filter+"&page=2", nil, cookie)
	require.Equal(t, http.StatusOK, second.Code)
	require.Contains(t, second.Body.String(), "Extra rating 49")
	require.NotContains(t, second.Body.String(), "Long queue.")
}

func TestAdminRatingModeration(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	prevStorage := cron.StorageDir
	cron.StorageDir = t.TempDir() + "/"
	t.Cleanup(func() { cron.StorageDir = prevStorage })

	canteen := model.Canteen{Name: "MENSA_GARCHING", Address: "Garching"}
	require.NoError(t, db.Create(&canteen).Error)
	troll, other := null.StringFrom("troll-device-hash"), null.StringFrom("other-device-hash")
	created := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	imageDir := filepath.Join(cron.StorageDir, "rating", "cafeterias", "1")
	require.NoError(t, os.MkdirAll(imageDir, 0o755))
	imagePath := filepath.Join(imageDir, "photo.jpeg")
	require.NoError(t, os.WriteFile(imagePath, []byte("jpeg-bytes"), 0o644))
	ratings := []model.CanteenRating{
		{CanteenID: canteen.CanteenID, Points: 1, Comment: "'; DROP TABLE canteen_ratings; --", DeviceHash: troll, Timestamp: created, Image: imagePath},
		{CanteenID: canteen.CanteenID, Points: 1, Comment: "What is your mother's maiden name?", DeviceHash: troll, Timestamp: created.Add(time.Minute)},
		{CanteenID: canteen.CanteenID, Points: 5, Comment: "Great pasta, 100% recommended", DeviceHash: other, Timestamp: created.Add(2 * time.Minute)},
		{CanteenID: canteen.CanteenID, Points: 4, Comment: "Nice salad bar", Timestamp: created.Add(3 * time.Minute)},
	}
	require.NoError(t, db.Create(&ratings).Error)

	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	get := func(path string) string {
		t.Helper()
		response := adminRequest(handler, http.MethodGet, path, nil, cookie)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		return response.Body.String()
	}
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		form.Set("csrf", session.CSRFToken)
		return adminRequest(handler, http.MethodPost, path, form, cookie)
	}
	status := func(id int64) (string, time.Time) {
		t.Helper()
		var rating model.CanteenRating
		require.NoError(t, db.First(&rating, id).Error)
		return rating.Status, rating.Timestamp.UTC()
	}

	// The list links to the device's other ratings and shows the photo via the admin route.
	page := get("/admin/ratings")
	require.Contains(t, page, "Show all from this device")
	require.Contains(t, page, fmt.Sprintf(`src="/admin/ratings/canteen/%d/image"`, ratings[0].CanteenRating))
	require.Contains(t, page, "2 ratings")
	require.Contains(t, page, "No device ID; cannot be grouped by device")

	// Requests without CSRF token, for the wrong list, or without a target are rejected.
	single := url.Values{"kind": {"canteen"}, "rating": {fmt.Sprintf("hide:%d", ratings[0].CanteenRating)}}
	noCSRF := adminRequest(handler, http.MethodPost, "/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "rating": single["rating"]}, cookie)
	require.Equal(t, http.StatusForbidden, noCSRF.Code)
	require.Equal(t, http.StatusBadRequest, post("/admin/ratings/moderate", url.Values{"kind": {"dish"}, "rating": single["rating"]}).Code)
	// Selection mistakes return to the list with an explanation and change nothing.
	empty := post("/admin/ratings/moderate?status=visible", url.Values{"kind": {"canteen"}, "action": {"hide"}})
	require.Equal(t, http.StatusSeeOther, empty.Code)
	require.Equal(t, "/admin/ratings?done=empty#moderation-result", empty.Header().Get("Location"))
	require.Contains(t, get("/admin/ratings?done=empty"), "Tick at least one rating")
	mixed := post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "rating": single["rating"], "ids": {fmt.Sprint(ratings[1].CanteenRating)}})
	require.Equal(t, http.StatusSeeOther, mixed.Code)
	require.Contains(t, mixed.Header().Get("Location"), "done=mixed")
	require.Contains(t, get("/admin/ratings?done=mixed"), "pressed one card's own button")
	require.Equal(t, http.StatusBadRequest, post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "action": {"delete"}, "ids": {"1"}}).Code)
	for _, malformed := range []string{"hide:", "hide:abc", "hide:-1", "delete:1", "hide"} {
		require.Equal(t, http.StatusBadRequest, post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "rating": {malformed}}).Code, malformed)
	}
	foreign := url.Values{"csrf": {session.CSRFToken}, "kind": {"canteen"}, "rating": single["rating"]}
	foreignReq := httptest.NewRequest(http.MethodPost, "https://admin.example/admin/ratings/moderate", strings.NewReader(foreign.Encode()))
	foreignReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	foreignReq.Header.Set("Origin", "https://evil.example")
	foreignReq.AddCookie(cookie)
	foreignResp := httptest.NewRecorder()
	handler.ServeHTTP(foreignResp, foreignReq)
	require.Equal(t, http.StatusForbidden, foreignResp.Code)
	current, _ := status(ratings[0].CanteenRating)
	require.Equal(t, model.RatingStatusVisible, current)

	// Hiding a single rating keeps its date and returns to the same filter with an undo option.
	response := post("/admin/ratings/moderate?status=visible&page=1", single)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	location := response.Header().Get("Location")
	require.Equal(t, fmt.Sprintf("/admin/ratings?done=hide&ids=%d&page=1#moderation-result", ratings[0].CanteenRating), location)
	current, timestamp := status(ratings[0].CanteenRating)
	require.Equal(t, model.RatingStatusHidden, current)
	require.Equal(t, created, timestamp)
	result := get(location[:strings.Index(location, "#")])
	require.Contains(t, result, "Hid 1 rating.")
	require.Contains(t, result, `value="restore">Undo</button>`)
	require.NotContains(t, result, "done=hide", "pagination and forms must not repeat the result")
	// Hidden photos stay available to moderators only.
	image := adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/ratings/canteen/%d/image", ratings[0].CanteenRating), nil, cookie)
	require.Equal(t, http.StatusOK, image.Code)
	require.Equal(t, "jpeg-bytes", image.Body.String())
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/ratings/canteen/%d/image", ratings[0].CanteenRating), nil, nil).Code)
	require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodGet, fmt.Sprintf("/admin/ratings/canteen/%d/image", ratings[1].CanteenRating), nil, cookie).Code)

	// Repeating the action changes nothing and records nothing.
	response = post("/admin/ratings/moderate", single)
	require.Equal(t, http.StatusSeeOther, response.Code)
	require.Contains(t, response.Header().Get("Location"), "done=none")
	var audits int64
	require.NoError(t, db.Model(&model.AdminAudit{}).Count(&audits).Error)
	require.EqualValues(t, 1, audits)

	// Undo restores via the selected IDs.
	response = post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "action": {"restore"}, "ids": {fmt.Sprint(ratings[0].CanteenRating)}})
	require.Equal(t, http.StatusSeeOther, response.Code)
	current, timestamp = status(ratings[0].CanteenRating)
	require.Equal(t, model.RatingStatusVisible, current)
	require.Equal(t, created, timestamp)

	// Bulk-hide the selected ratings; the figures then exclude them.
	response = post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "action": {"hide"}, "ids": {fmt.Sprint(ratings[0].CanteenRating), fmt.Sprint(ratings[1].CanteenRating)}})
	require.Equal(t, http.StatusSeeOther, response.Code)
	page = get("/admin/ratings")
	require.Contains(t, page, "4.50")
	for _, rating := range ratings[:2] {
		current, _ := status(rating.CanteenRating)
		require.Equal(t, model.RatingStatusHidden, current)
	}

	// Acting on every match needs a narrowing filter and the count the moderator saw.
	// Acting on every match needs a narrowing filter and only covers ratings
	// that existed when the page was rendered.
	devicePage := get("/admin/ratings?device=troll-device-hash&status=hidden")
	upto := fmt.Sprint(ratings[1].CanteenRating)
	require.Contains(t, devicePage, `name="upto" value="`+upto+`"`)
	restoreDevice := url.Values{"kind": {"canteen"}, "action": {"restore-matching"}, "upto": {upto}}
	require.Equal(t, http.StatusBadRequest, post("/admin/ratings/moderate", restoreDevice).Code)
	require.Equal(t, http.StatusBadRequest, post("/admin/ratings/moderate?device=troll-device-hash&status=hidden", url.Values{"kind": {"canteen"}, "action": {"restore-matching"}}).Code)
	late := model.CanteenRating{CanteenID: canteen.CanteenID, Points: 1, Comment: "Posted after the page loaded", DeviceHash: troll, Status: model.RatingStatusHidden, Timestamp: created}
	require.NoError(t, db.Create(&late).Error)
	require.Contains(t, devicePage, "Restore all 2 hidden matches")
	// The rendered form must post back to the same filter.
	require.Contains(t, devicePage, `action="/admin/ratings/moderate?device=troll-device-hash&amp;status=hidden"`)
	require.NotContains(t, devicePage, "Great pasta")
	response = post("/admin/ratings/moderate?device=troll-device-hash&status=hidden", restoreDevice)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	require.Contains(t, response.Header().Get("Location"), "device=troll-device-hash")
	current, _ = status(late.CanteenRating)
	require.Equal(t, model.RatingStatusHidden, current, "ratings newer than the page must not be changed unseen")
	// Search treats LIKE wildcards literally: "%" only matches the comment containing it.
	searchPage := get("/admin/ratings?q=%25")
	require.Contains(t, searchPage, "Great pasta")
	require.NotContains(t, searchPage, "Nice salad bar")
	require.Contains(t, searchPage, "Hide the visible match")
	underscore := get("/admin/ratings?q=a_d")
	require.Contains(t, underscore, "0</strong> ratings match", "_ must not act as a wildcard")
	response = post("/admin/ratings/moderate?q=DROP+TABLE", url.Values{"kind": {"canteen"}, "action": {"hide-matching"}, "upto": {upto}})
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	current, _ = status(ratings[0].CanteenRating)
	require.Equal(t, model.RatingStatusHidden, current)
	current, _ = status(ratings[1].CanteenRating)
	require.Equal(t, model.RatingStatusVisible, current)

	// Each action is recorded once with a copy of the ratings, escaped on display.
	audit := get("/admin/audit")
	require.Contains(t, audit, "Ratings hidden")
	require.Contains(t, audit, "Ratings restored")
	require.Contains(t, audit, "2 cafeteria ratings")
	require.Contains(t, audit, "1 cafeteria rating<")
	require.Contains(t, audit, "&#39;; DROP TABLE canteen_ratings; --")
	require.NotContains(t, audit, "Details unavailable")
	require.NoError(t, db.Model(&model.AdminAudit{}).Count(&audits).Error)
	require.EqualValues(t, 5, audits)
	var entry model.AdminAudit
	require.NoError(t, db.Order("id DESC").First(&entry).Error)
	require.Equal(t, session.Subject, entry.Subject)
	require.Equal(t, "rating.hide", entry.Action)

	// In the default list a hidden card disappears, so a single action returns
	// to the card that followed it; the Undo banner stays pinned above.
	// The list is newest first, so the salad bar rating is followed by the pasta one.
	next := fmt.Sprintf("hide:%d:%d", ratings[3].CanteenRating, ratings[2].CanteenRating)
	require.Contains(t, get("/admin/ratings"), fmt.Sprintf(`value="%s"`, next))
	response = post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "rating": {next}})
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	require.True(t, strings.HasSuffix(response.Header().Get("Location"), fmt.Sprintf("#rating-%d", ratings[2].CanteenRating)))
	require.NotContains(t, get("/admin/ratings"), "Nice salad bar")
	require.Equal(t, http.StatusBadRequest, post("/admin/ratings/moderate", url.Values{"kind": {"canteen"}, "rating": {"hide:1:x"}}).Code)
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/admin/ratings?status=reported", nil, cookie).Code)
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodGet, "/admin/ratings?kind=bogus", nil, cookie).Code)
}

func TestAdminDishRatingModeration(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	canteen := model.Canteen{Name: "MENSA_ARCISSTR", Address: "Munich"}
	require.NoError(t, db.Create(&canteen).Error)
	dish := model.Dish{Name: "Spaghetti", Type: "Pasta", CanteenID: canteen.CanteenID}
	require.NoError(t, db.Create(&dish).Error)
	ratings := []model.DishRating{
		{DishID: dish.Dish, Points: 1, Comment: "<b>spam</b>", Timestamp: time.Now()},
		{DishID: dish.Dish, Points: 4, Comment: "Tasty", Timestamp: time.Now().Add(-time.Hour)},
	}
	require.NoError(t, db.Create(&ratings).Error)
	require.NoError(t, db.Create(&model.DishRatingReport{RatingID: ratings[0].DishRating, DeviceHash: "reporter", Reason: "Offensive language"}).Error)

	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	response := adminRequest(handler, http.MethodGet, "/admin/ratings?kind=dish&status=reported", nil, cookie)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	page := response.Body.String()
	require.Contains(t, page, "Spaghetti · MENSA_ARCISSTR")
	require.Contains(t, page, "Reported 1×")
	require.Contains(t, page, "Offensive language")
	require.Contains(t, page, "&lt;b&gt;spam&lt;/b&gt;")
	require.NotContains(t, page, "Tasty")

	form := url.Values{"csrf": {session.CSRFToken}, "kind": {"dish"}, "rating": {fmt.Sprintf("hide:%d", ratings[0].DishRating)}}
	response = adminRequest(handler, http.MethodPost, "/admin/ratings/moderate?kind=dish&status=reported", form, cookie)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	var hidden model.DishRating
	require.NoError(t, db.First(&hidden, ratings[0].DishRating).Error)
	require.Equal(t, model.RatingStatusHidden, hidden.Status)
	require.WithinDuration(t, ratings[0].Timestamp, hidden.Timestamp, time.Second)
	audit := adminRequest(handler, http.MethodGet, "/admin/audit", nil, cookie).Body.String()
	require.Contains(t, audit, "1 dish rating<")
	require.Contains(t, audit, "Spaghetti · MENSA_ARCISSTR")

	// Restoring through the "all matches" path overrules and clears the reports,
	// so one more report cannot immediately auto-hide the rating again.
	form = url.Values{"csrf": {session.CSRFToken}, "kind": {"dish"}, "action": {"restore-matching"}, "upto": {fmt.Sprint(ratings[1].DishRating)}}
	response = adminRequest(handler, http.MethodPost, "/admin/ratings/moderate?kind=dish&q=spam&status=hidden", form, cookie)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	require.NoError(t, db.First(&hidden, ratings[0].DishRating).Error)
	require.Equal(t, model.RatingStatusVisible, hidden.Status)
	var reports int64
	require.NoError(t, db.Model(&model.DishRatingReport{}).Count(&reports).Error)
	require.Zero(t, reports)
	audit = adminRequest(handler, http.MethodGet, "/admin/audit", nil, cookie).Body.String()
	require.Contains(t, audit, "Cleared reports: Offensive language")
	edited := adminRequest(handler, http.MethodGet, "/admin/ratings?kind=dish", nil, cookie).Body.String()
	require.NotContains(t, edited, "Edited ")
	require.NoError(t, db.Model(&model.DishRating{}).Where("dishRating = ?", ratings[1].DishRating).
		Updates(map[string]any{"updated_at": time.Now(), "timestamp": gorm.Expr("timestamp")}).Error)
	edited = adminRequest(handler, http.MethodGet, "/admin/ratings?kind=dish", nil, cookie).Body.String()
	require.Contains(t, edited, "Edited ")
}
