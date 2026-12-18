package admin

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// maxMatchingModeration caps "hide all matching" so a broad filter cannot
// rewrite the whole table in one click.
const maxMatchingModeration = 500

// ratingKind describes one of the two rating tables that share the
// visible/hidden moderation status.
type ratingKind struct {
	Key, Label, Plural string
	table, idColumn    string
	joins              string
	place              string
	canteenColumn      string
	tagTable, tagRef   string
	tagOptions, tagID  string
	reports            bool
}

var ratingKinds = map[string]ratingKind{
	"canteen": {
		Key: "canteen", Label: "Cafeteria rating", Plural: "cafeteria ratings",
		table: "canteen_ratings", idColumn: "cafeteriaRating",
		joins:         "JOIN canteens c ON c.cafeteria = r.cafeteriaID",
		place:         "c.name",
		canteenColumn: "r.cafeteriaID",
		tagTable:      "canteen_rating_tags", tagRef: "correspondingRating",
		tagOptions: "canteen_rating_tag_options", tagID: "cafeteriaRatingTagOption",
	},
	"dish": {
		Key: "dish", Label: "Dish rating", Plural: "dish ratings",
		table: "dish_ratings", idColumn: "dishRating",
		joins:         "JOIN dishes d ON d.dish = r.dishID JOIN canteens c ON c.cafeteria = d.cafeteriaID",
		place:         "CONCAT(d.name, ' · ', c.name)",
		canteenColumn: "d.cafeteriaID",
		tagTable:      "dish_rating_tags", tagRef: "parentRating",
		tagOptions: "dish_rating_tag_options", tagID: "dishRatingTagOption",
		reports: true,
	},
}

type ratingTag struct {
	RatingID int64
	Label    string
	Points   int32
}

type ratingEntry struct {
	ID         int64
	Place      string
	Points     int32
	Comment    string
	Status     string
	Image      string
	UpdatedAt  null.Time
	DeviceHash null.String
	Timestamp  time.Time
	Reports    int64
	// Next is the following card's ID, so a single action can return there
	// once this card has left the filtered list.
	Next int64       `gorm:"-"`
	Tags []ratingTag `gorm:"-"`
	// Reasons and device totals are loaded after the page query.
	Reasons       []string `gorm:"-"`
	DeviceRatings int64    `gorm:"-"`
	DeviceHidden  int64    `gorm:"-"`
}

func (e ratingEntry) Hidden() bool { return e.Status == model.RatingStatusHidden }

// ShortDevice abbreviates the device hash for display; the full value is in the filter link.
func (e ratingEntry) ShortDevice() string {
	if len(e.DeviceHash.String) > 10 {
		return e.DeviceHash.String[:10]
	}
	return e.DeviceHash.String
}

type ratingFilter struct {
	Kind      ratingKind
	CanteenID int64
	Status    string
	Search    string
	Device    string
}

// values encodes the filter for links and redirects, omitting defaults.
func (f ratingFilter) values() url.Values {
	v := url.Values{}
	if f.Kind.Key != "canteen" {
		v.Set("kind", f.Kind.Key)
	}
	if f.CanteenID != 0 {
		v.Set("canteen", strconv.FormatInt(f.CanteenID, 10))
	}
	for key, value := range map[string]string{"status": f.Status, "q": f.Search, "device": f.Device} {
		if value != "" {
			v.Set(key, value)
		}
	}
	return v
}

// Narrowed reports whether the filter targets specific ratings, which is
// required before "hide all matching" is offered.
func (f ratingFilter) Narrowed() bool { return f.Search != "" || f.Device != "" }

func parseRatingFilter(query url.Values) (ratingFilter, error) {
	kindKey := query.Get("kind")
	if kindKey == "" {
		kindKey = "canteen"
	}
	kind, ok := ratingKinds[kindKey]
	if !ok {
		return ratingFilter{}, errors.New("unknown rating type")
	}
	f := ratingFilter{Kind: kind, Status: query.Get("status"), Search: strings.TrimSpace(query.Get("q")), Device: query.Get("device")}
	if value := query.Get("canteen"); value != "" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return f, errors.New("invalid cafeteria ID")
		}
		f.CanteenID = id
	}
	// The list shows live (visible) ratings unless the moderator asks for
	// hidden ones or everything.
	if f.Status == model.RatingStatusVisible {
		f.Status = ""
	}
	switch f.Status {
	case "", "all", model.RatingStatusHidden:
	case "reported":
		if !kind.reports {
			return f, errors.New("only dish ratings can be reported")
		}
	default:
		return f, errors.New("invalid status filter")
	}
	if utf8.RuneCountInString(f.Search) > 200 {
		return f, errors.New("search text must be at most 200 characters")
	}
	if len(f.Device) > 64 {
		return f, errors.New("invalid device filter")
	}
	return f, nil
}

