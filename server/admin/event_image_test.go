package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/backend"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/disintegration/imaging"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/gorm"
)

// useEventStorage stores uploads in a temporary directory and returns a
// handler that serves it like /files/ in production.
func useEventStorage(t *testing.T) http.Handler {
	t.Helper()
	prev := cron.StorageDir
	cron.StorageDir = t.TempDir() + "/"
	t.Cleanup(func() { cron.StorageDir = prev })
	return http.StripPrefix("/files/", utils.PublicFileServer(cron.StorageDir))
}

func requireServedJPEG(t *testing.T, files http.Handler, url string) image.Image {
	t.Helper()
	rec := httptest.NewRecorder()
	files.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	require.Equal(t, http.StatusOK, rec.Code, url)
	require.Equal(t, "image/jpeg", rec.Header().Get("Content-Type"), url)
	img, err := jpeg.Decode(rec.Body)
	require.NoError(t, err, url)
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// bandImage is a PNG with red, green and blue bands along its longer side,
// so the centre colour of a crop shows which part was kept.
func bandImage(t *testing.T, w, h int) []byte {
	t.Helper()
	bands := []color.NRGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			band := x * 3 / w
			if h > w {
				band = y * 3 / h
			}
			img.SetNRGBA(x, y, bands[band])
		}
	}
	return encodePNG(t, img)
}

func centreColor(img image.Image) string {
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2).RGBA()
	switch {
	case r > g && r > bl:
		return "red"
	case g > r && g > bl:
		return "green"
	case bl > r && bl > g:
		return "blue"
	}
	return "grey"
}

// thumbnail stores a w × h bandImage and returns its thumbnail at focus.
func thumbnail(t *testing.T, w, h int, focus int64) image.Image {
	t.Helper()
	dir := fmt.Sprintf("events/%016x%016x/", w, h)
	src, err := imaging.Decode(bytes.NewReader(bandImage(t, w, h)))
	require.NoError(t, err)
	require.NoError(t, writeEventImage(dir+eventImageName, src))
	require.NoError(t, ensureEventThumbnail(&model.File{Path: dir, Name: eventImageName}, focus))
	thumb, err := imaging.Open(filepath.Join(cron.StorageDir, dir, model.EventThumbnailName(focus)))
	require.NoError(t, err)
	return thumb
}

func uploadRequest(handler http.Handler, target, origin, csrf string, img []byte, cookie *http.Cookie) *httptest.ResponseRecorder {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if csrf != "" {
		_ = form.WriteField("csrf", csrf)
	}
	if img != nil {
		part, _ := form.CreateFormFile("image", "photo.png")
		_, _ = part.Write(img)
	}
	_ = form.Close()
	req := httptest.NewRequest(http.MethodPost, target, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Origin", origin)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func uploaded(t *testing.T, rec *httptest.ResponseRecorder) eventImageUpload {
	t.Helper()
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var upload eventImageUpload
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &upload))
	return upload
}

func uploadError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body["error"]
}

func uploadedFile(t *testing.T, db *gorm.DB, upload eventImageUpload) model.File {
	t.Helper()
	dir, name := path.Split(upload.Image)
	var file model.File
	require.NoError(t, db.First(&file, "path = ? AND name = ?", dir, name).Error)
	return file
}

func countFiles(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&model.File{}).Count(&n).Error)
	return n
}

func publicEvent(t *testing.T, db *gorm.DB) *pb.Event {
	t.Helper()
	reply, err := backend.New(db).ListEvents(metadata.NewIncomingContext(t.Context(), metadata.MD{}), &pb.ListEventsRequest{From: timestamppb.New(time.Unix(0, 0))})
	require.NoError(t, err)
	require.Len(t, reply.Events, 1)
	return reply.Events[0]
}

func lastEventChanges(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var entry model.AdminAudit
	require.NoError(t, db.Where("action LIKE ?", "event.%").Order("id DESC").First(&entry).Error)
	var fields []string
	for _, change := range describeChange(entry).Changes {
		fields = append(fields, change.Field)
	}
	return fields
}

func editorRevision(t *testing.T, handler http.Handler, cookie *http.Cookie, eventID int64) string {
	t.Helper()
	editor, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/events/%d", eventID), nil, cookie).Body)
	require.NoError(t, err)
	return editor.Find("input[name=revision]").AttrOr("value", "")
}

