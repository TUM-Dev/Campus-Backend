package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// The audit log records the changes admins make in admin_audits and
// describes them for the change history page.
//
// Each kind of change is declared once, as an auditKind with its actions:
// feeds in feed_audit.go, events in event_audit.go, admin users in
// user_audit.go and rating moderation in rating_audit.go. Handlers record a
// change with recordChange, and the change history reads the log with
// parseAuditFilter and queryChanges.
//
// Production keeps every entry ever written, so never rename a stored action
// or a JSON field of a payload.

// auditKinds lists the kinds of change in the order of the type filter.
// recordChange refuses to write a kind missing here, which the change history could not read.
var auditKinds = []auditKindInfo{eventChanges, feedChanges, clubChanges, moderationChanges, userChanges, ratingChanges}

// errUnregisteredAuditKind means an action's kind is not in auditKinds.
var errUnregisteredAuditKind = errors.New("audit kind is not registered in auditKinds")

func init() {
	keys, items := make(map[string]bool), make(map[string]bool)
	for _, kind := range auditKinds {
		if keys[kind.key()] {
			panic("duplicate audit kind " + kind.key())
		}
		keys[kind.key()] = true
		if item := kind.item(); item != nil {
			if items[item.Name] {
				panic("duplicate audit item name " + item.Name)
			}
			items[item.Name] = true
		}
	}
}

// An auditKind declares a kind of change. Its payload P is stored as JSON.
type auditKind[P auditPayload] struct {
	// Key starts the names of the kind's actions, as in "feed.update", and
	// selects the kind in the type filter.
	Key string
	// Plural names the kind in the type filter.
	Plural string
	// Target names the changed item if the kind has no Item.
	Target string
	// Item, if set, stores the ID that ItemID returns, so that the change
	// history can show the history of one item.
	Item   *auditItem
	ItemID func(P) int64

	actions map[string]*auditAction[P]
}

// An auditPayload holds the details of a change.
type auditPayload interface {
	// describe sets the title and changes of an entry. It reports false if
	// the payload is inconsistent.
	describe(*auditEntry) bool
}

// An auditItem identifies the item a change applies to.
type auditItem struct {
	// Column stores the item ID.
	Column auditColumn
	// Name refers to items in the history filter, as in "event 4412" or
	// ?event=4412.
	Name string
	// Label formats the item ID for display, as in "Event #%d".
	Label string
	// EditorURL formats the link to the item's editor, for actions declared
	// withEditorLink.
	EditorURL string
}

// An auditColumn of admin_audits stores the ID of the changed item.
type auditColumn string

const (
	auditSourceID auditColumn = "source_id"
	auditEventID  auditColumn = "event_id"
)

var auditColumns = []auditColumn{auditSourceID, auditEventID}

func (c auditColumn) of(entry *model.AdminAudit) *null.Int {
	switch c {
	case auditSourceID:
		return &entry.SourceID
	case auditEventID:
		return &entry.EventID
	}
	panic("unknown audit column " + string(c))
}

// An auditAction is something done to items of a kind, such as "feed.update".
type auditAction[P auditPayload] struct {
	kind                *auditKind[P]
	name, label, effect string
	editorLink          bool
}

// action declares an action of the kind. The name is stored with every
// entry. The label and effect describe the action in the change history, as
// in "Source added" and "added". The effect is one of added, edited,
// removed, hidden, or restored.
func (k *auditKind[P]) action(name, label, effect string) *auditAction[P] {
	if !strings.HasPrefix(name, k.Key+".") || k.actions[name] != nil {
		panic("invalid or duplicate audit action " + name)
	}
	if k.actions == nil {
		k.actions = make(map[string]*auditAction[P])
	}
	k.actions[name] = &auditAction[P]{kind: k, name: name, label: label, effect: effect}
	return k.actions[name]
}

// withEditorLink links entries of the action to the editor of their item.
func (a *auditAction[P]) withEditorLink() *auditAction[P] {
	a.editorLink = true
	return a
}

// recordChange adds a change to the audit log. Call it in the transaction
// that makes the change, so that neither is saved without the other.
func recordChange[P auditPayload](tx *gorm.DB, subject string, action *auditAction[P], payload P) error {
	if registered, ok := auditKindByKey(action.kind.Key).(*auditKind[P]); !ok || registered != action.kind {
		return fmt.Errorf("%w: %s", errUnregisteredAuditKind, action.name)
	}
	details, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	entry := model.AdminAudit{Subject: subject, Action: action.name, Details: string(details)}
	if kind := action.kind; kind.Item != nil {
		*kind.Item.Column.of(&entry) = null.IntFrom(kind.ItemID(payload))
	}
	return tx.Create(&entry).Error
}

