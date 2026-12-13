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

	maxBadRequestRetries   = 2
	defaultMaxRetries      = 3
	defaultEntryInterval   = 5 * time.Minute
	defaultPictureInterval = 10 * time.Second
	defaultRetryDelay      = 2 * time.Second
	defaultIdleInterval    = 15 * time.Second
	maxBackoffShift        = 6
)

// PublisherConfig configures pacing and retries for Publisher.
type PublisherConfig struct {
	EntryInterval   time.Duration
	PictureInterval time.Duration
	IdleInterval    time.Duration
	RetryDelay      time.Duration
	MaxRetries      int
	Logger          *slog.Logger
	Sleep           SleepFunc
}

// Publisher drains pending Entries from Store in FIFO order and publishes them via StatusClient.
type Publisher struct {
	store           Store
	downloader      PictureDownloader
	client          StatusClient
	entryInterval   time.Duration
	pictureInterval time.Duration
	idleInterval    time.Duration
	retryDelay      time.Duration
	maxRetries      int
	logger          *slog.Logger
	sleep           SleepFunc
}

// NewPublisher constructs a Publisher.
// Explicitly configured 0s durations for PictureInterval and RetryDelay are preserved;
// negative values fall back to defaults.
func NewPublisher(store Store, downloader PictureDownloader, client StatusClient, cfg PublisherConfig) *Publisher {
	entryInterval := cfg.EntryInterval
	if entryInterval <= 0 {
		entryInterval = defaultEntryInterval
	}
	pictureInterval := cfg.PictureInterval
	if pictureInterval < 0 {
		pictureInterval = defaultPictureInterval
	}
	idleInterval := cfg.IdleInterval
	if idleInterval <= 0 {
		idleInterval = min(defaultIdleInterval, entryInterval)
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
	return &Publisher{
		store:           store,
		downloader:      downloader,
		client:          client,
		entryInterval:   entryInterval,
		pictureInterval: pictureInterval,
		idleInterval:    idleInterval,
		retryDelay:      retryDelay,
		maxRetries:      maxRetries,
		logger:          logger,
		sleep:           sleep,
	}
}

// PublishNext dequeues the oldest pending Entry and publishes all of its pending Pictures.
// Pictures within the same Entry are separated by PictureInterval.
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
		if processedInEntry > 0 && p.pictureInterval > 0 {
			if err := p.sleep(ctx, p.pictureInterval); err != nil {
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
