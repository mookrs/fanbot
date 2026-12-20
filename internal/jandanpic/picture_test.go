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

func TestHTTPPictureDownloader_Download(t *testing.T) {
	t.Parallel()

	t.Run("downloads large picture directly when within size limit", func(t *testing.T) {
		t.Parallel()
		var requested []string
		var gotUA string
		payload := []byte("fake-jpeg-bytes")
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			gotUA = r.Header.Get("User-Agent")
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "custom-ua/1.0")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/cat.jpg")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/cat.jpg"}, requested)
		assert.Equal(t, "custom-ua/1.0", gotUA)
		assert.False(t, pic.LinkOnly)
		assert.Equal(t, payload, pic.Data)
		assert.Equal(t, "cat.jpg", pic.Filename)
		assert.Equal(t, "image/jpeg", pic.ContentType)
	})

	t.Run("downloads large GIF up to 3MiB directly without falling back", func(t *testing.T) {
		t.Parallel()
		var requested []string
		gifPayload := bytes.Repeat([]byte("G"), (2<<20)+(512<<10)) // 2.5 MiB
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/gif")
			w.Header().Set("Content-Length", strconv.Itoa(len(gifPayload)))
			_, _ = w.Write(gifPayload)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/mid.gif")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/mid.gif"}, requested)
		assert.False(t, pic.LinkOnly)
		assert.Empty(t, pic.FallbackURL)
		assert.Len(t, pic.Data, len(gifPayload))
		assert.Equal(t, "mid.gif", pic.Filename)
	})

	t.Run("falls back from large to mw600 cover with large URL when large GIF exceeds 3MiB", func(t *testing.T) {
		t.Parallel()
		var requested []string
		smallGIF := []byte("GIF89a-small")
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/gif")
			if r.URL.Path == "/large/dance.gif" {
				w.Header().Set("Content-Length", strconv.Itoa(4<<20))
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(smallGIF)))
			_, _ = w.Write(smallGIF)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/dance.gif")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/dance.gif", "/mw600/dance.gif"}, requested)
		assert.False(t, pic.LinkOnly)
		assert.Equal(t, smallGIF, pic.Data)
		assert.Equal(t, "dance.gif", pic.Filename)
		assert.Equal(t, "https://img.wangmoyu.com/large/dance.gif", pic.FallbackURL)
	})

	t.Run("falls back from large to mw600 without URL when large JPEG exceeds 4MiB", func(t *testing.T) {
		t.Parallel()
		var requested []string
		smallJPG := []byte("fake-medium-jpg")
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/jpeg")
			if r.URL.Path == "/large/big.jpg" {
				w.Header().Set("Content-Length", strconv.Itoa(5<<20))
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(smallJPG)))
			_, _ = w.Write(smallJPG)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/big.jpg")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/big.jpg", "/mw600/big.jpg"}, requested)
		assert.False(t, pic.LinkOnly)
		assert.Equal(t, smallJPG, pic.Data)
		assert.Empty(t, pic.FallbackURL)
	})

	t.Run("falls back to link-only with large URL when both large and mw600 exceed size limit", func(t *testing.T) {
		t.Parallel()
		var requested []string
		oversized := bytes.Repeat([]byte("x"), (3<<20)+10)
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			requested = append(requested, r.URL.Path)
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(oversized)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/huge.gif")
		require.NoError(t, err)
		assert.Equal(t, []string{"/large/huge.gif", "/mw600/huge.gif"}, requested)
		assert.True(t, pic.LinkOnly)
		assert.Equal(t, "https://img.wangmoyu.com/large/huge.gif", pic.FallbackURL)
		assert.Empty(t, pic.Data)
	})

	t.Run("falls back to link-only with large URL when large is oversized and mw600 is 404", func(t *testing.T) {
		t.Parallel()
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/large/only-large.gif" {
				w.Header().Set("Content-Type", "image/gif")
				w.Header().Set("Content-Length", strconv.Itoa(4<<20))
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/only-large.gif")
		require.NoError(t, err)
		assert.True(t, pic.LinkOnly)
		assert.Equal(t, "https://img.wangmoyu.com/large/only-large.gif", pic.FallbackURL)
	})

	t.Run("falls back to link-only with mw600 URL when large is 404 and mw600 is webp", func(t *testing.T) {
		t.Parallel()
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/large/only-med.webp" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF....WEBP"))
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/only-med.webp")
		require.NoError(t, err)
		assert.True(t, pic.LinkOnly)
		assert.Equal(t, "https://img.wangmoyu.com/mw600/only-med.webp", pic.FallbackURL)
	})

	t.Run("falls back to link-only on unsupported MIME like webp", func(t *testing.T) {
		t.Parallel()
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF....WEBP"))
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		pic, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/pic.webp")
		require.NoError(t, err)
		assert.True(t, pic.LinkOnly)
		assert.Equal(t, "https://img.wangmoyu.com/large/pic.webp", pic.FallbackURL)
	})

	t.Run("returns error on HTTP 502 from image host", func(t *testing.T) {
		t.Parallel()
		hc := newMockHTTPClient(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		})

		dl := jandanpic.NewHTTPPictureDownloader(hc, "")
		_, err := dl.Download(context.Background(), "https://img.wangmoyu.com/mw600/broken.jpg")
		require.ErrorContains(t, err, "502")
	})
}
