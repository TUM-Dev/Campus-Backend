package admin

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/go-sql-driver/mysql"
	"github.com/guregu/null"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type clubListRow struct {
	model.ClubAccount
	MemberCount    int64
	SourceCount    int64
	DirectoryCount int64
	PendingCount   int64
}

type clubDirectoryRow struct {
	ID          uint64
	KindLabel   string
	DisplayName string
	MatchLabel  string
	Matched     bool
	Languages   string
}

type directoryOption struct {
	Value string
	Label string
}

type clubsPage struct {
	page
	pagination
	Clubs       []clubListRow
	Suggestions []string
}

type clubDetailPage struct {
	page
	Club              model.ClubAccount
	Members           []model.ClubMember
	LinkedSources     []model.NewsSource
	AvailableSources  []model.NewsSource
	LinkedDirectory   []clubDirectoryRow
	AvailableClubs    []directoryOption
	AvailableCouncils []directoryOption
}

var (
	errDuplicateClubName      = errors.New("a club workspace with this name already exists")
	errDuplicateClubMember    = errors.New("this subject is already allowlisted for this club")
	errSourceAlreadyLinked    = errors.New("this feed is already linked to a club")
	errArchivedLink           = errors.New("archived feeds cannot be linked to a club")
	errDirectoryAlreadyLinked = errors.New("this directory entry is already linked to a club")
	errRetrySubjectLocks      = errors.New("club membership changed before lock")
	errClubAccessDenied       = errors.New("club access denied")
)

func isDuplicateKey(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1062
}

func (s *server) clubs(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	paging, err := requestedPage(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var rows []clubListRow
	if err := db.Table("club_accounts").
		Select(`club_accounts.*,
			(SELECT COUNT(*) FROM club_members WHERE club_members.club_id = club_accounts.id) AS member_count,
			(SELECT COUNT(*) FROM club_news_sources WHERE club_news_sources.club_id = club_accounts.id) AS source_count,
			(SELECT COUNT(*) FROM club_directory_links WHERE club_directory_links.club_id = club_accounts.id) AS directory_count,
			(SELECT COUNT(*) FROM moderation_requests WHERE moderation_requests.club_id = club_accounts.id AND moderation_requests.status = ?) AS pending_count`,
			model.ModerationStatusPending).
		Order("club_accounts.name ASC, club_accounts.id ASC").
		Offset((paging.Number - 1) * pageSize).
		Limit(pageSize + 1).
		Scan(&rows).Error; err != nil {
		s.internalError(w, err)
		return
	}
	paging.HasNext = len(rows) > pageSize
	if paging.HasNext {
		rows = rows[:pageSize]
	}
	var suggestions []string
	if err := db.Raw(`
		SELECT name FROM student_clubs WHERE deleted_at IS NULL AND name <> ''
		UNION SELECT name FROM student_councils WHERE deleted_at IS NULL AND name <> ''
		ORDER BY name`).Scan(&suggestions).Error; err != nil {
		s.internalError(w, err)
		return
	}
	s.render(w, "clubs", clubsPage{
		page:        basePage("Student clubs", "clubs", session),
		pagination:  paging,
		Clubs:       rows,
		Suggestions: suggestions,
	})
}

func (s *server) createClub(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if name == "" || len(name) > 255 {
		http.Error(w, "Club name must be 1 to 255 bytes.", http.StatusBadRequest)
		return
	}
	var club model.ClubAccount
	err := s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var existing model.ClubAccount
		err := tx.Where("name = ?", name).First(&existing).Error
		if err == nil {
			return errDuplicateClubName
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		club = model.ClubAccount{Name: name, AddedBy: session.Subject}
		if err := tx.Create(&club).Error; err != nil {
			if isDuplicateKey(err) {
				return errDuplicateClubName
			}
			return err
		}
		return recordChange(tx, session.Subject, clubCreated, clubChange{ClubID: club.ID, ClubName: club.Name})
	})
	if errors.Is(err, errDuplicateClubName) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/clubs/%d", club.ID), http.StatusSeeOther)
}