func TestEventImageUploadScalesDownLargePhotos(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	files := useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)

	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 3000, 1000), cookie))

	require.Regexp(t, `^events/[0-9a-f]{32}/image\.jpg$`, photo.Image)
	require.Equal(t, "/files/"+photo.Image, photo.URL)
	require.Equal(t, [2]int{1920, 640}, [2]int{photo.Width, photo.Height})
	require.Equal(t, image.Rect(0, 0, 1920, 640), requireServedJPEG(t, files, photo.URL).Bounds())
	file := uploadedFile(t, db, photo)
	require.Equal(t, null.BoolFrom(true), file.Downloaded)
	require.False(t, file.URL.Valid, "the download job skips files without a URL")
}

func TestEventImageUploadTurnsTransparencyWhite(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	files := useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	transparent := encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 300, 300)))

	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, transparent, cookie))

	r, g, b, _ := requireServedJPEG(t, files, photo.URL).At(150, 150).RGBA()
	require.Greater(t, min(r, g, b), uint32(0xf000))
}

func TestEventImageUploadRejectsUnusableFiles(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)

	tooSmall := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 300, 200), cookie)
	calendar := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, []byte("BEGIN:VCALENDAR"), cookie)
	hugeScan := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, encodePNG(t, image.NewGray(image.Rect(0, 0, 2600, 2600))), cookie)
	overFiveMB := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bytes.Repeat([]byte{0}, maxEventImageBytes+1), cookie)
	noFile := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, nil, cookie)

	require.Equal(t, "Choose an image at least 256 pixels on its shorter side; this one is 300 × 200.", uploadError(t, tooSmall))
	require.Equal(t, "Choose a JPEG, PNG, GIF or WebP image.", uploadError(t, calendar))
	require.Equal(t, "Choose an image of at most 2560 × 2560 pixels.", uploadError(t, hugeScan))
	require.Equal(t, "Choose an image of at most 5 MB.", uploadError(t, overFiveMB))
	require.Equal(t, "Choose an image to upload.", uploadError(t, noFile))
	require.Zero(t, countFiles(t, db))
}

func TestEventImageUploadChecksCSRFAndOrigin(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)

	withoutToken := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", "", bandImage(t, 300, 300), cookie)
	wrongToken := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", "wrong", bandImage(t, 300, 300), cookie)
	otherOrigin := uploadRequest(handler, "https://admin.example/event-images", "https://evil.example", session.CSRFToken, bandImage(t, 300, 300), cookie)

	require.Equal(t, http.StatusForbidden, withoutToken.Code)
	require.Equal(t, http.StatusForbidden, wrongToken.Code)
	require.Equal(t, http.StatusForbidden, otherOrigin.Code)
	require.Zero(t, countFiles(t, db))
}

func TestLandscapeThumbnailCropsAlongTheWidth(t *testing.T) {
	useEventStorage(t)

	require.Equal(t, image.Rect(0, 0, eventThumbSide, eventThumbSide), thumbnail(t, 1800, 600, 500).Bounds())
	require.Equal(t, "red", centreColor(thumbnail(t, 1800, 600, 0)))
	require.Equal(t, "green", centreColor(thumbnail(t, 1800, 600, 500)))
	require.Equal(t, "blue", centreColor(thumbnail(t, 1800, 600, 1000)))
}

func TestPortraitThumbnailCropsAlongTheHeight(t *testing.T) {
	useEventStorage(t)

	require.Equal(t, image.Rect(0, 0, eventThumbSide, eventThumbSide), thumbnail(t, 600, 1800, 500).Bounds())
	require.Equal(t, "red", centreColor(thumbnail(t, 600, 1800, 0)))
	require.Equal(t, "green", centreColor(thumbnail(t, 600, 1800, 500)))
	require.Equal(t, "blue", centreColor(thumbnail(t, 600, 1800, 1000)))
}

func TestAdminPublishesEventWithImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	files := useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	editor, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, "/events/new", nil, cookie).Body)
	require.NoError(t, err)
	require.Equal(t, "/event-images", editor.Find("[data-image-upload]").AttrOr("data-image-upload", ""))
	require.Equal(t, 1, editor.Find(`script[src="/event-image.js"]`).Length())
	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))

	saved := adminRequest(handler, http.MethodPost, "/events/new", url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"},
		"image": {photo.Image}, "image_focus": {"1000"}, "image_author": {"Studentische Vertretung der TUM"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var event model.Event
	require.NoError(t, db.Preload("File").First(&event, "title = ?", "GARNIX Open Air").Error)
	require.Equal(t, photo.Image, imageReference(event.File))
	require.Equal(t, null.StringFrom("Studentische Vertretung der TUM"), event.ImageAuthor)
	require.Equal(t, null.IntFrom(1000), event.ImageFocus)
	thumb := requireServedJPEG(t, files, "/files/"+event.File.Path+"thumb-1000.jpg")
	require.Equal(t, image.Rect(0, 0, 400, 400), thumb.Bounds())
	require.Equal(t, "blue", centreColor(thumb))

	reopened, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, saved.Header().Get("Location"), nil, cookie).Body)
	require.NoError(t, err)
	require.Equal(t, photo.Image, reopened.Find("[data-image-ref]").AttrOr("value", ""))
	require.Equal(t, photo.URL, reopened.Find("[data-image-full]").AttrOr("src", ""))
	require.Equal(t, "1000", reopened.Find("#image_focus").AttrOr("value", ""))
	require.Equal(t, "Studentische Vertretung der TUM", reopened.Find("#image_author").AttrOr("value", ""))
	require.Contains(t, reopened.Find(".event-preview-image figcaption").Text(), "Studentische Vertretung der TUM · CC BY 4.0")

	api := publicEvent(t, db)
	require.Equal(t, "https://api.tum.app/files/"+photo.Image, api.GetImageUrl())
	require.Equal(t, "https://api.tum.app/files/"+event.File.Path+"thumb-1000.jpg", api.GetThumbnailUrl())
	require.Equal(t, "Studentische Vertretung der TUM", api.GetImageAuthor())
}

func TestAdminEventImageNeedsCredit(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))

	rejected := adminRequest(handler, http.MethodPost, "/events/new", url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "title": {"GARNIX Open Air"},
		"start_date": {"2032-06-15"}, "start_time": {"16:00"}, "image": {photo.Image}, "image_focus": {"500"},
	}, cookie)

	require.Equal(t, http.StatusBadRequest, rejected.Code)
	page, err := goquery.NewDocumentFromReader(rejected.Body)
	require.NoError(t, err)
	require.Contains(t, page.Find("[role=alert]").Text(), "credit the author of the image")
	require.Equal(t, photo.Image, page.Find("[data-image-ref]").AttrOr("value", ""))
}

func TestAdminTitleEditKeepsEventImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		Latitude: null.FloatFrom(48.262908), Longitude: null.FloatFrom(11.669102),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(1000), ImageAuthor: null.StringFrom("Studentische Vertretung der TUM"),
	}
	require.NoError(t, db.Create(&event).Error)
	filesBefore := countFiles(t, db)

	saved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d", event.ID), url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "revision": {editorRevision(t, handler, cookie, event.ID)},
		"title": {"GARNIX Festival"}, "start_date": {"2032-06-15"}, "start_time": {"16:00"}, "navigatum": {"on"}, "pin": {"48.262908, 11.669102"},
		"image": {photo.Image}, "image_focus": {"1000"}, "image_author": {"Studentische Vertretung der TUM"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var edited model.Event
	require.NoError(t, db.First(&edited, event.ID).Error)
	require.Equal(t, "GARNIX Festival", edited.Title)
	require.Equal(t, event.FileID, edited.FileID)
	require.Equal(t, event.ImageFocus, edited.ImageFocus)
	require.Equal(t, event.ImageAuthor, edited.ImageAuthor)
	require.Equal(t, event.Latitude, edited.Latitude)
	require.Equal(t, filesBefore, countFiles(t, db))
	require.Equal(t, []string{"Title (DE)"}, lastEventChanges(t, db))
}

