package gitlab

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	gogitlab "gitlab.com/gitlab-org/api/client-go/v2"

	"gitlab.local/tools/codereview/internal/config"
)

var insecureSkipVerifyOnce sync.Once

// Client is a thin wrapper around the official GitLab client-go v2 library.
type Client struct {
	raw   *gogitlab.Client
	token string
}

// New constructs a GitLab API client. cfg.URL and token must be non-empty.
// The token is retained only so library errors can be redacted before they
// reach logs or test output.
func New(cfg config.GitLab, token string) (*Client, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("gitlab url is empty")
	}
	if token == "" {
		return nil, fmt.Errorf("gitlab token is empty")
	}
	httpClient := &http.Client{Timeout: time.Duration(cfg.Timeout)}
	if cfg.InsecureSkipVerify {
		insecureSkipVerifyOnce.Do(func() {
			slog.Warn("gitlab TLS certificate verification is disabled")
		})
		httpClient.Transport = insecureTransport()
	}
	raw, err := gogitlab.NewClient(token,
		gogitlab.WithBaseURL(cfg.URL),
		gogitlab.WithHTTPClient(httpClient),
		gogitlab.WithCustomRetryMax(0),
	)
	if err != nil {
		return nil, wrapGitLabError("new gitlab client", err, token)
	}
	return &Client{raw: raw, token: token}, nil
}

// Raw exposes the underlying client-go client for Task 19 publishing.
func (c *Client) Raw() *gogitlab.Client {
	return c.raw
}

func insecureTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t := dt.Clone()
		t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		return t
	}
	return &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
}

func wrapGitLabError(op string, err error, token string) error {
	if err == nil {
		return nil
	}
	if token != "" && strings.Contains(err.Error(), token) {
		return fmt.Errorf("%s: %s", op, strings.ReplaceAll(err.Error(), token, "[redacted]"))
	}
	return fmt.Errorf("%s: %w", op, err)
}
