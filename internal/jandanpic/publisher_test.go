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

func TestPublisher_PublishBatch_SelectsTopNExpiresStaleAndSendsScoreAscending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)

	now := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)

	seed := []struct {
		id    int64
		text  string
		score int
		age   time.Duration
		url   string
	}{
		{id: 1, text: "stale-mega-hit", score: 500, age: 26 * time.Hour, url: "https://img.wangmoyu.com/mw600/stale.jpg"},
		{id: 2, text: "low", score: 20, age: 2 * time.Hour, url: "https://img.wangmoyu.com/mw600/low.jpg"},
		{id: 3, text: "mid", score: 60, age: 3 * time.Hour, url: "https://img.wangmoyu.com/mw600/mid.jpg"},
		{id: 4, text: "top", score: 200, age: 1 * time.Hour, url: "https://img.wangmoyu.com/mw600/top.jpg"},
		{id: 5, text: "high", score: 120, age: 4 * time.Hour, url: "https://img.wangmoyu.com/mw600/high.jpg"},
	}
	for _, s := range seed {
		added, err := store.Enqueue(ctx, jandan.Entry{
			ID:          s.id,
			Text:        s.text,
			OO:          s.score,
			CreatedAt:   now.Add(-s.age),
			PictureURLs: []string{s.url},
		}, s.score)
		require.NoError(t, err)
		require.True(t, added)
	}

	dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
		return jandanpic.DownloadedPicture{Data: []byte("img"), Filename: "p.jpg"}, nil
	}}
	client := &fakeStatusClient{}
	var sleeps []time.Duration

	pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
		BatchSize:       3,
		CandidateTTL:    24 * time.Hour,
		EntryInterval:   20 * time.Second,
		PictureInterval: 10 * time.Second,
		Now:             func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})

	stats, err := pub.PublishBatch(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), stats.ExpiredEntries)
	assert.Equal(t, 3, stats.SelectedEntries)
	assert.Equal(t, 3, stats.PublishedEntries)

	// Top 3 fresh are mid(60), high(120), top(200); published lowest->highest so top sits on top of timeline.
	require.Len(t, client.calls, 3)
	assert.Equal(t, "mid", client.calls[0].status)
	assert.Equal(t, "high", client.calls[1].status)
	assert.Equal(t, "top", client.calls[2].status)
	assert.Equal(t, []time.Duration{20 * time.Second, 20 * time.Second}, sleeps)

	// Only "low" remains pending (stale was expired, top 3 are done).
	remaining, err := store.SelectBatchEntries(ctx, 10)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, int64(2), remaining[0].ID)
}

