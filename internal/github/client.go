package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	defaultBaseURL = "https://api.github.com"
	defaultTimeout = 30 * time.Second

	// maxResponseBodyBytes bounds how much of a 2xx response body do will
	// decode, so a misbehaving or malicious server can't exhaust memory
	// by sending an unbounded body.
	maxResponseBodyBytes = 4 * 1024 * 1024 // 4 MiB
)

// Client reads GitHub issues over the REST API.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	timeout    time.Duration
	logger     *slog.Logger
}

// clientOptions holds New's configuration, built up by Option functions.
type clientOptions struct {
	baseURL     string
	token       string
	tokenSet    bool
	httpClient  *http.Client
	timeout     time.Duration
	logger      *slog.Logger
	ghAuthToken func(ctx context.Context) (string, error)
}

// Option configures New.
type Option func(*clientOptions)

// WithBaseURL overrides "https://api.github.com" (no trailing slash).
// Tests pass an httptest.NewServer's URL.
func WithBaseURL(url string) Option {
	return func(o *clientOptions) { o.baseURL = url }
}

// WithToken sets the token directly and skips GITHUB_TOKEN/GH_TOKEN/
// `gh auth token` resolution entirely. Tests use this to isolate
// unrelated cases (rate-limit, get-issue, timeout) from the token source.
func WithToken(token string) Option {
	return func(o *clientOptions) {
		o.token = token
		o.tokenSet = true
	}
}

// WithHTTPClient overrides the *http.Client New's Client issues requests
// with (default: &http.Client{}, whose own Timeout is left at 0 — the
// per-call timeout comes from WithTimeout/context, not http.Client.Timeout,
// so a caller-supplied client's transport can still be wrapped, e.g. by a
// test's loopback-only-host RoundTripper for AC6).
func WithHTTPClient(hc *http.Client) Option {
	return func(o *clientOptions) { o.httpClient = hc }
}

// WithTimeout overrides the 30-second default applied to every call's
// context via context.WithTimeout.
func WithTimeout(d time.Duration) Option {
	return func(o *clientOptions) { o.timeout = d }
}

// WithGHAuthTokenFunc overrides the function New calls, with ctx, when
// GITHUB_TOKEN and GH_TOKEN are both empty and WithToken was not given.
// Default: run `gh auth token` via exec.CommandContext and return its
// trimmed stdout. Tests substitute a fake to avoid depending on a real
// `gh` login.
func WithGHAuthTokenFunc(f func(ctx context.Context) (string, error)) Option {
	return func(o *clientOptions) { o.ghAuthToken = f }
}

// WithLogger sets the *slog.Logger used for any diagnostic logging.
// Default: slog.Default(). Never used to log the token (see redact).
func WithLogger(logger *slog.Logger) Option {
	return func(o *clientOptions) { o.logger = logger }
}

// New resolves the client's token (GITHUB_TOKEN, then GH_TOKEN, then
// `gh auth token`, unless WithToken overrides this) and returns a *Client
// ready to call. It returns an error satisfying errors.Is(err, ErrNoToken)
// if no token can be resolved. ctx bounds only the `gh auth token`
// subprocess, if it runs.
func New(ctx context.Context, opts ...Option) (*Client, error) {
	o := &clientOptions{
		baseURL:     defaultBaseURL,
		httpClient:  &http.Client{},
		timeout:     defaultTimeout,
		logger:      slog.Default(),
		ghAuthToken: defaultGHAuthToken,
	}
	for _, opt := range opts {
		opt(o)
	}

	token := o.token
	if !o.tokenSet {
		resolved, err := resolveToken(ctx, o.ghAuthToken)
		if err != nil {
			return nil, err
		}
		token = resolved
	}

	return &Client{
		baseURL:    strings.TrimSuffix(o.baseURL, "/"),
		token:      token,
		httpClient: o.httpClient,
		timeout:    o.timeout,
		logger:     o.logger,
	}, nil
}

// redact replaces every occurrence of c.token in s with "[REDACTED]".
func (c *Client) redact(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "[REDACTED]")
}

// redactedError reports msg (already redacted) from Error(), while letting
// errors.Is and errors.As see through to original for sentinel/type checks
// (e.g. errors.Is(err, context.DeadlineExceeded)). It deliberately has no
// Unwrap method: original's own Error() text may still contain whatever
// msg was redacted of (for example if a *url.Error's URL embedded it), and
// exposing original through Unwrap would let a caller walk straight past
// the redaction by calling Error() on it directly.
type redactedError struct {
	msg      string
	original error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Is(target error) bool { return errors.Is(e.original, target) }

func (e *redactedError) As(target any) bool { return errors.As(e.original, target) }

// do is the only place any Client method makes a request: it applies the
// client's timeout to ctx, sets the auth header, issues the request, and
// (when out is non-nil) decodes a 2xx JSON response into out.
func (c *Client) do(ctx context.Context, method, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("github: request failed: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		msg := c.redact(fmt.Sprintf("github: request failed: %v", err))
		return &redactedError{msg: msg, original: err}
	}
	defer func() { _ = resp.Body.Close() }()

	if rl, ok := parseRateLimit(resp, time.Now()); ok {
		return rl
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &StatusError{StatusCode: resp.StatusCode, Status: resp.Status}
	}

	if out != nil {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
		if err != nil {
			return fmt.Errorf("github: read response: %w", err)
		}
		if len(body) > maxResponseBodyBytes {
			return fmt.Errorf("github: response body exceeds %d bytes", maxResponseBodyBytes)
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("github: decode response: %w", err)
		}
	}
	return nil
}
