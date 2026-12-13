package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mookrs/fango"

	"github.com/mookrs/fanbot/internal/config"
	"github.com/mookrs/fanbot/internal/jandan"
	"github.com/mookrs/fanbot/internal/jandanpic"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "fanbot: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("subcommand required")
	}

	switch args[0] {
	case "auth":
		return runAuth(args[1:], stdin, stdout, stderr, nil)
	case "jandan-pic":
		return runJandanPic(args[1:], stderr)
	case "-h", "--help", "help":
		printUsage(stderr)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage: fanbot <command> [flags]")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "Commands:")
	_, _ = fmt.Fprintln(w, "  auth          Obtain Fanfou OAuth access token interactively")
	_, _ = fmt.Fprintln(w, "  jandan-pic    Run the Jandan pic bot daemon")
}

func runJandanPic(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("jandan-pic", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", "config.yaml", "path to YAML configuration file")
	dryRun := fs.Bool("dry-run", false, "crawl, score, and log outgoing statuses without posting to Fanfou")
	logLevelStr := fs.String("log-level", "info", "log level: debug, info, warn, error")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	level, err := parseLogLevel(*logLevelStr)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if err := cfg.Validate(*dryRun); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dbPath := cfg.JandanPic.DBPath
	if *dryRun {
		dbPath = ":memory:"
	}
	store, err := jandanpic.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			logger.Error("close sqlite store failed", "error", closeErr)
		}
	}()

	scraper := jandan.NewScraper(
		jandan.WithBaseURL(cfg.JandanPic.BaseURL),
		jandan.WithUserAgent(cfg.JandanPic.UserAgent),
		jandan.WithHTTPClient(&http.Client{Timeout: 20 * time.Second}),
	)
	scorer := jandanpic.NewThresholdScorer(cfg.JandanPic.MinOO, cfg.JandanPic.XXWeight)
	downloader := jandanpic.NewHTTPPictureDownloader(&http.Client{Timeout: 30 * time.Second}, cfg.JandanPic.UserAgent)

	var statusClient jandanpic.StatusClient
	if *dryRun {
		statusClient = jandanpic.NewDryRunClient(logger)
	} else {
		statusClient = jandanpic.NewFanfouClient(newFanfouClient(cfg.Fanfou), cfg.Fanfou.Source)
	}

	crawler := jandanpic.NewCrawler(scraper, scorer, store, jandanpic.CrawlerConfig{
		Interval:  cfg.JandanPic.CrawlInterval,
		Pages:     cfg.JandanPic.CrawlPages,
		PageDelay: cfg.JandanPic.PageDelay,
		Logger:    logger.With("component", "crawler"),
	})
	publisher := jandanpic.NewPublisher(store, downloader, statusClient, jandanpic.PublisherConfig{
		EntryInterval:   cfg.JandanPic.EntryInterval,
		PictureInterval: cfg.JandanPic.PictureInterval,
		IdleInterval:    cfg.JandanPic.IdleInterval,
		RetryDelay:      cfg.JandanPic.RetryDelay,
		MaxRetries:      cfg.JandanPic.MaxRetries,
		Logger:          logger.With("component", "publisher"),
	})

	logger.Info("starting jandan-pic daemon",
		"dry_run", *dryRun,
		"db_path", dbPath,
		"crawl_interval", cfg.JandanPic.CrawlInterval,
		"crawl_pages", cfg.JandanPic.CrawlPages,
		"page_delay", cfg.JandanPic.PageDelay,
		"entry_interval", cfg.JandanPic.EntryInterval,
		"picture_interval", cfg.JandanPic.PictureInterval,
	)

	var wg sync.WaitGroup
	wg.Go(func() {
		if err := crawler.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("crawler stopped with error", "error", err)
		}
	})
	wg.Go(func() {
		if err := publisher.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("publisher stopped with error", "error", err)
		}
	})

	<-ctx.Done()
	logger.Info("shutdown signal received; waiting for loops to stop")
	wg.Wait()
	logger.Info("jandan-pic daemon stopped")
	return nil
}

func fanfouClientOptions(cfg config.FanfouConfig, hc *http.Client) []fanfou.ClientOption {
	var opts []fanfou.ClientOption
	if hc != nil {
		opts = append(opts, fanfou.WithHTTPClient(hc))
	}
	if cfg.APIBaseURL != "" {
		opts = append(opts, fanfou.WithBaseURL(cfg.APIBaseURL))
	}
	sigBase := cfg.SignatureBaseURL
	if sigBase == "" && (cfg.APIBaseURL == "" || strings.TrimRight(cfg.APIBaseURL, "/") == "https://api.fanfou.com") {
		// Fanfou terminates TLS at nginx and verifies OAuth signatures against http://api.fanfou.com.
		sigBase = "http://api.fanfou.com"
	}
	if sigBase != "" {
		opts = append(opts, fanfou.WithSignatureBaseURL(sigBase))
	}
	return opts
}

func newFanfouClient(cfg config.FanfouConfig) *fanfou.Client {
	return fanfou.New(
		fanfou.Credentials{Key: cfg.ConsumerKey, Secret: cfg.ConsumerSecret},
		fanfou.Credentials{Key: cfg.AccessToken, Secret: cfg.AccessSecret},
		fanfouClientOptions(cfg, &http.Client{Timeout: 30 * time.Second})...,
	)
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log-level %q", raw)
	}
}
