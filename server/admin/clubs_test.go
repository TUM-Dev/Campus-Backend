package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAdminClubsManagement(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	feed := model.NewsSource{Title: "Club Feed", URL: null.StringFrom("https://club.example/rss"), FileID: icon.File, Language: model.FeedMixed}
	require.NoError(t, db.Create(&feed).Error)

	// Create club workspace and reject duplicate names.
	createResp := adminRequest(handler, http.MethodPost, "/clubs", url.Values{
		"csrf": {adminSession.CSRFToken},
		"name": {"TUM Robotics"},
	}, adminCookie)
	require.Equal(t, http.StatusSeeOther, createResp.Code, createResp.Body.String())
	var club, otherClub model.ClubAccount
	require.NoError(t, db.First(&club, "name = ?", "TUM Robotics").Error)
	require.Equal(t, fmt.Sprintf("/clubs/%d", club.ID), createResp.Header().Get("Location"))

	dupClubResp := adminRequest(handler, http.MethodPost, "/clubs", url.Values{
		"csrf": {adminSession.CSRFToken},
		"name": {"TUM Robotics"},
	}, adminCookie)
	require.Equal(t, http.StatusConflict, dupClubResp.Code)

	otherClub = model.ClubAccount{Name: "TUM Boring", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&otherClub).Error)

	// Add allowlisted member to both clubs, link feed, reject cross-club link.
	addMember := func(cID uint64, subject, name string) *http.Response {
		return adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/members", cID), url.Values{
			"csrf":         {adminSession.CSRFToken},
			"subject":      {subject},
			"display_name": {name},
		}, adminCookie).Result()
	}
	require.Equal(t, http.StatusSeeOther, addMember(club.ID, "rep@tum.de", "Rep").StatusCode)
	require.Equal(t, http.StatusConflict, addMember(club.ID, "rep@tum.de", "Rep").StatusCode)
	require.Equal(t, http.StatusSeeOther, addMember(otherClub.ID, "rep@tum.de", "Rep").StatusCode)
	require.Equal(t, http.StatusSeeOther, addMember(club.ID, "solo@tum.de", "Solo").StatusCode)

	linkResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/sources", club.ID), url.Values{
		"csrf":      {adminSession.CSRFToken},
		"source_id": {fmt.Sprintf("%d", feed.Source)},
	}, adminCookie)
	require.Equal(t, http.StatusSeeOther, linkResp.Code, linkResp.Body.String())
	crossLink := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/sources", otherClub.ID), url.Values{
		"csrf":      {adminSession.CSRFToken},
		"source_id": {fmt.Sprintf("%d", feed.Source)},
	}, adminCookie)
	require.Equal(t, http.StatusConflict, crossLink.Code)

	// Verify list, detail, and club audit pages render.
	require.Contains(t, adminRequest(handler, http.MethodGet, "/clubs", nil, adminCookie).Body.String(), "TUM Robotics")
	detailBody := adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d", club.ID), nil, adminCookie).Body.String()
	require.Contains(t, detailBody, "rep@tum.de")
	require.Contains(t, detailBody, "Club Feed")

	// Removing solo member revokes their session; removing multi-club member from one club keeps theirs.
	soloCookie, _ := startSession(t, db, sessions, "solo@tum.de", "Solo")
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	var soloMember, repMember model.ClubMember
	require.NoError(t, db.First(&soloMember, "club_id = ? AND subject = ?", club.ID, "solo@tum.de").Error)
	require.NoError(t, db.First(&repMember, "club_id = ? AND subject = ?", club.ID, "rep@tum.de").Error)

	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/members/%d/delete", club.ID, soloMember.ID),
		url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie).Code)
	_, _, _, err := validateCookie(sessions, soloCookie)
	require.ErrorIs(t, err, errNoSession)

	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/members/%d/delete", club.ID, repMember.ID),
		url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie).Code)
	repSess, _, _, err := validateCookie(sessions, repCookie)
	require.NoError(t, err)
	require.Equal(t, []uint64{otherClub.ID}, repSess.ClubIDs)

	// Unlink source and check audit history.
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/sources/%d/unlink", club.ID, feed.Source),
		url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie).Code)
	auditBody := adminRequest(handler, http.MethodGet, "/audit?kind=club", nil, adminCookie).Body.String()
	require.Contains(t, auditBody, "Club workspace added")
	require.Contains(t, auditBody, "Club member allowlisted")
	require.Contains(t, auditBody, "Club member removed")
	require.Contains(t, auditBody, "Club feed linked")
	require.Contains(t, auditBody, "Club feed unlinked")
}

