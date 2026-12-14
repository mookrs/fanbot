// Package config loads and validates YAML configuration with environment overrides.
package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mookrs/fanbot/internal/jandanpic"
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
	DBPath          string        `yaml:"db_path"`
	BaseURL         string        `yaml:"base_url"`
	UserAgent       string        `yaml:"user_agent"`
	CrawlInterval   time.Duration `yaml:"crawl_interval"`
	CrawlPages      int           `yaml:"crawl_pages"`
	PageDelay       time.Duration `yaml:"page_delay"`
	Timezone        string        `yaml:"timezone"`
	PublishTimes    []string      `yaml:"publish_times"`
	BatchSize       int           `yaml:"batch_size"`
	CandidateTTL    time.Duration `yaml:"candidate_ttl"`
	EntryInterval   time.Duration `yaml:"entry_interval"`
	PictureInterval time.Duration `yaml:"picture_interval"`
	RetryDelay      time.Duration `yaml:"retry_delay"`
	MaxRetries      int           `yaml:"max_retries"`
	MinOO           int           `yaml:"min_oo"`
	XXWeight        int           `yaml:"xx_weight"`
}

func defaultConfig() Config {
	return Config{
		JandanPic: JandanPicConfig{
			DBPath:          "data/jandan_pic.db",
			BaseURL:         "https://jandan.net",
			CrawlInterval:   30 * time.Minute,
			CrawlPages:      5,
			PageDelay:       3 * time.Second,
			Timezone:        jandanpic.DefaultTimezone,
			PublishTimes:    slices.Clone(jandanpic.DefaultPublishTimes),
			BatchSize:       5,
			CandidateTTL:    24 * time.Hour,
			EntryInterval:   20 * time.Second,
			PictureInterval: 10 * time.Second,
			RetryDelay:      2 * time.Second,
			MaxRetries:      3,
			MinOO:           15,
			XXWeight:        3,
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

// ValidateConsumer checks only the Fanfou consumer credentials required for OAuth.
func (c Config) ValidateConsumer() error {
	if strings.TrimSpace(c.Fanfou.ConsumerKey) == "" {
		return errors.New("fanfou.consumer_key is required")
	}
	if strings.TrimSpace(c.Fanfou.ConsumerSecret) == "" {
		return errors.New("fanfou.consumer_secret is required")
	}
	return nil
}

// Validate checks required fields and numeric/duration bounds.
func (c Config) Validate(dryRun bool) error {
	if !dryRun {
		if err := c.ValidateConsumer(); err != nil {
			return err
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
	if _, err := jandanpic.ParseSchedule(jp.Timezone, jp.PublishTimes); err != nil {
		return fmt.Errorf("jandan_pic schedule: %w", err)
	}
	if jp.BatchSize <= 0 {
		return errors.New("jandan_pic.batch_size must be positive")
	}
	if jp.CandidateTTL < 0 {
		return errors.New("jandan_pic.candidate_ttl must be non-negative")
	}
	if jp.EntryInterval < 0 {
		return errors.New("jandan_pic.entry_interval must be non-negative")
	}
	if jp.PictureInterval < 0 {
		return errors.New("jandan_pic.picture_interval must be non-negative")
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

// UpdateAccessToken updates fanfou.access_token and fanfou.access_secret in the YAML file at path
// while preserving comments and other keys.
func UpdateAccessToken(path, accessToken, accessSecret string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("config path is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %s: %w", path, err)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse config %s: %w", path, err)
	}

	if doc.Kind == 0 || len(doc.Content) == 0 {
		doc = yaml.Node{
			Kind: yaml.DocumentNode,
			Content: []*yaml.Node{
				{Kind: yaml.MappingNode},
			},
		}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("config %s root is not a YAML mapping", path)
	}

	fanfouNode := ensureMappingValue(root, "fanfou")
	if fanfouNode.Kind != yaml.MappingNode {
		return fmt.Errorf("config %s fanfou section is not a YAML mapping", path)
	}
	setScalarValue(fanfouNode, "access_token", accessToken)
	setScalarValue(fanfouNode, "access_secret", accessSecret)

	var out strings.Builder
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encode config %s: %w", path, err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("finalize config %s: %w", path, err)
	}

	if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

func ensureMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	mapping.Content = append(mapping.Content, keyNode, valNode)
	return valNode
}

func setScalarValue(mapping *yaml.Node, key, val string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1].Kind = yaml.ScalarNode
			mapping.Content[i+1].Tag = "!!str"
			mapping.Content[i+1].Value = val
			return
		}
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val}
	mapping.Content = append(mapping.Content, keyNode, valNode)
}
