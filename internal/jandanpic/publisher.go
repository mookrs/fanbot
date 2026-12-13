package jandanpic

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mookrs/fango"
)

const (
	// MaxStatusRunes is Fanfou's maximum Status length in Unicode characters.
	MaxStatusRunes = 140

	maxBadRequestRetries = 2
	defaultMaxRetries    = 3
	defaultEntryInterval = 5 * time.Minute
	defaultImageInterval = 10 * time.Second
	defaultRetryDelay    = 2 * time.Second
	defaultIdleInterval  = 15 * time.Second
)

// PublisherConfig configures pacing and retries for Publisher.
type PublisherConfig struct {
	EntryInterval time.Duration
	ImageInterval time.Duration
	IdleInterval  time.Duration
	RetryDelay    time.Duration
	MaxRetries    int
	Logger        *slog.Logger
	Sleep         SleepFunc
}

// Publisher drains pending Entries from Store in FIFO order and posts them via Poster.
type Publisher struct {
	store         Store
	fetcher       ImageFetcher
	poster        Poster
	entryInterval time.Duration
	imageInterval time.Duration
	idleInterval  time.Duration
	retryDelay    time.Duration
	maxRetries    int
	logger        *slog.Logger
	sleep         SleepFunc
}

// NewPublisher constructs a Publisher.
func NewPublisher(store Store, fetcher ImageFetcher, poster Poster, cfg PublisherConfig) *Publisher {
	entryInterval := cfg.EntryInterval
	if entryInterval <= 0 {
		entryInterval = defaultEntryInterval
	}
	imageInterval := cfg.ImageInterval
	if imageInterval <= 0 {
		imageInterval = defaultImageInterval
	}
	idleInterval := cfg.IdleInterval
	if idleInterval <= 0 {
		idleInterval = min(defaultIdleInterval, entryInterval)
	}
	retryDelay := cfg.RetryDelay
	if retryDelay <= 0 {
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
	return &Publisher{
		store:         store,
		fetcher:       fetcher,
		poster:        poster,
		entryInterval: entryInterval,
		imageInterval: imageInterval,
		idleInterval:  idleInterval,
		retryDelay:    retryDelay,
		maxRetries:    maxRetries,
		logger:        logger,
		sleep:         sleep,
	}
}

// PublishNext dequeues the oldest pending Entry and publishes all of its pending Pictures.
// Pictures within the same Entry are separated by ImageInterval.
// Returns (false, nil) when no pending Entry exists.
func (p *Publisher) PublishNext(ctx context.Context) (bool, error) {
	entry, err := p.store.NextPendingEntry(ctx)
	if err != nil {
		return false, fmt.Errorf("load next pending entry: %w", err)
	}
	if entry == nil {
		return false, nil
	}

	processedInEntry := 0
	for _, pic := range entry.Pictures {
		if pic.State != PicturePending {
			continue
		}
		if processedInEntry > 0 {
			if err := p.sleep(ctx, p.imageInterval); err != nil {
				return false, err
			}
		}
		if err := p.publishPicture(ctx, entry, pic); err != nil {
			return false, err
		}
		processedInEntry++
	}

	if _, err := p.store.CompleteEntryIfDone(ctx, entry.ID); err != nil {
		return false, fmt.Errorf("complete entry %d: %w", entry.ID, err)
	}
	return true, nil
}

// Run continuously publishes pending Entries paced by EntryInterval until ctx is canceled.
func (p *Publisher) Run(ctx context.Context) error {
	for {
		published, err := p.PublishNext(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if _, isAuth := errors.AsType[*fanfou.AuthError](err); isAuth {
				p.logger.Error("fanfou auth error; keeping entry pending and backing off",
					"backoff", p.entryInterval,
					"error", err,
				)
			} else {
				p.logger.Warn("publish cycle error; backing off",
					"backoff", p.entryInterval,
					"error", err,
				)
			}
			if err := p.sleep(ctx, p.entryInterval); err != nil {
				return err
			}
			continue
		}

		wait := p.idleInterval
		if published {
			wait = p.entryInterval
		}
		if err := p.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (p *Publisher) publishPicture(ctx context.Context, entry *QueuedEntry, pic Picture) error {
	img, terminal, err := p.fetchWithRetry(ctx, entry.ID, pic)
	if err != nil || terminal {
		return err
	}

	fallbackURL := ""
	if img.LinkOnly {
		fallbackURL = img.FallbackURL
	}
	status := formatStatus(entry.Text, pic.Seq, pic.Total, fallbackURL)

	return p.postWithRetry(ctx, entry.ID, pic, status, img)
}

func (p *Publisher) fetchWithRetry(ctx context.Context, entryID int64, pic Picture) (FetchedImage, bool, error) {
	for {
		img, err := p.fetcher.Fetch(ctx, pic.URL)
		if err == nil {
			return img, false, nil
		}
		if ctx.Err() != nil {
			return FetchedImage{}, false, ctx.Err()
		}

		retries, recErr := p.store.RecordPictureRetry(ctx, pic.ID, err.Error())
		if recErr != nil {
			return FetchedImage{}, false, recErr
		}
		if retries >= p.maxRetries {
			p.logger.Warn("picture download exhausted retries; marking failed",
				"entry_id", entryID,
				"picture_id", pic.ID,
				"url", pic.URL,
				"retries", retries,
				"error", err,
			)
			if markErr := p.store.MarkPictureTerminal(ctx, pic.ID, PictureFailed, err.Error()); markErr != nil {
				return FetchedImage{}, false, markErr
			}
			return FetchedImage{}, true, nil
		}

		p.logger.Warn("picture download failed; retrying",
			"entry_id", entryID,
			"picture_id", pic.ID,
			"url", pic.URL,
			"attempt", retries,
			"error", err,
		)
		if err := p.sleep(ctx, p.retryDelay); err != nil {
			return FetchedImage{}, false, err
		}
	}
}

func (p *Publisher) postWithRetry(ctx context.Context, entryID int64, pic Picture, initialStatus string, img FetchedImage) error {
	status := initialStatus
	badReqRetries := 0

	for {
		var (
			statusID string
			err      error
		)
		if img.LinkOnly {
			statusID, err = p.poster.PostText(ctx, status)
		} else {
			statusID, err = p.poster.PostPhoto(ctx, status, img.Filename, img.Data)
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
				"link_only", img.LinkOnly,
				"status_id", statusID,
			)
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if _, isAuth := errors.AsType[*fanfou.AuthError](err); isAuth {
			return fmt.Errorf("post entry %d picture %d: %w", entryID, pic.ID, err)
		}

		if _, isBadReq := errors.AsType[*fanfou.BadRequestError](err); isBadReq && badReqRetries < maxBadRequestRetries {
			badReqRetries++
			status = appendDotWithinLimit(status)
			p.logger.Warn("fanfou returned 400; appending dot and retrying",
				"entry_id", entryID,
				"picture_id", pic.ID,
				"retry", badReqRetries,
				"error", err,
			)
			if err := p.sleep(ctx, p.retryDelay); err != nil {
				return err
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

		retries, recErr := p.store.RecordPictureRetry(ctx, pic.ID, err.Error())
		if recErr != nil {
			return recErr
		}
		if retries >= p.maxRetries {
			p.logger.Warn("picture publish exhausted retries; marking failed",
				"entry_id", entryID,
				"picture_id", pic.ID,
				"retries", retries,
				"error", err,
			)
			return p.store.MarkPictureTerminal(ctx, pic.ID, PictureFailed, err.Error())
		}

		p.logger.Warn("picture publish failed; retrying",
			"entry_id", entryID,
			"picture_id", pic.ID,
			"attempt", retries,
			"error", err,
		)
		if err := p.sleep(ctx, p.retryDelay); err != nil {
			return err
		}
	}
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

func appendDotWithinLimit(status string) string {
	if utf8.RuneCountInString(status) < MaxStatusRunes {
		return status + "."
	}
	return truncateRunes(status, MaxStatusRunes-1) + "."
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
