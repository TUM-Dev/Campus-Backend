package newsspread

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 0, G: 93, B: 179, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestConfigAndHelpers(t *testing.T) {
	require.NoError(t, (Config{}).Validate())
	require.False(t, (Config{}).Enabled())
	require.Error(t, (Config{Username: "u"}).Validate())
	require.Error(t, (Config{Password: "p"}).Validate())
	require.Error(t, (Config{Username: "u", Password: "p"}).Validate())
	require.Error(t, (Config{Username: "u", Password: "p", ChannelID: "500", MandantID: "42"}).Validate())
	require.Error(t, (Config{Username: "u", Password: "p", ChannelID: "500", AbsenderID: "7"}).Validate())
	require.Error(t, (Config{Username: "u", Password: "p", MandantID: "42", AbsenderID: "7"}).Validate())
	require.Error(t, (Config{ChannelID: "500"}).Validate())
	require.Error(t, (Config{Username: "u", Password: "p", ChannelID: "500", MandantID: "42", AbsenderID: "7", BaseURL: "ftp://bad.example"}).Validate())
	valid := Config{Username: "u", Password: "p", ChannelID: "500", MandantID: "42", AbsenderID: "7", BaseURL: "https://tum-news.example"}
	require.NoError(t, valid.Validate())
	require.True(t, valid.Enabled())
	_, err := New(Config{Username: "u", Password: "p"}, nil)
	require.Error(t, err)

	all, err := ResolveCampusMixes(nil)
	require.NoError(t, err)
	require.Len(t, all, 24)
	ga, err := ResolveCampusMixes([]string{"ga", "mu"})
	require.NoError(t, err)
	require.Len(t, ga, 15)
	_, err = ResolveCampusMixes([]string{"unknown"})
	require.Error(t, err)

	require.NoError(t, ValidateSlideImage(nil))
	require.NoError(t, ValidateSlideImage(&ImageInfo{Width: 922, Height: 1080}))
	require.NoError(t, ValidateSlideImage(&ImageInfo{Width: 384, Height: 1080}))
	require.Error(t, ValidateSlideImage(&ImageInfo{Width: 800, Height: 600}))
	require.Error(t, ValidateSlideImage(&ImageInfo{Width: 922, Height: 1000}))
	require.Error(t, ValidateSlideImage(&ImageInfo{Width: 500, Height: 1080}))
	require.Equal(t, TemplateMeldungTextOnly, RecommendedMeldungTemplate(nil))
	require.Equal(t, TemplateMeldungSmallImg, RecommendedMeldungTemplate(&ImageInfo{Width: 384, Height: 1080}))
	require.Equal(t, TemplateMeldungLargeImg, RecommendedMeldungTemplate(&ImageInfo{Width: 922, Height: 1080}))
	require.Equal(t, "tum.app/event", FormatDisplayLink("https://tum.app/event/"))
	require.Equal(t, "tum.app/event", FormatDisplayLink("http://tum.app/event"))
	require.NoError(t, ValidateDisplayLink("https://"+strings.Repeat("a", 39)+"/"))
	require.Error(t, ValidateDisplayLink("https://"+strings.Repeat("a", 40)))
	require.Error(t, ValidateDisplayLink("tum.app/bad link"))
}

func TestBuildMeldungForm(t *testing.T) {
	fd := &FormData{
		Action: "/newsitems/add",
		Method: "POST",
		Fields: []FormField{
			{Name: "_method", Value: "POST"},
			{Name: "data[Newsitem][mo]", Value: "0"},
			{Name: "data[Newsitem][mo]", Value: "on"},
			{Name: "data[Newsitem][template_id]", Value: "1278"},
			{Name: "data[Newsitem][templatevarsArray][vinfo]", Value: "stale"},
		},
	}
	built := BuildMeldungForm(fd, CreateMeldungRequest{Title: "Hi", PictureID: "42", AbsenderID: "7"}, "500", "42")
	_, ok := built.Get("data[Newsitem][templatevarsArray][vinfo]")
	require.False(t, ok)
	tpl, _ := built.Get("data[Newsitem][template_id]")
	require.Equal(t, TemplateMeldungLargeImg, tpl)
	pic, _ := built.Get("data[Newsitem][teaserpicture_id]")
	require.Equal(t, "42", pic)
	ch, _ := built.Get("data[Newsitem][channel_id]")
	require.Equal(t, "500", ch)
	md, _ := built.Get("data[Newsitem][mandant_id]")
	require.Equal(t, "42", md)
	ab, _ := built.Get("data[Newsitem][absender_id]")
	require.Equal(t, "7", ab)
}

