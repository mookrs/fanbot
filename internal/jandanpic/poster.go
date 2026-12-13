package jandanpic

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"

	"github.com/mookrs/fango"
)

// Poster publishes a Status (with or without a Photo) to Fanfou.
type Poster interface {
	PostPhoto(ctx context.Context, status, filename string, data []byte) (statusID string, err error)
	PostText(ctx context.Context, status string) (statusID string, err error)
}

// FanfouPoster adapts a fango *fanfou.Client to Poster.
type FanfouPoster struct {
	client *fanfou.Client
	source string
}

// NewFanfouPoster constructs a FanfouPoster using the given fango Client.
func NewFanfouPoster(client *fanfou.Client, source string) *FanfouPoster {
	return &FanfouPoster{
		client: client,
		source: source,
	}
}

// PostPhoto uploads photo bytes along with status text to Fanfou.
func (p *FanfouPoster) PostPhoto(ctx context.Context, status, filename string, data []byte) (string, error) {
	posted, err := p.client.Photos.Upload(ctx, bytes.NewReader(data), filename, fanfou.UploadParams{
		Status: status,
		Source: p.source,
	})
	if err != nil {
		return "", err
	}
	return posted.ID, nil
}

// PostText publishes a text-only Status to Fanfou.
func (p *FanfouPoster) PostText(ctx context.Context, status string) (string, error) {
	posted, err := p.client.Statuses.Update(ctx, status, fanfou.UpdateParams{
		Source: p.source,
	})
	if err != nil {
		return "", err
	}
	return posted.ID, nil
}

// DryRunPoster logs statuses instead of calling Fanfou.
type DryRunPoster struct {
	logger *slog.Logger
	seq    int
}

// NewDryRunPoster constructs a DryRunPoster that logs outgoing posts.
func NewDryRunPoster(logger *slog.Logger) *DryRunPoster {
	if logger == nil {
		logger = slog.Default()
	}
	return &DryRunPoster{logger: logger}
}

// PostPhoto logs the photo upload without calling Fanfou.
func (p *DryRunPoster) PostPhoto(_ context.Context, status, filename string, data []byte) (string, error) {
	p.seq++
	id := fmt.Sprintf("dry-run-photo-%d", p.seq)
	p.logger.Info("dry-run photo status",
		"status", status,
		"filename", filename,
		"bytes", len(data),
		"status_id", id,
	)
	return id, nil
}

// PostText logs the text status without calling Fanfou.
func (p *DryRunPoster) PostText(_ context.Context, status string) (string, error) {
	p.seq++
	id := fmt.Sprintf("dry-run-text-%d", p.seq)
	p.logger.Info("dry-run text status",
		"status", status,
		"status_id", id,
	)
	return id, nil
}