// auditEntry describes a change for the change history.
type auditEntry struct {
	model.AdminAudit
	Title, ActionLabel, Target, ActorName string
	// Local is the time of the change in the admins' time zone.
	Local time.Time
	// Effect is one of added, edited, removed, hidden, or restored.
	Effect                           string
	Created, Removed, InvalidDetails bool
	Changes                          []auditChange
	HistoryURL, OpenURL              string
	// Ratings lists the ratings a moderation action changed.
	Ratings []ratingAuditItem
}

type auditChange struct {
	Field, Before, After string
}

// addChanges adds the fields that changed. Entries that add or remove an
// item list every recorded value instead.
func (view *auditEntry) addChanges(changes []auditChange) {
	for _, change := range changes {
		if view.Created && change.After == "" || view.Removed && change.Before == "" {
			continue
		}
		if view.Created || view.Removed || change.Before != change.After {
			view.Changes = append(view.Changes, change)
		}
	}
}

// auditKindInfo is an auditKind of any payload type.
type auditKindInfo interface {
	key() string
	plural() string
	item() *auditItem
	describe(model.AdminAudit) auditEntry
}

func (k *auditKind[P]) key() string      { return k.Key }
func (k *auditKind[P]) plural() string   { return k.Plural }
func (k *auditKind[P]) item() *auditItem { return k.Item }

func (k *auditKind[P]) describe(entry model.AdminAudit) auditEntry {
	// The columns locate the item even if the details cannot be decoded.
	view := auditEntry{AdminAudit: entry, Target: k.Target}
	var id null.Int
	if k.Item != nil {
		id = *k.Item.Column.of(&entry)
		view.Target = fmt.Sprintf(k.Item.Label, id.Int64)
		if id.Valid {
			view.HistoryURL = fmt.Sprintf("/admin/audit?%s=%d", k.Item.Name, id.Int64)
		}
	}
	action := k.actions[entry.Action]
	if action != nil {
		view.ActionLabel, view.Effect = action.label, action.effect
		view.Created, view.Removed = action.effect == "added", action.effect == "removed"
		if action.editorLink && id.Valid {
			view.OpenURL = fmt.Sprintf(k.Item.EditorURL, id.Int64)
		}
	}
	var payload P
	err := json.Unmarshal([]byte(entry.Details), &payload)
	described := view
	if err == nil && action != nil && k.matchesColumns(entry, payload) && payload.describe(&described) {
		return described
	}
	logInvalidEntry(entry, err)
	view.InvalidDetails = true
	return view
}

// matchesColumns reports whether the entry stores the ID of the payload's
// item, if the kind has items, and no other ID.
func (k *auditKind[P]) matchesColumns(entry model.AdminAudit, payload P) bool {
	for _, column := range auditColumns {
		id := *column.of(&entry)
		if k.Item != nil && k.Item.Column == column {
			if !id.Valid || id.Int64 != k.ItemID(payload) {
				return false
			}
		} else if id.Valid {
			return false
		}
	}
	return true
}

func logInvalidEntry(entry model.AdminAudit, err error) {
	logger := log.WithFields(log.Fields{"audit_id": entry.ID, "action": entry.Action})
	if err != nil {
		logger = logger.WithError(err)
	}
	logger.Error("invalid audit log entry")
}

func describeChange(entry model.AdminAudit) auditEntry {
	key, _, _ := strings.Cut(entry.Action, ".")
	if kind := auditKindByKey(key); kind != nil {
		return kind.describe(entry)
	}
	logInvalidEntry(entry, nil)
	return auditEntry{AdminAudit: entry, Target: entry.Action, InvalidDetails: true}
}

func auditKindByKey(key string) auditKindInfo {
	for _, kind := range auditKinds {
		if kind.key() == key {
			return kind
		}
	}
	return nil
}

// auditKindOption is a choice of the change history's type filter.
type auditKindOption struct {
	Key, Label string
}

func auditKindOptions() []auditKindOption {
	options := make([]auditKindOption, len(auditKinds))
	for i, kind := range auditKinds {
		options[i] = auditKindOption{Key: kind.key(), Label: kind.plural()}
	}
	return options
}

