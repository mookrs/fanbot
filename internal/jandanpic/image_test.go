package jandanpic_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/jandanpic"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newMockHTTPClient(handler http.HandlerFunc) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler(rec, req)
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		}),
	}
}

func TestHTTPImageFetcher_Fetch(t *testing.T) {
	t.Parallel()

	t.Run("downloads large image directly when within size limit", func(t *testing.T) {
		t.Parallel()
		var requested []string
		payload := []byte("fake-jpeg-bytes")
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
		})

		fetcher := jandanpic.NewHTTPImageFetcher(hc)
		img, err := fetcher.Fetch(context.Background(), "https://img.wangmoyu.com/mw600/cat.jpg")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/cat.jpg"}, requested)
		assert.False(t, img.LinkOnly)
		assert.Equal(t, payload, img.Data)
		assert.Equal(t, "cat.jpg", img.Filename)
		assert.Equal(t, "image/jpeg", img.ContentType)
	})

	t.Run("falls back from large to mw600 when large GIF exceeds 2MB", func(t *testing.T) {
		t.Parallel()
		var requested []string
		smallGIF := []byte("GIF89a-small")
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/gif")
			if r.URL.Path == "/large/dance.gif" {
				w.Header().Set("Content-Length", strconv.Itoa(3<<20))
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(smallGIF)))
			_, _ = w.Write(smallGIF)
		})

		fetcher := jandanpic.NewHTTPImageFetcher(hc)
		img, err := fetcher.Fetch(context.Background(), "https://img.wangmoyu.com/mw600/dance.gif")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/dance.gif", "/mw600/dance.gif"}, requested)
		assert.False(t, img.LinkOnly)
		assert.Equal(t, smallGIF, img.Data)
		assert.Equal(t, "dance.gif", img.Filename)
	})

	t.Run("falls back to link-only when both large and mw600 exceed size limit", func(t *testing.T) {
		t.Parallel()
		var requested []string
		oversized := bytes.Repeat([]byte("x"), (2<<20)+10)
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/gif")
			// Omit Content-Length to exercise body-streaming size cap as well.
			_, _ = w.Write(oversized)
		})

		fetcher := jandanpic.NewHTTPImageFetcher(hc)
		img, err := fetcher.Fetch(context.Background(), "https://img.wangmoyu.com/mw600/huge.gif")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/huge.gif", "/mw600/huge.gif"}, requested)
		assert.True(t, img.LinkOnly)
		assert.Equal(t, "https://img.wangmoyu.com/large/huge.gif", img.FallbackURL)
		assert.Empty(t, img.Data)
	})

	t.Run("falls back to link-only on unsupported MIME like webp", func(t *testing.T) {
		t.Parallel()
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF....WEBP"))
		})

		fetcher := jandanpic.NewHTTPImageFetcher(hc)
		img, err := fetcher.Fetch(context.Background(), "https://img.wangmoyu.com/mw600/pic.webp")
		require.NoError(t, err)
		assert.True(t, img.LinkOnly)
		assert.Equal(t, "https://img.wangmoyu.com/large/pic.webp", img.FallbackURL)
	})

	t.Run("returns error on HTTP 502 from image host", func(t *testing.T) {
		t.Parallel()
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		})

		fetcher := jandanpic.NewHTTPImageFetcher(hc)
		_, err := fetcher.Fetch(context.Background(), "https://img.wangmoyu.com/mw600/broken.jpg")
		require.ErrorContains(t, err, "502")
	})
}
