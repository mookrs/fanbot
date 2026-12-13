// Package jandan fetches and parses Jandan pic entries.
package jandan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	defaultBaseURL   = "https://jandan.net"
	defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxPageBytes     = 10 << 20 // 10 MiB
	maxResolveDepth  = 16
)

var sizePathSegments = []string{
	"/mw600/",
	"/mw1024/",
	"/large/",
	"/thumb180/",
	"/orj360/",
	"/bmiddle/",
}

// Entry represents a single post in the Jandan pic section.
type Entry struct {
	ID        int64
	Author    string
	Text      string
	OO        int
	XX        int
	PostedAt  time.Time
	ImageURLs []string
}

// Page represents one paginated response from Jandan pic.
type Page struct {
	CurrentPage int
	TotalPages  int
	Entries     []Entry
}

// Source fetches pages of Jandan pic entries.
// A page <= 0 requests the latest page (/pic).
type Source interface {
	FetchPage(ctx context.Context, page int) (Page, error)
}

// Scraper fetches Jandan pic pages over HTTP and parses the Nuxt SSR payload.
type Scraper struct {
	baseURL    string
	httpClient *http.Client
	userAgent  string
}

// ScraperOption configures a Scraper.
type ScraperOption func(*Scraper)

// WithBaseURL overrides the Jandan origin URL.
func WithBaseURL(rawURL string) ScraperOption {
	return func(s *Scraper) {
		if trimmed := strings.TrimRight(rawURL, "/"); trimmed != "" {
			s.baseURL = trimmed
		}
	}
}

// WithHTTPClient sets the HTTP client used for requests.
func WithHTTPClient(hc *http.Client) ScraperOption {
	return func(s *Scraper) {
		if hc != nil {
			s.httpClient = hc
		}
	}
}

// WithUserAgent sets the User-Agent header sent to Jandan.
func WithUserAgent(ua string) ScraperOption {
	return func(s *Scraper) {
		if ua != "" {
			s.userAgent = ua
		}
	}
}

