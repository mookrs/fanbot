package jandanpic

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"

	"github.com/mookrs/fango"
)

// StatusClient publishes a Status (with or without a Photo) to Fanfou.
type StatusClient interface {
	UploadPhoto(ctx context.Context, status, filename string, data []byte) (statusID string, err error)
	UpdateStatus(ctx context.Context, status string) (statusID string, err error)
}

// FanfouClient adapts a fango *fanfou.Client to StatusClient.
type FanfouClient struct {
	client *fanfou.Client
	source string
}

// NewFanfouClient constructs a FanfouClient using the given fango Client.
func NewFanfouClient(client *fanfou.Client, source string) *FanfouClient {
	return &FanfouClient{
		client: client,
		source: source,
	}
}

// UploadPhoto uploads photo bytes along with status text to Fanfou.
func (c *FanfouClient) UploadPhoto(ctx context.Context, status, filename string, data []byte) (string, error) {
	statusObj, err := c.client.Photos.Upload(ctx, bytes.NewReader(data), filename, fanfou.UploadParams{
		Status: status,
		Source: c.source,
	})
	if err != nil {
		return "", err
	}
	return statusObj.ID, nil
}

// UpdateStatus publishes a text-only Status to Fanfou.
func (c *FanfouClient) UpdateStatus(ctx context.Context, status string) (string, error) {
	statusObj, err := c.client.Statuses.Update(ctx, status, fanfou.UpdateParams{
		Source: c.source,
	})
	if err != nil {
		return "", err
	}
	return statusObj.ID, nil
}

// DryRunClient logs statuses instead of calling Fanfou.
type DryRunClient struct {
	logger *slog.Logger
	seq    int
}

// NewDryRunClient constructs a DryRunClient that logs outgoing Status calls.
func NewDryRunClient(logger *slog.Logger) *DryRunClient {
	if logger == nil {
		logger = slog.Default()
	}
	return &DryRunClient{logger: logger}
}

// UploadPhoto logs the Photo upload without calling Fanfou.
func (c *DryRunClient) UploadPhoto(_ context.Context, status, filename string, data []byte) (string, error) {
	c.seq++
	id := fmt.Sprintf("dry-run-photo-%d", c.seq)
	c.logger.Info("dry-run photo status",
		"status", status,
		"filename", filename,
		"bytes", len(data),
		"status_id", id,
	)
	return id, nil
}

// UpdateStatus logs the text Status without calling Fanfou.
func (c *DryRunClient) UpdateStatus(_ context.Context, status string) (string, error) {
	c.seq++
	id := fmt.Sprintf("dry-run-text-%d", c.seq)
	c.logger.Info("dry-run text status",
		"status", status,
		"status_id", id,
	)
	return id, nil
}