// scope returns ratings of the filtered kind and cafeteria, aliased as r.
func (f ratingFilter) scope(db *gorm.DB) *gorm.DB {
	q := db.Table(f.Kind.table + " AS r").Joins(f.Kind.joins)
	if f.CanteenID != 0 {
		q = q.Where(f.Kind.canteenColumn+" = ?", f.CanteenID)
	}
	return q
}

// matching additionally applies the status, search and device filters.
func (f ratingFilter) matching(db *gorm.DB) *gorm.DB {
	q := f.scope(db)
	switch f.Status {
	case "":
		q = q.Where("r.status = ?", model.RatingStatusVisible)
	case model.RatingStatusHidden:
		q = q.Where("r.status = ?", f.Status)
	case "reported":
		q = q.Where("EXISTS (SELECT 1 FROM dish_rating_reports rep WHERE rep.rating_id = r.dishRating)")
	}
	if f.Search != "" {
		// "!" as the escape character works regardless of NO_BACKSLASH_ESCAPES.
		escaped := strings.NewReplacer(`!`, `!!`, `%`, `!%`, `_`, `!_`).Replace(f.Search)
		q = q.Where("r.comment LIKE ? ESCAPE '!'", "%"+escaped+"%")
	}
	if f.Device != "" {
		q = q.Where("r.device_hash = ?", f.Device)
	}
	return q
}

type ratingsPage struct {
	page
	pagination
	Kinds    []ratingKind
	Filter   ratingFilter
	Query    string
	Canteens []model.Canteen
	Count    int64
	Hidden   int64
	Average  null.Float
	// Matching counts the ratings that pass every filter, split by status.
	// MatchingMaxID bounds "act on all matches" to ratings that existed when
	// the page was rendered.
	Matching, MatchingVisible, MatchingHidden, MatchingMaxID int64
	Entries                                                  []ratingEntry
	Notice                                                   *moderationNotice
	MaxBulk                                                  int
}

// ModerateURL is the form target. It is built in Go because html/template
// escapes "=" and "&" when a query is interpolated after a literal "?".
func (p ratingsPage) ModerateURL() string {
	return "/admin/ratings/moderate?" + p.Query
}

type moderationNotice struct {
	Action string
	IDs    []int64
	Undo   string
}

// ShortFilterDevice abbreviates the device filter like the cards do.
func (p ratingsPage) ShortFilterDevice() string {
	return ratingEntry{DeviceHash: null.StringFrom(p.Filter.Device)}.ShortDevice()
}

func (n moderationNotice) Count() int { return len(n.IDs) }

