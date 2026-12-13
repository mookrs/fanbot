package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mookrs/fango"

	"github.com/mookrs/fanbot/internal/config"
)

func runAuth(args []string, stdin io.Reader, stdout, stderr io.Writer, hc *http.Client) error {
	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", "config.yaml", "path to YAML configuration file")
	oauthBaseURL := fs.String("oauth-base-url", "http://fanfou.com", "Fanfou OAuth token base URL (Fanfou verifies signatures against http://fanfou.com)")
	mobile := fs.Bool("mobile", false, "use mobile authorize URL (m.fanfou.com)")
	writeConfig := fs.Bool("write", false, "write access_token and access_secret back into the config file")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if err := cfg.ValidateConsumer(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}

	authOpts := []fanfou.AuthOption{fanfou.WithAuthHTTPClient(hc)}
	if trimmed := strings.TrimSpace(*oauthBaseURL); trimmed != "" {
		authOpts = append(authOpts, fanfou.WithOAuthBaseURL(trimmed))
	}

	auth := fanfou.NewAuth(
		fanfou.Credentials{Key: cfg.Fanfou.ConsumerKey, Secret: cfg.Fanfou.ConsumerSecret},
		authOpts...,
	)

	reqToken, err := auth.RequestToken(ctx)
	if err != nil {
		return fmt.Errorf("request oauth token: %w", err)
	}

	authURL := auth.AuthorizeURL(reqToken, "oob")
	if *mobile {
		authURL = auth.MobileAuthorizeURL(reqToken, "oob")
	} else if strings.HasPrefix(authURL, "http://fanfou.com/") {
		// Keep the interactive browser login page on HTTPS even though token signing uses http://fanfou.com.
		authURL = "https://" + strings.TrimPrefix(authURL, "http://")
	}

	_, _ = fmt.Fprintln(stdout, "请在浏览器打开以下链接并完成授权：")
	_, _ = fmt.Fprintln(stdout, authURL)
	_, _ = fmt.Fprintln(stdout)
	_, _ = fmt.Fprint(stdout, "授权完成后，如有 PIN 请输入并回车；若页面未显示 PIN，直接按回车继续：")

	reader := bufio.NewReader(stdin)
	line, readErr := reader.ReadString('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return fmt.Errorf("read verifier: %w", readErr)
	}
	verifier := strings.TrimSpace(line)

	accessToken, err := auth.AccessToken(ctx, reqToken, verifier)
	if err != nil {
		return fmt.Errorf("exchange access token: %w", err)
	}

	// Best-effort account verification so the user can confirm which account was authorized.
	verifyOpts := fanfouClientOptions(cfg.Fanfou, nil)
	if user, verifyErr := auth.Client(accessToken, verifyOpts...).Account.VerifyCredentials(ctx, fanfou.ShowParams{}); verifyErr == nil {
		_, _ = fmt.Fprintf(stdout, "\n授权成功：%s (%s)\n", user.Name, user.ID)
	} else {
		_, _ = fmt.Fprintln(stdout, "\n授权成功！")
	}

	_, _ = fmt.Fprintf(stdout, "access_token: %q\n", accessToken.Key)
	_, _ = fmt.Fprintf(stdout, "access_secret: %q\n", accessToken.Secret)

	if *writeConfig {
		if err := config.UpdateAccessToken(*configPath, accessToken.Key, accessToken.Secret); err != nil {
			return fmt.Errorf("write access token to %s: %w", *configPath, err)
		}
		_, _ = fmt.Fprintf(stdout, "已写入 %s\n", *configPath)
	}

	return nil
}
