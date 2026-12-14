package jandanpic_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/jandan"
	"github.com/mookrs/fanbot/internal/jandanpic"
)

type fakeSource struct {
	pages   map[int]jandan.Page
	errOn   map[int]error
	fetched []int
}

func (f *fakeSource) LoadPage(_ context.Context, page int) (jandan.Page, error) {
	f.fetched = append(f.fetched, page)
	if err := f.errOn[page]; err != nil {
		return jandan.Page{}, err
	}
	return f.pages[page], nil
}

func TestCrawler_CrawlOnce(t *testing.T) {
	t.Parallel()

	t.Run("scans N pages with delay, filters by scorer, persists scores, picks up late bloomers, and refreshes pending votes", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)

		src := &fakeSource{
			pages: map[int]jandan.Page{
				0: {
					CurrentPage: 100,
					TotalPages:  100,
					Entries: []jandan.Entry{
						{ID: 5003, OO: 10, XX: 0, PictureURLs: []string{"https://img.wangmoyu.com/mw600/5003.jpg"}}, // below threshold on pass 1
						{ID: 5002, OO: 20, XX: 1, PictureURLs: []string{"https://img.wangmoyu.com/mw600/5002.jpg"}}, // score 17
					},
				},
				99: {
					CurrentPage: 99,
					TotalPages:  100,
					Entries: []jandan.Entry{
						{ID: 5002, OO: 20, XX: 1, PictureURLs: []string{"https://img.wangmoyu.com/mw600/5002.jpg"}}, // page-shift overlap
						{ID: 5001, OO: 30, XX: 2, PictureURLs: []string{"https://img.wangmoyu.com/mw600/5001.jpg"}}, // score 24
					},
				},
				98: {
					CurrentPage: 98,
					TotalPages:  100,
					Entries: []jandan.Entry{
						{ID: 5000, OO: 15, XX: 6, PictureURLs: []string{"https://img.wangmoyu.com/mw600/5000.jpg"}}, // xx*3 > oo
						{ID: 4999, OO: 18, XX: 0, PictureURLs: []string{"https://img.wangmoyu.com/mw600/4999.jpg"}}, // score 18
					},
				},
			},
		}

		var sleeps []time.Duration
		crawler := jandanpic.NewCrawler(src, jandanpic.NewThresholdScorer(15, 3), store, jandanpic.CrawlerConfig{
			Pages:     3,
			PageDelay: 3 * time.Second,
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		})

		stats, err := crawler.CrawlOnce(ctx)
		require.NoError(t, err)
		assert.Equal(t, []int{0, 99, 98}, src.fetched)
		assert.Equal(t, []time.Duration{3 * time.Second, 3 * time.Second}, sleeps)
		assert.Equal(t, 3, stats.PagesFetched)
		assert.Equal(t, 3, stats.EntriesEnqueued)

		// Ranked by score DESC: 5001 (24), 4999 (18), 5002 (17).
		batch, err := store.SelectBatchEntries(ctx, 10)
		require.NoError(t, err)
		require.Len(t, batch, 3)
		assert.Equal(t, []int64{5001, 4999, 5002}, []int64{batch[0].ID, batch[1].ID, batch[2].ID})

		// On pass 2, entry 5003 crosses threshold AND pending entry 5002 explodes to OO=200!
		src.pages[0].Entries[0].OO = 25
		src.pages[0].Entries[1].OO = 200
		src.pages[99].Entries[0].OO = 200
		stats2, err := crawler.CrawlOnce(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, stats2.EntriesEnqueued)

		batch2, err := store.SelectBatchEntries(ctx, 10)
		require.NoError(t, err)
		require.Len(t, batch2, 4)
		// 5002 jumped to top with refreshed score 200 - 3 = 197, followed by 5003 (25), 5001 (24), 4999 (18).
		assert.Equal(t, []int64{5002, 5003, 5001, 4999}, []int64{batch2[0].ID, batch2[1].ID, batch2[2].ID, batch2[3].ID})
		assert.Equal(t, 197, batch2[0].Score)
	})

	t.Run("enqueues entries from earlier pages even if a later page fails", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		store := openTestStore(t)

		src := &fakeSource{
			pages: map[int]jandan.Page{
				0: {
					CurrentPage: 10,
					Entries: []jandan.Entry{
						{ID: 6001, OO: 25, XX: 0, PictureURLs: []string{"https://img.wangmoyu.com/mw600/6001.jpg"}},
					},
				},
			},
			errOn: map[int]error{
				9: errors.New("boom"),
			},
		}

		crawler := jandanpic.NewCrawler(src, jandanpic.NewThresholdScorer(15, 3), store, jandanpic.CrawlerConfig{
			Pages:     2,
			PageDelay: 0,
		})

		stats, err := crawler.CrawlOnce(ctx)
		require.ErrorContains(t, err, "boom")
		assert.Equal(t, 1, stats.PagesFetched)
		assert.Equal(t, 1, stats.EntriesEnqueued)

		batch, err := store.SelectBatchEntries(ctx, 5)
		require.NoError(t, err)
		require.Len(t, batch, 1)
		assert.Equal(t, int64(6001), batch[0].ID)
	})
}