// NewScraper constructs a Scraper with sensible defaults.
func NewScraper(opts ...ScraperOption) *Scraper {
	s := &Scraper{
		baseURL:    defaultBaseURL,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		userAgent:  defaultUserAgent,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// FetchPage retrieves and parses a Jandan pic page.
// Passing page <= 0 fetches the latest page (/pic); otherwise /pic/page/{page}.
func (s *Scraper) FetchPage(ctx context.Context, page int) (Page, error) {
	targetURL := s.baseURL + "/pic"
	if page > 0 {
		targetURL = fmt.Sprintf("%s/pic/page/%d", s.baseURL, page)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return Page{}, fmt.Errorf("build jandan request: %w", err)
	}
	req.Header.Set("User-Agent", s.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return Page{}, fmt.Errorf("fetch jandan page %s: %w", targetURL, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return Page{}, fmt.Errorf("fetch jandan page %s: unexpected status %d", targetURL, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		return Page{}, fmt.Errorf("read jandan page %s: %w", targetURL, err)
	}

	rawPayload, err := extractNuxtData(body)
	if err != nil {
		return Page{}, fmt.Errorf("parse jandan page %s: %w", targetURL, err)
	}

	parsed, err := decodeNuxtPicPage(rawPayload)
	if err != nil {
		return Page{}, fmt.Errorf("decode jandan nuxt payload %s: %w", targetURL, err)
	}
	return parsed, nil
}

// NormalizeImageURL produces a canonical deduplication key for a Jandan image URL.
// It normalizes scheme to https, strips fragments, and unifies known CDN size segments.
func NormalizeImageURL(raw string) string {
	return rewriteImageSize(raw, "/large/")
}

// LargeImageURL returns the full-resolution URL variant when a known CDN size segment is present.
func LargeImageURL(raw string) string {
	return rewriteImageSize(raw, "/large/")
}

// MediumImageURL returns the mw600 URL variant when a known CDN size segment is present.
func MediumImageURL(raw string) string {
	return rewriteImageSize(raw, "/mw600/")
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

func rewriteImageSize(raw, targetSegment string) string {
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

func extractNuxtData(docBytes []byte) ([]byte, error) {
	z := html.NewTokenizer(bytes.NewReader(docBytes))
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			if errors.Is(z.Err(), io.EOF) {
				return nil, errors.New("__NUXT_DATA__ script tag not found")
			}
			return nil, fmt.Errorf("tokenize html: %w", z.Err())
		case html.StartTagToken:
			name, hasAttr := z.TagName()
			if !bytes.Equal(name, []byte("script")) || !hasAttr {
				continue
			}
			isNuxt := false
			for {
				k, v, more := z.TagAttr()
				if bytes.Equal(k, []byte("id")) && bytes.Equal(v, []byte("__NUXT_DATA__")) {
					isNuxt = true
				}
				if !more {
					break
				}
			}
			if !isNuxt {
				continue
			}
			var buf bytes.Buffer
			for {
				nt := z.Next()
				if nt == html.TextToken {
					buf.Write(z.Text())
					continue
				}
				if nt == html.EndTagToken || nt == html.ErrorToken {
					break
				}
			}
			if buf.Len() == 0 {
				return nil, errors.New("empty __NUXT_DATA__ payload")
			}
			return buf.Bytes(), nil
		}
	}
}

func decodeNuxtPicPage(raw []byte) (Page, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var table []any
	if err := dec.Decode(&table); err != nil {
		return Page{}, fmt.Errorf("unmarshal nuxt table: %w", err)
	}
	if len(table) == 0 {
		return Page{}, errors.New("empty nuxt table")
	}

	root, ok := resolveNuxtValue(table, 0, 0).(map[string]any)
	if !ok {
		return Page{}, errors.New("nuxt root is not an object")
	}
	dataMap, ok := root["data"].(map[string]any)
	if !ok {
		return Page{}, errors.New("nuxt root missing data map")
	}

	var picData map[string]any
	for k, v := range dataMap {
		if strings.HasPrefix(k, "ugc:pic:") {
			if m, ok := v.(map[string]any); ok {
				picData = m
				break
			}
		}
	}
	if picData == nil {
		return Page{}, errors.New("nuxt data missing ugc:pic:* section")
	}

	page := Page{
		CurrentPage: asInt(picData["current_page"]),
		TotalPages:  asInt(picData["total_pages"]),
	}

	rawList, _ := picData["list"].([]any)
	entries := make([]Entry, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		entry, ok := decodeEntry(m)
		if !ok {
			continue
		}
		entries = append(entries, entry)
	}
	page.Entries = entries
	return page, nil
}

func decodeEntry(m map[string]any) (Entry, bool) {
	id := asInt64(m["id"])
	if id <= 0 {
		return Entry{}, false
	}

	contentHTML, _ := m["content"].(string)
	text, contentImages := parseEntryContent(contentHTML)

	extraImages := extractStringSlice(m["images"])
	mergedImages := deduplicateURLs(append(contentImages, extraImages...))

	var postedAt time.Time
	if rawDate, ok := m["date_gmt"].(string); ok && rawDate != "" {
		if t, err := time.Parse(time.RFC3339, rawDate); err == nil {
			postedAt = t
		}
	}

	author, _ := m["author"].(string)

	return Entry{
		ID:        id,
		Author:    author,
		Text:      text,
		OO:        asInt(m["vote_positive"]),
		XX:        asInt(m["vote_negative"]),
		PostedAt:  postedAt,
		ImageURLs: mergedImages,
	}, true
}

func parseEntryContent(fragment string) (string, []string) {
	doc, err := html.Parse(strings.NewReader("<body>" + fragment + "</body>"))
	if err != nil {
		return strings.TrimSpace(fragment), nil
	}

	var textParts []string
	var imgs []string

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			cleaned := strings.ReplaceAll(n.Data, "[查看原图]", "")
			if fields := strings.Fields(cleaned); len(fields) > 0 {
				textParts = append(textParts, strings.Join(fields, " "))
			}
		case html.ElementNode:
			if n.Data == "img" {
				for _, attr := range n.Attr {
					if attr.Key == "src" {
						if u := ensureHTTPS(attr.Val); u != "" {
							imgs = append(imgs, u)
						}
						break
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	return strings.TrimSpace(strings.Join(textParts, " ")), imgs
}

func deduplicateURLs(rawURLs []string) []string {
	if len(rawURLs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(rawURLs))
	out := make([]string, 0, len(rawURLs))
	for _, raw := range rawURLs {
		u := ensureHTTPS(raw)
		if u == "" {
			continue
		}
		norm := NormalizeImageURL(u)
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, u)
	}
	return out
}

func resolveNuxtValue(table []any, idx int, depth int) any {
	if depth > maxResolveDepth || idx < 0 || idx >= len(table) {
		return nil
	}
	val := table[idx]
	switch v := val.(type) {
	case []any:
		if len(v) == 2 {
			if tag, ok := v[0].(string); ok && isNuxtWrapperTag(tag) {
				if ref, ok := asIndex(v[1]); ok {
					return resolveNuxtValue(table, ref, depth+1)
				}
			}
		}
		out := make([]any, len(v))
		for i, elem := range v {
			if ref, ok := asIndex(elem); ok {
				out[i] = resolveNuxtValue(table, ref, depth+1)
			} else {
				out[i] = elem
			}
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, elem := range v {
			if ref, ok := asIndex(elem); ok {
				out[k] = resolveNuxtValue(table, ref, depth+1)
			} else {
				out[k] = elem
			}
		}
		return out
	default:
		return val
	}
}

func isNuxtWrapperTag(tag string) bool {
	switch tag {
	case "ShallowReactive", "Reactive", "Ref", "EmptyRef", "Set", "Map":
		return true
	default:
		return false
	}
}

func asIndex(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(n.String())
	if err != nil {
		return 0, false
	}
	return i, true
}

func asInt(v any) int {
	return int(asInt64(v))
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, err := strconv.ParseInt(n.String(), 10, 64)
		if err == nil {
			return i
		}
		f, err := strconv.ParseFloat(n.String(), 64)
		if err == nil {
			return int64(f)
		}
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

func extractStringSlice(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, elem := range list {
		if s, ok := elem.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}
