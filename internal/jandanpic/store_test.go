package jandanpic_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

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

func TestSQLiteStore_BatchRankingRefreshAndDualDedup(t *testing.T) {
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
	}, 17)
	require.NoError(t, err)
	assert.True(t, added)

	// Re-enqueuing an existing pending entry refreshes its OO/XX/score without duplicating it.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:          100,
		Author:      "alice",
		Text:        "first-again",
		OO:          120,
		XX:          2,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/other.jpg"},
	}, 114)
	require.NoError(t, err)
	assert.False(t, added)

	// Different entry ID with same normalized image URL (/large/ vs /mw600/) is ignored.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:          101,
		Author:      "bob",
		Text:        "repost",
		OO:          25,
		XX:          0,
		PictureURLs: []string{"http://img.wangmoyu.com/large/pic1.jpg"},
	}, 25)
	require.NoError(t, err)
	assert.False(t, added)

	// Entry with one duplicate URL and two brand-new URLs keeps only the new URLs.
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
	}, 34)
	require.NoError(t, err)
	assert.True(t, added)

	// Tied score with 100, lower ID 95 should win tie-breaker.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:          95,
		Author:      "late-bloomer",
		Text:        "tied-high",
		OO:          114,
		XX:          0,
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/pic4.jpg"},
	}, 114)
	require.NoError(t, err)
	assert.True(t, added)

	// Top 2 selection -> [95 (score 114, older ID), 100 (refreshed score 114)].
	batch, err := store.SelectBatchEntries(ctx, 2)
	require.NoError(t, err)
	require.Len(t, batch, 2)
	assert.Equal(t, int64(95), batch[0].ID)
	assert.Equal(t, 114, batch[0].Score)
	assert.Equal(t, int64(100), batch[1].ID)
	assert.Equal(t, 120, batch[1].OO)
	assert.Equal(t, 114, batch[1].Score)
	assert.Equal(t, "first", batch[1].Text)
	require.Len(t, batch[1].Pictures, 1)
	assert.Equal(t, 1, batch[1].Pictures[0].Seq)
	assert.Equal(t, 1, batch[1].Pictures[0].Total)

	// Complete 95 and 100.
	require.NoError(t, store.MarkPictureSent(ctx, batch[0].Pictures[0].ID, "ff-1"))
	done, err := store.CompleteEntryIfDone(ctx, batch[0].ID)
	require.NoError(t, err)
	assert.True(t, done)

	require.NoError(t, store.MarkPictureSent(ctx, batch[1].Pictures[0].ID, "ff-2"))
	done, err = store.CompleteEntryIfDone(ctx, batch[1].ID)
	require.NoError(t, err)
	assert.True(t, done)

	// Remaining entry 102 has 2 non-duplicate pictures renumbered 1/2, 2/2.
	batch2, err := store.SelectBatchEntries(ctx, 5)
	require.NoError(t, err)
	require.Len(t, batch2, 1)
	e2 := batch2[0]
	assert.Equal(t, int64(102), e2.ID)
	require.Len(t, e2.Pictures, 2)
	assert.Equal(t, 1, e2.Pictures[0].Seq)
	assert.Equal(t, 2, e2.Pictures[0].Total)
	assert.Equal(t, "https://img.wangmoyu.com/mw600/pic2.gif", e2.Pictures[0].URL)
	assert.Equal(t, 2, e2.Pictures[1].Seq)
	assert.Equal(t, 2, e2.Pictures[1].Total)

	// No partial entry yet.
	partial, err := store.NextPartialEntry(ctx)
	require.NoError(t, err)
	assert.Nil(t, partial)

	// Mark first picture sent; entry must NOT complete yet and must appear as NextPartialEntry.
	require.NoError(t, store.MarkPictureSent(ctx, e2.Pictures[0].ID, "ff-3"))
	done, err = store.CompleteEntryIfDone(ctx, e2.ID)
	require.NoError(t, err)
	assert.False(t, done)

	partial, err = store.NextPartialEntry(ctx)
	require.NoError(t, err)
	require.NotNil(t, partial)
	assert.Equal(t, int64(102), partial.ID)
	assert.Equal(t, jandanpic.PictureSent, partial.Pictures[0].State)
	assert.Equal(t, "ff-3", partial.Pictures[0].StatusID)
	assert.Equal(t, jandanpic.PicturePending, partial.Pictures[1].State)

	// Record retries and mark terminal on second picture.
	retries, err := store.RecordPictureRetry(ctx, partial.Pictures[1].ID, "timeout")
	require.NoError(t, err)
	assert.Equal(t, 1, retries)

	require.NoError(t, store.MarkPictureTerminal(ctx, partial.Pictures[1].ID, jandanpic.PictureFailed, "max retries"))
	done, err = store.CompleteEntryIfDone(ctx, partial.ID)
	require.NoError(t, err)
	assert.True(t, done)

	// Queue now empty.
	empty, err := store.SelectBatchEntries(ctx, 5)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestSQLiteStore_ExpirePendingEntries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// Stale entry (30h old by posted_at) -> should expire.
	added, err := store.Enqueue(ctx, jandan.Entry{
		ID:          301,
		Text:        "old",
		OO:          50,
		CreatedAt:   now.Add(-30 * time.Hour),
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/old.jpg"},
	}, 50)
	require.NoError(t, err)
	require.True(t, added)

	// Fresh entry (2h old by posted_at) -> should remain pending.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:          302,
		Text:        "fresh",
		OO:          30,
		CreatedAt:   now.Add(-2 * time.Hour),
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/fresh.jpg"},
	}, 30)
	require.NoError(t, err)
	require.True(t, added)

	// Stale entry that is already partially sent -> must NOT expire.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:        303,
		Text:      "partial-old",
		OO:        40,
		CreatedAt: now.Add(-30 * time.Hour),
		PictureURLs: []string{
			"https://img.wangmoyu.com/mw600/p1.jpg",
			"https://img.wangmoyu.com/mw600/p2.jpg",
		},
	}, 40)
	require.NoError(t, err)
	require.True(t, added)

	batch, err := store.SelectBatchEntries(ctx, 10)
	require.NoError(t, err)
	var entry303 *jandanpic.QueuedEntry
	for _, e := range batch {
		if e.ID == 303 {
			entry303 = e
		}
	}
	require.NotNil(t, entry303)
	require.NoError(t, store.MarkPictureSent(ctx, entry303.Pictures[0].ID, "ff-partial"))

	expired, err := store.ExpirePendingEntries(ctx, now.Add(-24*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, int64(1), expired)

	// Re-enqueuing expired entry 301 must NOT re-add or revive it.
	added, err = store.Enqueue(ctx, jandan.Entry{
		ID:          301,
		Text:        "old",
		OO:          999,
		CreatedAt:   now.Add(-30 * time.Hour),
		PictureURLs: []string{"https://img.wangmoyu.com/mw600/old.jpg"},
	}, 999)
	require.NoError(t, err)
	assert.False(t, added)

	remaining, err := store.SelectBatchEntries(ctx, 10)
	require.NoError(t, err)
	require.Len(t, remaining, 2)
	assert.Equal(t, []int64{303, 302}, []int64{remaining[0].ID, remaining[1].ID})
}