// auditFilter selects entries of the audit log. Its exported fields hold the
// values as entered, for the filter form.
type auditFilter struct {
	Actor, Kind, From, To, Item string
	ID                          int64

	kind, itemKind auditKindInfo
	itemID         int64
	from, to       time.Time
}

func (f auditFilter) Active() bool {
	return f.Actor != "" || f.Kind != "" || f.From != "" || f.To != "" || f.ID != 0 || f.Item != ""
}

// itemLabel names the item whose history the filter selects, as in
// "Event #4412", or returns "".
func (f auditFilter) itemLabel() string {
	if f.itemKind == nil {
		return ""
	}
	return fmt.Sprintf(f.itemKind.item().Label, f.itemID)
}

// auditItemReference matches item references such as "event 4412" or "Source #12".
var auditItemReference = regexp.MustCompile(`^\s*([A-Za-z]+)\s*#?\s*(\d+)\s*$`)

// parseAuditFilter reads the change history's filter from a query. Its
// errors are meant for the admin.
func parseAuditFilter(query url.Values, zone *time.Location) (auditFilter, error) {
	f := auditFilter{Actor: query.Get("actor"), Kind: query.Get("kind"), From: query.Get("from"), To: query.Get("to")}
	if f.Kind != "" {
		if f.kind = auditKindByKey(f.Kind); f.kind == nil {
			return f, errors.New("invalid kind filter")
		}
	}
	if value := query.Get("id"); value != "" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id < 1 {
			return f, errors.New("invalid id filter")
		}
		f.ID = id
	}
	// An item is given as a reference, as in item=event+4412, or as in event=4412.
	if reference := query.Get("item"); reference != "" {
		match := auditItemReference.FindStringSubmatch(reference)
		if match == nil || auditKindByItem(strings.ToLower(match[1])) == nil {
			return f, errors.New(`invalid item filter, use for example "event 4412" or "source 12"`)
		}
		query = maps.Clone(query)
		query.Set(strings.ToLower(match[1]), match[2])
	}
	for _, kind := range auditKinds {
		item := kind.item()
		if item == nil || query.Get(item.Name) == "" {
			continue
		}
		id, err := strconv.ParseInt(query.Get(item.Name), 10, 64)
		if err != nil || id < 1 {
			return f, fmt.Errorf("invalid %s filter", item.Name)
		}
		if f.itemKind != nil {
			return f, errors.New("invalid item filter, choose one item")
		}
		f.itemKind, f.itemID = kind, id
		f.Item = fmt.Sprintf("%s %d", item.Name, id)
	}
	for _, bound := range []struct {
		value string
		time  *time.Time
		days  int
	}{{f.From, &f.from, 0}, {f.To, &f.to, 1}} {
		if bound.value == "" {
			continue
		}
		day, err := time.ParseInLocation(time.DateOnly, bound.value, zone)
		if err != nil {
			return f, errors.New("invalid date filter")
		}
		*bound.time = day.AddDate(0, 0, bound.days).UTC()
	}
	return f, nil
}

func auditKindByItem(name string) auditKindInfo {
	for _, kind := range auditKinds {
		if item := kind.item(); item != nil && item.Name == name {
			return kind
		}
	}
	return nil
}

// queryChanges returns at most limit entries that match the filter, newest
// first, after skipping offset entries, and the number of matching entries.
func queryChanges(db *gorm.DB, filter auditFilter, offset, limit int) ([]auditEntry, int64, error) {
	query := db.Model(&model.AdminAudit{})
	if filter.Actor != "" {
		query = query.Where("subject = ?", filter.Actor)
	}
	if filter.kind != nil {
		query = query.Where("action LIKE ?", filter.kind.key()+".%")
	}
	if filter.ID != 0 {
		query = query.Where("id = ?", filter.ID)
	}
	if filter.itemKind != nil {
		query = query.Where("action LIKE ?", filter.itemKind.key()+".%").
			Where(string(filter.itemKind.item().Column)+" = ?", filter.itemID)
	}
	if !filter.from.IsZero() {
		query = query.Where("created_at >= ?", filter.from)
	}
	if !filter.to.IsZero() {
		query = query.Where("created_at < ?", filter.to)
	}
	var total int64
	if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var entries []model.AdminAudit
	if err := query.Order("id DESC").Offset(offset).Limit(limit).Find(&entries).Error; err != nil {
		return nil, 0, err
	}
	views := make([]auditEntry, len(entries))
	for i, entry := range entries {
		views[i] = describeChange(entry)
	}
	return views, total, nil
}
