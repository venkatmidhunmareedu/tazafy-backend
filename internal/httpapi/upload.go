package httpapi

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/service"
)

// MaxImageBytes is the per-photo upload limit.
const MaxImageBytes = 5 << 20

var (
	imageExt       = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}
	uploadNameRe   = regexp.MustCompile(`^[0-9a-f-]{36}\.(jpg|png|webp)$`)
	errImageTooBig = &service.Error{Status: http.StatusRequestEntityTooLarge, Code: "image_too_large", Message: "The photo must be 5 MB or smaller."}
	errImageType   = &service.Error{Status: http.StatusUnprocessableEntity, Code: "unsupported_image", Message: "The photo must be a JPEG, PNG or WebP image."}
	errNoUploads   = &service.Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "Photo upload is not set up on this server."}
)

// uploadProductImage stores one photo (multipart field "file") and returns its public URL for use as a product image_url.
func (a *API) uploadProductImage(w http.ResponseWriter, r *http.Request) {
	if a.uploadDir == "" {
		writeErr(w, errNoUploads)
		return
	}
	// Phones on slow links need longer than the server-wide read timeout.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(60 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, MaxImageBytes+64<<10) // the photo plus multipart framing
	file, _, err := r.FormFile("file")
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, errImageTooBig)
			return
		}
		writeErr(w, bad("invalid_upload", "Send the photo as multipart form field \"file\"."))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxImageBytes+1))
	if err != nil {
		writeErr(w, errImageTooBig) // the body limit cut the read short
		return
	}
	if len(data) > MaxImageBytes {
		writeErr(w, errImageTooBig)
		return
	}
	ext, ok := imageExt[http.DetectContentType(data)] // sniffed from the bytes, never trusted from the client
	if !ok {
		writeErr(w, errImageType)
		return
	}
	name := uuid.NewString() + ext
	if err := os.MkdirAll(a.uploadDir, 0o755); err != nil {
		writeErr(w, err)
		return
	}
	if err := os.WriteFile(filepath.Join(a.uploadDir, name), data, 0o644); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"url": a.baseURL(r) + "/uploads/" + name})
}

func (a *API) baseURL(r *http.Request) string {
	if a.publicURL != "" {
		return a.publicURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); a.trustProxy && (p == "http" || p == "https") {
		scheme = p
	}
	return scheme + "://" + r.Host
}

// serveUpload serves a stored photo. Names are random and never reused, so clients may cache forever.
func (a *API) serveUpload(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if a.uploadDir == "" || !uploadNameRe.MatchString(name) {
		writeErr(w, errNotFound)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, filepath.Join(a.uploadDir, name))
}
