package jandanpic_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mookrs/fango"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/jandan"
	"github.com/mookrs/fanbot/internal/jandanpic"
)

type fakePictureDownloader struct {
	fn func(ctx context.Context, rawURL string) (jandanpic.DownloadedPicture, error)
}

func (f fakePictureDownloader) Download(ctx context.Context, rawURL string) (jandanpic.DownloadedPicture, error) {
	return f.fn(ctx, rawURL)
}

type statusCall struct {
	kind     string // "photo" or "text"
	status   string
	filename string
	dataLen  int
}

type fakeStatusClient struct {
	calls []statusCall
	fn    func(call statusCall) (string, error)
}

func (c *fakeStatusClient) UploadPhoto(_ context.Context, status, filename string, data []byte) (string, error) {
	call := statusCall{kind: "photo", status: status, filename: filename, dataLen: len(data)}
	c.calls = append(c.calls, call)
	if c.fn != nil {
		return c.fn(call)
	}
	return "st-photo", nil
}

func (c *fakeStatusClient) UpdateStatus(_ context.Context, status string) (string, error) {
	call := statusCall{kind: "text", status: status}
	c.calls = append(c.calls, call)
	if c.fn != nil {
		return c.fn(call)
	}
	return "st-text", nil
}

func TestPublisher_PublishNext_MultiPictureAndLinkFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)

	added, err := store.Enqueue(ctx, jandan.Entry{
		ID:   7001,
		Text: "三连漫画",
		OO:   40,
		XX:   1,
		PictureURLs: []string{
			"https://img.wangmoyu.com/mw600/p1.jpg",
			"https://img.wangmoyu.com/mw600/p2.gif",
			"https://img.wangmoyu.com/mw600/p3.png",
		},
	})
	require.NoError(t, err)
	require.True(t, added)

	dl := fakePictureDownloader{fn: func(_ context.Context, rawURL string) (jandanpic.DownloadedPicture, error) {
		if strings.HasSuffix(rawURL, "p2.gif") {
			return jandanpic.DownloadedPicture{
				LinkOnly:    true,
				FallbackURL: "https://img.wangmoyu.com/large/p2.gif",
			}, nil
		}
		return jandanpic.DownloadedPicture{
			Data:        []byte("pic-bytes"),
			Filename:    "pic.jpg",
			ContentType: "image/jpeg",
		}, nil
	}}

	client := &fakeStatusClient{}
	var sleeps []time.Duration
	pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
		PictureInterval: 10 * time.Second,
		EntryInterval:   5 * time.Minute,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})

	published, err := pub.PublishNext(ctx)
	require.NoError(t, err)
	assert.True(t, published)

	require.Len(t, client.calls, 3)
	assert.Equal(t, statusCall{kind: "photo", status: "(1/3) 三连漫画", filename: "pic.jpg", dataLen: 9}, client.calls[0])
	assert.Equal(t, statusCall{kind: "text", status: "(2/3) https://img.wangmoyu.com/large/p2.gif"}, client.calls[1])
	assert.Equal(t, statusCall{kind: "photo", status: "(3/3)", filename: "pic.jpg", dataLen: 9}, client.calls[2])

	assert.Equal(t, []time.Duration{10 * time.Second, 10 * time.Second}, sleeps)

	next, err := store.NextPendingEntry(ctx)
	require.NoError(t, err)
	assert.Nil(t, next)
}

func TestPublisher_PublishNext_TruncatesOver140Runes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)

	longText := strings.Repeat("哈", 160)
	added, err := store.Enqueue(ctx, jandan.Entry{
		ID:   7002,
		Text: longText,
		OO:   20,
		XX:   0,
		PictureURLs: []string{
			"https://img.wangmoyu.com/mw600/huge.webp",
			"https://img.wangmoyu.com/mw600/small.jpg",
		},
	})
	require.NoError(t, err)
	require.True(t, added)

	fallbackURL := "https://img.wangmoyu.com/large/huge.webp"
	dl := fakePictureDownloader{fn: func(_ context.Context, rawURL string) (jandanpic.DownloadedPicture, error) {
		if strings.HasSuffix(rawURL, "huge.webp") {
			return jandanpic.DownloadedPicture{LinkOnly: true, FallbackURL: fallbackURL}, nil
		}
		return jandanpic.DownloadedPicture{Data: []byte("ok"), Filename: "small.jpg"}, nil
	}}

	client := &fakeStatusClient{}
	pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
		Sleep: func(context.Context, time.Duration) error { return nil },
	})

	published, err := pub.PublishNext(ctx)
	require.NoError(t, err)
	assert.True(t, published)

	require.Len(t, client.calls, 2)
	firstStatus := client.calls[0].status
	assert.LessOrEqual(t, utf8.RuneCountInString(firstStatus), 140)
	assert.True(t, strings.HasPrefix(firstStatus, "(1/2) "))
	assert.True(t, strings.HasSuffix(firstStatus, " "+fallbackURL))
	assert.Contains(t, firstStatus, "…")
}