func TestAdminEventImageMustBeAnUpload(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(1000), ImageAuthor: null.StringFrom("Studentische Vertretung der TUM"),
	}
	require.NoError(t, db.Create(&event).Error)
	require.NoError(t, db.Create(&model.File{Name: "icon.png", Path: "newspread/", Downloaded: null.BoolFrom(true)}).Error)
	dir, _ := path.Split(photo.Image)

	for name, ref := range map[string]string{
		"an upload that does not exist": "events/00000000000000000000000000000000/image.jpg",
		"a news feed icon":              "newspread/icon.png",
		"a thumbnail":                   dir + "thumb-1000.jpg",
		"a path leaving events/":        "events/../newspread/icon.png",
	} {
		t.Run(name, func(t *testing.T) {
			rejected := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d", event.ID), url.Values{
				"csrf": {session.CSRFToken}, "action": {"publish"}, "revision": {editorRevision(t, handler, cookie, event.ID)},
				"title": {"GARNIX Open Air"}, "start_date": {"2032-06-15"}, "start_time": {"16:00"},
				"image": {ref}, "image_focus": {"1000"}, "image_author": {"Studentische Vertretung der TUM"},
			}, cookie)

			require.Equal(t, http.StatusBadRequest, rejected.Code)
			require.Contains(t, rejected.Body.String(), "Please upload the image again.")
			var unchanged model.Event
			require.NoError(t, db.First(&unchanged, event.ID).Error)
			require.Equal(t, event.FileID, unchanged.FileID)
		})
	}
}

func TestAdminReplacesEventImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	files := useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	landscape := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		FileID: null.IntFrom(uploadedFile(t, db, landscape).File), ImageFocus: null.IntFrom(1000), ImageAuthor: null.StringFrom("Studentische Vertretung der TUM"),
	}
	require.NoError(t, db.Create(&event).Error)
	portrait := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 400, 1200), cookie))

	saved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d", event.ID), url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "revision": {editorRevision(t, handler, cookie, event.ID)},
		"title": {"GARNIX Open Air"}, "start_date": {"2032-06-15"}, "start_time": {"16:00"},
		"image": {portrait.Image}, "image_focus": {"0"}, "image_author": {"Studentische Vertretung der TUM"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var replaced model.Event
	require.NoError(t, db.Preload("File").First(&replaced, event.ID).Error)
	require.Equal(t, portrait.Image, imageReference(replaced.File))
	require.Equal(t, "red", centreColor(requireServedJPEG(t, files, "/files/"+replaced.File.Path+"thumb-0.jpg")))
}

func TestAdminRemovesEventImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	cfg := testConfig(t)
	handler, err := newHandler(db, cron.New(db), "test", cfg)
	require.NoError(t, err)
	cookie, session := signIn(t, db, handler, cfg)
	photo := uploaded(t, uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", session.CSRFToken, bandImage(t, 1200, 400), cookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true,
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(1000), ImageAuthor: null.StringFrom("Studentische Vertretung der TUM"),
	}
	require.NoError(t, db.Create(&event).Error)

	saved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/events/%d", event.ID), url.Values{
		"csrf": {session.CSRFToken}, "action": {"publish"}, "revision": {editorRevision(t, handler, cookie, event.ID)},
		"title": {"GARNIX Open Air"}, "start_date": {"2032-06-15"}, "start_time": {"16:00"},
		"image": {""}, "image_focus": {"1000"}, "image_author": {"Studentische Vertretung der TUM"},
	}, cookie)
	require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())

	var removed model.Event
	require.NoError(t, db.First(&removed, event.ID).Error)
	require.False(t, removed.FileID.Valid)
	require.False(t, removed.ImageAuthor.Valid)
	require.False(t, removed.ImageFocus.Valid)
	api := publicEvent(t, db)
	require.Empty(t, api.GetImageUrl())
	require.Empty(t, api.GetThumbnailUrl())
	require.Empty(t, api.GetImageAuthor())
	require.ElementsMatch(t, []string{"Image", "Image crop", "Image credit"}, lastEventChanges(t, db))
}

