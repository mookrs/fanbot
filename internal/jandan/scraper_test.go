package jandan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/jandan"
)

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func newTestHTTPClient(fn http.HandlerFunc) *http.Client {
	return &http.Client{Transport: handlerRoundTripper{handler: fn}}
}

const sampleLatestPageHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head><title>无聊图</title></head>
<body>
<div id="__nuxt"></div>
<script type="application/json" data-nuxt-data="nuxt-app" data-ssr="true" id="__NUXT_DATA__">[
  ["ShallowReactive", 1],
  {"data": 2},
  ["ShallowReactive", 3],
  {"ugc:pic:0": 4},
  {"total": 5, "total_pages": 6, "current_page": 6, "list": 7},
  0,
  8865,
  [8, 17],
  {"id": 9, "author": 10, "date_gmt": 11, "content": 12, "vote_positive": 13, "vote_negative": 14, "images": 15},
  6261435,
  "HeHeDa",
  "2026-12-13T16:34:03+08:00",
  "<img src=\"https://img.wangmoyu.com/mw600/f759a7.gif\" />\n",
  18,
  1,
  null,
  null,
  {"id": 18, "author": 19, "date_gmt": 20, "content": 21, "vote_positive": 22, "vote_negative": 23, "images": 15},
  6261434,
  "蛋友A",
  "2026-12-13T16:30:00+08:00",
  "今天天气真好<br/><img src=\"//img.wangmoyu.com/mw600/a1.jpg\" />\n<img src=\"https://img.wangmoyu.com/large/a1.jpg\" />\n<img src=\"https://img.wangmoyu.com/mw600/a2.png\" /> &amp; 开心",
  25,
  2
]</script>
</body>
</html>`

const sampleNumberedPageHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<body>
<script type="application/json" id="__NUXT_DATA__">[
  ["ShallowReactive", 1],
  {"data": 2},
  ["ShallowReactive", 3],
  {"ugc:pic:8864": 4},
  {"total": 5, "total_pages": 6, "current_page": 7, "list": 8},
  0,
  8865,
  8864,
  [9],
  {"id": 10, "author": 11, "date_gmt": 12, "content": 13, "vote_positive": 14, "vote_negative": 15, "images": 16},
  6261420,
  "Tester",
  "2026-12-13T15:00:00+08:00",
  "配文[查看原图]",
  33,
  3,
  [17],
  "https://img.wangmoyu.com/mw600/from-images.jpg"
]</script>
</body>
</html>`

