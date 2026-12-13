package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/config"
)

func TestLoad(t *testing.T) {
	t.Run("applies defaults and overrides credentials from environment", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		raw := `
fanfou:
  consumer_key: file-ck
  consumer_secret: file-cs
  access_token: file-at
  access_secret: file-as
  api_base_url: https://proxy.example.com
  signature_base_url: https://api.fanfou.com
jandan_pic:
  crawl_pages: 4
  entry_interval: 8m
`
		require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0o600))

		t.Setenv("FANBOT_ACCESS_TOKEN", "env-at")
		t.Setenv("FANBOT_ACCESS_SECRET", "env-as")
		t.Setenv("FANBOT_DB_PATH", "/tmp/custom.db")

		cfg, err := config.Load(cfgPath)
		require.NoError(t, err)
		require.NoError(t, cfg.Validate(false))

		assert.Equal(t, "file-ck", cfg.Fanfou.ConsumerKey)
		assert.Equal(t, "file-cs", cfg.Fanfou.ConsumerSecret)
		assert.Equal(t, "env-at", cfg.Fanfou.AccessToken)
		assert.Equal(t, "env-as", cfg.Fanfou.AccessSecret)
		assert.Equal(t, "https://proxy.example.com", cfg.Fanfou.APIBaseURL)
		assert.Equal(t, "https://api.fanfou.com", cfg.Fanfou.SignatureBaseURL)

		assert.Equal(t, "/tmp/custom.db", cfg.JandanPic.DBPath)
		assert.Equal(t, "https://jandan.net", cfg.JandanPic.BaseURL)
		assert.Equal(t, 4, cfg.JandanPic.CrawlPages)
		assert.Equal(t, 30*time.Minute, cfg.JandanPic.CrawlInterval)
		assert.Equal(t, 3*time.Second, cfg.JandanPic.PageDelay)
		assert.Equal(t, 8*time.Minute, cfg.JandanPic.EntryInterval)
		assert.Equal(t, 10*time.Second, cfg.JandanPic.PictureInterval)
		assert.Equal(t, 15, cfg.JandanPic.MinOO)
		assert.Equal(t, 3, cfg.JandanPic.XXWeight)
		assert.Equal(t, 3, cfg.JandanPic.MaxRetries)
	})

	t.Run("requires fanfou credentials unless dry-run", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "minimal.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("jandan_pic:\n  crawl_pages: 2\n"), 0o600))

		cfg, err := config.Load(cfgPath)
		require.NoError(t, err)

		require.ErrorContains(t, cfg.Validate(false), "consumer_key")
		require.NoError(t, cfg.Validate(true))
	})

	t.Run("rejects invalid intervals and thresholds", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "bad.yaml")
		raw := `
jandan_pic:
  entry_interval: -1m
`
		require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0o600))

		cfg, err := config.Load(cfgPath)
		require.NoError(t, err)
		require.ErrorContains(t, cfg.Validate(true), "entry_interval")
	})
}

func TestConfig_ValidateConsumerAndUpdateAccessToken(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	raw := `# top comment
fanfou:
  consumer_key: "ck"
  consumer_secret: "cs"
  access_token: ""
  access_secret: ""
jandan_pic:
  crawl_pages: 5
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0o600))

	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)
	require.NoError(t, cfg.ValidateConsumer())

	require.NoError(t, config.UpdateAccessToken(cfgPath, "new-token", "new-secret"))

	updatedBytes, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Contains(t, string(updatedBytes), "# top comment")

	reloaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, "ck", reloaded.Fanfou.ConsumerKey)
	assert.Equal(t, "cs", reloaded.Fanfou.ConsumerSecret)
	assert.Equal(t, "new-token", reloaded.Fanfou.AccessToken)
	assert.Equal(t, "new-secret", reloaded.Fanfou.AccessSecret)
	assert.Equal(t, 5, reloaded.JandanPic.CrawlPages)
}