func (s *server) deleteClub(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	if r.PostForm.Get("confirm") != "on" {
		http.Error(w, "Confirm workspace deletion before submitting.", http.StatusBadRequest)
		return
	}
	for range 3 {
		var subjects []string
		if err = s.db.WithContext(r.Context()).Model(&model.ClubMember{}).
			Where("club_id = ?", clubID).Distinct().Pluck("subject", &subjects).Error; err != nil {
			break
		}
		locked := make(map[string]struct{}, len(subjects))
		for _, subject := range subjects {
			locked[subject] = struct{}{}
		}
		err = withSubjectLocks(r.Context(), s.db, subjects, func(tx *gorm.DB) error {
			var club model.ClubAccount
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&club, clubID).Error; err != nil {
				return err
			}
			var members []model.ClubMember
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("club_id = ?", club.ID).Find(&members).Error; err != nil {
				return err
			}
			actualSubjects := make([]string, 0, len(members))
			for _, member := range members {
				if _, ok := locked[member.Subject]; !ok {
					return errRetrySubjectLocks
				}
				actualSubjects = append(actualSubjects, member.Subject)
			}
			if err := bumpNewsCacheVersion(tx); err != nil {
				return err
			}
			if err := tx.Delete(&club).Error; err != nil {
				return err
			}
			if len(actualSubjects) > 0 {
				if err := s.sessions.revokeRejected(tx, actualSubjects...); err != nil {
					return err
				}
			}
			return recordChange(tx, session.Subject, clubDeleted, clubChange{ClubID: club.ID, ClubName: club.Name})
		})
		if !errors.Is(err, errRetrySubjectLocks) {
			break
		}
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Club not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, "/clubs", http.StatusSeeOther)
}

func parseClubID(r *http.Request) (uint64, error) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		return 0, errors.New("invalid club ID")
	}
	return id, nil
}

func (s *server) clubDetail(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	id, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	db := s.db.WithContext(r.Context())
	var club model.ClubAccount
	if err := db.First(&club, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			http.Error(w, "Club not found.", http.StatusNotFound)
			return
		}
		s.internalError(w, err)
		return
	}
	var members []model.ClubMember
	if err := db.Where("club_id = ?", club.ID).Order("created_at ASC, id ASC").Find(&members).Error; err != nil {
		s.internalError(w, err)
		return
	}
	var linked []model.NewsSource
	if err := db.Table("news_sources").
		Joins("JOIN club_news_sources ON club_news_sources.source_id = news_sources.source").
		Where("club_news_sources.club_id = ?", club.ID).
		Order("news_sources.title ASC, news_sources.source ASC").
		Find(&linked).Error; err != nil {
		s.internalError(w, err)
		return
	}
	var available []model.NewsSource
	if err := db.Where("archived = ? AND source NOT IN (SELECT source_id FROM club_news_sources)", false).
		Order("title ASC, source ASC").
		Find(&available).Error; err != nil {
		s.internalError(w, err)
		return
	}
	var allLinks []model.ClubDirectoryLink
	if err := db.Order("directory_kind ASC, display_name ASC, id ASC").Find(&allLinks).Error; err != nil {
		s.internalError(w, err)
		return
	}
	dirEntries, err := loadScrapedDirectoryEntries(db)
	if err != nil {
		s.internalError(w, err)
		return
	}
	linkIndex := model.NewDirectoryLinkIndex(allLinks)
	var linkedDir []clubDirectoryRow
	for _, link := range allLinks {
		if link.ClubID != club.ID {
			continue
		}
		langs := matchedLanguages(link, dirEntries)
		matchLabel := "Name: " + link.MatchKey
		if link.MatchType == model.DirectoryMatchURL {
			matchLabel = "URL: " + link.MatchKey
		}
		linkedDir = append(linkedDir, clubDirectoryRow{
			ID:          link.ID,
			KindLabel:   directoryKindLabel(link.DirectoryKind),
			DisplayName: link.DisplayName,
			MatchLabel:  matchLabel,
			Matched:     len(langs) > 0,
			Languages:   strings.Join(langs, ", "),
		})
	}
	availableClubs, availableCouncils := buildDirectoryOptions(dirEntries, linkIndex)
	s.render(w, "club-detail", clubDetailPage{
		page:              basePage(club.Name, "clubs", session),
		Club:              club,
		Members:           members,
		LinkedSources:     linked,
		AvailableSources:  available,
		LinkedDirectory:   linkedDir,
		AvailableClubs:    availableClubs,
		AvailableCouncils: availableCouncils,
	})
}

