package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // decoders for uploaded event images
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"github.com/TUM-Dev/Campus-Backend/server/backend/cron"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/disintegration/imaging"
	"github.com/guregu/null"
	_ "golang.org/x/image/webp"
	"gorm.io/gorm"
)

// Images upload as soon as they are chosen, so they survive previews and
// validation errors.
const (
	eventImageUploadLimit = 6 << 20
	maxEventImageBytes    = 5 << 20
	// bounds the memory of a decode; the editor scales photos down to fit
	maxEventImagePixels = 2560 * 2560
	// NavigaTUM renders map markers from a 256 px crop.
	minEventImageSide = 256
	eventImageMaxSide = 1920
	eventThumbSide    = 512
	eventImageName    = "image.jpg"
)

// errEventImage messages are shown to the uploader.
type errEventImage string

func (e errEventImage) Error() string { return string(e) }

type eventImageUpload struct {
	Image  string `json:"image"`
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

func (s *server) uploadEventImage(w http.ResponseWriter, r *http.Request, _ model.AdminSession) {
	writeJSON := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	file, _, err := r.FormFile("image")
	if err != nil {
		writeJSON(http.StatusBadRequest, map[string]string{"error": "Choose an image to upload."})
		return
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxEventImageBytes+1))
	if err != nil {
		s.internalError(w, err)
		return
	}
	upload, err := storeEventImage(r.Context(), s.db, raw)
	var userErr errEventImage
	switch {
	case errors.As(err, &userErr):
		writeJSON(http.StatusBadRequest, map[string]string{"error": userErr.Error()})
	case err != nil:
		s.internalError(w, err)
	default:
		writeJSON(http.StatusCreated, upload)
	}
}

func (s *server) clubUploadEventImage(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	if _, _, ok := s.resolveClub(w, r, session); ok {
		s.uploadEventImage(w, r, session)
	}
}

// storeEventImage re-encodes the upload as a JPEG without metadata, so photo
// locations and other EXIF data are never published.
func storeEventImage(ctx context.Context, db *gorm.DB, raw []byte) (eventImageUpload, error) {
	if len(raw) > maxEventImageBytes {
		return eventImageUpload{}, errEventImage(fmt.Sprintf("Choose an image of at most %d MB.", maxEventImageBytes>>20))
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return eventImageUpload{}, errEventImage("Choose a JPEG, PNG, GIF or WebP image.")
	}
	if config.Width*config.Height > maxEventImagePixels {
		return eventImageUpload{}, errEventImage("Choose an image of at most 2560 × 2560 pixels.")
	}
	img, err := imaging.Decode(bytes.NewReader(raw), imaging.AutoOrientation(true))
	if err != nil {
		return eventImageUpload{}, errEventImage("The image could not be read. Choose another file.")
	}
	bounds := img.Bounds()
	if min(bounds.Dx(), bounds.Dy()) < minEventImageSide {
		return eventImageUpload{}, errEventImage(fmt.Sprintf(
			"Choose an image at least %d pixels on its shorter side; this one is %d × %d.", minEventImageSide, bounds.Dx(), bounds.Dy()))
	}
	if max(bounds.Dx(), bounds.Dy()) > eventImageMaxSide {
		img = imaging.Fit(img, eventImageMaxSide, eventImageMaxSide, imaging.Lanczos)
	}
	// JPEG has no transparency, so transparent areas turn white instead of black.
	flat := imaging.New(img.Bounds().Dx(), img.Bounds().Dy(), color.White)
	flat = imaging.Overlay(flat, img, image.Point{}, 1)

	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return eventImageUpload{}, err
	}
	dir := "events/" + hex.EncodeToString(token) + "/"
	if err := writeEventImage(path.Join(dir, eventImageName), flat); err != nil {
		return eventImageUpload{}, err
	}
	// Downloaded rows without a URL are not touched by the file download job.
	if err := db.WithContext(ctx).Create(&model.File{Name: eventImageName, Path: dir, Downloaded: null.BoolFrom(true)}).Error; err != nil {
		return eventImageUpload{}, err
	}
	return eventImageUpload{
		Image: dir + eventImageName, URL: "/files/" + dir + eventImageName,
		Width: flat.Bounds().Dx(), Height: flat.Bounds().Dy(),
	}, nil
}