func TestAdminClubsConcurrency(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	feed := model.NewsSource{Title: "Shared Feed", URL: null.StringFrom("https://shared.example/rss"), FileID: icon.File, Language: model.FeedMixed}
	require.NoError(t, db.Create(&feed).Error)

	// 1. Concurrent club creation with the same name -> 303 and 409, one row.
	racePosts := func(pathA, pathB string, valsA, valsB url.Values) []int {
		start := make(chan struct{})
		codes := make([]int, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			codes[0] = adminRequest(handler, http.MethodPost, pathA, valsA, adminCookie).Code
		}()
		go func() {
			defer wg.Done()
			<-start
			codes[1] = adminRequest(handler, http.MethodPost, pathB, valsB, adminCookie).Code
		}()
		close(start)
		wg.Wait()
		slices.Sort(codes)
		return codes
	}

	csrf := url.Values{"csrf": {adminSession.CSRFToken}}
	clubVals := url.Values{"csrf": {adminSession.CSRFToken}, "name": {"Race Club"}}
	require.Equal(t, []int{http.StatusSeeOther, http.StatusConflict}, racePosts("/clubs", "/clubs", clubVals, clubVals))
	var clubCount int64
	require.NoError(t, db.Model(&model.ClubAccount{}).Where("name = ?", "Race Club").Count(&clubCount).Error)
	require.EqualValues(t, 1, clubCount)

	var clubA, clubB model.ClubAccount
	require.NoError(t, db.First(&clubA, "name = ?", "Race Club").Error)
	clubB = model.ClubAccount{Name: "Race Club B", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubB).Error)

	// 2. Concurrent member addition to the same club -> 303 and 409, one row.
	memPath := fmt.Sprintf("/clubs/%d/members", clubA.ID)
	memVals := url.Values{"csrf": {adminSession.CSRFToken}, "subject": {"dup@tum.de"}}
	require.Equal(t, []int{http.StatusSeeOther, http.StatusConflict}, racePosts(memPath, memPath, memVals, memVals))
	var memCount int64
	require.NoError(t, db.Model(&model.ClubMember{}).Where("club_id = ? AND subject = ?", clubA.ID, "dup@tum.de").Count(&memCount).Error)
	require.EqualValues(t, 1, memCount)

	// 3. Competing feed links from different clubs -> 303 and 409, one row.
	linkVals := url.Values{"csrf": {adminSession.CSRFToken}, "source_id": {fmt.Sprintf("%d", feed.Source)}}
	require.Equal(t, []int{http.StatusSeeOther, http.StatusConflict},
		racePosts(fmt.Sprintf("/clubs/%d/sources", clubA.ID), fmt.Sprintf("/clubs/%d/sources", clubB.ID), linkVals, linkVals))
	var linkCount int64
	require.NoError(t, db.Model(&model.ClubNewsSource{}).Where("source_id = ?", feed.Source).Count(&linkCount).Error)
	require.EqualValues(t, 1, linkCount)

	// 4. Sign-in racing removal from the sole club leaves zero sessions.
	for i := range 5 {
		subj := fmt.Sprintf("signin-race-%d@tum.de", i)
		member := model.ClubMember{ClubID: clubA.ID, Subject: subj, AddedBy: "admin@tum.de"}
		require.NoError(t, db.Create(&member).Error)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var delCode int
		go func() {
			defer wg.Done()
			<-start
			delCode = adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/members/%d/delete", clubA.ID, member.ID), csrf, adminCookie).Code
		}()
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodGet, "https://admin.example/saml/acs", nil)
			_ = sessions.start(httptest.NewRecorder(), req, subj, "Race")
		}()
		close(start)
		wg.Wait()
		require.Equal(t, http.StatusSeeOther, delCode)
		var sessCount int64
		require.NoError(t, db.Model(&model.AdminSession{}).Where("subject = ?", subj).Count(&sessCount).Error)
		require.Zero(t, sessCount, "iteration %d left unrevoked session", i)
	}

	// 5. Concurrent removals from two clubs leave zero sessions even after re-allowlisting.
	for i := range 5 {
		subj := fmt.Sprintf("dual-rem-%d@tum.de", i)
		mA := model.ClubMember{ClubID: clubA.ID, Subject: subj, AddedBy: "admin@tum.de"}
		mB := model.ClubMember{ClubID: clubB.ID, Subject: subj, AddedBy: "admin@tum.de"}
		require.NoError(t, db.Create(&mA).Error)
		require.NoError(t, db.Create(&mB).Error)
		cookie, _ := startSession(t, db, sessions, subj, "Dual")
		codes := racePosts(
			fmt.Sprintf("/clubs/%d/members/%d/delete", clubA.ID, mA.ID),
			fmt.Sprintf("/clubs/%d/members/%d/delete", clubB.ID, mB.ID),
			csrf, csrf,
		)
		require.Equal(t, []int{http.StatusSeeOther, http.StatusSeeOther}, codes)
		var sessCount int64
		require.NoError(t, db.Model(&model.AdminSession{}).Where("subject = ?", subj).Count(&sessCount).Error)
		require.Zero(t, sessCount, "iteration %d left unrevoked session", i)

		require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: subj, AddedBy: "admin@tum.de"}).Error)
		_, _, _, err := validateCookie(sessions, cookie)
		require.ErrorIs(t, err, errNoSession)
	}
}