func TestScraper_LoadPage(t *testing.T) {
	t.Parallel()

	t.Run("loads latest page and parses entries with intra-entry dedup", func(t *testing.T) {
		t.Parallel()
		var gotPath string
		var gotUA string
		hc := newTestHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotUA = r.Header.Get("User-Agent")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(sampleLatestPageHTML))
		})

		scraper := jandan.NewScraper(
			jandan.WithBaseURL("https://jandan.example"),
			jandan.WithHTTPClient(hc),
			jandan.WithUserAgent("fanbot-test/1.0"),
		)

		page, err := scraper.LoadPage(context.Background(), 0)
		require.NoError(t, err)
		assert.Equal(t, "/pic", gotPath)
		assert.Equal(t, "fanbot-test/1.0", gotUA)
		assert.Equal(t, 8865, page.CurrentPage)
		assert.Equal(t, 8865, page.TotalPages)
		require.Len(t, page.Entries, 2)

		first := page.Entries[0]
		assert.Equal(t, int64(6261435), first.ID)
		assert.Equal(t, "HeHeDa", first.Author)
		assert.Equal(t, "", first.Text)
		assert.Equal(t, 18, first.OO)
		assert.Equal(t, 1, first.XX)
		wantTime, _ := time.Parse(time.RFC3339, "2026-12-13T16:34:03+08:00")
		assert.True(t, first.CreatedAt.Equal(wantTime))
		assert.Equal(t, []string{"https://img.wangmoyu.com/mw600/f759a7.gif"}, first.PictureURLs)

		second := page.Entries[1]
		assert.Equal(t, int64(6261434), second.ID)
		assert.Equal(t, "今天天气真好 & 开心", second.Text)
		assert.Equal(t, []string{
			"https://img.wangmoyu.com/mw600/a1.jpg",
			"https://img.wangmoyu.com/mw600/a2.png",
		}, second.PictureURLs)
	})

	t.Run("loads numbered page and merges images field", func(t *testing.T) {
		t.Parallel()
		var gotPath string
		hc := newTestHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			_, _ = w.Write([]byte(sampleNumberedPageHTML))
		})

		scraper := jandan.NewScraper(jandan.WithBaseURL("https://jandan.example"), jandan.WithHTTPClient(hc))
		page, err := scraper.LoadPage(context.Background(), 8864)
		require.NoError(t, err)
		assert.Equal(t, "/pic/page/8864", gotPath)
		assert.Equal(t, 8864, page.CurrentPage)
		assert.Equal(t, 8865, page.TotalPages)
		require.Len(t, page.Entries, 1)
		assert.Equal(t, "配文", page.Entries[0].Text)
		assert.Equal(t, []string{"https://img.wangmoyu.com/mw600/from-images.jpg"}, page.Entries[0].PictureURLs)
	})

	t.Run("returns error on non-200 status", func(t *testing.T) {
		t.Parallel()
		hc := newTestHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		scraper := jandan.NewScraper(jandan.WithBaseURL("https://jandan.example"), jandan.WithHTTPClient(hc))
		_, err := scraper.LoadPage(context.Background(), 0)
		require.ErrorContains(t, err, "unexpected status 503")
	})

	t.Run("returns error when nuxt payload is missing", func(t *testing.T) {
		t.Parallel()
		hc := newTestHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`<html><body>no nuxt data</body></html>`))
		})

		scraper := jandan.NewScraper(jandan.WithBaseURL("https://jandan.example"), jandan.WithHTTPClient(hc))
		_, err := scraper.LoadPage(context.Background(), 0)
		require.ErrorContains(t, err, "__NUXT_DATA__")
	})
}

func TestPictureURLHelpers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		raw        string
		wantNorm   string
		wantLarge  string
		wantMedium string
	}{
		{
			name:       "mw600 https",
			raw:        "https://img.wangmoyu.com/mw600/abc.gif",
			wantNorm:   "https://img.wangmoyu.com/large/abc.gif",
			wantLarge:  "https://img.wangmoyu.com/large/abc.gif",
			wantMedium: "https://img.wangmoyu.com/mw600/abc.gif",
		},
		{
			name:       "large http normalized to https",
			raw:        "http://img.wangmoyu.com/large/abc.gif#frag",
			wantNorm:   "https://img.wangmoyu.com/large/abc.gif",
			wantLarge:  "https://img.wangmoyu.com/large/abc.gif",
			wantMedium: "https://img.wangmoyu.com/mw600/abc.gif",
		},
		{
			name:       "protocol relative thumb180",
			raw:        "//img.wangmoyu.com/thumb180/xyz.jpg",
			wantNorm:   "https://img.wangmoyu.com/large/xyz.jpg",
			wantLarge:  "https://img.wangmoyu.com/large/xyz.jpg",
			wantMedium: "https://img.wangmoyu.com/mw600/xyz.jpg",
		},
		{
			name:       "third-party url without size segment",
			raw:        "https://example.com/pics/photo.png",
			wantNorm:   "https://example.com/pics/photo.png",
			wantLarge:  "https://example.com/pics/photo.png",
			wantMedium: "https://example.com/pics/photo.png",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.wantNorm, jandan.NormalizePictureURL(tt.raw))
			assert.Equal(t, tt.wantLarge, jandan.LargePictureURL(tt.raw))
			assert.Equal(t, tt.wantMedium, jandan.MediumPictureURL(tt.raw))
		})
	}
}
