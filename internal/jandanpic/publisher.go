package jandanpic

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mookrs/fango"
)

const (
	// MaxStatusRunes is Fanfou's maximum Status length in Unicode characters.
	MaxStatusRunes = 140

	maxBadRequestRetries   = 2
	defaultMaxRetries      = 3
	defaultBatchSize       = 5
	defaultCandidateTTL    = 24 * time.Hour
	defaultEntryInterval   = 20 * time.Second
	defaultPictureInterval = 10 * time.Second
	defaultRetryDelay      = 2 * time.Second
	maxBackoffShift        = 6
)

// PublisherConfig configures scheduled Batch publishing, pacing, and retries for Publisher.
type PublisherConfig struct {
	Schedule        *Schedule
	BatchSize       int
	CandidateTTL    time.Duration
	EntryInterval   time.Duration
	PictureInterval time.Duration
	RetryDelay      time.Duration
	MaxRetries      int
	Logger          *slog.Logger
	Sleep           SleepFunc
	Now             func() time.Time
}

// BatchStats summarizes one Batch publishing execution.
type BatchStats struct {
	ExpiredEntries   int64
	SelectedEntries  int
	PublishedEntries int
}

// Publisher triggers on daily Publish Slots, expires stale candidates, selects the highest-scored
// Batch from Store, and publishes Entries from lowest to highest score via StatusClient.
type Publisher struct {
	store           Store
	downloader      PictureDownloader
	client          StatusClient
	schedule        *Schedule
	batchSize       int
	candidateTTL    time.Duration
	entryInterval   time.Duration
	pictureInterval time.Duration
	retryDelay      time.Duration
	maxRetries      int
	logger          *slog.Logger
	sleep           SleepFunc
	now             func() time.Time
}