func TestDeleteClubWorkspace(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")

	club := model.ClubAccount{Name: "TUM Disbanding", AddedBy: "admin@tum.de"}
	otherClub := model.ClubAccount{Name: "TUM Remaining", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&otherClub).Error)

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	feed := model.NewsSource{Title: "Disbanding Feed", URL: null.StringFrom("https://disband.example/rss"), FileID: icon.File, Language: model.FeedMixed}
	require.NoError(t, db.Create(&feed).Error)
	require.NoError(t, db.Create(&model.ClubNewsSource{ClubID: club.ID, SourceID: feed.Source}).Error)

	ev := model.Event{
		Title: "Farewell Talk", Description: "Still live after workspace deletion.",
		StartsAt: time.Now().UTC().Add(24 * time.Hour), Published: true, ClubID: null.IntFrom(int64(club.ID)),
	}
	require.NoError(t, db.Create(&ev).Error)
	req := model.ModerationRequest{
		ClubID: club.ID, Kind: model.ModerationKindEventCreate, Status: model.ModerationStatusPending,
		Payload: "{}", SubmittedBy: "solo@tum.de",
	}
	require.NoError(t, db.Create(&req).Error)

	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "solo@tum.de", AddedBy: "admin@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "shared@tum.de", AddedBy: "admin@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: otherClub.ID, Subject: "shared@tum.de", AddedBy: "admin@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "admin@tum.de", AddedBy: "admin@tum.de"}).Error)

	soloCookie, _ := startSession(t, db, sessions, "solo@tum.de", "Solo")
	sharedCookie, _ := startSession(t, db, sessions, "shared@tum.de", "Shared")

	// 1. Missing confirm=on returns 400 and leaves the workspace intact.
	unconfirmed := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/delete", club.ID),
		url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie)
	require.Equal(t, http.StatusBadRequest, unconfirmed.Code)
	var clubCount int64
	require.NoError(t, db.Model(&model.ClubAccount{}).Where("id = ?", club.ID).Count(&clubCount).Error)
	require.EqualValues(t, 1, clubCount)

	// 2. Detail page renders the deletion panel.
	detailBody := adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d", club.ID), nil, adminCookie).Body.String()
	require.Contains(t, detailBody, "Delete workspace")

	// 3. Confirmed deletion redirects, cascades memberships/links/requests, keeps feed & published event.
	delResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/delete", club.ID),
		url.Values{"csrf": {adminSession.CSRFToken}, "confirm": {"on"}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, delResp.Code, delResp.Body.String())
	require.Equal(t, "/clubs", delResp.Header().Get("Location"))

	for name, q := range map[string]*gorm.DB{
		"club":    db.Model(&model.ClubAccount{}).Where("id = ?", club.ID),
		"members": db.Model(&model.ClubMember{}).Where("club_id = ?", club.ID),
		"links":   db.Model(&model.ClubNewsSource{}).Where("club_id = ?", club.ID),
		"reqs":    db.Model(&model.ModerationRequest{}).Where("club_id = ?", club.ID),
	} {
		var c int64
		require.NoError(t, q.Count(&c).Error)
		require.Zero(t, c, name)
	}

	var keptFeed model.NewsSource
	require.NoError(t, db.First(&keptFeed, feed.Source).Error)
	var keptEvent model.Event
	require.NoError(t, db.First(&keptEvent, ev.ID).Error)
	require.True(t, keptEvent.Published)
	require.False(t, keptEvent.ClubID.Valid)

	// 4. Solo member session revoked; shared member and admin sessions preserved with updated clubs.
	_, _, _, err := validateCookie(sessions, soloCookie)
	require.ErrorIs(t, err, errNoSession)
	sharedSess, _, _, err := validateCookie(sessions, sharedCookie)
	require.NoError(t, err)
	require.Equal(t, []uint64{otherClub.ID}, sharedSess.ClubIDs)
	adminSess, _, _, err := validateCookie(sessions, adminCookie)
	require.NoError(t, err)
	require.True(t, adminSess.IsAdmin)
	require.Empty(t, adminSess.ClubIDs)

	// 5. Audit history records deletion without a broken /clubs/{id} link.
	auditBody := adminRequest(handler, http.MethodGet, "/audit?kind=club", nil, adminCookie).Body.String()
	require.Contains(t, auditBody, "Club workspace deleted")
	require.Contains(t, auditBody, "TUM Disbanding")
	require.NotContains(t, auditBody, fmt.Sprintf(`href="/clubs/%d"`, club.ID))

	// 6. Deleting an already-deleted workspace returns 404.
	missingResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/delete", club.ID),
		url.Values{"csrf": {adminSession.CSRFToken}, "confirm": {"on"}}, adminCookie)
	require.Equal(t, http.StatusNotFound, missingResp.Code)

	// 7. Sign-in racing workspace deletion leaves zero active sessions for a solo member.
	for i := range 5 {
		rc := model.ClubAccount{Name: fmt.Sprintf("Race Del %d", i), AddedBy: "admin@tum.de"}
		require.NoError(t, db.Create(&rc).Error)
		subj := fmt.Sprintf("del-race-%d@tum.de", i)
		require.NoError(t, db.Create(&model.ClubMember{ClubID: rc.ID, Subject: subj, AddedBy: "admin@tum.de"}).Error)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var delCode int
		go func() {
			defer wg.Done()
			<-start
			delCode = adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/delete", rc.ID),
				url.Values{"csrf": {adminSession.CSRFToken}, "confirm": {"on"}}, adminCookie).Code
		}()
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodGet, "https://admin.example/saml/acs", nil)
			_ = sessions.start(httptest.NewRecorder(), req, subj, "Race")
		}()
		close(start)
		wg.Wait()
		require.Equal(t, http.StatusSeeOther, delCode)
		var sessCount int64
		require.NoError(t, db.Model(&model.AdminSession{}).Where("subject = ?", subj).Count(&sessCount).Error)
		require.Zero(t, sessCount, "iteration %d left unrevoked session", i)
	}
}

