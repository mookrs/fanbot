package jandanpic

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/mookrs/fanbot/internal/jandan"
)

const (
	// MaxStaticPhotoBytes is Fanfou's size limit for JPEG/PNG Photo uploads (4 MiB).
	MaxStaticPhotoBytes = 4 << 20
	// MaxGIFPhotoBytes is Fanfou's size limit for GIF Photo uploads (3 MiB).
	MaxGIFPhotoBytes = 3 << 20
)

// DownloadedPicture is the result of downloading a Picture for publishing.
// When LinkOnly is true, FallbackURL is sent as a text-only Status.
// When LinkOnly is false and FallbackURL is non-empty (e.g. an oversized GIF whose /mw600/
// thumbnail is a static preview), the Photo is uploaded with FallbackURL appended to the Status.
type DownloadedPicture struct {
	Data        []byte
	Filename    string
	ContentType string
	FallbackURL string
	LinkOnly    bool
}

// PictureDownloader downloads a Picture and decides whether it can be uploaded as a Photo or must fall back to a URL.
type PictureDownloader interface {
	Download(ctx context.Context, rawURL string) (DownloadedPicture, error)
}

// HTTPPictureDownloader downloads Pictures over HTTP, preferring /large/ and falling back to /mw600/ or link-only.
type HTTPPictureDownloader struct {
	httpClient *http.Client
	userAgent  string
}

// NewHTTPPictureDownloader creates an HTTPPictureDownloader.
func NewHTTPPictureDownloader(hc *http.Client, userAgent string) *HTTPPictureDownloader {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if userAgent == "" {
		userAgent = jandan.DefaultUserAgent
	}
	return &HTTPPictureDownloader{
		httpClient: hc,
		userAgent:  userAgent,
	}
}

type downloadOutcome int

const (
	outcomeAccepted downloadOutcome = iota
	outcomeOversized
	outcomeUnsupported
	outcomeNotFound
)

// Download tries /large/ first; on oversize (or 404 when a /mw600/ variant exists),
// it falls back to /mw600/. For an oversized GIF, /mw600/ thumbnails are static previews,
// so FallbackURL is populated with the /large/ URL to attach alongside the preview Photo.
// If still oversized or unsupported MIME, it returns LinkOnly=true.
func (d *HTTPPictureDownloader) Download(ctx context.Context, rawURL string) (DownloadedPicture, error) {
	largeURL := jandan.LargePictureURL(rawURL)
	mediumURL := jandan.MediumPictureURL(rawURL)

	res, outcome, err := d.downloadCandidate(ctx, largeURL)
	if err != nil {
		return DownloadedPicture{}, err
	}
	switch outcome {
	case outcomeAccepted:
		return res, nil
	case outcomeUnsupported:
		return DownloadedPicture{
			LinkOnly:    true,
			FallbackURL: largeURL,
			ContentType: res.ContentType,
		}, nil
	case outcomeOversized, outcomeNotFound:
		if mediumURL != largeURL {
			medRes, medOutcome, medErr := d.downloadCandidate(ctx, mediumURL)
			if medErr != nil {
				return DownloadedPicture{}, medErr
			}
			switch medOutcome {
			case outcomeAccepted:
				if outcome == outcomeOversized && res.ContentType == "image/gif" {
					medRes.FallbackURL = largeURL
				}
				return medRes, nil
			case outcomeOversized, outcomeUnsupported:
				fallback := largeURL
				if outcome == outcomeNotFound {
					fallback = mediumURL
				}
				return DownloadedPicture{
					LinkOnly:    true,
					FallbackURL: fallback,
					ContentType: medRes.ContentType,
				}, nil
			case outcomeNotFound:
				if outcome == outcomeOversized {
					return DownloadedPicture{
						LinkOnly:    true,
						FallbackURL: largeURL,
						ContentType: res.ContentType,
					}, nil
				}
				return DownloadedPicture{}, fmt.Errorf("download picture %s: status 404", largeURL)
			}
		}
		if outcome == outcomeNotFound {
			return DownloadedPicture{}, fmt.Errorf("download picture %s: status 404", largeURL)
		}
		return DownloadedPicture{
			LinkOnly:    true,
			FallbackURL: largeURL,
			ContentType: res.ContentType,
		}, nil
	default:
		return DownloadedPicture{LinkOnly: true, FallbackURL: largeURL}, nil
	}
}

func (d *HTTPPictureDownloader) downloadCandidate(ctx context.Context, targetURL string) (DownloadedPicture, downloadOutcome, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return DownloadedPicture{}, outcomeUnsupported, fmt.Errorf("build picture request %s: %w", targetURL, err)
	}
	req.Header.Set("User-Agent", d.userAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return DownloadedPicture{}, outcomeUnsupported, fmt.Errorf("download picture %s: %w", targetURL, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		return DownloadedPicture{}, outcomeNotFound, nil
	}
	if resp.StatusCode != http.StatusOK {
		return DownloadedPicture{}, outcomeUnsupported, fmt.Errorf("download picture %s: unexpected status %d", targetURL, resp.StatusCode)
	}

	mediaType := parseMediaType(resp.Header.Get("Content-Type"))
	var prefix []byte
	if mediaType == "" || mediaType == "application/octet-stream" {
		buf := make([]byte, 512)
		n, readErr := io.ReadFull(resp.Body, buf)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return DownloadedPicture{}, outcomeUnsupported, fmt.Errorf("sniff picture %s: %w", targetURL, readErr)
		}
		prefix = buf[:n]
		mediaType = parseMediaType(http.DetectContentType(prefix))
	}

	maxBytes, supported := maxBytesForMIME(mediaType)
	if !supported {
		return DownloadedPicture{ContentType: mediaType}, outcomeUnsupported, nil
	}

	if resp.ContentLength > maxBytes {
		return DownloadedPicture{ContentType: mediaType}, outcomeOversized, nil
	}

	remainingLimit := maxBytes - int64(len(prefix)) + 1
	rest, err := io.ReadAll(io.LimitReader(resp.Body, remainingLimit))
	if err != nil {
		return DownloadedPicture{}, outcomeUnsupported, fmt.Errorf("read picture %s: %w", targetURL, err)
	}

	data := rest
	if len(prefix) > 0 {
		data = make([]byte, 0, len(prefix)+len(rest))
		data = append(data, prefix...)
		data = append(data, rest...)
	}
	if int64(len(data)) > maxBytes {
		return DownloadedPicture{ContentType: mediaType}, outcomeOversized, nil
	}

	return DownloadedPicture{
		Data:        data,
		Filename:    filenameFromURL(targetURL, mediaType),
		ContentType: mediaType,
	}, outcomeAccepted, nil
}

func parseMediaType(raw string) string {
	if raw == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return strings.ToLower(mt)
}

func maxBytesForMIME(mediaType string) (int64, bool) {
	switch mediaType {
	case "image/jpeg", "image/jpg", "image/png":
		return MaxStaticPhotoBytes, true
	case "image/gif":
		return MaxGIFPhotoBytes, true
	default:
		return 0, false
	}
}

func filenameFromURL(rawURL, mediaType string) string {
	if u, err := url.Parse(rawURL); err == nil {
		base := path.Base(u.Path)
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	switch mediaType {
	case "image/png":
		return "photo.png"
	case "image/gif":
		return "photo.gif"
	default:
		return "photo.jpg"
	}
}