func TestPublisher_PublishNext_FanfouErrorHandling(t *testing.T) {
	t.Parallel()

	t.Run("400 bad request appends dot and retries up to 2 times", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:          7010,
			Text:        "",
			OO:          20,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/dup.jpg"},
		})
		require.NoError(t, err)

		attempts := 0
		client := &fakeStatusClient{fn: func(c statusCall) (string, error) {
			attempts++
			if attempts < 3 {
				return "", &fanfou.BadRequestError{APIError: &fanfou.APIError{HTTP: 400, Message: "duplicate"}}
			}
			return "st-ok", nil
		}}
		dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
			return jandanpic.DownloadedPicture{Data: []byte("pic"), Filename: "dup.jpg"}, nil
		}}

		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		require.Len(t, client.calls, 3)
		assert.Equal(t, "", client.calls[0].status)
		assert.Equal(t, ".", client.calls[1].status)
		assert.Equal(t, "..", client.calls[2].status)
	})

	t.Run("400 stops after 2 retries and preserves fallback URL on 140-rune link status", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:          7015,
			Text:        strings.Repeat("字", 150),
			OO:          20,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/dup.webp"},
		})
		require.NoError(t, err)

		fallbackURL := "https://img.wangmoyu.com/large/dup.webp"
		client := &fakeStatusClient{fn: func(statusCall) (string, error) {
			return "", &fanfou.BadRequestError{APIError: &fanfou.APIError{HTTP: 400, Message: "duplicate"}}
		}}
		dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
			return jandanpic.DownloadedPicture{LinkOnly: true, FallbackURL: fallbackURL}, nil
		}}

		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		// Exactly 1 initial + 2 retries = 3 attempts (no extra transient retries).
		require.Len(t, client.calls, 3)
		for _, c := range client.calls {
			assert.LessOrEqual(t, utf8.RuneCountInString(c.status), 140)
			assert.True(t, strings.HasSuffix(c.status, " "+fallbackURL), "fallback URL corrupted: %q", c.status)
		}
		assert.True(t, strings.Contains(client.calls[1].status, ". "+fallbackURL))

		next, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		assert.Nil(t, next)
	})

	t.Run("500 internal error stops retrying and marks picture uncertain", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:          7011,
			Text:        "server flake",
			OO:          20,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/500.jpg"},
		})
		require.NoError(t, err)

		client := &fakeStatusClient{fn: func(statusCall) (string, error) {
			return "", &fanfou.APIError{HTTP: 500, Message: "internal error"}
		}}
		dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
			return jandanpic.DownloadedPicture{Data: []byte("pic"), Filename: "500.jpg"}, nil
		}}

		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		assert.Len(t, client.calls, 1)

		next, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		assert.Nil(t, next)
	})

	t.Run("401 auth error keeps entry pending without draining queue", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:          7012,
			Text:        "needs auth",
			OO:          20,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/401.jpg"},
		})
		require.NoError(t, err)

		client := &fakeStatusClient{fn: func(statusCall) (string, error) {
			return "", &fanfou.AuthError{APIError: &fanfou.APIError{HTTP: 401, Message: "invalid token"}}
		}}
		dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
			return jandanpic.DownloadedPicture{Data: []byte("pic"), Filename: "401.jpg"}, nil
		}}

		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.Error(t, err)
		assert.False(t, published)
		var authErr *fanfou.AuthError
		assert.ErrorAs(t, err, &authErr)

		stillPending, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		require.NotNil(t, stillPending)
		assert.Equal(t, int64(7012), stillPending.ID)
		assert.Equal(t, jandanpic.PicturePending, stillPending.Pictures[0].State)
	})

	t.Run("transient download error retries 3 times with exponential backoff then marks picture failed", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:   7013,
			Text: "one bad one good",
			OO:   20,
			PictureURLs: []string{
				"https://img.wangmoyu.com/mw600/bad.jpg",
				"https://img.wangmoyu.com/mw600/good.jpg",
			},
		})
		require.NoError(t, err)

		badAttempts := 0
		dl := fakePictureDownloader{fn: func(_ context.Context, rawURL string) (jandanpic.DownloadedPicture, error) {
			if strings.HasSuffix(rawURL, "bad.jpg") {
				badAttempts++
				return jandanpic.DownloadedPicture{}, errors.New("connection reset")
			}
			return jandanpic.DownloadedPicture{Data: []byte("good"), Filename: "good.jpg"}, nil
		}}
		client := &fakeStatusClient{}
		var sleeps []time.Duration

		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			MaxRetries:      3,
			RetryDelay:      time.Second,
			PictureInterval: 0,
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		// 1 initial attempt + 3 retries = 4 total attempts.
		assert.Equal(t, 4, badAttempts)
		assert.Equal(t, []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}, sleeps)
		require.Len(t, client.calls, 1)
		assert.Equal(t, "(2/2)", client.calls[0].status)

		next, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		assert.Nil(t, next)
	})

	t.Run("resumes partially sent multi-picture entry from first pending picture", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:   7014,
			Text: "resume me",
			OO:   30,
			PictureURLs: []string{
				"https://img.wangmoyu.com/mw600/r1.jpg",
				"https://img.wangmoyu.com/mw600/r2.jpg",
			},
		})
		require.NoError(t, err)

		entry, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		require.NoError(t, store.MarkPictureSent(ctx, entry.Pictures[0].ID, "already-sent"))

		dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
			return jandanpic.DownloadedPicture{Data: []byte("r2"), Filename: "r2.jpg"}, nil
		}}
		client := &fakeStatusClient{}
		var sleeps []time.Duration
		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			PictureInterval: 10 * time.Second,
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		require.Len(t, client.calls, 1)
		assert.Equal(t, "(2/2)", client.calls[0].status)
		assert.Empty(t, sleeps)
	})
}