func parseClubMemberForm(r *http.Request) (string, string, error) {
	subject := strings.TrimSpace(r.PostForm.Get("subject"))
	if subject == "" || len(subject) > 255 || strings.ContainsAny(subject, " \t\r\n") {
		return "", "", errors.New("subject must be 1 to 255 characters without whitespace")
	}
	displayName := strings.TrimSpace(r.PostForm.Get("display_name"))
	if len(displayName) > 255 {
		return "", "", errors.New("name must be at most 255 bytes")
	}
	return subject, displayName, nil
}

func hasExactClubMember(tx *gorm.DB, clubID uint64, subject string) (bool, error) {
	var members []model.ClubMember
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("club_id = ? AND subject = ?", clubID, subject).Find(&members).Error; err != nil {
		return false, err
	}
	for _, member := range members {
		if subtle.ConstantTimeCompare([]byte(member.Subject), []byte(subject)) == 1 {
			return true, nil
		}
	}
	return false, nil
}

func (s *server) insertClubMember(ctx context.Context, clubID uint64, actorSubject, subject, displayName string, requireActorMembership bool) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var club model.ClubAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&club, clubID).Error; err != nil {
			return err
		}
		if requireActorMembership {
			ok, err := hasExactClubMember(tx, club.ID, actorSubject)
			if err != nil {
				return err
			}
			if !ok {
				return errClubAccessDenied
			}
		}
		exists, err := hasExactClubMember(tx, club.ID, subject)
		if err != nil {
			return err
		}
		if exists {
			return errDuplicateClubMember
		}
		member := model.ClubMember{ClubID: club.ID, Subject: subject, DisplayName: displayName, AddedBy: actorSubject}
		if err := tx.Create(&member).Error; err != nil {
			if isDuplicateKey(err) {
				return errDuplicateClubMember
			}
			return err
		}
		return recordChange(tx, actorSubject, clubMemberAdded, clubChange{
			ClubID: club.ID, ClubName: club.Name, Subject: subject, DisplayName: displayName,
		})
	})
}

func (s *server) removeClubMember(ctx context.Context, clubID, memberID uint64, actorSubject string, requireActorMembership, forbidSelf bool) error {
	var target model.ClubMember
	if err := s.db.WithContext(ctx).Where("id = ? AND club_id = ?", memberID, clubID).First(&target).Error; err != nil {
		return err
	}
	if forbidSelf && subtle.ConstantTimeCompare([]byte(target.Subject), []byte(actorSubject)) == 1 {
		return errCannotRemoveSelf
	}
	return withSubjectLock(ctx, s.db, target.Subject, func(tx *gorm.DB) error {
		// Lock club before members so concurrent mutual removals serialize cleanly
		// under GET_LOCK(targetSubject) -> ClubAccount -> ClubMember -> AdminSession.
		var club model.ClubAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&club, clubID).Error; err != nil {
			return err
		}
		if requireActorMembership {
			ok, err := hasExactClubMember(tx, club.ID, actorSubject)
			if err != nil {
				return err
			}
			if !ok {
				return errClubAccessDenied
			}
		}
		var member model.ClubMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND club_id = ?", memberID, club.ID).First(&member).Error; err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(member.Subject), []byte(target.Subject)) != 1 {
			return gorm.ErrRecordNotFound
		}
		if forbidSelf && subtle.ConstantTimeCompare([]byte(member.Subject), []byte(actorSubject)) == 1 {
			return errCannotRemoveSelf
		}
		if err := tx.Delete(&member).Error; err != nil {
			return err
		}
		if err := s.sessions.revokeRejected(tx, member.Subject); err != nil {
			return err
		}
		return recordChange(tx, actorSubject, clubMemberRemoved, clubChange{
			ClubID: club.ID, ClubName: club.Name, Subject: member.Subject, DisplayName: member.DisplayName,
		})
	})
}