func TestAdminClubDirectoryLinking(t *testing.T) {
	db := utils.SetupTestContainer(context.Background(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")
	csrf := adminSession.CSRFToken

	clubA := model.ClubAccount{Name: "TUM Dev", AddedBy: "admin@tum.de"}
	clubB := model.ClubAccount{Name: "Other Workspace", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&[]*model.ClubAccount{&clubA, &clubB}).Error)

	clubColDE := model.StudentClubCollection{Name: "Tech", Language: model.FeedGerman}
	clubColEN := model.StudentClubCollection{Name: "Tech", Language: model.FeedEnglish}
	councilCol := model.StudentCouncilCollection{Name: "CIT", Language: model.FeedGerman}
	require.NoError(t, db.Create(&[]*model.StudentClubCollection{&clubColDE, &clubColEN}).Error)
	require.NoError(t, db.Create(&councilCol).Error)

	scDE := model.StudentClub{Name: "TUM Dev", Language: model.FeedGerman, LinkUrl: null.StringFrom("https://TUM.Dev/"), StudentClubCollectionID: clubColDE.ID}
	scEN := model.StudentClub{Name: "TUM Dev", Language: model.FeedEnglish, LinkUrl: null.StringFrom("https://tum.dev"), StudentClubCollectionID: clubColEN.ID}
	scNoURL := model.StudentClub{Name: "Chess Club", Language: model.FeedGerman, StudentClubCollectionID: clubColDE.ID}
	council := model.StudentCouncil{Name: "MPIC", Language: model.FeedGerman, StudentCouncilCollectionID: councilCol.ID}
	require.NoError(t, db.Create(&[]*model.StudentClub{&scDE, &scEN, &scNoURL}).Error)
	require.NoError(t, db.Create(&council).Error)

	// Invalid targets and missing entries.
	require.Equal(t, http.StatusBadRequest, adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubA.ID),
		url.Values{"csrf": {csrf}, "target": {"bad"}}, adminCookie).Code)
	require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubA.ID),
		url.Values{"csrf": {csrf}, "target": {"club:url:https://missing.example"}}, adminCookie).Code)

	// Link club entry by URL and verify duplicate/cross-club/name-collision rejection.
	resp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubA.ID),
		url.Values{"csrf": {csrf}, "target": {"club:url:https://tum.dev"}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, resp.Code, resp.Body.String())

	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubB.ID),
		url.Values{"csrf": {csrf}, "target": {"club:url:https://tum.dev/"}}, adminCookie).Code)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubB.ID),
		url.Values{"csrf": {csrf}, "target": {"club:name:tum dev"}}, adminCookie).Code)

	// Link council entry by name.
	resp = adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubA.ID),
		url.Values{"csrf": {csrf}, "target": {"council:name:MPIC"}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, resp.Code, resp.Body.String())

	// Concurrent link attempts on the same unlinked entry yield one 303 and one 409.
	start := make(chan struct{})
	codes := make([]int, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		codes[0] = adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubA.ID),
			url.Values{"csrf": {csrf}, "target": {"club:name:chess club"}}, adminCookie).Code
	}()
	go func() {
		defer wg.Done()
		<-start
		codes[1] = adminRequest(handler, http.MethodPost, fmt.Sprintf("/clubs/%d/directory", clubB.ID),
			url.Values{"csrf": {csrf}, "target": {"club:name:chess club"}}, adminCookie).Code
	}()
	close(start)
	wg.Wait()
	slices.Sort(codes)
	require.Equal(t, []int{http.StatusSeeOther, http.StatusConflict}, codes)

	// Verify /clubs, /clubs/{id}, /groups, and /councils display linked status.
	clubsBody := adminRequest(handler, http.MethodGet, "/clubs", nil, adminCookie).Body.String()
	require.Contains(t, clubsBody, "Linked")

	detailBody := adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d", clubA.ID), nil, adminCookie).Body.String()
	require.Contains(t, detailBody, "Matched (DE, EN)")
	require.Contains(t, detailBody, "Matched (DE)")
	require.NotContains(t, detailBody, `value="club:url:https://tum.dev"`)

	groupsBody := adminRequest(handler, http.MethodGet, "/groups", nil, adminCookie).Body.String()
	require.Contains(t, groupsBody, fmt.Sprintf(`href="/clubs/%d"`, clubA.ID))
	councilsBody := adminRequest(handler, http.MethodGet, "/councils", nil, adminCookie).Body.String()
	require.Contains(t, councilsBody, fmt.Sprintf(`href="/clubs/%d"`, clubA.ID))

	// Removing scraped council rows marks the link as "Not in directory" without deleting it.
	require.NoError(t, db.Unscoped().Delete(&council).Error)
	detailBody = adminRequest(handler, http.MethodGet, fmt.Sprintf("/clubs/%d", clubA.ID), nil, adminCookie).Body.String()
	require.Contains(t, detailBody, "Not in directory")

	// Unlink council link and check 404 on repeat.
	var councilLink model.ClubDirectoryLink
	require.NoError(t, db.First(&councilLink, "club_id = ? AND directory_kind = ?", clubA.ID, model.DirectoryKindCouncil).Error)
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/directory/%d/unlink", clubA.ID, councilLink.ID),
		url.Values{"csrf": {csrf}}, adminCookie).Code)
	require.Equal(t, http.StatusNotFound, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/directory/%d/unlink", clubA.ID, councilLink.ID),
		url.Values{"csrf": {csrf}}, adminCookie).Code)

	// Audit history contains link and unlink events.
	auditBody := adminRequest(handler, http.MethodGet, "/audit?kind=club", nil, adminCookie).Body.String()
	require.Contains(t, auditBody, "Club directory entry linked")
	require.Contains(t, auditBody, "Club directory entry unlinked")

	// Linking, unlinking a feed, and deleting a club workspace bump news_cache_versions.
	readVersion := func() uint64 {
		var v model.NewsCacheVersion
		require.NoError(t, db.First(&v, 1).Error)
		return v.Version
	}
	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	feed := model.NewsSource{Title: "Club News", FileID: icon.File, Language: model.FeedMixed}
	require.NoError(t, db.Create(&feed).Error)

	v0 := readVersion()
	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/sources", clubA.ID),
		url.Values{"csrf": {csrf}, "source_id": {fmt.Sprintf("%d", feed.Source)}}, adminCookie).Code)
	v1 := readVersion()
	require.Greater(t, v1, v0)

	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/sources/%d/unlink", clubA.ID, feed.Source),
		url.Values{"csrf": {csrf}}, adminCookie).Code)
	v2 := readVersion()
	require.Greater(t, v2, v1)

	require.Equal(t, http.StatusSeeOther, adminRequest(handler, http.MethodPost,
		fmt.Sprintf("/clubs/%d/delete", clubA.ID),
		url.Values{"csrf": {csrf}, "confirm": {"on"}}, adminCookie).Code)
	require.Greater(t, readVersion(), v2)
	var remainingLinks int64
	require.NoError(t, db.Model(&model.ClubDirectoryLink{}).Where("club_id = ?", clubA.ID).Count(&remainingLinks).Error)
	require.Zero(t, remainingLinks)
}