// NewPublisher constructs a Publisher.
// Explicitly configured 0 durations for CandidateTTL, EntryInterval, PictureInterval, and RetryDelay
// are preserved; negative values fall back to defaults.
func NewPublisher(store Store, downloader PictureDownloader, client StatusClient, cfg PublisherConfig) *Publisher {
	sched := cfg.Schedule
	if sched == nil {
		sched = DefaultSchedule()
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	candidateTTL := cfg.CandidateTTL
	if candidateTTL < 0 {
		candidateTTL = defaultCandidateTTL
	}
	entryInterval := cfg.EntryInterval
	if entryInterval < 0 {
		entryInterval = defaultEntryInterval
	}
	pictureInterval := cfg.PictureInterval
	if pictureInterval < 0 {
		pictureInterval = defaultPictureInterval
	}
	retryDelay := cfg.RetryDelay
	if retryDelay < 0 {
		retryDelay = defaultRetryDelay
	}
	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = defaultMaxRetries
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sleep := cfg.Sleep
	if sleep == nil {
		sleep = defaultSleep
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Publisher{
		store:           store,
		downloader:      downloader,
		client:          client,
		schedule:        sched,
		batchSize:       batchSize,
		candidateTTL:    candidateTTL,
		entryInterval:   entryInterval,
		pictureInterval: pictureInterval,
		retryDelay:      retryDelay,
		maxRetries:      maxRetries,
		logger:          logger,
		sleep:           sleep,
		now:             nowFn,
	}
}

// ResumePartialEntries finishes any multi-picture Entries that were interrupted mid-publish
// in a previous run. Returns the number of Entries completed.
func (p *Publisher) ResumePartialEntries(ctx context.Context) (int, error) {
	resumed := 0
	for {
		partial, err := p.store.NextPartialEntry(ctx)
		if err != nil {
			return resumed, fmt.Errorf("load partial entry: %w", err)
		}
		if partial == nil {
			return resumed, nil
		}
		if resumed > 0 && p.entryInterval > 0 {
			if err := p.sleep(ctx, p.entryInterval); err != nil {
				return resumed, err
			}
		}
		if err := p.publishEntry(ctx, partial); err != nil {
			return resumed, err
		}
		resumed++
	}
}

// PublishBatch expires stale candidates, finishes any partially-sent Entries, selects the
// highest-scored Entries up to BatchSize, and publishes them from lowest to highest score
// so the hottest Entry lands at the top of the reverse-chronological Fanfou timeline.
func (p *Publisher) PublishBatch(ctx context.Context) (BatchStats, error) {
	var stats BatchStats

	if p.candidateTTL > 0 {
		expired, err := p.store.ExpirePendingEntries(ctx, p.now().Add(-p.candidateTTL))
		if err != nil {
			return stats, fmt.Errorf("expire pending entries: %w", err)
		}
		stats.ExpiredEntries = expired
	}

	resumed, err := p.ResumePartialEntries(ctx)
	stats.SelectedEntries += resumed
	stats.PublishedEntries += resumed
	if err != nil {
		return stats, err
	}

	remaining := p.batchSize - resumed
	if remaining <= 0 {
		return stats, nil
	}

	entries, err := p.store.SelectBatchEntries(ctx, remaining)
	if err != nil {
		return stats, fmt.Errorf("select batch entries: %w", err)
	}
	if len(entries) == 0 {
		return stats, nil
	}
	stats.SelectedEntries += len(entries)

	// Send lowest-scored Entry of the Top-N first and highest-scored last so the hottest
	// Entry sits at the top of followers' Fanfou timeline.
	slices.SortFunc(entries, func(a, b *QueuedEntry) int {
		if c := cmp.Compare(a.Score, b.Score); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	for _, entry := range entries {
		if stats.PublishedEntries > 0 && p.entryInterval > 0 {
			if err := p.sleep(ctx, p.entryInterval); err != nil {
				return stats, err
			}
		}
		if err := p.publishEntry(ctx, entry); err != nil {
			return stats, err
		}
		stats.PublishedEntries++
	}

	return stats, nil
}

// Run resumes any interrupted multi-picture Entries on startup, then waits for each daily
// Publish Slot and publishes one Batch per slot until ctx is canceled.
func (p *Publisher) Run(ctx context.Context) error {
	if resumed, err := p.ResumePartialEntries(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.logPublishError("startup partial resume failed; waiting for next publish slot", err)
	} else if resumed > 0 {
		p.logger.Info("resumed interrupted entries on startup", "entries", resumed)
	}

	cursor := p.now()
	for {
		nextSlot := p.schedule.Next(cursor)
		now := p.now()
		if wait := nextSlot.Sub(now); wait > 0 {
			p.logger.Info("waiting for next publish slot",
				"next_slot", nextSlot.Format(time.RFC3339),
				"wait", wait.Round(time.Second),
			)
			if err := p.sleep(ctx, wait); err != nil {
				return err
			}
		}

		stats, err := p.PublishBatch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			p.logPublishError("publish batch failed; waiting for next publish slot", err)
		} else {
			p.logger.Info("publish batch complete",
				"slot", nextSlot.Format("15:04"),
				"expired", stats.ExpiredEntries,
				"selected", stats.SelectedEntries,
				"published", stats.PublishedEntries,
			)
		}

		cursor = p.now()
		if !cursor.After(nextSlot) {
			cursor = nextSlot
		}
	}
}

func (p *Publisher) logPublishError(msg string, err error) {
	if _, isAuth := errors.AsType[*fanfou.AuthError](err); isAuth {
		p.logger.Error("fanfou auth error; keeping remaining entries pending until next publish slot",
			"error", err,
		)
		return
	}
	p.logger.Warn(msg, "error", err)
}

func (p *Publisher) publishEntry(ctx context.Context, entry *QueuedEntry) error {
	processedInEntry := 0
	for _, pic := range entry.Pictures {
		if pic.State != PicturePending {
			continue
		}
		if processedInEntry > 0 && p.pictureInterval > 0 {
			if err := p.sleep(ctx, p.pictureInterval); err != nil {
				return err
			}
		}
		if err := p.publishPicture(ctx, entry, pic); err != nil {
			return err
		}
		processedInEntry++
	}

	if _, err := p.store.CompleteEntryIfDone(ctx, entry.ID); err != nil {
		return fmt.Errorf("complete entry %d: %w", entry.ID, err)
	}
	return nil
}

func (p *Publisher) publishPicture(ctx context.Context, entry *QueuedEntry, pic Picture) error {
	downloaded, terminal, err := p.downloadWithRetry(ctx, entry.ID, pic)
	if err != nil || terminal {
		return err
	}

	fallbackURL := ""
	if downloaded.LinkOnly {
		fallbackURL = downloaded.FallbackURL
	}
	status := formatStatus(entry.Text, pic.Seq, pic.Total, fallbackURL)

	return p.deliverWithRetry(ctx, entry.ID, pic, status, fallbackURL, downloaded)
}

func (p *Publisher) downloadWithRetry(ctx context.Context, entryID int64, pic Picture) (DownloadedPicture, bool, error) {
	for {
		downloaded, err := p.downloader.Download(ctx, pic.URL)
		if err == nil {
			return downloaded, false, nil
		}
		if ctx.Err() != nil {
			return DownloadedPicture{}, false, ctx.Err()
		}

		terminal, retryErr := p.handleTransientFailure(ctx, entryID, pic.ID, "download", err)
		if retryErr != nil || terminal {
			return DownloadedPicture{}, terminal, retryErr
		}
	}
}

func (p *Publisher) deliverWithRetry(ctx context.Context, entryID int64, pic Picture, initialStatus, fallbackURL string, downloaded DownloadedPicture) error {
	status := initialStatus
	badReqRetries := 0

	for {
		var (
			statusID string
			err      error
		)
		if downloaded.LinkOnly {
			statusID, err = p.client.UpdateStatus(ctx, status)
		} else {
			statusID, err = p.client.UploadPhoto(ctx, status, downloaded.Filename, downloaded.Data)
		}

		if err == nil {
			if markErr := p.store.MarkPictureSent(ctx, pic.ID, statusID); markErr != nil {
				return markErr
			}
			p.logger.Info("published picture",
				"entry_id", entryID,
				"picture_id", pic.ID,
				"seq", pic.Seq,
				"total", pic.Total,
				"link_only", downloaded.LinkOnly,
				"status_id", statusID,
			)
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if _, isAuth := errors.AsType[*fanfou.AuthError](err); isAuth {
			return fmt.Errorf("publish entry %d picture %d: %w", entryID, pic.ID, err)
		}

		if _, isBadReq := errors.AsType[*fanfou.BadRequestError](err); isBadReq {
			if badReqRetries >= maxBadRequestRetries {
				p.logger.Warn("fanfou returned 400 after max retries; marking picture failed",
					"entry_id", entryID,
					"picture_id", pic.ID,
					"retries", badReqRetries,
					"error", err,
				)
				return p.store.MarkPictureTerminal(ctx, pic.ID, PictureFailed, err.Error())
			}
			badReqRetries++
			status = appendDotPreservingURL(status, fallbackURL)
			p.logger.Warn("fanfou returned 400; appending dot and retrying",
				"entry_id", entryID,
				"picture_id", pic.ID,
				"retry", badReqRetries,
				"error", err,
			)
			if p.retryDelay > 0 {
				if err := p.sleep(ctx, p.retryDelay); err != nil {
					return err
				}
			}
			continue
		}

		if apiErr, isAPI := errors.AsType[*fanfou.APIError](err); isAPI && apiErr.HTTP == http.StatusInternalServerError {
			p.logger.Warn("fanfou returned 500; marking picture uncertain without retry",
				"entry_id", entryID,
				"picture_id", pic.ID,
				"error", err,
			)
			return p.store.MarkPictureTerminal(ctx, pic.ID, PictureUncertain, err.Error())
		}

		terminal, retryErr := p.handleTransientFailure(ctx, entryID, pic.ID, "publish", err)
		if retryErr != nil || terminal {
			return retryErr
		}
	}
}

func (p *Publisher) handleTransientFailure(ctx context.Context, entryID, picID int64, stage string, cause error) (bool, error) {
	retries, recErr := p.store.RecordPictureRetry(ctx, picID, cause.Error())
	if recErr != nil {
		return false, recErr
	}
	if retries > p.maxRetries {
		p.logger.Warn("picture exhausted retries; marking failed",
			"stage", stage,
			"entry_id", entryID,
			"picture_id", picID,
			"retries", p.maxRetries,
			"error", cause,
		)
		if markErr := p.store.MarkPictureTerminal(ctx, picID, PictureFailed, cause.Error()); markErr != nil {
			return false, markErr
		}
		return true, nil
	}

	backoff := p.retryDelay << min(retries-1, maxBackoffShift)
	p.logger.Warn("picture operation failed; retrying with backoff",
		"stage", stage,
		"entry_id", entryID,
		"picture_id", picID,
		"retry", retries,
		"backoff", backoff,
		"error", cause,
	)
	if backoff > 0 {
		if err := p.sleep(ctx, backoff); err != nil {
			return false, err
		}
	}
	return false, nil
}

func formatStatus(entryText string, seq, total int, fallbackURL string) string {
	prefix := ""
	if total > 1 {
		prefix = fmt.Sprintf("(%d/%d) ", seq, total)
	}

	body := ""
	if seq == 1 {
		body = strings.TrimSpace(entryText)
	}

	if fallbackURL == "" {
		if body == "" {
			return strings.TrimSpace(prefix)
		}
		full := prefix + body
		if utf8.RuneCountInString(full) <= MaxStatusRunes {
			return full
		}
		avail := MaxStatusRunes - utf8.RuneCountInString(prefix) - 1
		if avail <= 0 {
			return truncateRunes(full, MaxStatusRunes)
		}
		return prefix + truncateRunes(body, avail) + "…"
	}

	if body == "" {
		if prefix == "" {
			return fallbackURL
		}
		return strings.TrimSpace(prefix) + " " + fallbackURL
	}

	suffix := " " + fallbackURL
	avail := MaxStatusRunes - utf8.RuneCountInString(prefix) - utf8.RuneCountInString(suffix)
	if avail <= 0 {
		if prefix == "" {
			return fallbackURL
		}
		return strings.TrimSpace(prefix) + suffix
	}
	if utf8.RuneCountInString(body) <= avail {
		return prefix + body + suffix
	}
	if avail == 1 {
		return prefix + "…" + suffix
	}
	return prefix + truncateRunes(body, avail-1) + "…" + suffix
}

// appendDotPreservingURL appends "." to disambiguate a duplicate Status on HTTP 400
// while keeping the length within MaxStatusRunes and never mutating fallbackURL.
func appendDotPreservingURL(status, fallbackURL string) string {
	if fallbackURL == "" {
		if utf8.RuneCountInString(status) < MaxStatusRunes {
			return status + "."
		}
		return truncateRunes(status, MaxStatusRunes-1) + "."
	}

	suffix := " " + fallbackURL
	if status == fallbackURL {
		return "." + suffix
	}
	if head, ok := strings.CutSuffix(status, suffix); ok {
		maxHead := MaxStatusRunes - utf8.RuneCountInString(suffix)
		if maxHead <= 1 {
			return "." + suffix
		}
		if utf8.RuneCountInString(head) < maxHead {
			return head + "." + suffix
		}
		return truncateRunes(head, maxHead-1) + "." + suffix
	}
	return status
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}