func TestSQLiteStore_PersistsAcrossReopenAndMigratesLegacySchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Simulate an existing DB created before the score column existed.
	rawDB, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = rawDB.ExecContext(ctx, `
		CREATE TABLE entries (
			queue_seq   INTEGER PRIMARY KEY AUTOINCREMENT,
			entry_id    INTEGER NOT NULL UNIQUE,
			author      TEXT NOT NULL DEFAULT '',
			text        TEXT NOT NULL DEFAULT '',
			oo          INTEGER NOT NULL DEFAULT 0,
			xx          INTEGER NOT NULL DEFAULT 0,
			posted_at   TEXT NOT NULL DEFAULT '',
			enqueued_at TEXT NOT NULL,
			state       TEXT NOT NULL DEFAULT 'pending'
		);
		CREATE TABLE pictures (
			id             INTEGER PRIMARY KEY AUTOINCREMENT,
			entry_id       INTEGER NOT NULL REFERENCES entries(entry_id),
			seq            INTEGER NOT NULL,
			total          INTEGER NOT NULL,
			url            TEXT NOT NULL,
			normalized_url TEXT NOT NULL UNIQUE,
			state          TEXT NOT NULL DEFAULT 'pending',
			status_id      TEXT NOT NULL DEFAULT '',
			retries        INTEGER NOT NULL DEFAULT 0,
			last_error     TEXT NOT NULL DEFAULT '',
			updated_at     TEXT NOT NULL,
			UNIQUE(entry_id, seq)
		);
		INSERT INTO entries (entry_id, author, text, oo, xx, posted_at, enqueued_at, state)
		VALUES (200, 'alice', 'legacy row', 50, 2, '2026-12-14T10:00:00Z', '2026-12-14T10:05:00Z', 'pending');
		INSERT INTO pictures (entry_id, seq, total, url, normalized_url, state, updated_at)
		VALUES (200, 1, 1, 'https://img.wangmoyu.com/mw600/legacy.jpg', 'https://img.wangmoyu.com/legacy.jpg', 'pending', '2026-12-14T10:05:00Z');
	`)
	require.NoError(t, err)
	require.NoError(t, rawDB.Close())

	store, err := jandanpic.OpenSQLiteStore(ctx, dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	entries, err := store.SelectBatchEntries(ctx, 5)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, int64(200), entries[0].ID)
	assert.Equal(t, 44, entries[0].Score) // backfilled: 50 - 2*3
}
