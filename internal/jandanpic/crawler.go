package jandanpic

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/mookrs/fanbot/internal/jandan"
)

// SleepFunc waits for d or returns early if ctx is canceled.
type SleepFunc func(ctx context.Context, d time.Duration) error

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// CrawlerConfig configures how Crawler fetches and throttles Jandan pages.
type CrawlerConfig struct {
	Interval  time.Duration
	Pages     int
	PageDelay time.Duration
	Logger    *slog.Logger
	Sleep     SleepFunc
}

// CrawlStats summarizes one crawl cycle.
type CrawlStats struct {
	PagesFetched    int
	EntriesScanned  int
	EntriesAccepted int
	EntriesEnqueued int
}

// Crawler periodically fetches Jandan pic pages, scores Entries, and enqueues accepted ones.
type Crawler struct {
	source    jandan.Source
	scorer    Scorer
	store     Store
	interval  time.Duration
	pages     int
	pageDelay time.Duration
	logger    *slog.Logger
	sleep     SleepFunc
}

// NewCrawler constructs a Crawler.
func NewCrawler(source jandan.Source, scorer Scorer, store Store, cfg CrawlerConfig) *Crawler {
	pages := cfg.Pages
	if pages <= 0 {
		pages = 5
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sleep := cfg.Sleep
	if sleep == nil {
		sleep = defaultSleep
	}
	return &Crawler{
		source:    source,
		scorer:    scorer,
		store:     store,
		interval:  interval,
		pages:     pages,
		pageDelay: cfg.PageDelay,
		logger:    logger,
		sleep:     sleep,
	}
}

// CrawlOnce fetches up to cfg.Pages pages backwards from the latest page,
// scores each Entry, and enqueues accepted Entries in ascending ID order.
func (c *Crawler) CrawlOnce(ctx context.Context) (CrawlStats, error) {
	var stats CrawlStats
	seen := make(map[int64]jandan.Entry)

	firstPage, err := c.source.LoadPage(ctx, 0)
	if err != nil {
		return stats, fmt.Errorf("fetch latest page: %w", err)
	}
	stats.PagesFetched++
	collectEntries(seen, firstPage.Entries)

	var fetchErr error
	nextPage := firstPage.CurrentPage - 1
	for i := 1; i < c.pages && nextPage > 0; i++ {
		if err := c.sleep(ctx, c.pageDelay); err != nil {
			fetchErr = err
			break
		}
		p, err := c.source.LoadPage(ctx, nextPage)
		if err != nil {
			fetchErr = fmt.Errorf("fetch page %d: %w", nextPage, err)
			break
		}
		stats.PagesFetched++
		collectEntries(seen, p.Entries)
		nextPage--
	}

	entries := make([]jandan.Entry, 0, len(seen))
	for _, e := range seen {
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b jandan.Entry) int {
		return cmp.Compare(a.ID, b.ID)
	})

	stats.EntriesScanned = len(entries)
	for _, e := range entries {
		if !c.scorer.Accept(e) {
			continue
		}
		stats.EntriesAccepted++
		added, err := c.store.Enqueue(ctx, e, c.scorer.Score(e))
		if err != nil {
			return stats, fmt.Errorf("enqueue entry %d: %w", e.ID, err)
		}
		if added {
			stats.EntriesEnqueued++
		}
	}

	return stats, fetchErr
}

// Run executes CrawlOnce immediately and then on every Interval until ctx is canceled.
func (c *Crawler) Run(ctx context.Context) error {
	for {
		stats, err := c.CrawlOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.logger.Warn("crawl cycle finished with error",
				"pages", stats.PagesFetched,
				"scanned", stats.EntriesScanned,
				"accepted", stats.EntriesAccepted,
				"enqueued", stats.EntriesEnqueued,
				"error", err,
			)
		} else {
			c.logger.Info("crawl cycle complete",
				"pages", stats.PagesFetched,
				"scanned", stats.EntriesScanned,
				"accepted", stats.EntriesAccepted,
				"enqueued", stats.EntriesEnqueued,
			)
		}

		if err := c.sleep(ctx, c.interval); err != nil {
			return err
		}
	}
}

func collectEntries(dst map[int64]jandan.Entry, entries []jandan.Entry) {
	for _, e := range entries {
		if _, exists := dst[e.ID]; !exists {
			dst[e.ID] = e
		}
	}
}
