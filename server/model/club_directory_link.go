package model

import (
	"net/url"
	"strings"
	"time"

	"github.com/guregu/null"
)

const (
	DirectoryKindClub    = "club"
	DirectoryKindCouncil = "council"

	DirectoryMatchURL  = "url"
	DirectoryMatchName = "name"
)

// ClubDirectoryLink durably links a ClubAccount workspace to a scraped student club or council entry.
// Entries are matched by normalized URL (preferred) or normalized name so delete+reinsert scrapes never break links.
type ClubDirectoryLink struct {
	ID            uint64      `gorm:"column:id;type:bigint unsigned;primaryKey;autoIncrement"`
	ClubID        uint64      `gorm:"column:club_id;type:bigint unsigned;not null;index"`
	Club          ClubAccount `gorm:"foreignKey:ClubID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	DirectoryKind string      `gorm:"column:directory_kind;type:enum('club','council');not null;uniqueIndex:uni_club_directory_target,priority:1"`
	MatchType     string      `gorm:"column:match_type;type:enum('url','name');not null;uniqueIndex:uni_club_directory_target,priority:2"`
	MatchKey      string      `gorm:"column:match_key;type:varchar(255) COLLATE utf8mb4_bin;not null;uniqueIndex:uni_club_directory_target,priority:3"`
	DisplayName   string      `gorm:"column:display_name;type:varchar(255);not null;default:''"`
	CreatedAt     time.Time   `gorm:"column:created_at;type:datetime(6);not null"`
}

// NormalizeDirectoryURL canonicalizes a scraped student group URL for durable matching.
func NormalizeDirectoryURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err == nil && u.Scheme != "" && u.Host != "" {
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.Fragment = ""
		u.Path = strings.TrimRight(u.Path, "/")
		return u.String()
	}
	return strings.TrimRight(trimmed, "/")
}

// NormalizeDirectoryName canonicalizes a scraped student group name for durable matching.
func NormalizeDirectoryName(raw string) string {
	s := strings.ReplaceAll(raw, "\u00ad", "")
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = strings.Join(strings.Fields(s), " ")
	return strings.ToLower(s)
}

// DirectoryTargetForEntry returns the canonical (matchType, matchKey) for a scraped directory entry.
func DirectoryTargetForEntry(name string, linkURL null.String) (matchType, matchKey string) {
	if linkURL.Valid {
		if normalized := NormalizeDirectoryURL(linkURL.String); normalized != "" {
			return DirectoryMatchURL, normalized
		}
	}
	return DirectoryMatchName, NormalizeDirectoryName(name)
}

type directoryLookupKey struct {
	kind string
	key  string
}

// DirectoryLinkIndex indexes ClubDirectoryLink rows for fast URL-first, name-fallback matching.
type DirectoryLinkIndex struct {
	byURL  map[directoryLookupKey]ClubDirectoryLink
	byName map[directoryLookupKey]ClubDirectoryLink
}

// NewDirectoryLinkIndex constructs an index over links.
func NewDirectoryLinkIndex(links []ClubDirectoryLink) *DirectoryLinkIndex {
	idx := &DirectoryLinkIndex{
		byURL:  make(map[directoryLookupKey]ClubDirectoryLink),
		byName: make(map[directoryLookupKey]ClubDirectoryLink),
	}
	for _, link := range links {
		key := directoryLookupKey{kind: link.DirectoryKind, key: link.MatchKey}
		switch link.MatchType {
		case DirectoryMatchURL:
			idx.byURL[key] = link
		case DirectoryMatchName:
			idx.byName[key] = link
		}
	}
	return idx
}

// Match finds the link matching a scraped entry, preferring normalized URL over normalized name.
func (idx *DirectoryLinkIndex) Match(kind, name string, linkURL null.String) (ClubDirectoryLink, bool) {
	if idx == nil {
		return ClubDirectoryLink{}, false
	}
	if linkURL.Valid {
		if normalized := NormalizeDirectoryURL(linkURL.String); normalized != "" {
			if link, ok := idx.byURL[directoryLookupKey{kind: kind, key: normalized}]; ok {
				return link, true
			}
		}
	}
	if normalized := NormalizeDirectoryName(name); normalized != "" {
		if link, ok := idx.byName[directoryLookupKey{kind: kind, key: normalized}]; ok {
			return link, true
		}
	}
	return ClubDirectoryLink{}, false
}

// ClubID returns the linked ClubAccount ID for a scraped entry, if any.
func (idx *DirectoryLinkIndex) ClubID(kind, name string, linkURL null.String) (uint64, bool) {
	link, ok := idx.Match(kind, name, linkURL)
	if !ok {
		return 0, false
	}
	return link.ClubID, true
}