func (n moderationNotice) JoinedIDs() string {
	parts := make([]string, len(n.IDs))
	for i, id := range n.IDs {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func (s *server) ratings(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	query := r.URL.Query()
	filter, err := parseRatingFilter(query)
	if err != nil {
		http.Error(w, "Invalid filter: "+err.Error()+".", http.StatusBadRequest)
		return
	}
	// Moderation results arrive as query parameters on the redirect; keep them
	// out of the filter and pagination links.
	var notice *moderationNotice
	if done := query.Get("done"); done == "hide" || done == "restore" {
		ids, err := parseIDs(strings.Split(query.Get("ids"), ","), maxMatchingModeration)
		if err == nil {
			notice = &moderationNotice{Action: done, IDs: ids, Undo: map[string]string{"hide": "restore", "restore": "hide"}[done]}
		}
	} else if done == "none" || done == "empty" || done == "mixed" {
		notice = &moderationNotice{Action: done}
	}
	clean := *r.URL
	cleanQuery := filter.values()
	if page := query.Get("page"); page != "" {
		cleanQuery.Set("page", page)
	}
	clean.RawQuery = cleanQuery.Encode()
	paging, err := requestedPage(&http.Request{URL: &clean})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	db := s.db.WithContext(r.Context())
	data := ratingsPage{
		page: basePage("Cafeteria ratings", "ratings", session), pagination: paging,
		Filter: filter, Query: cleanQuery.Encode(), Notice: notice, MaxBulk: maxMatchingModeration,
		Kinds: []ratingKind{ratingKinds["canteen"], ratingKinds["dish"]},
	}
	if err := db.Order("name").Find(&data.Canteens).Error; err != nil {
		s.internalError(w, err)
		return
	}
	if filter.CanteenID != 0 {
		found := false
		for _, canteen := range data.Canteens {
			found = found || canteen.CanteenID == filter.CanteenID
		}
		if !found {
			http.Error(w, "Cafeteria not found.", http.StatusNotFound)
			return
		}
	}

	// Hidden ratings are excluded from the figures, as in the public API.
	var stats struct {
		Count   int64
		Hidden  int64
		Average null.Float
	}
	if err := filter.scope(db).Select("COALESCE(SUM(r.status = ?), 0) AS count, COALESCE(SUM(r.status = ?), 0) AS hidden, AVG(CASE WHEN r.status = ? THEN r.points END) AS average",
		model.RatingStatusVisible, model.RatingStatusHidden, model.RatingStatusVisible).Scan(&stats).Error; err != nil {
		s.internalError(w, err)
		return
	}
	data.Count, data.Hidden, data.Average = stats.Count, stats.Hidden, stats.Average
	var matching struct{ Total, Visible, Hidden, MaxID int64 }
	if err := filter.matching(db).Select("COUNT(*) AS total, COALESCE(SUM(r.status = ?), 0) AS visible, COALESCE(SUM(r.status = ?), 0) AS hidden, COALESCE(MAX(r."+filter.Kind.idColumn+"), 0) AS max_id",
		model.RatingStatusVisible, model.RatingStatusHidden).Scan(&matching).Error; err != nil {
		s.internalError(w, err)
		return
	}
	data.Matching, data.MatchingVisible, data.MatchingHidden, data.MatchingMaxID = matching.Total, matching.Visible, matching.Hidden, matching.MaxID

	columns := fmt.Sprintf("r.%s AS id, %s AS place, r.points, r.comment, r.status, r.image, r.updated_at, r.device_hash, r.timestamp", filter.Kind.idColumn, filter.Kind.place)
	if filter.Kind.reports {
		columns += ", (SELECT COUNT(*) FROM dish_rating_reports rep WHERE rep.rating_id = r.dishRating) AS reports"
	}
	if err := filter.matching(db).Select(columns).
		Order("r.timestamp DESC").Order("r." + filter.Kind.idColumn + " DESC").
		Offset((paging.Number - 1) * pageSize).Limit(pageSize + 1).Scan(&data.Entries).Error; err != nil {
		s.internalError(w, err)
		return
	}
	data.HasNext = len(data.Entries) > pageSize
	if data.HasNext {
		data.Entries = data.Entries[:pageSize]
	}
	for i := 0; i+1 < len(data.Entries); i++ {
		data.Entries[i].Next = data.Entries[i+1].ID
	}
	if err := s.loadRatingDetails(db, filter.Kind, data.Entries); err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, "ratings", data)
}

// loadRatingDetails adds tags, report reasons and per-device totals to a page of ratings.
func (s *server) loadRatingDetails(db *gorm.DB, kind ratingKind, entries []ratingEntry) error {
	if len(entries) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(entries))
	var devices []string
	for _, entry := range entries {
		ids = append(ids, entry.ID)
		if entry.DeviceHash.Valid && entry.DeviceHash.String != "" {
			devices = append(devices, entry.DeviceHash.String)
		}
	}
	index := make(map[int64]*ratingEntry, len(entries))
	for i := range entries {
		index[entries[i].ID] = &entries[i]
	}

	var tags []ratingTag
	if err := db.Table(kind.tagTable+" AS t").
		Joins(fmt.Sprintf("JOIN %s AS o ON o.%s = t.tagID", kind.tagOptions, kind.tagID)).
		Select("t."+kind.tagRef+" AS rating_id, o.EN AS label, t.points").
		Where("t."+kind.tagRef+" IN ?", ids).Order("o.EN").Scan(&tags).Error; err != nil {
		return err
	}
	for _, tag := range tags {
		if entry := index[tag.RatingID]; entry != nil {
			entry.Tags = append(entry.Tags, tag)
		}
	}

	if kind.reports {
		var reasons []struct {
			RatingID int64
			Reason   string
		}
		if err := db.Model(&model.DishRatingReport{}).Select("rating_id, reason").
			Where("rating_id IN ? AND reason <> ''", ids).Order("created_at").Scan(&reasons).Error; err != nil {
			return err
		}
		for _, reason := range reasons {
			if entry := index[reason.RatingID]; entry != nil {
				entry.Reasons = append(entry.Reasons, reason.Reason)
			}
		}
	}

	if len(devices) > 0 {
		var totals []struct {
			DeviceHash string
			Total      int64
			Hidden     int64
		}
		if err := db.Table(kind.table).Select("device_hash, COUNT(*) AS total, COALESCE(SUM(status = ?), 0) AS hidden", model.RatingStatusHidden).
			Where("device_hash IN ?", devices).Group("device_hash").Scan(&totals).Error; err != nil {
			return err
		}
		for i := range entries {
			for _, total := range totals {
				if entries[i].DeviceHash.String == total.DeviceHash {
					entries[i].DeviceRatings, entries[i].DeviceHidden = total.Total, total.Hidden
				}
			}
		}
	}
	return nil
}