func writeEventImage(name string, img image.Image) error {
	full := filepath.Join(cron.StorageDir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	// Write to a temporary name first, so a half-written file is never served.
	tmp := full + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	encodeErr := imaging.Encode(out, img, imaging.JPEG, imaging.JPEGQuality(85))
	if err := errors.Join(encodeErr, out.Close()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, full)
}

// ensureEventThumbnail writes the square crop for focus next to the image.
// Thumbnails are named by focus and never rewritten, so a pending edit with a
// new crop cannot change the live event's thumbnail.
func ensureEventThumbnail(file *model.File, focus int64) error {
	name := path.Join(file.Path, model.EventThumbnailName(focus))
	if _, err := os.Stat(filepath.Join(cron.StorageDir, filepath.FromSlash(name))); err == nil {
		return nil
	}
	img, err := openEventImage(file)
	if err != nil {
		return err
	}
	crop := cropAtFocus(img, 1, 1, focus)
	if crop.Bounds().Dx() > eventThumbSide {
		crop = imaging.Resize(crop, eventThumbSide, eventThumbSide, imaging.Lanczos)
	}
	return writeEventImage(name, crop)
}

func openEventImage(file *model.File) (image.Image, error) {
	return imaging.Open(filepath.Join(cron.StorageDir, filepath.FromSlash(file.Path+file.Name)))
}

// cropAtFocus cuts the largest ratioW:ratioH area out of img. focus places it
// along the side that is too long, like the frame in event_image.js.
func cropAtFocus(img image.Image, ratioW, ratioH int, focus int64) *image.NRGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	size := image.Pt(min(w, h*ratioW/ratioH), min(h, w*ratioH/ratioW))
	offset := image.Pt(
		int(int64(w-size.X)*focus/model.EventImageFocusMax),
		int(int64(h-size.Y)*focus/model.EventImageFocusMax),
	)
	return imaging.Crop(img, image.Rectangle{Min: offset, Max: offset.Add(size)})
}

// eventSlideImage cuts the event image to the exact size of an Infoscreen
// slide. Small images are scaled up, because NewsSpread accepts no other size.
func eventSlideImage(file *model.File, width, height int, focus int64) (io.Reader, error) {
	img, err := openEventImage(file)
	if err != nil {
		return nil, err
	}
	slide := imaging.Resize(cropAtFocus(img, width, height, focus), width, height, imaging.Lanczos)
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, slide, imaging.JPEG, imaging.JPEGQuality(90)); err != nil {
		return nil, err
	}
	return &buf, nil
}

// ImageSrc is the URL of Image on the dashboard hosts.
func (input eventInput) ImageSrc() string {
	if input.Image == "" {
		return ""
	}
	return (&url.URL{Path: "/files/" + input.Image}).String()
}

func (input eventInput) eventImageFields() (author null.String, focus null.Int, err error) {
	if input.Image == "" {
		return author, focus, nil
	}
	if input.ImageAuthor == "" {
		return author, focus, errors.New("credit the author of the image, for example the club or photographer")
	}
	if utf8.RuneCountInString(input.ImageAuthor) > 255 {
		return author, focus, errors.New("shorten the image credit to 255 characters or fewer")
	}
	value, ok := parseImageFocus(input.ImageFocus)
	if !ok {
		return author, focus, errors.New("choose the map marker crop again")
	}
	return null.StringFrom(input.ImageAuthor), null.IntFrom(int64(value)), nil
}

// parseImageFocus reads a crop slider. A missing value centres the crop.
func parseImageFocus(raw string) (focus int, ok bool) {
	if raw == "" {
		return model.EventImageFocusMax / 2, true
	}
	focus, err := strconv.Atoi(raw)
	return focus, err == nil && focus >= 0 && focus <= model.EventImageFocusMax
}

func imageReference(file *model.File) string {
	if file == nil {
		return ""
	}
	return file.Path + file.Name
}

var errEventImageMissing = errors.New("upload the image again")

// resolveEventImage finds the file row of the submitted image: the event's
// current image or a new upload, never another stored file.
func resolveEventImage(tx *gorm.DB, input eventInput, current *model.File) (*model.File, error) {
	if input.Image == "" {
		return nil, nil
	}
	if current != nil && input.Image == imageReference(current) {
		return current, nil
	}
	dir, name := path.Split(input.Image)
	if !model.EventImageDir.MatchString(dir) || name != eventImageName {
		return nil, errEventImageMissing
	}
	var file model.File
	err := tx.Where("path = ? AND name = ?", dir, name).First(&file).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errEventImageMissing
	}
	return &file, err
}

// attachEventImage points event at the submitted image and writes its
// thumbnail. Writes must omit associations, since event.File is set.
func attachEventImage(tx *gorm.DB, input eventInput, current *model.File, event *model.Event) error {
	file, err := resolveEventImage(tx, input, current)
	if err != nil {
		return err
	}
	event.File, event.FileID = file, null.Int{}
	if file == nil {
		return nil
	}
	event.FileID = null.IntFrom(file.File)
	if event.Thumbnail() != nil {
		return ensureEventThumbnail(file, event.ImageFocus.Int64)
	}
	return nil
}