func TestClubEventImageUploadIsScopedToTheClub(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	other := model.ClubAccount{Name: "Fachschaft Mathematik/Physik/Informatik", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&other).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")

	editor, err := goquery.NewDocumentFromReader(clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new", club.ID), nil, repCookie).Body)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("/%d/event-images", club.ID), editor.Find("[data-image-upload]").AttrOr("data-image-upload", ""))

	ownClub := uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie)
	require.Equal(t, http.StatusCreated, ownClub.Code, ownClub.Body.String())
	otherClub := uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", other.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie)
	require.Equal(t, http.StatusForbidden, otherClub.Code)
	adminEndpoint := uploadRequest(handler, "https://admin.example/event-images", "https://admin.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie)
	require.Equal(t, http.StatusForbidden, adminEndpoint.Code)
}

func TestClubEventImageIsReviewedBeforeItsThumbnailIsMade(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	files := useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")
	photo := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie))
	dir, _ := path.Split(photo.Image)

	submitted := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", club.ID), url.Values{
		"csrf": {repSession.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"}, "start_date": {"2032-06-15"},
		"image": {photo.Image}, "image_focus": {"500"}, "image_author": {"Fachschaft Maschinenbau"},
	}, repCookie)
	require.Equal(t, http.StatusSeeOther, submitted.Code, submitted.Body.String())
	var request model.ModerationRequest
	require.NoError(t, db.First(&request, "club_id = ?", club.ID).Error)
	var payload eventInput
	require.NoError(t, json.Unmarshal([]byte(request.Payload), &payload))
	require.Equal(t, photo.Image, payload.Image)
	require.Equal(t, "500", payload.ImageFocus)
	require.Equal(t, "Fachschaft Maschinenbau", payload.ImageAuthor)

	review, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/moderation/%d", request.ID), nil, adminCookie).Body)
	require.NoError(t, err)
	require.Equal(t, photo.URL, review.Find("canvas[data-image-marker]").AttrOr("data-image-src", ""))
	require.Equal(t, "500", review.Find("canvas[data-image-marker]").AttrOr("data-image-focus", ""))
	require.Contains(t, review.Find(".event-image-review").Text(), "Credit: Fachschaft Maschinenbau · CC BY 4.0")
	_, err = os.Stat(filepath.Join(cron.StorageDir, dir, "thumb-500.jpg"))
	require.ErrorIs(t, err, fs.ErrNotExist)

	approved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/moderation/%d/approve", request.ID), url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, approved.Code, approved.Body.String())
	var event model.Event
	require.NoError(t, db.Preload("File").First(&event, "title = ?", "GARNIX Open Air").Error)
	require.Equal(t, photo.Image, imageReference(event.File))
	require.Equal(t, "green", centreColor(requireServedJPEG(t, files, "/files/"+dir+"thumb-500.jpg")))
}

func TestClubSubmissionWithAnExpiredUploadIsRejected(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")

	rejected := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/new", club.ID), url.Values{
		"csrf": {repSession.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"}, "start_date": {"2032-06-15"},
		"image": {"events/00000000000000000000000000000000/image.jpg"}, "image_focus": {"500"}, "image_author": {"Fachschaft Maschinenbau"},
	}, repCookie)

	require.Equal(t, http.StatusBadRequest, rejected.Code)
	require.Contains(t, rejected.Body.String(), "Please upload the image again.")
	var requests int64
	require.NoError(t, db.Model(&model.ModerationRequest{}).Count(&requests).Error)
	require.Zero(t, requests)
}

func TestClubCloneKeepsEventImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")
	photo := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true, ClubID: null.IntFrom(int64(club.ID)),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(500), ImageAuthor: null.StringFrom("Fachschaft Maschinenbau"),
	}
	require.NoError(t, db.Create(&event).Error)

	clone, err := goquery.NewDocumentFromReader(clubsRequest(handler, http.MethodGet, fmt.Sprintf("/%d/events/new?from_event=%d", club.ID, event.ID), nil, repCookie).Body)
	require.NoError(t, err)

	require.Equal(t, photo.Image, clone.Find("[data-image-ref]").AttrOr("value", ""))
	require.Equal(t, "Fachschaft Maschinenbau", clone.Find("#image_author").AttrOr("value", ""))
}

func TestClubTitleEditKeepsEventImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, adminSession := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")
	photo := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true, ClubID: null.IntFrom(int64(club.ID)),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(500), ImageAuthor: null.StringFrom("Fachschaft Maschinenbau"),
	}
	require.NoError(t, db.Create(&event).Error)
	filesBefore := countFiles(t, db)

	proposed := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/%d", club.ID, event.ID), url.Values{
		"csrf": {repSession.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Festival"}, "start_date": {"2032-06-15"}, "start_time": {"16:00"},
		"image": {photo.Image}, "image_focus": {"500"}, "image_author": {"Fachschaft Maschinenbau"},
	}, repCookie)
	require.Equal(t, http.StatusSeeOther, proposed.Code, proposed.Body.String())
	var edit model.ModerationRequest
	require.NoError(t, db.First(&edit, "target_event_id = ?", event.ID).Error)
	approved := adminRequest(handler, http.MethodPost, fmt.Sprintf("/moderation/%d/approve", edit.ID), url.Values{"csrf": {adminSession.CSRFToken}}, adminCookie)
	require.Equal(t, http.StatusSeeOther, approved.Code, approved.Body.String())

	var edited model.Event
	require.NoError(t, db.First(&edited, event.ID).Error)
	require.Equal(t, "GARNIX Festival", edited.Title)
	require.Equal(t, event.FileID, edited.FileID)
	require.Equal(t, null.IntFrom(500), edited.ImageFocus)
	require.Equal(t, filesBefore, countFiles(t, db))
	require.Equal(t, []string{"Title (DE)"}, lastEventChanges(t, db))
}

func TestClubImageReplacementIsComparedInReview(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	adminCookie, _ := startSession(t, db, sessions, "admin@tum.de", "Admin")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")
	photo := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true, ClubID: null.IntFrom(int64(club.ID)),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(500), ImageAuthor: null.StringFrom("Fachschaft Maschinenbau"),
	}
	require.NoError(t, db.Create(&event).Error)
	replacement := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie))

	proposed := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/%d", club.ID, event.ID), url.Values{
		"csrf": {repSession.CSRFToken}, "action": {"submit"}, "title": {"GARNIX Open Air"}, "start_date": {"2032-06-15"}, "start_time": {"16:00"},
		"image": {replacement.Image}, "image_focus": {"500"}, "image_author": {"Fachschaft Maschinenbau"},
	}, repCookie)
	require.Equal(t, http.StatusSeeOther, proposed.Code, proposed.Body.String())
	var edit model.ModerationRequest
	require.NoError(t, db.First(&edit, "target_event_id = ?", event.ID).Error)

	review, err := goquery.NewDocumentFromReader(adminRequest(handler, http.MethodGet, fmt.Sprintf("/moderation/%d", edit.ID), nil, adminCookie).Body)
	require.NoError(t, err)
	shown := review.Find(".moderation-diff img").Map(func(_ int, img *goquery.Selection) string { return img.AttrOr("src", "") })
	require.Equal(t, []string{photo.URL, replacement.URL}, shown)
}

func TestClubUnpublishKeepsEventImage(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	useEventStorage(t)
	handler, sessions := samlModeHandler(t, db, "admin@tum.de")
	club := model.ClubAccount{Name: "Fachschaft Maschinenbau", AddedBy: "admin@tum.de"}
	require.NoError(t, db.Create(&club).Error)
	require.NoError(t, db.Create(&model.ClubMember{ClubID: club.ID, Subject: "rep@tum.de"}).Error)
	repCookie, repSession := startSession(t, db, sessions, "rep@tum.de", "Rep")
	photo := uploaded(t, uploadRequest(handler, fmt.Sprintf("https://clubs.example/%d/event-images", club.ID), "https://clubs.example", repSession.CSRFToken, bandImage(t, 900, 300), repCookie))
	event := model.Event{
		Title: "GARNIX Open Air", StartsAt: time.Date(2032, 6, 15, 14, 0, 0, 0, time.UTC), Published: true, ClubID: null.IntFrom(int64(club.ID)),
		FileID: null.IntFrom(uploadedFile(t, db, photo).File), ImageFocus: null.IntFrom(500), ImageAuthor: null.StringFrom("Fachschaft Maschinenbau"),
	}
	require.NoError(t, db.Create(&event).Error)
	filesBefore := countFiles(t, db)

	unpublished := clubsRequest(handler, http.MethodPost, fmt.Sprintf("/%d/events/%d/unpublish", club.ID, event.ID), url.Values{"csrf": {repSession.CSRFToken}}, repCookie)
	require.Equal(t, http.StatusSeeOther, unpublished.Code, unpublished.Body.String())

	var hidden model.Event
	require.NoError(t, db.First(&hidden, event.ID).Error)
	require.False(t, hidden.Published)
	require.Equal(t, event.FileID, hidden.FileID)
	require.Equal(t, filesBefore, countFiles(t, db))
}
