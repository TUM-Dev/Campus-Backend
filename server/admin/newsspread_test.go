package admin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/internal/newsspread"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/crewjam/saml"
	"github.com/disintegration/imaging"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type fakeNewsSpread struct {
	server *httptest.Server
	mu     sync.Mutex
	fail   bool
	nextID int
	forms  []string
	images []image.Image
}

func newFakeNewsSpread(t *testing.T) *fakeNewsSpread {
	t.Helper()
	f := &fakeNewsSpread{nextID: 700}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.fail {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/login":
			_, _ = w.Write([]byte(`<form id="UserLoginForm" action="/users/login"><input name="data[User][username]"><input type="password" name="data[User][pw]"></form>`))
		case r.Method == http.MethodPost && r.URL.Path == "/users/login":
			http.SetCookie(w, &http.Cookie{Name: "CAKEPHP", Value: "sess", Path: "/"})
			http.Redirect(w, r, "/newsitems", http.StatusFound)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/bilder/htmluploadbb/"):
			file, _, err := r.FormFile("files[]")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			img, err := jpeg.Decode(file)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.images = append(f.images, img)
			_, _ = w.Write([]byte(`{"files":[{"id":55}]}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/newsitems/add/"):
			_, _ = w.Write([]byte(`<form id="NewsitemAddForm" action="/newsitems/add"><input type="hidden" name="data[Newsitem][mo]" value="0"><input type="checkbox" name="data[Newsitem][mo]" value="on" checked></form>`))
		case r.Method == http.MethodPost && r.URL.Path == "/newsitems/add":
			body, _ := io.ReadAll(r.Body)
			f.forms = append(f.forms, string(body))
			f.nextID++
			http.Redirect(w, r, "/newsitems", http.StatusFound)
		case r.Method == http.MethodGet && r.URL.Path == "/newsitems":
			_, _ = fmt.Fprintf(w, `<table><tr><td><a href="/newsitems/editsameorganisation/%d/42">e</a></td><td>Item</td></tr></table>`, f.nextID)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// newsSpreadHandler serves both portals with NewsSpread publishing to fake.
func newsSpreadHandler(t *testing.T, db *gorm.DB, fake *fakeNewsSpread) http.Handler {
	t.Helper()
	_, _, certPEM, keyPEM := generateTestCertAndKey(t, "admin.example")
	idp := &saml.EntityDescriptor{
		EntityID:          testIdPEntityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{{SingleSignOnServices: []saml.Endpoint{{Binding: saml.HTTPRedirectBinding, Location: "https://idp.example/sso"}}}},
	}
	handler, err := New(db, cron.New(db), "test", Config{
		BaseURL: "https://admin.example", ClubsBaseURL: "https://clubs.example", AllowedSubjects: []string{"admin@tum.de"},
		SAML:       SAMLConfig{CertPEM: certPEM, KeyPEM: keyPEM, idpMetadata: idp},
		NewsSpread: newsspread.Config{BaseURL: fake.server.URL, Username: "bot", Password: "secret", ChannelID: "500", MandantID: "42", AbsenderID: "7"},
	})
	require.NoError(t, err)
	return handler
}

func (f *fakeNewsSpread) lastForm(t *testing.T) url.Values {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.NotEmpty(t, f.forms)
	form, err := url.ParseQuery(f.forms[len(f.forms)-1])
	require.NoError(t, err)
	return form
}

func TestNewsSpreadEventWorkflow(t *testing.T) {
	useEventStorage(t)
	fake := newFakeNewsSpread(t)
	db := utils.SetupTestContainer(context.Background(), t)
	handler := newsSpreadHandler(t, db, fake)
	sessions := newSAMLSessions(db, testIdPEntityID)
	clubA := model.ClubAccount{Name: "Club Alpha", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de"}).Error)
	adminCookie, adminSess := startSession(t, db, sessions, "admin@tum.de", "Admin")
	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")

	newEvent := fmt.Sprintf("/%d/events/new", clubA.ID)
	badLayout := clubsRequest(handler, http.MethodPost, newEvent, url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Bad Layout"},
		"start_date": {"2027-06-10"}, "infoscreen_enabled": {"on"}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}, "infoscreen_slide": {"huge"},
	}, alphaCookie)
	require.Equal(t, http.StatusBadRequest, badLayout.Code)
	require.Contains(t, badLayout.Body.String(), "choose an Infoscreen slide layout")
	badCrop := clubsRequest(handler, http.MethodPost, newEvent, url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Bad Crop"},
		"start_date": {"2027-06-10"}, "infoscreen_enabled": {"on"}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}, "infoscreen_slide": {"large"}, "infoscreen_slide_focus": {"1001"},
	}, alphaCookie)
	require.Equal(t, http.StatusBadRequest, badCrop.Code)
	require.Contains(t, badCrop.Body.String(), "choose the Infoscreen slide crop again")
	badLink := clubsRequest(handler, http.MethodPost, newEvent, url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Bad Link"},
		"start_date": {"2027-06-10"}, "infoscreen_enabled": {"on"}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}, "infoscreen_link": {"https://" + strings.Repeat("x", 40)},
	}, alphaCookie)
	require.Equal(t, http.StatusBadRequest, badLink.Code)
	require.Contains(t, badLink.Body.String(), "40 characters")

	// Club A uploads one photo: the map marker shows its left end, the slide its right end.
	photo := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", clubA.ID), "https://clubs.example", alphaSess.CSRFToken, bandImage(t, 1800, 600), alphaCookie))
	resp := clubsRequest(handler, http.MethodPost, newEvent, url.Values{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Robotics Demo"},
		"description": {"Live robots in MW"}, "organizer": {"Club Alpha"}, "location": {"MW 1801"},
		"link": {"https://tum.app/robotics"}, "start_date": {"2027-06-10"}, "start_time": {"18:00"},
		"image": {photo.Image}, "image_focus": {"0"}, "image_author": {"Club Alpha"},
		"infoscreen_enabled": {"on"}, "infoscreen_campuses": {"ga", "mu"},
		"infoscreen_show_from": {"2027-06-01"}, "infoscreen_show_until": {"2027-06-10"},
		"infoscreen_slide": {"large"}, "infoscreen_slide_focus": {"1000"},
	}, alphaCookie)
	require.Equal(t, http.StatusSeeOther, resp.Code, resp.Body.String())

	var modReq model.ModerationRequest
	require.NoError(t, db.Order("id DESC").First(&modReq).Error)
	reopened, err := goquery.NewDocumentFromReader(clubsRequest(handler, http.MethodGet, resp.Header().Get("Location"), nil, alphaCookie).Body)
	require.NoError(t, err)
	require.Equal(t, photo.URL, reopened.Find("[data-crop]:has(#infoscreen_slide) img").AttrOr("src", ""))
	require.Equal(t, "large", reopened.Find("#infoscreen_slide option[selected]").AttrOr("value", ""))
	require.Equal(t, "1000", reopened.Find("#infoscreen_slide_focus").AttrOr("value", ""))
	require.Equal(t, "0", reopened.Find("#image_focus").AttrOr("value", ""))
	require.Zero(t, reopened.Find("input[name=infoscreen_image]").Length())

	// Moderation detail shows request metadata and pre-checked publish box.
	detail := adminRequest(handler, http.MethodGet, fmt.Sprintf("/moderation/%d", modReq.ID), nil, adminCookie)
	require.Equal(t, http.StatusOK, detail.Code)
	require.Contains(t, detail.Body.String(), "Large image (922×1080)")
	detailPage, err := goquery.NewDocumentFromReader(detail.Body)
	require.NoError(t, err)
	require.Equal(t, []string{"mu", "ga"}, detailPage.Find("input[name=infoscreen_campuses][checked]").Map(func(_ int, campus *goquery.Selection) string {
		return campus.AttrOr("value", "")
	}))
	require.Equal(t, photo.URL, detailPage.Find(".infoscreen-slide-large").AttrOr("src", ""))
	require.Equal(t, "1000", detailPage.Find(".infoscreen-slide-large").AttrOr("data-slide-focus", ""))

	// Approve and publish to NewsSpread (active, template 1278).
	approveResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/moderation/%d/approve", modReq.ID), url.Values{
		"csrf": {adminSess.CSRFToken}, "publish_newsspread": {"on"}, "infoscreen_campuses": {"ga"},
		"infoscreen_show_from": {"2027-06-02"}, "infoscreen_show_until": {"2027-06-10"},
	}, adminCookie)
	require.Equal(t, http.StatusSeeOther, approveResp.Code)
	require.Contains(t, approveResp.Header().Get("Location"), "?newsspread=1")

	var ev model.Event
	require.NoError(t, db.Where("title = ?", "Robotics Demo").First(&ev).Error)
	require.True(t, ev.NewsSpreadID.Valid)
	require.Equal(t, int64(701), ev.NewsSpreadID.Int64)
	require.Contains(t, ev.NewsSpreadURL.String, "/newsitems/editsameorganisation/701/42")

	fake.mu.Lock()
	require.Len(t, fake.forms, 1)
	form0 := fake.forms[0]
	require.Len(t, fake.images, 1)
	slide := fake.images[0]
	fake.mu.Unlock()
	require.Equal(t, image.Rect(0, 0, 922, 1080), slide.Bounds())
	require.Equal(t, "blue", centreColor(slide))
	marker, err := imaging.Open(filepath.Join(cron.StorageDir, path.Dir(photo.Image), "thumb-0.jpg"))
	require.NoError(t, err)
	require.Equal(t, "red", centreColor(marker))
	require.Contains(t, form0, "data%5BNewsitem%5D%5Bcopyright%5D=Club+Alpha")
	require.Contains(t, form0, "data%5BNewsitem%5D%5Btemplate_id%5D=1278")
	require.Contains(t, form0, "data%5BNewsitem%5D%5Bpublishmode_id%5D=1")
	require.Contains(t, form0, "data%5BNewsitem%5D%5Bpublishon%5D=2027-06-02+00%3A00%3A00")

	// Duplicate and draft publishes return 409 Conflict.
	dup := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/newsspread", ev.ID), url.Values{"csrf": {adminSess.CSRFToken}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}}, adminCookie)
	require.Equal(t, http.StatusConflict, dup.Code)
	draft := model.Event{Title: "Draft Event", StartsAt: time.Date(2027, 7, 1, 18, 0, 0, 0, time.UTC)}
	require.NoError(t, db.Create(&draft).Error)
	require.Equal(t, http.StatusConflict, adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/newsspread", draft.ID), url.Values{"csrf": {adminSess.CSRFToken}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}}, adminCookie).Code)

	// Direct publish: text-only with long event link omitted (1276) and the narrow layout with short override (1277).
	longURL := "https://tum.app/events/" + strings.Repeat("very-long-slug-", 3)
	textEv := model.Event{Title: "Text Only", StartsAt: time.Date(2027, 7, 2, 18, 0, 0, 0, time.UTC), Published: true, Link: null.StringFrom(longURL)}
	smallEv := model.Event{Title: "Small Poster", StartsAt: time.Date(2027, 7, 3, 18, 0, 0, 0, time.UTC), Published: true, Link: null.StringFrom(longURL),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(500), ImageAuthor: null.StringFrom("Club Alpha")}
	require.NoError(t, db.Create(&textEv).Error)
	require.NoError(t, db.Create(&smallEv).Error)
	textResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/newsspread", textEv.ID), url.Values{"csrf": {adminSess.CSRFToken}, "infoscreen_campuses": {"fs"}}, adminCookie)
	require.Equal(t, "/events/"+strconv.FormatInt(textEv.ID, 10)+"?newsspread=1", textResp.Header().Get("Location"))
	smallResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/newsspread", smallEv.ID), url.Values{"csrf": {adminSess.CSRFToken}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}, "infoscreen_link": {"https://go.tum.de/demo/"}, "infoscreen_slide": {"small"}, "infoscreen_slide_focus": {"500"}}, adminCookie)
	require.Equal(t, "/events/"+strconv.FormatInt(smallEv.ID, 10)+"?newsspread=1", smallResp.Header().Get("Location"))

	fake.mu.Lock()
	require.Len(t, fake.forms, 3)
	require.Contains(t, fake.forms[1], "data%5BNewsitem%5D%5Btemplate_id%5D=1276")
	require.Contains(t, fake.forms[1], "data%5BNewsitem%5D%5BtemplatevarsArray%5D%5Bverlinkung%5D=&")
	require.Contains(t, fake.forms[2], "data%5BNewsitem%5D%5Btemplate_id%5D=1277")
	require.Contains(t, fake.forms[2], "data%5BNewsitem%5D%5BtemplatevarsArray%5D%5Bverlinkung%5D=go.tum.de%2Fdemo")
	require.Len(t, fake.images, 2)
	require.Equal(t, image.Rect(0, 0, 384, 1080), fake.images[1].Bounds())
	require.Equal(t, "green", centreColor(fake.images[1]))
	fake.fail = true
	fake.mu.Unlock()

	// Upstream NewsSpread failure redirects with error flag and leaves DB column null.
	failEv := model.Event{Title: "Fail Event", StartsAt: time.Date(2027, 7, 4, 18, 0, 0, 0, time.UTC), Published: true}
	require.NoError(t, db.Create(&failEv).Error)
	failResp := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/newsspread", failEv.ID), url.Values{"csrf": {adminSess.CSRFToken}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}}, adminCookie)
	require.Equal(t, "/events/"+strconv.FormatInt(failEv.ID, 10)+"?newsspread_error=1", failResp.Header().Get("Location"))
	require.NoError(t, db.First(&failEv, failEv.ID).Error)
	require.False(t, failEv.NewsSpreadID.Valid)
}

func TestClubChoosesInfoscreenCampuses(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	handler := newsSpreadHandler(t, db, newFakeNewsSpread(t))
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	cookie, session := startSession(t, db, newSAMLSessions(db, testIdPEntityID), "rep@tum.de", "Rep")
	newEvent := fmt.Sprintf("/%d/events/new", club.ID)

	editor, err := goquery.NewDocumentFromReader(clubsRequest(handler, http.MethodGet, newEvent, nil, cookie).Body)
	require.NoError(t, err)
	require.Equal(t, 4, editor.Find("input[name=infoscreen_campuses][checked]").Length())

	none := clubsRequest(handler, http.MethodPost, newEvent, url.Values{
		"csrf": {session.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"},
		"start_date": {"2027-06-15"}, "infoscreen_enabled": {"on"},
	}, cookie)
	require.Equal(t, http.StatusBadRequest, none.Code)
	require.Contains(t, none.Body.String(), "choose at least one Infoscreen campus")

	all := clubsRequest(handler, http.MethodPost, newEvent, url.Values{
		"csrf": {session.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"},
		"start_date": {"2027-06-15"}, "infoscreen_enabled": {"on"}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, all.Code, all.Body.String())
	var request model.ModerationRequest
	require.NoError(t, db.First(&request, "club_id = ?", club.ID).Error)
	require.Contains(t, request.Payload, `"infoscreen":{"enabled":true`)
	require.NotContains(t, request.Payload, "campuses")
}

func TestInfoscreenSlideNeedsAnEventImage(t *testing.T) {
	useEventStorage(t)
	fake := newFakeNewsSpread(t)
	db := utils.SetupTestContainer(t.Context(), t)
	handler := newsSpreadHandler(t, db, fake)
	cookie, session := startSession(t, db, newSAMLSessions(db, testIdPEntityID), "admin@tum.de", "Admin")
	event := model.Event{Title: "Vollversammlung", StartsAt: time.Date(2027, 6, 14, 14, 0, 0, 0, time.UTC), Published: true}
	require.NoError(t, db.Create(&event).Error)

	editor, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/events/%d", event.ID), nil, cookie).Body)
	require.NoError(t, err)
	published := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d/newsspread", event.ID), url.Values{
		"csrf": {session.CSRFToken}, "infoscreen_campuses": {"mu", "ga", "fs", "hn"}, "infoscreen_slide": {"large"}, "infoscreen_slide_focus": {"500"},
	}, cookie)

	require.Contains(t, editor.Find("[data-crop-empty]:not([hidden])").Text(), "the slide shows text only")
	require.Equal(t, fmt.Sprintf("/events/%d?newsspread=1", event.ID), published.Header().Get("Location"))
	require.Equal(t, newsspread.TemplateMeldungTextOnly, fake.lastForm(t).Get("data[Newsitem][template_id]"))
	require.Empty(t, fake.images)
}

func TestInfoscreenSlideKeepsTheWholeOfAReadyMadePoster(t *testing.T) {
	poster, err := imaging.Decode(bytes.NewReader(bandImage(t, 922, 1080)))
	require.NoError(t, err)

	require.Equal(t, image.Pt(922, 1080), cropAtFocus(poster, 922, 1080, 1000).Bounds().Size())
}

func TestInfoscreenSlideCropsTallPhotosAlongTheHeight(t *testing.T) {
	photo, err := imaging.Decode(bytes.NewReader(bandImage(t, 600, 1800)))
	require.NoError(t, err)

	require.Equal(t, image.Pt(600, 702), cropAtFocus(photo, 922, 1080, 0).Bounds().Size())
	require.Equal(t, "red", centreColor(cropAtFocus(photo, 922, 1080, 0)))
	require.Equal(t, "green", centreColor(cropAtFocus(photo, 922, 1080, 500)))
	require.Equal(t, "blue", centreColor(cropAtFocus(photo, 922, 1080, 1000)))
}
