package jandan

import (
	"net/url"
	"strings"
)

var sizePathSegments = []string{
	"/mw600/",
	"/mw1024/",
	"/large/",
	"/thumb180/",
	"/orj360/",
	"/bmiddle/",
}

// NormalizePictureURL produces a canonical deduplication key for a Jandan Picture URL.
// It normalizes scheme to https, strips fragments, and unifies known CDN size segments.
func NormalizePictureURL(raw string) string {
	return rewritePictureSize(raw, "/large/")
}

// LargePictureURL returns the full-resolution URL variant when a known CDN size segment is present.
func LargePictureURL(raw string) string {
	return rewritePictureSize(raw, "/large/")
}

// MediumPictureURL returns the mw600 URL variant when a known CDN size segment is present.
func MediumPictureURL(raw string) string {
	return rewritePictureSize(raw, "/mw600/")
}

func ensureHTTPS(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.Scheme == "http" {
		u.Scheme = "https"
	}
	u.Fragment = ""
	return u.String()
}

func rewritePictureSize(raw, targetSegment string) string {
	normalized := ensureHTTPS(raw)
	if normalized == "" {
		return ""
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return normalized
	}
	for _, seg := range sizePathSegments {
		if strings.Contains(u.Path, seg) {
			u.Path = strings.Replace(u.Path, seg, targetSegment, 1)
			break
		}
	}
	return u.String()
}