func TestPublisher_Run_WaitsForScheduledSlotsAndResumesPartialOnStartup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := openTestStore(t)
	sched, err := jandanpic.ParseSchedule("Asia/Shanghai", []string{"09:00", "11:00"})
	require.NoError(t, err)
	loc := sched.Location()

	// Seed a partially sent entry (pic 1 sent, pic 2 pending) plus two normal pending entries.
	_, err = store.Enqueue(ctx, jandan.Entry{
		ID:   8001,
		Text: "interrupted comic",
		OO:   40,
		PictureURLs: []string{
			"https://img.wangmoyu.com/mw600/c1.jpg",
			"https://img.wangmoyu.com/mw600/c2.jpg",
		},
	}, 40)
	require.NoError(t, err)
	seeded, err := store.SelectBatchEntries(ctx, 1)
	require.NoError(t, err)
	require.NoError(t, store.MarkPictureSent(ctx, seeded[0].Pictures[0].ID, "prior-1"))

	_, err = store.Enqueue(ctx, jandan.Entry{
		ID:          8002,
		Text:        "slot-1-pic",
		OO:          90,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/s1.jpg"},
	}, 90)
	require.NoError(t, err)

	_, err = store.Enqueue(ctx, jandan.Entry{
		ID:          8003,
		Text:        "slot-2-pic",
		OO:          50,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/s2.jpg"},
	}, 50)
	require.NoError(t, err)

	// Clock starts at 08:30 Asia/Shanghai.
	currentTime := time.Date(2026, 12, 14, 8, 30, 0, 0, loc)
	var sleeps []time.Duration

	dl := fakePictureDownloader{fn: func(context.Context, string) (jandanpic.DownloadedPicture, error) {
		return jandanpic.DownloadedPicture{Data: []byte("ok"), Filename: "ok.jpg"}, nil
	}}
	client := &fakeStatusClient{}

	pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
		Schedule:        sched,
		BatchSize:       1,
		EntryInterval:   0,
		PictureInterval: 0,
		Now:             func() time.Time { return currentTime },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			currentTime = currentTime.Add(d)
			// Stop after waiting for 09:00 and 11:00 slots (when entering the 3rd wait for next day 09:00).
			if len(sleeps) == 3 {
				cancel()
				return context.Canceled
			}
			return nil
		},
	})

	err = pub.Run(ctx)
	require.ErrorIs(t, err, context.Canceled)

	// Startup resumed 8001 pic 2/2 immediately; 09:00 sent 8002 (higher score); 11:00 sent 8003.
	require.Len(t, client.calls, 3)
	assert.Equal(t, "(2/2)", client.calls[0].status)
	assert.Equal(t, "slot-1-pic", client.calls[1].status)
	assert.Equal(t, "slot-2-pic", client.calls[2].status)

	assert.Equal(t, []time.Duration{
		30 * time.Minute, // 08:30 -> 09:00
		2 * time.Hour,    // 09:00 -> 11:00
		22 * time.Hour,   // 11:00 -> next day 09:00 (canceled)
	}, sleeps)
}

func TestPublisher_PublishBatch_MultiPictureAndLinkFallback(t *testing.T) {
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
	}, 37)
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
		EntryInterval:   20 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})

	stats, err := pub.PublishBatch(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, stats.PublishedEntries)

	require.Len(t, client.calls, 3)
	assert.Equal(t, statusCall{kind: "photo", status: "(1/3) 三连漫画", filename: "pic.jpg", dataLen: 9}, client.calls[0])
	assert.Equal(t, statusCall{kind: "text", status: "(2/3) https://img.wangmoyu.com/large/p2.gif"}, client.calls[1])
	assert.Equal(t, statusCall{kind: "photo", status: "(3/3)", filename: "pic.jpg", dataLen: 9}, client.calls[2])

	assert.Equal(t, []time.Duration{10 * time.Second, 10 * time.Second}, sleeps)

	remaining, err := store.SelectBatchEntries(ctx, 5)
	require.NoError(t, err)
	assert.Empty(t, remaining)
}

func TestPublisher_PublishBatch_TruncatesOver140Runes(t *testing.T) {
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
	}, 20)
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

	stats, err := pub.PublishBatch(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, stats.PublishedEntries)

	require.Len(t, client.calls, 2)
	firstStatus := client.calls[0].status
	assert.LessOrEqual(t, utf8.RuneCountInString(firstStatus), 140)
	assert.True(t, strings.HasPrefix(firstStatus, "(1/2) "))
	assert.True(t, strings.HasSuffix(firstStatus, " "+fallbackURL))
	assert.Contains(t, firstStatus, "…")
}