func TestPublishSlideAndValidationError(t *testing.T) {
	var (
		mu             sync.Mutex
		loggedIn       bool
		uploadedFile   string
		submittedForm  string
		imageListCalls int
		failSave       bool
		jsonUpload     = true
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/login":
			_, _ = w.Write([]byte(`<form id="UserLoginForm" method="post" action="/users/login"><input name="data[User][username]"><input type="password" name="data[User][pw]"></form>`))
		case r.Method == http.MethodPost && r.URL.Path == "/users/login":
			_ = r.ParseForm()
			if r.PostForm.Get("data[User][username]") == "bot" && r.PostForm.Get("data[User][pw]") == "secret" {
				loggedIn = true
				http.SetCookie(w, &http.Cookie{Name: "CAKEPHP", Value: "sess123", Path: "/"})
				http.Redirect(w, r, "/newsitems", http.StatusFound)
				return
			}
			_, _ = w.Write([]byte(`<form id="UserLoginForm"></form>`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/bilder/index"):
			imageListCalls++
			if imageListCalls == 1 || jsonUpload {
				_, _ = w.Write([]byte(`<table><tr><td><a href="/bilder/editown/10">e</a></td><td>x</td><td>old.png</td></tr></table>`))
			} else {
				_, _ = w.Write([]byte(`<table><tr><td><a href="/bilder/editown/11">e</a></td><td>x</td><td>poster.png</td></tr></table>`))
			}
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/bilder/htmluploadbb/"):
			require.True(t, loggedIn)
			_, hdr, err := r.FormFile("files[]")
			require.NoError(t, err)
			uploadedFile = hdr.Filename
			if jsonUpload {
				_, _ = w.Write([]byte(`{"files":[{"id":99}]}`))
			} else {
				_, _ = w.Write([]byte(`ok`))
			}
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/newsitems/add/"):
			_, _ = w.Write([]byte(`<form id="NewsitemAddForm" method="post" action="/newsitems/add"><input type="hidden" name="data[Newsitem][mo]" value="0"><input type="checkbox" name="data[Newsitem][mo]" value="on" checked></form>`))
		case r.Method == http.MethodPost && r.URL.Path == "/newsitems/add":
			body, _ := io.ReadAll(r.Body)
			submittedForm = string(body)
			if failSave {
				_, _ = w.Write([]byte(`<form id="NewsitemAddForm"></form>`))
				return
			}
			http.Redirect(w, r, "/newsitems", http.StatusFound)
		case r.Method == http.MethodGet && r.URL.Path == "/newsitems":
			if submittedForm != "" {
				_, _ = w.Write([]byte(`<table><tr><td><a href="/newsitems/editsameorganisation/501/42">e</a></td><td>Open Lab</td></tr></table>`))
			} else {
				_, _ = w.Write([]byte(`<table><tr><td><a href="/newsitems/editsameorganisation/500/42">e</a></td><td>Old</td></tr></table>`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := Config{BaseURL: srv.URL, Username: "bot", Password: "secret", ChannelID: "500", MandantID: "42", AbsenderID: "7"}
	client, err := New(cfg, srv.Client())
	require.NoError(t, err)

	imgBytes := makeTestPNG(t, 922, 1080)
	info, err := InspectImage(bytes.NewReader(imgBytes))
	require.NoError(t, err)
	require.Equal(t, 922, info.Width)

	created, err := client.PublishSlide(context.Background(), CreateMeldungRequest{
		Title:         "Open Lab",
		Infotext:      "Come visit",
		Link:          "tum.app/lab",
		TemplateID:    RecommendedMeldungTemplate(info),
		PublishModeID: PublishModeActive,
		ChannelMixIDs: CampusMixes["ga"],
	}, "poster.png", bytes.NewReader(imgBytes))
	require.NoError(t, err)
	require.Equal(t, 501, created.ID)
	require.Equal(t, srv.URL+"/newsitems/editsameorganisation/501/42", created.EditURL)
	require.Equal(t, "poster.png", uploadedFile)
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Bchannel_id%5D=500")
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Bmandant_id%5D=42")
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Babsender_id%5D=7")
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Bteaserpicture_id%5D=99")
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Btemplate_id%5D=1278")
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Bpublishmode_id%5D=1")
	require.Contains(t, submittedForm, "data%5BNewsitem%5D%5Bnewsmode_id%5D=23")

	// Fallback image ID resolution via /bilder/index.
	mu.Lock()
	jsonUpload = false
	imageListCalls = 0
	mu.Unlock()
	id, err := client.UploadImage(context.Background(), "poster.png", bytes.NewReader(imgBytes))
	require.NoError(t, err)
	require.Equal(t, 11, id)

	// Re-rendered add form indicates validation error.
	mu.Lock()
	failSave = true
	mu.Unlock()
	_, err = client.CreateMeldung(context.Background(), CreateMeldungRequest{Title: "Bad"})
	require.Error(t, err)

	// Reject invalid dimensions and >= 40-char link before any HTTP call.
	_, err = client.PublishSlide(context.Background(), CreateMeldungRequest{Title: "Bad Img"}, "bad.png", bytes.NewReader(makeTestPNG(t, 800, 600)))
	require.Error(t, err)
	_, err = client.PublishSlide(context.Background(), CreateMeldungRequest{Title: "Long Link", Link: "https://" + strings.Repeat("a", 40)}, "", nil)
	require.Error(t, err)

	// Bad credentials return error.
	badClient, err := New(Config{BaseURL: srv.URL, Username: "bot", Password: "wrong", ChannelID: "500", MandantID: "42", AbsenderID: "7"}, srv.Client())
	require.NoError(t, err)
	require.Error(t, badClient.Login(context.Background()))
}
