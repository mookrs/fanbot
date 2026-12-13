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
	// MaxStaticImageBytes is Fanfou's size limit for JPEG/PNG photo uploads (4 MiB).
	MaxStaticImageBytes = 4 << 20
	// MaxGIFImageBytes is Fanfou's size limit for GIF photo uploads (2 MiB).
	MaxGIFImageBytes = 2 << 20

	defaultImageUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// FetchedImage is the result of fetching a Picture for publishing.
type FetchedImage struct {
	Data        []byte
	Filename    string
	ContentType string
	FallbackURL string
	LinkOnly    bool
}

// ImageFetcher downloads a Picture and decides whether it can be uploaded or must fall back to a URL.
type ImageFetcher interface {
	Fetch(ctx context.Context, rawURL string) (FetchedImage, error)
}

// HTTPImageFetcher fetches Pictures over HTTP, preferring /large/ and falling back to /mw600/ or link-only.
type HTTPImageFetcher struct {
	httpClient *http.Client
	userAgent  string
}

// NewHTTPImageFetcher creates an HTTPImageFetcher. If hc is nil, a default client with a 30s timeout is used.
func NewHTTPImageFetcher(hc *http.Client) *HTTPImageFetcher {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &HTTPImageFetcher{
		httpClient: hc,
		userAgent:  defaultImageUserAgent,
	}
}

type fetchOutcome int

const (
	outcomeAccepted fetchOutcome = iota
	outcomeOversized
	outcomeUnsupported
	outcomeNotFound
)

// Fetch tries /large/ first; on oversize (or 404 when a /mw600/ variant exists),
// it falls back to /mw600/. If still oversized or unsupported MIME, it returns LinkOnly=true.
func (f *HTTPImageFetcher) Fetch(ctx context.Context, rawURL string) (FetchedImage, error) {
	largeURL := jandan.LargeImageURL(rawURL)
	mediumURL := jandan.MediumImageURL(rawURL)

	res, outcome, err := f.fetchCandidate(ctx, largeURL)
	if err != nil {
		return FetchedImage{}, err
	}
	switch outcome {
	case outcomeAccepted:
		return res, nil
	case outcomeUnsupported:
		return FetchedImage{
			LinkOnly:    true,
			FallbackURL: largeURL,
			ContentType: res.ContentType,
		}, nil
	case outcomeOversized, outcomeNotFound:
		if mediumURL != largeURL {
			medRes, medOutcome, medErr := f.fetchCandidate(ctx, mediumURL)
			if medErr != nil {
				return FetchedImage{}, medErr
			}
			switch medOutcome {
			case outcomeAccepted:
				return medRes, nil
			case outcomeOversized, outcomeUnsupported:
				return FetchedImage{
					LinkOnly:    true,
					FallbackURL: largeURL,
					ContentType: medRes.ContentType,
				}, nil
			case outcomeNotFound:
				return FetchedImage{}, fmt.Errorf("fetch image %s: status 404", largeURL)
			}
		}
		if outcome == outcomeNotFound {
			return FetchedImage{}, fmt.Errorf("fetch image %s: status 404", largeURL)
		}
		return FetchedImage{
			LinkOnly:    true,
			FallbackURL: largeURL,
			ContentType: res.ContentType,
		}, nil
	default:
		return FetchedImage{LinkOnly: true, FallbackURL: largeURL}, nil
	}
}

func (f *HTTPImageFetcher) fetchCandidate(ctx context.Context, targetURL string) (FetchedImage, fetchOutcome, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return FetchedImage{}, outcomeUnsupported, fmt.Errorf("build image request %s: %w", targetURL, err)
	}
	req.Header.Set("User-Agent", f.userAgent)

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return FetchedImage{}, outcomeUnsupported, fmt.Errorf("fetch image %s: %w", targetURL, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, resp.Body)
		return FetchedImage{}, outcomeNotFound, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return FetchedImage{}, outcomeUnsupported, fmt.Errorf("fetch image %s: unexpected status %d", targetURL, resp.StatusCode)
	}

	mediaType := parseMediaType(resp.Header.Get("Content-Type"))
	var prefix []byte
	if mediaType == "" || mediaType == "application/octet-stream" {
		buf := make([]byte, 512)
		n, readErr := io.ReadFull(resp.Body, buf)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return FetchedImage{}, outcomeUnsupported, fmt.Errorf("sniff image %s: %w", targetURL, readErr)
		}
		prefix = buf[:n]
		mediaType = parseMediaType(http.DetectContentType(prefix))
	}

	maxBytes, supported := maxBytesForMIME(mediaType)
	if !supported {
		return FetchedImage{ContentType: mediaType}, outcomeUnsupported, nil
	}

	if resp.ContentLength > maxBytes {
		return FetchedImage{ContentType: mediaType}, outcomeOversized, nil
	}

	remainingLimit := maxBytes - int64(len(prefix)) + 1
	rest, err := io.ReadAll(io.LimitReader(resp.Body, remainingLimit))
	if err != nil {
		return FetchedImage{}, outcomeUnsupported, fmt.Errorf("read image %s: %w", targetURL, err)
	}

	data := rest
	if len(prefix) > 0 {
		data = make([]byte, 0, len(prefix)+len(rest))
		data = append(data, prefix...)
		data = append(data, rest...)
	}
	if int64(len(data)) > maxBytes {
		return FetchedImage{ContentType: mediaType}, outcomeOversized, nil
	}

	return FetchedImage{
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
		return MaxStaticImageBytes, true
	case "image/gif":
		return MaxGIFImageBytes, true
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
