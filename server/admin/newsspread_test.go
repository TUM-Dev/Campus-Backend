package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/internal/newsspread"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/crewjam/saml"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func encodeTestImage(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 0, G: 93, B: 179, A: 255})
	var buf bytes.Buffer
	if format == "png" {
		require.NoError(t, png.Encode(&buf, img))
	} else {
		require.NoError(t, jpeg.Encode(&buf, img, nil))
	}
	return buf.Bytes()
}

type fakeNewsSpread struct {
	server *httptest.Server
	mu     sync.Mutex
	fail   bool
	nextID int
	forms  []string
	images []string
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
			_, hdr, err := r.FormFile("files[]")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.images = append(f.images, hdr.Filename)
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

func multipartRequest(t *testing.T, handler http.Handler, origin, path string, fields map[string][]string, fileField, filename string, fileData []byte, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, vals := range fields {
		for _, v := range vals {
			require.NoError(t, mw.WriteField(k, v))
		}
	}
	if fileField != "" {
		part, err := mw.CreateFormFile(fileField, filename)
		require.NoError(t, err)
		_, err = part.Write(fileData)
		require.NoError(t, err)
	}
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, origin+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", origin)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp
}

func TestNewsSpreadEventWorkflow(t *testing.T) {
	oldStorage := cron.StorageDir
	cron.StorageDir = t.TempDir()
	t.Cleanup(func() { cron.StorageDir = oldStorage })

	fake := newFakeNewsSpread(t)
	db := utils.SetupTestContainer(context.Background(), t)
	_, _, certPEM, keyPEM := generateTestCertAndKey(t, "admin.example")
	idp := &saml.EntityDescriptor{
		EntityID:          testIdPEntityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{{SingleSignOnServices: []saml.Endpoint{{Binding: saml.HTTPRedirectBinding, Location: "https://idp.example/sso"}}}},
	}
	cfg := Config{
		BaseURL: "https://admin.example", ClubsBaseURL: "https://clubs.example", AllowedSubjects: []string{"admin@tum.de"},
		SAML:       SAMLConfig{CertPEM: certPEM, KeyPEM: keyPEM, idpMetadata: idp},
		NewsSpread: newsspread.Config{BaseURL: fake.server.URL, Username: "bot", Password: "secret", ChannelID: "500", MandantID: "42", AbsenderID: "7"},
	}
	handler, err := New(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	sessions := newSAMLSessions(db, testIdPEntityID)
	clubA, clubB := model.ClubAccount{Name: "Club Alpha", AddedBy: "admin@tum.de"}, model.ClubAccount{Name: "Club Beta", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&clubA).Error)
	require.NoError(t, db.Create(&clubB).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubA.ID, Subject: "alpha@tum.de"}).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: clubB.ID, Subject: "beta@tum.de"}).Error)
	adminCookie, adminSess := startSession(t, db, sessions, "admin@tum.de", "Admin")
	alphaCookie, alphaSess := startSession(t, db, sessions, "alpha@tum.de", "Alpha")
	betaCookie, _ := startSession(t, db, sessions, "beta@tum.de", "Beta")

	// Reject non-image upload, wrong slide dimensions, and >= 40-char short link.
	bad := multipartRequest(t, handler, "https://clubs.example", fmt.Sprintf("/%d/events/new", clubA.ID), map[string][]string{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Bad Upload"},
		"start_date": {"2027-06-10"}, "infoscreen_enabled": {"on"},
	}, "infoscreen_image", "notes.txt", []byte("not an image"), alphaCookie)
	require.Equal(t, http.StatusBadRequest, bad.Code)
	require.Contains(t, bad.Body.String(), "PNG or JPEG")
	badDim := multipartRequest(t, handler, "https://clubs.example", fmt.Sprintf("/%d/events/new", clubA.ID), map[string][]string{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Bad Size"},
		"start_date": {"2027-06-10"}, "infoscreen_enabled": {"on"},
	}, "infoscreen_image", "bad.png", encodeTestImage(t, "png", 800, 600), alphaCookie)
	require.Equal(t, http.StatusBadRequest, badDim.Code)
	require.Contains(t, badDim.Body.String(), "922×1080 or 384×1080")
	badLink := multipartRequest(t, handler, "https://clubs.example", fmt.Sprintf("/%d/events/new", clubA.ID), map[string][]string{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Bad Link"},
		"start_date": {"2027-06-10"}, "infoscreen_enabled": {"on"}, "infoscreen_link": {"https://" + strings.Repeat("x", 40)},
	}, "", "", nil, alphaCookie)
	require.Equal(t, http.StatusBadRequest, badLink.Code)
	require.Contains(t, badLink.Body.String(), "40 characters")

	// Club A submits event with opt-in Infoscreen request + 922x1080 PNG.
	resp := multipartRequest(t, handler, "https://clubs.example", fmt.Sprintf("/%d/events/new", clubA.ID), map[string][]string{
		"csrf": {alphaSess.CSRFToken}, "action": {"submit"}, "title": {"Robotics Demo"},
		"description": {"Live robots in MW"}, "organizer": {"Club Alpha"}, "location": {"MW 1801"},
		"link": {"https://tum.app/robotics"}, "start_date": {"2027-06-10"}, "start_time": {"18:00"},
		"infoscreen_enabled": {"on"}, "infoscreen_campuses": {"ga", "mu"},
		"infoscreen_show_from": {"2027-06-01"}, "infoscreen_show_until": {"2027-06-10"},
		"infoscreen_copyright": {"Photo: Club Alpha"},
	}, "infoscreen_image", "poster.png", encodeTestImage(t, "png", 922, 1080), alphaCookie)
	require.Equal(t, http.StatusSeeOther, resp.Code)

	var modReq model.ModerationRequest
	require.NoError(t, db.Order("id DESC").First(&modReq).Error)
	var in eventInput
	require.NoError(t, json.Unmarshal([]byte(modReq.Payload), &in))
	require.NotNil(t, in.Infoscreen)
	require.Equal(t, 922, in.Infoscreen.ImageWidth)
	require.Equal(t, 1080, in.Infoscreen.ImageHeight)
	require.NotEmpty(t, in.Infoscreen.ImageFile)

	// Image served to owning club and admin, blocked for Club B.
	imgPath := fmt.Sprintf("/%d/infoscreen-images/%s", clubA.ID, in.Infoscreen.ImageFile)
	require.Equal(t, http.StatusOK, clubsRequest(handler, http.MethodGet, imgPath, nil, alphaCookie).Code)
	require.Equal(t, http.StatusForbidden, clubsRequest(handler, http.MethodGet, imgPath, nil, betaCookie).Code)
	require.Equal(t, http.StatusNotFound, clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/infoscreen-images/%s", clubB.ID, in.Infoscreen.ImageFile), nil, betaCookie).Code)
	require.Equal(t, http.StatusOK, adminRequest(handler, http.MethodGet, "/infoscreen-images/"+in.Infoscreen.ImageFile, nil, adminCookie).Code)

	// Moderation detail shows request metadata and pre-checked publish box.
	detail := adminRequest(handler, http.MethodGet, fmt.Sprintf("/moderation/%d", modReq.ID), nil, adminCookie)
	require.Equal(t, http.StatusOK, detail.Code)
	require.Contains(t, detail.Body.String(), "Large image (922×1080)")
	require.Contains(t, detail.Body.String(), "Garching, Munich")
	require.Contains(t, detail.Body.String(), "Photo: Club Alpha")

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
	fake.mu.Unlock()
	require.Contains(t, form0, "data%5BNewsitem%5D%5Btemplate_id%5D=1278")
	require.Contains(t, form0, "data%5BNewsitem%5D%5Bpublishmode_id%5D=1")
	require.Contains(t, form0, "data%5BNewsitem%5D%5Bpublishon%5D=2027-06-02+00%3A00%3A00")

	// Duplicate and draft publishes return 409 Conflict.
	dup := multipartRequest(t, handler, "https://admin.example", fmt.Sprintf("/events/%d/newsspread", ev.ID), map[string][]string{"csrf": {adminSess.CSRFToken}}, "", "", nil, adminCookie)
	require.Equal(t, http.StatusConflict, dup.Code)
	draft := model.Event{Title: "Draft Event", StartsAt: time.Date(2027, 7, 1, 18, 0, 0, 0, time.UTC)}
	require.NoError(t, db.Create(&draft).Error)
	require.Equal(t, http.StatusConflict, multipartRequest(t, handler, "https://admin.example", fmt.Sprintf("/events/%d/newsspread", draft.ID), map[string][]string{"csrf": {adminSess.CSRFToken}}, "", "", nil, adminCookie).Code)

	// Direct publish: text-only with long event link omitted (1276) and small 384x1080 JPEG with short override (1277).
	longURL := "https://tum.app/events/" + strings.Repeat("very-long-slug-", 3)
	textEv := model.Event{Title: "Text Only", StartsAt: time.Date(2027, 7, 2, 18, 0, 0, 0, time.UTC), Published: true, Link: null.StringFrom(longURL)}
	smallEv := model.Event{Title: "Small Poster", StartsAt: time.Date(2027, 7, 3, 18, 0, 0, 0, time.UTC), Published: true, Link: null.StringFrom(longURL)}
	require.NoError(t, db.Create(&textEv).Error)
	require.NoError(t, db.Create(&smallEv).Error)
	textResp := multipartRequest(t, handler, "https://admin.example", fmt.Sprintf("/events/%d/newsspread", textEv.ID), map[string][]string{"csrf": {adminSess.CSRFToken}, "infoscreen_campuses": {"fs"}}, "", "", nil, adminCookie)
	require.Equal(t, "/events/"+strconv.FormatInt(textEv.ID, 10)+"?newsspread=1", textResp.Header().Get("Location"))
	smallResp := multipartRequest(t, handler, "https://admin.example", fmt.Sprintf("/events/%d/newsspread", smallEv.ID), map[string][]string{"csrf": {adminSess.CSRFToken}, "infoscreen_link": {"https://go.tum.de/demo/"}}, "infoscreen_image", "small.jpg", encodeTestImage(t, "jpg", 384, 1080), adminCookie)
	require.Equal(t, "/events/"+strconv.FormatInt(smallEv.ID, 10)+"?newsspread=1", smallResp.Header().Get("Location"))

	fake.mu.Lock()
	require.Len(t, fake.forms, 3)
	require.Contains(t, fake.forms[1], "data%5BNewsitem%5D%5Btemplate_id%5D=1276")
	require.Contains(t, fake.forms[1], "data%5BNewsitem%5D%5BtemplatevarsArray%5D%5Bverlinkung%5D=&")
	require.Contains(t, fake.forms[2], "data%5BNewsitem%5D%5Btemplate_id%5D=1277")
	require.Contains(t, fake.forms[2], "data%5BNewsitem%5D%5BtemplatevarsArray%5D%5Bverlinkung%5D=go.tum.de%2Fdemo")
	fake.fail = true
	fake.mu.Unlock()

	// Upstream NewsSpread failure redirects with error flag and leaves DB column null.
	failEv := model.Event{Title: "Fail Event", StartsAt: time.Date(2027, 7, 4, 18, 0, 0, 0, time.UTC), Published: true}
	require.NoError(t, db.Create(&failEv).Error)
	failResp := multipartRequest(t, handler, "https://admin.example", fmt.Sprintf("/events/%d/newsspread", failEv.ID), map[string][]string{"csrf": {adminSess.CSRFToken}}, "", "", nil, adminCookie)
	require.Equal(t, "/events/"+strconv.FormatInt(failEv.ID, 10)+"?newsspread_error=1", failResp.Header().Get("Location"))
	require.NoError(t, db.First(&failEv, failEv.ID).Error)
	require.False(t, failEv.NewsSpreadID.Valid)
}
