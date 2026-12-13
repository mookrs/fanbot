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

type fakeImageFetcher struct {
	fn func(ctx context.Context, rawURL string) (jandanpic.FetchedImage, error)
}

func (f fakeImageFetcher) Fetch(ctx context.Context, rawURL string) (jandanpic.FetchedImage, error) {
	return f.fn(ctx, rawURL)
}

type postedCall struct {
	kind     string // "photo" or "text"
	status   string
	filename string
	dataLen  int
}

type fakePoster struct {
	calls []postedCall
	fn    func(call postedCall) (string, error)
}

func (p *fakePoster) PostPhoto(_ context.Context, status, filename string, data []byte) (string, error) {
	c := postedCall{kind: "photo", status: status, filename: filename, dataLen: len(data)}
	p.calls = append(p.calls, c)
	if p.fn != nil {
		return p.fn(c)
	}
	return "st-photo", nil
}

func (p *fakePoster) PostText(_ context.Context, status string) (string, error) {
	c := postedCall{kind: "text", status: status}
	p.calls = append(p.calls, c)
	if p.fn != nil {
		return p.fn(c)
	}
	return "st-text", nil
}

func TestPublisher_PublishNext_MultiImageAndLinkFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)

	added, err := store.Enqueue(ctx, jandan.Entry{
		ID:   7001,
		Text: "三连漫画",
		OO:   40,
		XX:   1,
		ImageURLs: []string{
			"https://img.wangmoyu.com/mw600/p1.jpg",
			"https://img.wangmoyu.com/mw600/p2.gif",
			"https://img.wangmoyu.com/mw600/p3.png",
		},
	})
	require.NoError(t, err)
	require.True(t, added)

	fetcher := fakeImageFetcher{fn: func(_ context.Context, rawURL string) (jandanpic.FetchedImage, error) {
		if strings.HasSuffix(rawURL, "p2.gif") {
			return jandanpic.FetchedImage{
				LinkOnly:    true,
				FallbackURL: "https://img.wangmoyu.com/large/p2.gif",
			}, nil
		}
		return jandanpic.FetchedImage{
			Data:        []byte("img-bytes"),
			Filename:    "pic.jpg",
			ContentType: "image/jpeg",
		}, nil
	}}

	poster := &fakePoster{}
	var sleeps []time.Duration
	pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
		ImageInterval: 10 * time.Second,
		EntryInterval: 5 * time.Minute,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})

	published, err := pub.PublishNext(ctx)
	require.NoError(t, err)
	assert.True(t, published)

	require.Len(t, poster.calls, 3)
	assert.Equal(t, postedCall{kind: "photo", status: "(1/3) 三连漫画", filename: "pic.jpg", dataLen: 9}, poster.calls[0])
	assert.Equal(t, postedCall{kind: "text", status: "(2/3) https://img.wangmoyu.com/large/p2.gif"}, poster.calls[1])
	assert.Equal(t, postedCall{kind: "photo", status: "(3/3)", filename: "pic.jpg", dataLen: 9}, poster.calls[2])

	// 10s sleep between pic1->pic2 and pic2->pic3 only.
	assert.Equal(t, []time.Duration{10 * time.Second, 10 * time.Second}, sleeps)

	// Queue should now be empty.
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
		ImageURLs: []string{
			"https://img.wangmoyu.com/mw600/huge.webp",
			"https://img.wangmoyu.com/mw600/small.jpg",
		},
	})
	require.NoError(t, err)
	require.True(t, added)

	fallbackURL := "https://img.wangmoyu.com/large/huge.webp"
	fetcher := fakeImageFetcher{fn: func(_ context.Context, rawURL string) (jandanpic.FetchedImage, error) {
		if strings.HasSuffix(rawURL, "huge.webp") {
			return jandanpic.FetchedImage{LinkOnly: true, FallbackURL: fallbackURL}, nil
		}
		return jandanpic.FetchedImage{Data: []byte("ok"), Filename: "small.jpg"}, nil
	}}

	poster := &fakePoster{}
	pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
		Sleep: func(context.Context, time.Duration) error { return nil },
	})

	published, err := pub.PublishNext(ctx)
	require.NoError(t, err)
	assert.True(t, published)

	require.Len(t, poster.calls, 2)
	firstStatus := poster.calls[0].status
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
			ID:        7010,
			Text:      "",
			OO:        20,
			ImageURLs: []string{"https://img.wangmoyu.com/mw600/dup.jpg"},
		})
		require.NoError(t, err)

		attempts := 0
		poster := &fakePoster{fn: func(c postedCall) (string, error) {
			attempts++
			if attempts < 3 {
				return "", &fanfou.BadRequestError{APIError: &fanfou.APIError{HTTP: 400, Message: "duplicate"}}
			}
			return "st-ok", nil
		}}
		fetcher := fakeImageFetcher{fn: func(context.Context, string) (jandanpic.FetchedImage, error) {
			return jandanpic.FetchedImage{Data: []byte("img"), Filename: "dup.jpg"}, nil
		}}

		pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		require.Len(t, poster.calls, 3)
		assert.Equal(t, "", poster.calls[0].status)
		assert.Equal(t, ".", poster.calls[1].status)
		assert.Equal(t, "..", poster.calls[2].status)
	})

	t.Run("500 internal error stops retrying and marks picture uncertain", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:        7011,
			Text:      "server flake",
			OO:        20,
			ImageURLs: []string{"https://img.wangmoyu.com/mw600/500.jpg"},
		})
		require.NoError(t, err)

		poster := &fakePoster{fn: func(postedCall) (string, error) {
			return "", &fanfou.APIError{HTTP: 500, Message: "internal error"}
		}}
		fetcher := fakeImageFetcher{fn: func(context.Context, string) (jandanpic.FetchedImage, error) {
			return jandanpic.FetchedImage{Data: []byte("img"), Filename: "500.jpg"}, nil
		}}

		pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		assert.Len(t, poster.calls, 1) // Must NOT retry on 500

		next, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		assert.Nil(t, next)
	})

	t.Run("401 auth error keeps entry pending without draining queue", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:        7012,
			Text:      "needs auth",
			OO:        20,
			ImageURLs: []string{"https://img.wangmoyu.com/mw600/401.jpg"},
		})
		require.NoError(t, err)

		poster := &fakePoster{fn: func(postedCall) (string, error) {
			return "", &fanfou.AuthError{APIError: &fanfou.APIError{HTTP: 401, Message: "invalid token"}}
		}}
		fetcher := fakeImageFetcher{fn: func(context.Context, string) (jandanpic.FetchedImage, error) {
			return jandanpic.FetchedImage{Data: []byte("img"), Filename: "401.jpg"}, nil
		}}

		pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
			Sleep: func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.Error(t, err)
		assert.False(t, published)
		var authErr *fanfou.AuthError
		assert.ErrorAs(t, err, &authErr)

		// Entry must still be pending for future retry once credentials are fixed.
		stillPending, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		require.NotNil(t, stillPending)
		assert.Equal(t, int64(7012), stillPending.ID)
		assert.Equal(t, jandanpic.PicturePending, stillPending.Pictures[0].State)
	})

	t.Run("transient download error retries 3 times then marks picture failed and advances", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:   7013,
			Text: "one bad one good",
			OO:   20,
			ImageURLs: []string{
				"https://img.wangmoyu.com/mw600/bad.jpg",
				"https://img.wangmoyu.com/mw600/good.jpg",
			},
		})
		require.NoError(t, err)

		badAttempts := 0
		fetcher := fakeImageFetcher{fn: func(_ context.Context, rawURL string) (jandanpic.FetchedImage, error) {
			if strings.HasSuffix(rawURL, "bad.jpg") {
				badAttempts++
				return jandanpic.FetchedImage{}, errors.New("connection reset")
			}
			return jandanpic.FetchedImage{Data: []byte("good"), Filename: "good.jpg"}, nil
		}}
		poster := &fakePoster{}

		pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
			MaxRetries: 3,
			RetryDelay: time.Second,
			Sleep:      func(context.Context, time.Duration) error { return nil },
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		assert.Equal(t, 3, badAttempts)
		require.Len(t, poster.calls, 1)
		assert.Equal(t, "(2/2)", poster.calls[0].status)

		next, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		assert.Nil(t, next)
	})

	t.Run("resumes partially sent multi-image entry from first pending picture", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:   7014,
			Text: "resume me",
			OO:   30,
			ImageURLs: []string{
				"https://img.wangmoyu.com/mw600/r1.jpg",
				"https://img.wangmoyu.com/mw600/r2.jpg",
			},
		})
		require.NoError(t, err)

		entry, err := store.NextPendingEntry(ctx)
		require.NoError(t, err)
		require.NoError(t, store.MarkPictureSent(ctx, entry.Pictures[0].ID, "already-sent"))

		fetcher := fakeImageFetcher{fn: func(context.Context, string) (jandanpic.FetchedImage, error) {
			return jandanpic.FetchedImage{Data: []byte("r2"), Filename: "r2.jpg"}, nil
		}}
		poster := &fakePoster{}
		var sleeps []time.Duration
		pub := jandanpic.NewPublisher(store, fetcher, poster, jandanpic.PublisherConfig{
			ImageInterval: 10 * time.Second,
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		})

		published, err := pub.PublishNext(ctx)
		require.NoError(t, err)
		assert.True(t, published)
		require.Len(t, poster.calls, 1)
		assert.Equal(t, "(2/2)", poster.calls[0].status)
		assert.Empty(t, sleeps)
	})
}
