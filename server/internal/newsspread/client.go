// Package newsspread publishes Slide-Meldungen to TUM NewsSpread (tum-news.max-manager.info).
package newsspread

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DefaultBaseURL = "https://tum-news.max-manager.info"

	TemplateMeldungTextOnly = "1276" // 01 - Blaue Meldung - nur Text
	TemplateMeldungSmallImg = "1277" // 02 - Blaue Meldung - Kleines Bild (384x1080)
	TemplateMeldungLargeImg = "1278" // 03 - Blaue Meldung - Großes Bild (922x1080)

	SmallImageWidth     = 384
	LargeImageWidth     = 922
	SlideImageHeight    = 1080
	MaxDisplayLinkRunes = 39
	maxImageBytes       = 10 << 20

	PublishModeActive      = "1"
	PublishModeDeactivated = "2"

	defaultTimeout = 45 * time.Second
	maxBodyBytes   = 4 << 20
)

// Config configures the TUM NewsSpread integration.
type Config struct {
	BaseURL    string
	Username   string
	Password   string
	ChannelID  string
	MandantID  string
	AbsenderID string
}

// ConfigFromEnv reads TUM_NEWS_* environment variables.
func ConfigFromEnv() Config {
	return Config{
		BaseURL:    cmp.Or(strings.TrimSpace(os.Getenv("TUM_NEWS_BASE_URL")), DefaultBaseURL),
		Username:   strings.TrimSpace(os.Getenv("TUM_NEWS_USER")),
		Password:   os.Getenv("TUM_NEWS_PASS"),
		ChannelID:  strings.TrimSpace(os.Getenv("TUM_NEWS_CHANNEL_ID")),
		MandantID:  strings.TrimSpace(os.Getenv("TUM_NEWS_MANDANT_ID")),
		AbsenderID: strings.TrimSpace(os.Getenv("TUM_NEWS_ABSENDER_ID")),
	}
}

// Enabled reports whether all required NewsSpread settings are configured.
func (c Config) Enabled() bool {
	return strings.TrimSpace(c.Username) != "" &&
		c.Password != "" &&
		strings.TrimSpace(c.ChannelID) != "" &&
		strings.TrimSpace(c.MandantID) != "" &&
		strings.TrimSpace(c.AbsenderID) != ""
}

// Validate checks that partially configured settings or invalid URLs fail at startup.
func (c Config) Validate() error {
	c = c.withDefaults()
	anySet := c.Username != "" || c.Password != "" || c.ChannelID != "" || c.MandantID != "" || c.AbsenderID != ""
	if !anySet {
		return nil
	}
	if !c.Enabled() {
		return errors.New("TUM_NEWS_USER, TUM_NEWS_PASS, TUM_NEWS_CHANNEL_ID, TUM_NEWS_MANDANT_ID, and TUM_NEWS_ABSENDER_ID must all be set")
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("invalid TUM_NEWS_BASE_URL %q", c.BaseURL)
	}
	return nil
}

func (c Config) withDefaults() Config {
	c.BaseURL = strings.TrimRight(cmp.Or(strings.TrimSpace(c.BaseURL), DefaultBaseURL), "/")
	c.Username = strings.TrimSpace(c.Username)
	c.ChannelID = strings.TrimSpace(c.ChannelID)
	c.MandantID = strings.TrimSpace(c.MandantID)
	c.AbsenderID = strings.TrimSpace(c.AbsenderID)
	return c
}

// CampusMixes maps campus shortnames to their Channelmixes IDs.
var CampusMixes = map[string][]string{
	"mu": {"1082", "1081", "1074", "1079", "1078"},
	"ga": {"1086", "1193", "1263", "1179", "1180", "1202", "1203", "1083", "1177", "1085"},
	"fs": {"1178", "1089", "1090", "1305", "1087", "1088"},
	"hn": {"1194", "1195", "1196"},
}

// AllCampusMixesOrder preserves the DOM order of all 24 displays.
var AllCampusMixesOrder = []string{
	"1082", "1081", "1074", "1079", "1078",
	"1086", "1193", "1263", "1179", "1180", "1202", "1203", "1083", "1177", "1085",
	"1178", "1089", "1090", "1305", "1087", "1088",
	"1194", "1195", "1196",
}

