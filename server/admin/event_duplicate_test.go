package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func duplicateIn(t *testing.T, response *httptest.ResponseRecorder) *eventDuplicate {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var reply eventDuplicateReply
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &reply))
	return reply.Duplicate
}

func daysFromNow(days int) time.Time {
	return time.Now().AddDate(0, 0, days).Truncate(time.Hour)
}

func TestAdminDuplicateCheckIgnoresCaseAndSpaces(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)
	garnix := model.Event{Title: "GARNIX Open Air", StartsAt: daysFromNow(30), Published: true}
	require.NoError(t, db.Create(&garnix).Error)

	found := duplicateIn(t, adminRequest(handler, http.MethodGet, "/events/duplicates?"+url.Values{"title": {" garnix open air "}}.Encode(), nil, cookie))

	require.Equal(t, "GARNIX Open Air", found.Title)
	require.NotEmpty(t, found.When)
	require.Equal(t, fmt.Sprintf("/events/%d", garnix.ID), found.URL)
	require.Empty(t, found.CopyURL)
}

func TestAdminDuplicateCheckMatchesEnglishTitles(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)
	require.NoError(t, db.Create(&model.Event{Title: "Schachabend", TitleEN: null.StringFrom("Chess night"), StartsAt: daysFromNow(10)}).Error)

	found := duplicateIn(t, adminRequest(handler, http.MethodGet, "/events/duplicates?"+url.Values{"title": {"Spieleabend", "CHESS NIGHT"}}.Encode(), nil, cookie))

	require.Equal(t, "Chess night", found.Title)
}

func TestAdminDuplicateCheckIncludesUnpublishedClubEvents(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.Event{Title: "Sommerfest", StartsAt: daysFromNow(20), ClubID: null.IntFrom(int64(club.ID))}).Error)

	found := duplicateIn(t, adminRequest(handler, http.MethodGet, "/events/duplicates?title=Sommerfest", nil, cookie))

	require.Equal(t, "Sommerfest", found.Title)
}

func TestDuplicateCheckIgnoresEventsThatAreNotDuplicates(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, _ := signIn(t, db, handler, cfg)
	garnix := model.Event{Title: "GARNIX Open Air", StartsAt: daysFromNow(30), Published: true}
	require.NoError(t, db.Create(&garnix).Error)
	require.NoError(t, db.Create(&model.Event{Title: "Lange Nacht der Wissenschaften", StartsAt: daysFromNow(400), Published: true}).Error)

	editingItself := adminRequest(handler, http.MethodGet, fmt.Sprintf("/events/duplicates?title=GARNIX+Open+Air&exclude=%d", garnix.ID), nil, cookie)
	longerTitle := adminRequest(handler, http.MethodGet, "/events/duplicates?title=GARNIX+Open+Air+2027", nil, cookie)
	overNineMonthsAway := adminRequest(handler, http.MethodGet, "/events/duplicates?title=Lange+Nacht+der+Wissenschaften", nil, cookie)

	require.Nil(t, duplicateIn(t, editingItself))
	require.Nil(t, duplicateIn(t, longerTitle))
	require.Nil(t, duplicateIn(t, overNineMonthsAway))
}

func TestClubDuplicateCheckLinksOwnEvents(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	chess := model.Event{Title: "Schachabend", TitleEN: null.StringFrom("Chess night"), StartsAt: daysFromNow(10), ClubID: null.IntFrom(int64(club.ID))}
	require.NoError(t, db.Create(&chess).Error)

	found := duplicateIn(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/duplicates?title=chess+night", club.ID), nil, repCookie))

	require.Equal(t, "Chess night", found.Title)
	require.Equal(t, fmt.Sprintf("/%d/events/%d", club.ID, chess.ID), found.URL)
	require.Equal(t, fmt.Sprintf("/%d/events/new?from_event=%d", club.ID, chess.ID), found.CopyURL)
}

func TestClubDuplicateCheckShowsOtherClubsPublishedEventsWithoutLinks(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	other := model.ClubAccount{Name: "Fachschaft Mathematik/Physik/Informatik", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&other).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	require.NoError(t, db.Create(&model.Event{Title: "Open Air", StartsAt: daysFromNow(-100), Published: true, ClubID: null.IntFrom(int64(other.ID))}).Error)

	found := duplicateIn(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/duplicates?title=open+air", club.ID), nil, repCookie))

	require.Equal(t, "Open Air", found.Title)
	require.Empty(t, found.URL)
	require.Empty(t, found.CopyURL)
}

func TestClubDuplicateCheckHidesOtherClubsUnpublishedEvents(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	other := model.ClubAccount{Name: "Fachschaft Mathematik/Physik/Informatik", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&other).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	require.NoError(t, db.Create(&model.Event{Title: "Sommerfest", StartsAt: daysFromNow(20), ClubID: null.IntFrom(int64(other.ID))}).Error)

	require.Nil(t, duplicateIn(t, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/duplicates?title=Sommerfest", club.ID), nil, repCookie)))
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/duplicates?title=Sommerfest", other.ID), nil, repCookie).Code)
}

func TestClonedClubEventSkipsDuplicateCheck(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, _ := startSession(t, db, sessions, "rep@tum.de", "Rep")
	chess := model.Event{Title: "Schachabend", StartsAt: daysFromNow(10), ClubID: null.IntFrom(int64(club.ID))}
	require.NoError(t, db.Create(&chess).Error)

	blank, err := goquery.NewDocumentFromReader(clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", club.ID), nil, repCookie).Body)
	require.NoError(t, err)
	clone, err := goquery.NewDocumentFromReader(clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d", club.ID, chess.ID), nil, repCookie).Body)
	require.NoError(t, err)

	require.Equal(t, 1, blank.Find("form[data-duplicates]").Length())
	require.Zero(t, clone.Find("form[data-duplicates]").Length())
}