func parseIDs(values []string, limit int) ([]int64, error) {
	if len(values) == 0 || len(values) > limit {
		return nil, fmt.Errorf("select between 1 and %d ratings", limit)
	}
	ids := make([]int64, 0, len(values))
	seen := make(map[int64]bool, len(values))
	for _, value := range values {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid rating ID")
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

var errTooManyMatches = errors.New("too many matching ratings")

// moderateRatings hides or restores ratings. The form carries the action and
// the rating IDs; the URL query carries the list filter to return to.
func (s *server) moderateRatings(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	filter, err := parseRatingFilter(r.URL.Query())
	if err != nil {
		http.Error(w, "Invalid filter: "+err.Error()+".", http.StatusBadRequest)
		return
	}
	if kind := r.PostForm.Get("kind"); kind != filter.Kind.Key {
		http.Error(w, "The rating type does not match the list.", http.StatusBadRequest)
		return
	}
	// A per-rating button submits "hide:ID" or "restore:ID"; bulk buttons
	// submit an action and use the checked IDs or the current filter.
	action, scope := r.PostForm.Get("action"), "selected"
	ids := r.PostForm["ids"]
	// Selection mistakes return to the list with an explanation instead of an
	// error page, so the moderator keeps their filter.
	retry := func(reason string) {
		back := filter.values()
		if page := r.URL.Query().Get("page"); page != "" {
			back.Set("page", page)
		}
		back.Set("done", reason)
		http.Redirect(w, r, "/admin/ratings?"+back.Encode()+"#moderation-result", http.StatusSeeOther)
	}
	single := r.PostForm.Get("rating")
	if single != "" && len(ids) > 0 {
		// A card's own button was pressed while other cards were ticked;
		// acting on either could surprise the moderator.
		retry("mixed")
		return
	}
	var next int64
	if single != "" {
		// "hide:ID" or "hide:ID:NEXT", where NEXT is the following card.
		parts := strings.Split(single, ":")
		if len(parts) < 2 || len(parts) > 3 {
			http.Error(w, "Invalid rating action.", http.StatusBadRequest)
			return
		}
		action, ids = parts[0], parts[1:2]
		if len(parts) == 3 {
			if next, err = strconv.ParseInt(parts[2], 10, 64); err != nil || next < 0 {
				http.Error(w, "Invalid rating action.", http.StatusBadRequest)
				return
			}
		}
	} else if strings.HasSuffix(action, "-matching") {
		action, scope = strings.TrimSuffix(action, "-matching"), "matching"
	}
	if action != "hide" && action != "restore" {
		http.Error(w, "Choose whether to hide or restore the ratings.", http.StatusBadRequest)
		return
	}
	from, to := model.RatingStatusVisible, model.RatingStatusHidden
	if action == "restore" {
		from, to = to, from
	}

	var targets []int64
	if scope == "selected" {
		if len(ids) == 0 {
			retry("empty")
			return
		}
		if targets, err = parseIDs(ids, maxMatchingModeration); err != nil {
			http.Error(w, "Invalid selection: "+err.Error()+".", http.StatusBadRequest)
			return
		}
	} else if !filter.Narrowed() {
		http.Error(w, "Search for text or filter by device before acting on all matching ratings.", http.StatusBadRequest)
		return
	}
	// Ratings submitted after the page was rendered have higher IDs; leave
	// them for the moderator to review instead of acting on them unseen.
	upto, err := strconv.ParseInt(r.PostForm.Get("upto"), 10, 64)
	if scope == "matching" && (err != nil || upto < 1) {
		http.Error(w, "Reload the page and try again.", http.StatusBadRequest)
		return
	}

	var changed []ratingAuditItem
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var q *gorm.DB
		if scope == "matching" {
			q = filter.matching(tx).Where("r."+filter.Kind.idColumn+" <= ?", upto).Limit(maxMatchingModeration + 1)
		} else {
			q = filter.Kind.withPlace(tx).Where("r."+filter.Kind.idColumn+" IN ?", targets)
		}
		if err := q.Clauses(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: "r"}}).
			Select(fmt.Sprintf("r.%s AS id, %s AS place, r.points, r.comment, r.device_hash", filter.Kind.idColumn, filter.Kind.place)).
			Where("r.status = ?", from).Order("r." + filter.Kind.idColumn).Scan(&changed).Error; err != nil {
			return err
		}
		if len(changed) > maxMatchingModeration {
			return errTooManyMatches
		}
		if len(changed) == 0 {
			return nil
		}
		changedIDs := make([]int64, len(changed))
		for i, item := range changed {
			changedIDs[i] = item.ID
		}
		// The timestamp column has ON UPDATE CURRENT_TIMESTAMP; keep the
		// original rating date, as the report auto-hide does.
		if err := tx.Table(filter.Kind.table).Where(filter.Kind.idColumn+" IN ?", changedIDs).
			Updates(map[string]any{"status": to, "timestamp": gorm.Expr("timestamp")}).Error; err != nil {
			return err
		}
		// Restoring overrules the user reports. Clear them, or the next
		// report would push the rating over the auto-hide threshold again.
		if filter.Kind.reports && action == "restore" {
			var reports []model.DishRatingReport
			if err := tx.Where("rating_id IN ?", changedIDs).Order("id").Find(&reports).Error; err != nil {
				return err
			}
			for _, report := range reports {
				for i := range changed {
					if changed[i].ID == report.RatingID {
						changed[i].Reports = append(changed[i].Reports, cmp.Or(report.Reason, "(no reason given)"))
					}
				}
			}
			if err := tx.Where("rating_id IN ?", changedIDs).Delete(&model.DishRatingReport{}).Error; err != nil {
				return err
			}
		}
		moderation := ratingsHidden
		if action == "restore" {
			moderation = ratingsRestored
		}
		return recordChange(tx, session.Subject, moderation, newRatingModeration(filter.Kind.Key, changed))
	})
	if errors.Is(err, errTooManyMatches) {
		http.Error(w, fmt.Sprintf("More than %d ratings match. Narrow the search or device filter and try again.", maxMatchingModeration), http.StatusBadRequest)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}

	back := filter.values()
	if page := r.URL.Query().Get("page"); page != "" && scope == "selected" {
		back.Set("page", page)
	}
	if len(changed) == 0 {
		back.Set("done", "none")
	} else {
		ids := make([]string, len(changed))
		for i, item := range changed {
			ids[i] = strconv.FormatInt(item.ID, 10)
		}
		back.Set("done", action)
		back.Set("ids", strings.Join(ids, ","))
	}
	// Keep the moderator's place after a single-rating action: the same card
	// if it is still listed, otherwise the next one. The result banner with
	// Undo stays pinned at the top.
	anchor := "#moderation-result"
	if single != "" && len(changed) == 1 {
		switch {
		case filter.Status == "all" || filter.Status == "reported":
			anchor = fmt.Sprintf("#rating-%d", changed[0].ID)
		case next > 0:
			anchor = fmt.Sprintf("#rating-%d", next)
		}
	}
	http.Redirect(w, r, "/admin/ratings?"+back.Encode()+anchor, http.StatusSeeOther)
}

// withPlace selects from the kind's table, aliased as r, with the joins needed for the place name.
func (k ratingKind) withPlace(db *gorm.DB) *gorm.DB {
	return db.Table(k.table + " AS r").Joins(k.joins)
}

// ratingImage serves a rating photo to moderators, including photos of hidden
// ratings, which the public /rating-images/ endpoint refuses to serve.
func (s *server) ratingImage(w http.ResponseWriter, r *http.Request, _ model.AdminSession) {
	kind, ok := ratingKinds[r.PathValue("kind")]
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if !ok || err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	var image string
	err = s.db.WithContext(r.Context()).Table(kind.table).Select("image").Where(kind.idColumn+" = ?", id).Scan(&image).Error
	if err != nil {
		s.internalError(w, err)
		return
	}
	// Only serve files from the rating storage directory.
	root := filepath.Join(cron.StorageDir, "rating") + string(filepath.Separator)
	if image == "" || !strings.HasPrefix(filepath.Clean(image), root) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(filepath.Clean(image))
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.WithError(err).WithField("path", image).Error("could not read rating image")
		http.Error(w, "Could not read the image.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(data)
}