func TestPublisher_PublishBatch_FanfouErrorHandling(t *testing.T) {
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
		}, 20)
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

		stats, err := pub.PublishBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, stats.PublishedEntries)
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
		}, 20)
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

		stats, err := pub.PublishBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, stats.PublishedEntries)
		require.Len(t, client.calls, 3)
		for _, c := range client.calls {
			assert.LessOrEqual(t, utf8.RuneCountInString(c.status), 140)
			assert.True(t, strings.HasSuffix(c.status, " "+fallbackURL), "fallback URL corrupted: %q", c.status)
		}
		assert.True(t, strings.Contains(client.calls[1].status, ". "+fallbackURL))

		remaining, err := store.SelectBatchEntries(ctx, 5)
		require.NoError(t, err)
		assert.Empty(t, remaining)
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
		}, 20)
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

		stats, err := pub.PublishBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, stats.PublishedEntries)
		assert.Len(t, client.calls, 1)

		remaining, err := store.SelectBatchEntries(ctx, 5)
		require.NoError(t, err)
		assert.Empty(t, remaining)
	})

	t.Run("401 auth error aborts batch and keeps entries pending", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)
		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:          7012,
			Text:        "needs auth 1",
			OO:          20,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/401a.jpg"},
		}, 20)
		require.NoError(t, err)
		_, err = store.Enqueue(ctx, jandan.Entry{
			ID:          7019,
			Text:        "needs auth 2",
			OO:          30,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/401b.jpg"},
		}, 30)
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

		stats, err := pub.PublishBatch(ctx)
		require.Error(t, err)
		assert.Equal(t, 0, stats.PublishedEntries)
		var authErr *fanfou.AuthError
		assert.ErrorAs(t, err, &authErr)
		assert.Len(t, client.calls, 1)

		stillPending, err := store.SelectBatchEntries(ctx, 5)
		require.NoError(t, err)
		require.Len(t, stillPending, 2)
		assert.Equal(t, jandanpic.PicturePending, stillPending[0].Pictures[0].State)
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
		}, 20)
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

		stats, err := pub.PublishBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, stats.PublishedEntries)
		assert.Equal(t, 4, badAttempts)
		assert.Equal(t, []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}, sleeps)
		require.Len(t, client.calls, 1)
		assert.Equal(t, "(2/2)", client.calls[0].status)

		remaining, err := store.SelectBatchEntries(ctx, 5)
		require.NoError(t, err)
		assert.Empty(t, remaining)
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
		}, 30)
		require.NoError(t, err)

		entries, err := store.SelectBatchEntries(ctx, 1)
		require.NoError(t, err)
		require.NoError(t, store.MarkPictureSent(ctx, entries[0].Pictures[0].ID, "already-sent"))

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

		stats, err := pub.PublishBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, stats.PublishedEntries)
		require.Len(t, client.calls, 1)
		assert.Equal(t, "(2/2)", client.calls[0].status)
		assert.Empty(t, sleeps)
	})

	t.Run("uploads cover photo with original URL appended for oversized GIF fallback", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)

		_, err := store.Enqueue(ctx, jandan.Entry{
			ID:          7015,
			Text:        "超大动图",
			OO:          40,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/big1.gif"},
		}, 40)
		require.NoError(t, err)

		_, err = store.Enqueue(ctx, jandan.Entry{
			ID:          7016,
			Text:        "",
			OO:          50,
			PictureURLs: []string{"https://img.wangmoyu.com/mw600/big2.gif"},
		}, 50)
		require.NoError(t, err)

		dl := fakePictureDownloader{fn: func(_ context.Context, rawURL string) (jandanpic.DownloadedPicture, error) {
			return jandanpic.DownloadedPicture{
				Data:        []byte("cover-frame"),
				Filename:    "big.gif",
				ContentType: "image/gif",
				FallbackURL: strings.Replace(rawURL, "/mw600/", "/large/", 1),
				LinkOnly:    false,
			}, nil
		}}

		client := &fakeStatusClient{}
		pub := jandanpic.NewPublisher(store, dl, client, jandanpic.PublisherConfig{
			EntryInterval: 0,
			Sleep:         func(context.Context, time.Duration) error { return nil },
		})

		stats, err := pub.PublishBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, 2, stats.PublishedEntries)

		require.Len(t, client.calls, 2)
		assert.Equal(t, statusCall{
			kind:     "photo",
			status:   "超大动图 https://img.wangmoyu.com/large/big1.gif",
			filename: "big.gif",
			dataLen:  len("cover-frame"),
		}, client.calls[0])
		assert.Equal(t, statusCall{
			kind:     "photo",
			status:   "https://img.wangmoyu.com/large/big2.gif",
			filename: "big.gif",
			dataLen:  len("cover-frame"),
		}, client.calls[1])
	})
}