func (s *server) addClubMember(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	subject, displayName, err := parseClubMemberForm(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.insertClubMember(r.Context(), clubID, session.Subject, subject, displayName, false)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Club not found.", http.StatusNotFound)
	case errors.Is(err, errDuplicateClubMember):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/clubs/%d", clubID), http.StatusSeeOther)
	}
}

func (s *server) deleteClubMember(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	memberID, err := strconv.ParseUint(r.PathValue("memberID"), 10, 64)
	if err != nil || memberID == 0 {
		http.Error(w, "Invalid member ID.", http.StatusBadRequest)
		return
	}
	err = s.removeClubMember(r.Context(), clubID, memberID, session.Subject, false, false)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Member not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/clubs/%d", clubID), http.StatusSeeOther)
}

func (s *server) linkClubSource(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	sourceID, err := strconv.ParseInt(r.PostForm.Get("source_id"), 10, 64)
	if err != nil || sourceID <= 0 {
		http.Error(w, "Choose a valid feed source.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		if err := bumpNewsCacheVersion(tx); err != nil {
			return err
		}
		var source model.NewsSource
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&source, sourceID).Error; err != nil {
			return err
		}
		if source.Archived {
			return errArchivedLink
		}
		var club model.ClubAccount
		if err := tx.First(&club, clubID).Error; err != nil {
			return err
		}
		var existing model.ClubNewsSource
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("source_id = ?", source.Source).First(&existing).Error
		if err == nil {
			return errSourceAlreadyLinked
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Create(&model.ClubNewsSource{ClubID: club.ID, SourceID: source.Source}).Error; err != nil {
			if isDuplicateKey(err) {
				return errSourceAlreadyLinked
			}
			return err
		}
		return recordChange(tx, session.Subject, clubSourceLinked, clubChange{
			ClubID: club.ID, ClubName: club.Name, SourceID: source.Source, SourceTitle: source.Title,
		})
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Club or feed source not found.", http.StatusNotFound)
	case errors.Is(err, errSourceAlreadyLinked), errors.Is(err, errArchivedLink):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/clubs/%d", clubID), http.StatusSeeOther)
	}
}

