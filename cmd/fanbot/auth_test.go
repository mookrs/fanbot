package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRunAuth_InteractiveFlowAndWrite(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	raw := `# keep me
fanfou:
  consumer_key: "ck-123"
  consumer_secret: "cs-456"
  access_token: ""
  access_secret: ""
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0o600))

	var gotVerifier string
	var gotReqScheme string
	hc := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch req.URL.Path {
			case "/oauth/request_token":
				gotReqScheme = req.URL.Scheme
				_, _ = rec.WriteString("oauth_token=req-key&oauth_token_secret=req-sec")
			case "/oauth/access_token":
				gotVerifier = req.URL.Query().Get("oauth_verifier")
				_, _ = rec.WriteString("oauth_token=acc-key&oauth_token_secret=acc-sec")
			case "/account/verify_credentials.json":
				rec.Header().Set("Content-Type", "application/json")
				_, _ = rec.WriteString(`{"id":"bot123","name":"无聊图机器人"}`)
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		}),
	}

	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader("987654\n")

	err := runAuth([]string{"-config", cfgPath, "-write"}, stdin, &stdout, &stderr, hc)
	require.NoError(t, err)

	assert.Equal(t, "https", gotReqScheme)
	assert.Equal(t, "987654", gotVerifier)
	out := stdout.String()
	assert.Contains(t, out, "https://fanfou.com/oauth/authorize?")
	assert.Contains(t, out, "oauth_token=req-key")
	assert.Contains(t, out, "无聊图机器人 (bot123)")
	assert.Contains(t, out, `access_token: "acc-key"`)
	assert.Contains(t, out, `access_secret: "acc-sec"`)

	reloaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, "acc-key", reloaded.Fanfou.AccessToken)
	assert.Equal(t, "acc-sec", reloaded.Fanfou.AccessSecret)
}

func TestRunAuth_EmptyVerifierAndMobileURL(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	raw := `fanfou:
  consumer_key: "ck-123"
  consumer_secret: "cs-456"
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0o600))

	var hasVerifier bool
	hc := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch req.URL.Path {
			case "/oauth/request_token":
				_, _ = rec.WriteString("oauth_token=req-m&oauth_token_secret=req-ms")
			case "/oauth/access_token":
				_, hasVerifier = req.URL.Query()["oauth_verifier"]
				_, _ = rec.WriteString("oauth_token=acc-m&oauth_token_secret=acc-ms")
			default:
				rec.WriteHeader(http.StatusServiceUnavailable)
			}
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		}),
	}

	var stdout, stderr bytes.Buffer
	err := runAuth([]string{"-config", cfgPath, "-mobile"}, strings.NewReader("\n"), &stdout, &stderr, hc)
	require.NoError(t, err)

	assert.False(t, hasVerifier)
	assert.Contains(t, stdout.String(), "https://m.fanfou.com/oauth/authorize?")
	assert.Contains(t, stdout.String(), `access_token: "acc-m"`)
}
