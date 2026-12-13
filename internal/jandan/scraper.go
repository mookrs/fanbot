// Package jandan retrieves and parses Jandan pic Entries.
package jandan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	// DefaultUserAgent is the default browser-like User-Agent used for Jandan requests.
	DefaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	defaultBaseURL  = "https://jandan.net"
	maxPageBytes    = 10 << 20 // 10 MiB
	maxDrainBytes   = 4 << 10  // 4 KiB
	maxResolveDepth = 16
)

// Entry represents a single Jandan pic submission.
type Entry struct {
	ID          int64
	Author      string
	Text        string
	OO          int
	XX          int
	CreatedAt   time.Time
	PictureURLs []string
}

// Page represents one paginated response from Jandan pic.
type Page struct {
	CurrentPage int
	TotalPages  int
	Entries     []Entry
}

// Source loads pages of Jandan pic Entries.
// A page <= 0 requests the latest page (/pic).
type Source interface {
	LoadPage(ctx context.Context, page int) (Page, error)
}

// Scraper loads Jandan pic pages over HTTP and parses the Nuxt SSR payload.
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
		userAgent:  DefaultUserAgent,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// LoadPage retrieves and parses a Jandan pic page.
// Passing page <= 0 loads the latest page (/pic); otherwise /pic/page/{page}.
func (s *Scraper) LoadPage(ctx context.Context, page int) (Page, error) {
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
		return Page{}, fmt.Errorf("load jandan page %s: %w", targetURL, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return Page{}, fmt.Errorf("load jandan page %s: unexpected status %d", targetURL, resp.StatusCode)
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
	for _, rawEntry := range rawList {
		m, ok := rawEntry.(map[string]any)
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
	text, contentPictures := parseEntryContent(contentHTML)

	extraPictures := extractStringSlice(m["images"])
	mergedPictures := deduplicateURLs(append(contentPictures, extraPictures...))

	var createdAt time.Time
	if rawDate, ok := m["date_gmt"].(string); ok && rawDate != "" {
		if t, err := time.Parse(time.RFC3339, rawDate); err == nil {
			createdAt = t
		}
	}

	author, _ := m["author"].(string)

	return Entry{
		ID:          id,
		Author:      author,
		Text:        text,
		OO:          asInt(m["vote_positive"]),
		XX:          asInt(m["vote_negative"]),
		CreatedAt:   createdAt,
		PictureURLs: mergedPictures,
	}, true
}

func parseEntryContent(fragment string) (string, []string) {
	doc, err := html.Parse(strings.NewReader("<body>" + fragment + "</body>"))
	if err != nil {
		return strings.TrimSpace(fragment), nil
	}

	var textParts []string
	var pictureURLs []string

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
							pictureURLs = append(pictureURLs, u)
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

	return strings.TrimSpace(strings.Join(textParts, " ")), pictureURLs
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
		norm := NormalizePictureURL(u)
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