func (s *server) unlinkClubSource(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	sourceID, err := strconv.ParseInt(r.PathValue("sourceID"), 10, 64)
	if err != nil || sourceID <= 0 {
		http.Error(w, "Invalid source ID.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		if err := bumpNewsCacheVersion(tx); err != nil {
			return err
		}
		var club model.ClubAccount
		if err := tx.First(&club, clubID).Error; err != nil {
			return err
		}
		var source model.NewsSource
		if err := tx.First(&source, sourceID).Error; err != nil {
			return err
		}
		result := tx.Where("club_id = ? AND source_id = ?", club.ID, source.Source).Delete(&model.ClubNewsSource{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return recordChange(tx, session.Subject, clubSourceUnlinked, clubChange{
			ClubID: club.ID, ClubName: club.Name, SourceID: source.Source, SourceTitle: source.Title,
		})
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Linked feed not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/clubs/%d", clubID), http.StatusSeeOther)
}

type scrapedDirectoryRow struct {
	kind     string
	name     string
	language string
	linkURL  null.String
}

func loadScrapedDirectoryEntries(db *gorm.DB) ([]scrapedDirectoryRow, error) {
	clubs, err := loadScrapedDirectoryKind(db, model.DirectoryKindClub)
	if err != nil {
		return nil, err
	}
	councils, err := loadScrapedDirectoryKind(db, model.DirectoryKindCouncil)
	if err != nil {
		return nil, err
	}
	return append(clubs, councils...), nil
}

func loadScrapedDirectoryKind(db *gorm.DB, kind string) ([]scrapedDirectoryRow, error) {
	rows := make([]scrapedDirectoryRow, 0)
	if kind == model.DirectoryKindCouncil {
		var councils []model.StudentCouncil
		if err := db.Select("name", "language", "link_url").Order("name ASC, id ASC").Find(&councils).Error; err != nil {
			return nil, err
		}
		for _, c := range councils {
			rows = append(rows, scrapedDirectoryRow{kind: kind, name: c.Name, language: c.Language, linkURL: c.LinkUrl})
		}
		return rows, nil
	}
	var clubs []model.StudentClub
	if err := db.Select("name", "language", "link_url").Order("name ASC, id ASC").Find(&clubs).Error; err != nil {
		return nil, err
	}
	for _, c := range clubs {
		rows = append(rows, scrapedDirectoryRow{kind: kind, name: c.Name, language: c.Language, linkURL: c.LinkUrl})
	}
	return rows, nil
}

func shortLang(lang string) string {
	switch lang {
	case "German":
		return "DE"
	case "English":
		return "EN"
	default:
		return lang
	}
}

func linkMatchesRow(link model.ClubDirectoryLink, row scrapedDirectoryRow) bool {
	if link.DirectoryKind != row.kind {
		return false
	}
	if link.MatchType == model.DirectoryMatchURL {
		return row.linkURL.Valid && model.NormalizeDirectoryURL(row.linkURL.String) == link.MatchKey
	}
	return model.NormalizeDirectoryName(row.name) == link.MatchKey
}

func matchedLanguages(link model.ClubDirectoryLink, entries []scrapedDirectoryRow) []string {
	var langs []string
	for _, row := range entries {
		if !linkMatchesRow(link, row) {
			continue
		}
		code := shortLang(row.language)
		if !slices.Contains(langs, code) {
			langs = append(langs, code)
		}
	}
	sort.Strings(langs)
	return langs
}

func buildDirectoryOptions(entries []scrapedDirectoryRow, linkIndex *model.DirectoryLinkIndex) (clubs, councils []directoryOption) {
	type optKey struct {
		kind      string
		matchType string
		matchKey  string
	}
	type agg struct {
		key    optKey
		name   string
		langs  []string
		rawURL string
	}
	byKey := make(map[optKey]*agg)
	for _, row := range entries {
		if _, claimed := linkIndex.ClubID(row.kind, row.name, row.linkURL); claimed {
			continue
		}
		mt, mk := model.DirectoryTargetForEntry(row.name, row.linkURL)
		if mk == "" {
			continue
		}
		k := optKey{kind: row.kind, matchType: mt, matchKey: mk}
		item, ok := byKey[k]
		if !ok {
			item = &agg{key: k, name: row.name, rawURL: row.linkURL.String}
			byKey[k] = item
		}
		code := shortLang(row.language)
		if !slices.Contains(item.langs, code) {
			item.langs = append(item.langs, code)
		}
	}
	nameCounts := make(map[string]int)
	for _, item := range byKey {
		nameCounts[item.key.kind+":"+strings.ToLower(item.name)]++
	}
	for _, item := range byKey {
		sort.Strings(item.langs)
		label := item.name
		if len(item.langs) > 0 {
			label += " (" + strings.Join(item.langs, ", ") + ")"
		}
		if nameCounts[item.key.kind+":"+strings.ToLower(item.name)] > 1 && item.key.matchType == model.DirectoryMatchURL {
			label += " — " + item.key.matchKey
		}
		opt := directoryOption{
			Value: item.key.kind + ":" + item.key.matchType + ":" + item.key.matchKey,
			Label: label,
		}
		if item.key.kind == model.DirectoryKindCouncil {
			councils = append(councils, opt)
		} else {
			clubs = append(clubs, opt)
		}
	}
	byLabel := func(a, b directoryOption) int {
		if cmp := strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Value, b.Value)
	}
	slices.SortFunc(clubs, byLabel)
	slices.SortFunc(councils, byLabel)
	return clubs, councils
}

func parseDirectoryTarget(raw string) (kind, matchType, matchKey string, err error) {
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 {
		return "", "", "", errors.New("choose a valid directory entry")
	}
	kind, matchType, rawKey := parts[0], parts[1], parts[2]
	if kind != model.DirectoryKindClub && kind != model.DirectoryKindCouncil {
		return "", "", "", errors.New("invalid directory entry type")
	}
	switch matchType {
	case model.DirectoryMatchURL:
		matchKey = model.NormalizeDirectoryURL(rawKey)
		u, parseErr := url.Parse(matchKey)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", "", "", errors.New("invalid directory entry URL")
		}
	case model.DirectoryMatchName:
		matchKey = model.NormalizeDirectoryName(rawKey)
	default:
		return "", "", "", errors.New("invalid directory match type")
	}
	if matchKey == "" || len(matchKey) > 255 {
		return "", "", "", errors.New("invalid directory match key")
	}
	return kind, matchType, matchKey, nil
}

func (s *server) linkClubDirectory(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	kind, matchType, matchKey, err := parseDirectoryTarget(r.PostForm.Get("target"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var club model.ClubAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&club, clubID).Error; err != nil {
			return err
		}
		entries, err := loadScrapedDirectoryKind(tx, kind)
		if err != nil {
			return err
		}
		candidate := model.ClubDirectoryLink{DirectoryKind: kind, MatchType: matchType, MatchKey: matchKey}
		var matched []scrapedDirectoryRow
		for _, row := range entries {
			if linkMatchesRow(candidate, row) {
				matched = append(matched, row)
			}
		}
		if len(matched) == 0 {
			return gorm.ErrRecordNotFound
		}
		var existingLinks []model.ClubDirectoryLink
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("directory_kind = ?", kind).Find(&existingLinks).Error; err != nil {
			return err
		}
		existingIndex := model.NewDirectoryLinkIndex(existingLinks)
		for _, row := range matched {
			if _, claimed := existingIndex.ClubID(kind, row.name, row.linkURL); claimed {
				return errDirectoryAlreadyLinked
			}
		}
		displayName := matched[0].name
		if len(displayName) > 255 {
			displayName = displayName[:255]
		}
		link := model.ClubDirectoryLink{
			ClubID:        club.ID,
			DirectoryKind: kind,
			MatchType:     matchType,
			MatchKey:      matchKey,
			DisplayName:   displayName,
		}
		if err := tx.Create(&link).Error; err != nil {
			if isDuplicateKey(err) {
				return errDirectoryAlreadyLinked
			}
			return err
		}
		return recordChange(tx, session.Subject, clubDirectoryLinked, clubChange{
			ClubID:        club.ID,
			ClubName:      club.Name,
			DirectoryKind: kind,
			DirectoryName: displayName,
			DirectoryKey:  matchKey,
		})
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		http.Error(w, "Club or directory entry not found.", http.StatusNotFound)
	case errors.Is(err, errDirectoryAlreadyLinked):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/clubs/%d", clubID), http.StatusSeeOther)
	}
}

func (s *server) unlinkClubDirectory(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	clubID, err := parseClubID(r)
	if err != nil {
		http.Error(w, "Invalid club ID.", http.StatusBadRequest)
		return
	}
	linkID, err := strconv.ParseUint(r.PathValue("linkID"), 10, 64)
	if err != nil || linkID == 0 {
		http.Error(w, "Invalid directory link ID.", http.StatusBadRequest)
		return
	}
	err = s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var club model.ClubAccount
		if err := tx.First(&club, clubID).Error; err != nil {
			return err
		}
		var link model.ClubDirectoryLink
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND club_id = ?", linkID, club.ID).First(&link).Error; err != nil {
			return err
		}
		if err := tx.Delete(&link).Error; err != nil {
			return err
		}
		return recordChange(tx, session.Subject, clubDirectoryUnlinked, clubChange{
			ClubID:        club.ID,
			ClubName:      club.Name,
			DirectoryKind: link.DirectoryKind,
			DirectoryName: link.DisplayName,
			DirectoryKey:  link.MatchKey,
		})
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "Linked directory entry not found.", http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/clubs/%d", clubID), http.StatusSeeOther)
}
