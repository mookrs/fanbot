package jandanpic_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/jandan"
	"github.com/mookrs/fanbot/internal/jandanpic"
)

func openTestStore(t *testing.T) *jandanpic.SQLiteStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "jandan_pic.db")
	store, err := jandanpic.OpenSQLiteStore(context.Background(), dbPath)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})
	return store
}

func TestSQLiteStore_FIFOAndDualDedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)

	createdAt := time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)

	added, err := store.Enqueue(ctx, jandan.Entry{
		ID:          100,
		Author:      "alice",
		Text:        "first",
		OO:          20,
		XX:          1,
		CreatedAt:   createdAt,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/pic1.jpg"},
	})
	require.NoError(t, err)
	assert.True(t, added)

	// Duplicate entry ID is ignored.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:        100,
		Author:    "alice",
		Text:      "first-again",
		OO:        30,
		XX:        1,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/other.jpg"},
	})
	require.NoError(t, err)
	assert.False(t, added)

	// Different entry ID with same normalized image URL (/large/ vs /mw600/) is ignored.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:        101,
		Author:    "bob",
		Text:      "repost",
		OO:        25,
		XX:        0,
		PictureURLs: []string{"http://img.wangmoyu.com/large/pic1.jpg"},
	})
	require.NoError(t, err)
	assert.False(t, added)

	// Entry with one duplicate URL and one brand-new URL keeps only the new URL.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:     102,
		Author: "carol",
		Text:   "mixed",
		OO:     40,
		XX:     2,
		PictureURLs: []string{
			"https://img.wangmoyu.com/large/pic1.jpg",
			"https://img.wangmoyu.com/mw600/pic2.gif",
			"https://img.wangmoyu.com/mw600/pic3.png",
		},
	})
	require.NoError(t, err)
	assert.True(t, added)

	// Earlier entry ID enqueued later still waits behind entry 100 and 102 (strict FIFO).
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:        95,
		Author:    "late-bloomer",
		Text:      "oo rose later",
		OO:        18,
		XX:        0,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/pic4.jpg"},
	})
	require.NoError(t, err)
	assert.True(t, added)

	// First dequeue -> 100
	e1, err := store.NextPendingEntry(ctx)
	require.NoError(t, err)
	require.NotNil(t, e1)
	assert.Equal(t, int64(100), e1.ID)
	assert.Equal(t, "first", e1.Text)
	require.Len(t, e1.Pictures, 1)
	assert.Equal(t, 1, e1.Pictures[0].Seq)
	assert.Equal(t, 1, e1.Pictures[0].Total)

	require.NoError(t, store.MarkPictureSent(ctx, e1.Pictures[0].ID, "ff-status-1"))
	done, err := store.CompleteEntryIfDone(ctx, e1.ID)
	require.NoError(t, err)
	assert.True(t, done)

	// Second dequeue -> 102 with 2 non-duplicate pictures renumbered 1/2, 2/2
	e2, err := store.NextPendingEntry(ctx)
	require.NoError(t, err)
	require.NotNil(t, e2)
	assert.Equal(t, int64(102), e2.ID)
	require.Len(t, e2.Pictures, 2)
	assert.Equal(t, 1, e2.Pictures[0].Seq)
	assert.Equal(t, 2, e2.Pictures[0].Total)
	assert.Equal(t, "https://img.wangmoyu.com/mw600/pic2.gif", e2.Pictures[0].URL)
	assert.Equal(t, 2, e2.Pictures[1].Seq)
	assert.Equal(t, 2, e2.Pictures[1].Total)
	assert.Equal(t, "https://img.wangmoyu.com/mw600/pic3.png", e2.Pictures[1].URL)

	// Mark first picture sent; entry must NOT complete yet (crash resume test).
	require.NoError(t, store.MarkPictureSent(ctx, e2.Pictures[0].ID, "ff-status-2"))
	done, err = store.CompleteEntryIfDone(ctx, e2.ID)
	require.NoError(t, err)
	assert.False(t, done)

	// NextPendingEntry still returns 102 with pic[0]=sent, pic[1]=pending.
	resumed, err := store.NextPendingEntry(ctx)
	require.NoError(t, err)
	require.NotNil(t, resumed)
	assert.Equal(t, int64(102), resumed.ID)
	assert.Equal(t, jandanpic.PictureSent, resumed.Pictures[0].State)
	assert.Equal(t, "ff-status-2", resumed.Pictures[0].StatusID)
	assert.Equal(t, jandanpic.PicturePending, resumed.Pictures[1].State)

	// Record retries and mark terminal on second picture.
	retries, err := store.RecordPictureRetry(ctx, resumed.Pictures[1].ID, "timeout")
	require.NoError(t, err)
	assert.Equal(t, 1, retries)

	require.NoError(t, store.MarkPictureTerminal(ctx, resumed.Pictures[1].ID, jandanpic.PictureFailed, "max retries"))
	done, err = store.CompleteEntryIfDone(ctx, resumed.ID)
	require.NoError(t, err)
	assert.True(t, done)

	// Third dequeue -> 95
	e3, err := store.NextPendingEntry(ctx)
	require.NoError(t, err)
	require.NotNil(t, e3)
	assert.Equal(t, int64(95), e3.ID)

	require.NoError(t, store.MarkPictureTerminal(ctx, e3.Pictures[0].ID, jandanpic.PictureUncertain, "http 500"))
	done, err = store.CompleteEntryIfDone(ctx, e3.ID)
	require.NoError(t, err)
	assert.True(t, done)

	// Queue now empty
	empty, err := store.NextPendingEntry(ctx)
	require.NoError(t, err)
	assert.Nil(t, empty)
}

func TestSQLiteStore_PersistsAcrossReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "persist.db")

	s1, err := jandanpic.OpenSQLiteStore(ctx, dbPath)
	require.NoError(t, err)
	added, err := s1.Enqueue(ctx, jandan.Entry{
		ID:        200,
		Text:      "survive restart",
		OO:        50,
		XX:        0,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/persist.jpg"},
	})
	require.NoError(t, err)
	require.True(t, added)
	require.NoError(t, s1.Close())

	s2, err := jandanpic.OpenSQLiteStore(ctx, dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	entry, err := s2.NextPendingEntry(ctx)
	require.NoError(t, err)
	require.NotNil(t, entry)
	assert.Equal(t, int64(200), entry.ID)
	assert.Equal(t, "survive restart", entry.Text)
}
