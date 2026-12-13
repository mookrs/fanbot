// Package config loads and validates YAML configuration with environment overrides.
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the top-level fanbot configuration.
type Config struct {
	Fanfou    FanfouConfig    `yaml:"fanfou"`
	JandanPic JandanPicConfig `yaml:"jandan_pic"`
}

// FanfouConfig holds Fanfou OAuth credentials and optional reverse-proxy settings.
type FanfouConfig struct {
	ConsumerKey      string `yaml:"consumer_key"`
	ConsumerSecret   string `yaml:"consumer_secret"`
	AccessToken      string `yaml:"access_token"`
	AccessSecret     string `yaml:"access_secret"`
	APIBaseURL       string `yaml:"api_base_url"`
	SignatureBaseURL string `yaml:"signature_base_url"`
	Source           string `yaml:"source"`
}

// JandanPicConfig holds crawler, scorer, storage, and publisher settings for jandan-pic.
type JandanPicConfig struct {
	DBPath        string        `yaml:"db_path"`
	BaseURL       string        `yaml:"base_url"`
	UserAgent     string        `yaml:"user_agent"`
	CrawlInterval time.Duration `yaml:"crawl_interval"`
	CrawlPages    int           `yaml:"crawl_pages"`
	PageDelay     time.Duration `yaml:"page_delay"`
	EntryInterval time.Duration `yaml:"entry_interval"`
	PictureInterval time.Duration `yaml:"picture_interval"`
	IdleInterval  time.Duration `yaml:"idle_interval"`
	RetryDelay    time.Duration `yaml:"retry_delay"`
	MaxRetries    int           `yaml:"max_retries"`
	MinOO         int           `yaml:"min_oo"`
	XXWeight      int           `yaml:"xx_weight"`
}

func defaultConfig() Config {
	return Config{
		JandanPic: JandanPicConfig{
			DBPath:        "data/jandan_pic.db",
			BaseURL:       "https://jandan.net",
			CrawlInterval: 30 * time.Minute,
			CrawlPages:    5,
			PageDelay:     3 * time.Second,
			EntryInterval: 5 * time.Minute,
			PictureInterval: 10 * time.Second,
			IdleInterval:  15 * time.Second,
			RetryDelay:    2 * time.Second,
			MaxRetries:    3,
			MinOO:         15,
			XXWeight:      3,
		},
	}
}

// Load reads a YAML file from path, applies defaults, and overlays FANBOT_* environment variables.
func Load(path string) (Config, error) {
	cfg := defaultConfig()

	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	applyEnv(&cfg)
	return cfg, nil
}

func applyEnv(cfg *Config) {
	overrideString(&cfg.Fanfou.ConsumerKey, "FANBOT_CONSUMER_KEY")
	overrideString(&cfg.Fanfou.ConsumerSecret, "FANBOT_CONSUMER_SECRET")
	overrideString(&cfg.Fanfou.AccessToken, "FANBOT_ACCESS_TOKEN")
	overrideString(&cfg.Fanfou.AccessSecret, "FANBOT_ACCESS_SECRET")
	overrideString(&cfg.Fanfou.APIBaseURL, "FANBOT_API_BASE_URL")
	overrideString(&cfg.Fanfou.SignatureBaseURL, "FANBOT_SIGNATURE_BASE_URL")
	overrideString(&cfg.JandanPic.DBPath, "FANBOT_DB_PATH")
}

func overrideString(dst *string, envKey string) {
	if v, ok := os.LookupEnv(envKey); ok && strings.TrimSpace(v) != "" {
		*dst = strings.TrimSpace(v)
	}
}

// Validate checks required fields and numeric/duration bounds.
func (c Config) Validate(dryRun bool) error {
	if !dryRun {
		if strings.TrimSpace(c.Fanfou.ConsumerKey) == "" {
			return errors.New("fanfou.consumer_key is required")
		}
		if strings.TrimSpace(c.Fanfou.ConsumerSecret) == "" {
			return errors.New("fanfou.consumer_secret is required")
		}
		if strings.TrimSpace(c.Fanfou.AccessToken) == "" {
			return errors.New("fanfou.access_token is required")
		}
		if strings.TrimSpace(c.Fanfou.AccessSecret) == "" {
			return errors.New("fanfou.access_secret is required")
		}
	}

	jp := c.JandanPic
	if strings.TrimSpace(jp.DBPath) == "" {
		return errors.New("jandan_pic.db_path is required")
	}
	if strings.TrimSpace(jp.BaseURL) == "" {
		return errors.New("jandan_pic.base_url is required")
	}
	if jp.CrawlPages <= 0 {
		return errors.New("jandan_pic.crawl_pages must be positive")
	}
	if jp.CrawlInterval <= 0 {
		return errors.New("jandan_pic.crawl_interval must be positive")
	}
	if jp.PageDelay < 0 {
		return errors.New("jandan_pic.page_delay must be non-negative")
	}
	if jp.EntryInterval <= 0 {
		return errors.New("jandan_pic.entry_interval must be positive")
	}
	if jp.PictureInterval < 0 {
		return errors.New("jandan_pic.picture_interval must be non-negative")
	}
	if jp.IdleInterval <= 0 {
		return errors.New("jandan_pic.idle_interval must be positive")
	}
	if jp.RetryDelay < 0 {
		return errors.New("jandan_pic.retry_delay must be non-negative")
	}
	if jp.MaxRetries <= 0 {
		return errors.New("jandan_pic.max_retries must be positive")
	}
	if jp.MinOO < 0 {
		return errors.New("jandan_pic.min_oo must be non-negative")
	}
	if jp.XXWeight < 0 {
		return errors.New("jandan_pic.xx_weight must be non-negative")
	}
	return nil
}