// ResolveCampusMixes expands campus codes (mu, ga, fs, hn, or all) into display mix IDs.
// Empty input selects all 24 displays.
func ResolveCampusMixes(campuses []string) ([]string, error) {
	if len(campuses) == 0 {
		out := make([]string, len(AllCampusMixesOrder))
		copy(out, AllCampusMixesOrder)
		return out, nil
	}
	seen := make(map[string]bool)
	var ids []string
	for _, raw := range campuses {
		code := strings.ToLower(strings.TrimSpace(raw))
		if code == "" {
			continue
		}
		if code == "all" {
			out := make([]string, len(AllCampusMixesOrder))
			copy(out, AllCampusMixesOrder)
			return out, nil
		}
		mixes, ok := CampusMixes[code]
		if !ok {
			return nil, fmt.Errorf("unknown campus %q (use mu, ga, fs, hn, or all)", raw)
		}
		for _, id := range mixes {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		out := make([]string, len(AllCampusMixesOrder))
		copy(out, AllCampusMixesOrder)
		return out, nil
	}
	return ids, nil
}

// ImageInfo describes image dimensions and format.
type ImageInfo struct {
	Width  int
	Height int
	Format string
}

// InspectImage reads image dimensions without decoding full pixel data.
func InspectImage(r io.Reader) (*ImageInfo, error) {
	cfg, format, err := image.DecodeConfig(r)
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	return &ImageInfo{Width: cfg.Width, Height: cfg.Height, Format: format}, nil
}

// ValidateSlideImage enforces exact TUM NewsSpread slide dimensions (922x1080 or 384x1080).
func ValidateSlideImage(img *ImageInfo) error {
	if img == nil {
		return nil
	}
	if (img.Width == LargeImageWidth || img.Width == SmallImageWidth) && img.Height == SlideImageHeight {
		return nil
	}
	return fmt.Errorf("slide image must be %d×%d or %d×%d pixels (got %d×%d)",
		LargeImageWidth, SlideImageHeight, SmallImageWidth, SlideImageHeight, img.Width, img.Height)
}

// RecommendedMeldungTemplate picks the matching blue Meldung template for an image.
func RecommendedMeldungTemplate(img *ImageInfo) string {
	if img == nil {
		return TemplateMeldungTextOnly
	}
	if img.Width == SmallImageWidth && img.Height == SlideImageHeight {
		return TemplateMeldungSmallImg
	}
	return TemplateMeldungLargeImg
}

// FormatDisplayLink strips URL schemes and trailing slashes for readable Infoscreen display.
func FormatDisplayLink(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	return strings.TrimRight(s, "/")
}

// ValidateDisplayLink enforces short, whitespace-free display links (< 40 characters).
func ValidateDisplayLink(raw string) error {
	link := FormatDisplayLink(raw)
	if link == "" {
		return nil
	}
	if strings.ContainsAny(link, " \t\r\n") {
		return errors.New("display link must not contain whitespace")
	}
	if n := utf8.RuneCountInString(link); n > MaxDisplayLinkRunes {
		return fmt.Errorf("display link must be shorter than 40 characters (got %d)", n)
	}
	return nil
}

// CreateMeldungRequest holds parameters for creating a Slide-Meldung newsitem.
type CreateMeldungRequest struct {
	Title         string
	SlideTitle    string
	Infotext      string
	Link          string
	TemplateID    string
	PictureID     string
	Copyright     string
	CopyrightMode string
	PublishModeID string
	PublishOn     string
	UnpublishOn   string
	Aufbewahrung  string
	AbsenderID    string
	Note          string
	ChannelMixIDs []string
}

// CreatedNewsitem summarizes a newly created NewsSpread item.
type CreatedNewsitem struct {
	ID         int
	Title      string
	EditURL    string
	PreviewURL string
}

// ImageEntry represents a row in /bilder/index.
type ImageEntry struct {
	ID   int
	Name string
}

// NewsitemSummary represents an entry on /newsitems.
type NewsitemSummary struct {
	ID        int
	MandantID string
	Title     string
	EditURL   string
}

// Client talks to tum-news.max-manager.info using session cookies.
type Client struct {
	cfg        Config
	httpClient *http.Client
}

// New creates a new Client with an isolated cookie jar.
func New(cfg Config, httpClient *http.Client) (*Client, error) {
	cfg = cfg.withDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if !cfg.Enabled() {
		return nil, errors.New("TUM_NEWS_USER, TUM_NEWS_PASS, TUM_NEWS_CHANNEL_ID, TUM_NEWS_MANDANT_ID, and TUM_NEWS_ABSENDER_ID must all be set")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: defaultTimeout, Jar: jar}
	if httpClient != nil {
		hc.Transport = httpClient.Transport
		if httpClient.Timeout > 0 {
			hc.Timeout = httpClient.Timeout
		}
		if httpClient.CheckRedirect != nil {
			hc.CheckRedirect = httpClient.CheckRedirect
		}
	}
	return &Client{cfg: cfg, httpClient: hc}, nil
}

// PublishSlide validates req and imgReader, logs in, optionally uploads imgReader, and creates a Slide-Meldung.
func (c *Client) PublishSlide(ctx context.Context, req CreateMeldungRequest, imgFilename string, imgReader io.Reader) (*CreatedNewsitem, error) {
	req.Link = FormatDisplayLink(req.Link)
	if err := ValidateDisplayLink(req.Link); err != nil {
		return nil, err
	}
	var imgBytes []byte
	if imgReader != nil {
		var err error
		imgBytes, err = io.ReadAll(io.LimitReader(imgReader, maxImageBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read slide image: %w", err)
		}
		if len(imgBytes) > maxImageBytes {
			return nil, errors.New("slide image must be 10 MiB or smaller")
		}
		info, err := InspectImage(bytes.NewReader(imgBytes))
		if err != nil {
			return nil, err
		}
		if err := ValidateSlideImage(info); err != nil {
			return nil, err
		}
		if req.TemplateID == "" {
			req.TemplateID = RecommendedMeldungTemplate(info)
		}
	}
	if err := c.Login(ctx); err != nil {
		return nil, err
	}
	if imgBytes != nil {
		picID, err := c.UploadImage(ctx, imgFilename, bytes.NewReader(imgBytes))
		if err != nil {
			return nil, err
		}
		req.PictureID = strconv.Itoa(picID)
	}
	if req.AbsenderID == "" {
		req.AbsenderID = c.cfg.AbsenderID
	}
	return c.CreateMeldung(ctx, req)
}

// Login authenticates against /users/login.
func (c *Client) Login(ctx context.Context) error {
	if !c.cfg.Enabled() {
		return errors.New("TUM_NEWS_USER, TUM_NEWS_PASS, TUM_NEWS_CHANNEL_ID, TUM_NEWS_MANDANT_ID, and TUM_NEWS_ABSENDER_ID are required")
	}
	loginURL := c.cfg.BaseURL + "/users/login"
	body, _, err := c.get(ctx, loginURL)
	if err != nil {
		return err
	}
	pageHTML := string(body)
	fd, err := ParseForm(pageHTML, "")
	if err != nil {
		fd = &FormData{Action: "/users/login", Method: http.MethodPost, Fields: []FormField{{Name: "_method", Value: "POST"}}}
	}
	pwField := cmp.Or(FindPasswordInputName(pageHTML), "data[User][password]")
	fd.Set("data[User][username]", c.cfg.Username)
	fd.Set(pwField, c.cfg.Password)

	postURL := c.resolveURL(fd.Action, "/users/login")
	postBody, finalPath, err := c.postForm(ctx, postURL, loginURL, fd)
	if err != nil {
		return err
	}
	if strings.Contains(finalPath, "/users/login") || strings.Contains(string(postBody), `id="UserLoginForm"`) {
		return fmt.Errorf("login failed: server remained on %s", finalPath)
	}
	return nil
}

// ListImages fetches recently uploaded images from /bilder/index.
func (c *Client) ListImages(ctx context.Context) ([]ImageEntry, error) {
	body, _, err := c.get(ctx, c.cfg.BaseURL+"/bilder/index/limit:100/sort:id/direction:desc")
	if err != nil {
		return nil, err
	}
	return parseImagesTable(string(body)), nil
}

// UploadImage uploads an image stream to /bilder/htmluploadbb/channel:<channelID> and returns its ID.
func (c *Client) UploadImage(ctx context.Context, filename string, r io.Reader) (int, error) {
	prevMaxID := 0
	if before, err := c.ListImages(ctx); err == nil {
		for _, img := range before {
			prevMaxID = max(prevMaxID, img.ID)
		}
	}
	baseName := filepath.Base(cmp.Or(filename, "slide.png"))
	contentType := cmp.Or(mime.TypeByExtension(strings.ToLower(filepath.Ext(baseName))), "application/octet-stream")

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="files[]"; filename=%q`, baseName))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return 0, err
	}
	if _, err := io.Copy(part, r); err != nil {
		return 0, err
	}
	if err := writer.Close(); err != nil {
		return 0, err
	}

	uploadURL := fmt.Sprintf("%s/bilder/htmluploadbb/channel:%s", c.cfg.BaseURL, c.cfg.ChannelID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, &buf)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Referer", fmt.Sprintf("%s/bilder/add/%s", c.cfg.BaseURL, c.cfg.ChannelID))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("POST %s: %w", uploadURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode >= 400 {
		return 0, fmt.Errorf("POST %s returned HTTP %d", uploadURL, resp.StatusCode)
	}
	if id := extractUploadedImageID(respBody); id > 0 {
		return id, nil
	}
	after, err := c.ListImages(ctx)
	if err != nil {
		return 0, fmt.Errorf("resolve uploaded image ID: %w", err)
	}
	wantSlug := slugify(strings.TrimSuffix(baseName, filepath.Ext(baseName)))
	newestID := 0
	for _, img := range after {
		if img.ID <= prevMaxID {
			continue
		}
		newestID = max(newestID, img.ID)
		if wantSlug != "" && strings.Contains(slugify(img.Name), wantSlug) {
			return img.ID, nil
		}
	}
	if newestID > 0 {
		return newestID, nil
	}
	return 0, fmt.Errorf("image upload succeeded (HTTP %d) but image ID was not found", resp.StatusCode)
}

// BuildMeldungForm overlays req onto a base FormData (from #NewsitemAddForm).
func BuildMeldungForm(base *FormData, req CreateMeldungRequest, channelID, mandantID string) *FormData {
	fd := base
	if fd == nil {
		fd = &FormData{Action: "/newsitems/add", Method: http.MethodPost}
	}
	for _, key := range []string{
		"data[Newsitem][templatevarsArray][vinfo]",
		"data[Newsitem][templatevarsArray][vort]",
		"data[Newsitem][templatevarsArray][vverlinkung]",
		"data[Newsitem][templatevarsArray][vtag]",
		"data[Newsitem][templatevarsArray][vwotag]",
		"data[Newsitem][templatevarsArray][vuhr]",
		"data[Newsitem][templatevarsArray][untertitel]",
	} {
		fd.Delete(key)
	}
	if req.TemplateID == "" {
		if req.PictureID != "" {
			req.TemplateID = TemplateMeldungLargeImg
		} else {
			req.TemplateID = TemplateMeldungTextOnly
		}
	}
	req.SlideTitle = cmp.Or(req.SlideTitle, req.Title)
	req.PublishModeID = cmp.Or(req.PublishModeID, PublishModeActive)
	req.CopyrightMode = cmp.Or(req.CopyrightMode, "copyright-white")
	req.Aufbewahrung = cmp.Or(req.Aufbewahrung, "99999")

	fd.Set("_method", "POST")
	fd.Set("data[Newsitem][channel_id]", channelID)
	fd.Set("data[Newsitem][mandant_id]", mandantID)
	fd.Set("data[Newsitem][newsmode_id]", "23")
	fd.Set("data[Newsitem][title]", req.Title)
	fd.Set("data[Newsitem][template_id]", req.TemplateID)
	fd.Set("data[Newsitem][template_id_slide]", req.TemplateID)
	fd.Set("data[Newsitem][templatevarsArray][name]", req.SlideTitle)
	fd.Set("data[Newsitem][templatevarsArray][infotext]", req.Infotext)
	fd.Set("data[Newsitem][templatevarsArray][verlinkung]", req.Link)
	fd.Set("data[Newsitem][templatevarsArray][bild]", "")
	fd.Set("data[Newsitem][templatevarsArray][options][CopyrightEinblendung]", req.CopyrightMode)
	fd.Set("data[Newsitem][teaserpicture_id]", req.PictureID)
	fd.Set("data[Newsitem][video_id]", "")
	fd.Set("data[Newsitem][copyright]", req.Copyright)
	fd.Set("data[Newsitem][publishmode_id]", req.PublishModeID)
	fd.Set("data[Newsitem][publishon]", req.PublishOn)
	fd.Set("data[Newsitem][unpublishon]", req.UnpublishOn)
	fd.Set("data[Newsitem][aufbewahrung_tage]", req.Aufbewahrung)
	if req.AbsenderID != "" {
		fd.Set("data[Newsitem][absender_id]", req.AbsenderID)
	}
	fd.Set("data[Newsitem][notiz]", req.Note)
	if len(req.ChannelMixIDs) > 0 {
		fd.ReplaceAll("data[Channelmixes][Channelmixes][]", req.ChannelMixIDs...)
	}
	return fd
}

// CreateMeldung fetches #NewsitemAddForm defaults, overlays req, and submits POST /newsitems/add.
func (c *Client) CreateMeldung(ctx context.Context, req CreateMeldungRequest) (*CreatedNewsitem, error) {
	req.Link = FormatDisplayLink(req.Link)
	if err := ValidateDisplayLink(req.Link); err != nil {
		return nil, err
	}
	prevMaxID := 0
	if before, err := c.ListNewsitems(ctx); err == nil {
		for _, item := range before {
			prevMaxID = max(prevMaxID, item.ID)
		}
	}
	addURL := fmt.Sprintf("%s/newsitems/add/%s/clear:1", c.cfg.BaseURL, c.cfg.ChannelID)
	if req.PictureID != "" {
		addURL = fmt.Sprintf("%s/newsitems/add/%s/return:/usepic:%s/tab:1", c.cfg.BaseURL, c.cfg.ChannelID, url.PathEscape(req.PictureID))
	}
	addHTML, _, err := c.get(ctx, addURL)
	if err != nil {
		return nil, err
	}
	baseForm, err := ParseForm(string(addHTML), "NewsitemAddForm")
	if err != nil {
		return nil, fmt.Errorf("parse #NewsitemAddForm: %w", err)
	}
	if req.AbsenderID == "" {
		req.AbsenderID = c.cfg.AbsenderID
	}
	fd := BuildMeldungForm(baseForm, req, c.cfg.ChannelID, c.cfg.MandantID)
	postBody, finalPath, err := c.postForm(ctx, c.resolveURL(fd.Action, "/newsitems/add"), addURL, fd)
	if err != nil {
		return nil, err
	}
	if strings.Contains(finalPath, "/users/login") {
		return nil, errors.New("session expired (redirected to /users/login)")
	}
	if strings.Contains(string(postBody), `id="NewsitemAddForm"`) && strings.Contains(finalPath, "/newsitems/add") {
		return nil, errors.New("server re-rendered #NewsitemAddForm instead of saving")
	}

	created := &CreatedNewsitem{Title: req.Title}
	items := parseNewsitemsList(string(postBody))
	if len(items) == 0 {
		if refreshed, listErr := c.ListNewsitems(ctx); listErr == nil {
			items = refreshed
		}
	}
	for _, item := range items {
		if item.ID > prevMaxID && item.ID > created.ID {
			created.ID = item.ID
		}
	}
	if created.ID > 0 {
		created.EditURL = fmt.Sprintf("%s/newsitems/editsameorganisation/%d/%s", c.cfg.BaseURL, created.ID, c.cfg.MandantID)
		created.PreviewURL = fmt.Sprintf("%s/newsitems/view/%d/scale:0.3500/preview:1", c.cfg.BaseURL, created.ID)
	}
	return created, nil
}

// ListNewsitems fetches the current items on /newsitems.
func (c *Client) ListNewsitems(ctx context.Context) ([]NewsitemSummary, error) {
	body, _, err := c.get(ctx, c.cfg.BaseURL+"/newsitems")
	if err != nil {
		return nil, err
	}
	items := parseNewsitemsList(string(body))
	for i := range items {
		items[i].EditURL = fmt.Sprintf("%s/newsitems/editsameorganisation/%d/%s", c.cfg.BaseURL, items[i].ID, items[i].MandantID)
	}
	return items, nil
}

func (c *Client) get(ctx context.Context, target string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("GET %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("GET %s returned HTTP %d", target, resp.StatusCode)
	}
	finalPath := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalPath = resp.Request.URL.Path
	}
	return body, finalPath, nil
}

func (c *Client) postForm(ctx context.Context, target, referer string, fd *FormData) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(fd.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", referer)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("POST %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("POST %s returned HTTP %d", target, resp.StatusCode)
	}
	finalPath := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalPath = resp.Request.URL.Path
	}
	return body, finalPath, nil
}

func (c *Client) resolveURL(action, fallback string) string {
	if action == "" {
		return c.cfg.BaseURL + fallback
	}
	if strings.HasPrefix(action, "http://") || strings.HasPrefix(action, "https://") {
		return action
	}
	if !strings.HasPrefix(action, "/") {
		action = "/" + action
	}
	return c.cfg.BaseURL + action
}

var (
	reTableRow      = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr>`)
	reEditBildID    = regexp.MustCompile(`href="/bilder/editown/(\d+)"`)
	reTableCell     = regexp.MustCompile(`(?is)<td\b[^>]*>(.*?)</td>`)
	reHTMLTag       = regexp.MustCompile(`(?s)<[^>]+>`)
	reNonAlphaNum   = regexp.MustCompile(`[^a-z0-9]+`)
	reEditNewsID    = regexp.MustCompile(`href="/newsitems/editsameorganisation/(\d+)/(\d+)"`)
	reAnyBildIDJSON = regexp.MustCompile(`"(?:id|bild_id|picture_id)"\s*:\s*"?(\d+)"?`)
)

func parseImagesTable(rawHTML string) []ImageEntry {
	var out []ImageEntry
	for _, row := range reTableRow.FindAllStringSubmatch(rawHTML, -1) {
		m := reEditBildID.FindStringSubmatch(row[1])
		if m == nil {
			continue
		}
		id, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		entry := ImageEntry{ID: id}
		if cells := reTableCell.FindAllStringSubmatch(row[1], -1); len(cells) >= 3 {
			entry.Name = stripTags(cells[2][1])
		}
		out = append(out, entry)
	}
	return out
}

func parseNewsitemsList(rawHTML string) []NewsitemSummary {
	seen := make(map[int]bool)
	var out []NewsitemSummary
	for _, row := range reTableRow.FindAllStringSubmatch(rawHTML, -1) {
		m := reEditNewsID.FindStringSubmatch(row[1])
		if m == nil {
			continue
		}
		id, err := strconv.Atoi(m[1])
		if err != nil || seen[id] {
			continue
		}
		seen[id] = true
		title := ""
		for _, cell := range reTableCell.FindAllStringSubmatch(row[1], -1) {
			txt := stripTags(cell[1])
			if len(txt) > 2 && !strings.HasPrefix(txt, "FACHS") && txt != strconv.Itoa(id) {
				title = txt
				break
			}
		}
		out = append(out, NewsitemSummary{ID: id, MandantID: m[2], Title: title})
	}
	return out
}

func extractUploadedImageID(body []byte) int {
	var parsed any
	if err := json.Unmarshal(body, &parsed); err == nil {
		if id := findIDInJSON(parsed); id > 0 {
			return id
		}
	}
	for _, re := range []*regexp.Regexp{reEditBildID, reAnyBildIDJSON} {
		if m := re.FindSubmatch(body); m != nil {
			if id, err := strconv.Atoi(string(m[1])); err == nil && id > 0 {
				return id
			}
		}
	}
	return 0
}

func findIDInJSON(v any) int {
	switch val := v.(type) {
	case map[string]any:
		for _, key := range []string{"id", "bild_id", "picture_id"} {
			if raw, ok := val[key]; ok {
				switch n := raw.(type) {
				case float64:
					if int(n) > 0 {
						return int(n)
					}
				case string:
					if id, err := strconv.Atoi(n); err == nil && id > 0 {
						return id
					}
				}
			}
		}
		for _, child := range val {
			if id := findIDInJSON(child); id > 0 {
				return id
			}
		}
	case []any:
		for _, child := range val {
			if id := findIDInJSON(child); id > 0 {
				return id
			}
		}
	}
	return 0
}

func stripTags(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(reHTMLTag.ReplaceAllString(s, " "))), " ")
}

func slugify(s string) string {
	r := strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss")
	return strings.Trim(reNonAlphaNum.ReplaceAllString(r.Replace(strings.ToLower(s)), "_"), "_")
}
