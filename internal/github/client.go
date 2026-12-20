package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
	baseURL     string
	token       string
	httpClient  *http.Client
	timeout     time.Duration
	logger      *slog.Logger
	clockNow    func() time.Time
	clockWait   func(context.Context, time.Duration) error
	requestMu   sync.Mutex
	nextRequest time.Time

	// userOnce/userVal/userErr memoize authenticatedUser's GET /user call
	// across every call on this *Client.
	userOnce sync.Once
	userVal  ghUser
	userErr  error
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
	clockNow    func() time.Time
	clockWait   func(context.Context, time.Duration) error
}

// WithClock supplies the clock shared by the request throttle and rate parser.
func WithClock(now func() time.Time, wait func(context.Context, time.Duration) error) Option {
	return func(o *clientOptions) { o.clockNow = now; o.clockWait = wait }
}

func waitReal(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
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
		clockNow:    time.Now,
		clockWait:   waitReal,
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
		clockNow:   o.clockNow,
		clockWait:  o.clockWait,
	}, nil
}

// redact replaces every occurrence of c.token in s with "[REDACTED]".
func (c *Client) redact(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "[REDACTED]")
}

// redactedError reports msg (already redacted) from Error(). It
// deliberately has no Unwrap and no As method: original's own Error()
// text, or a field of a concrete type reachable through errors.As, may
// still contain whatever msg was redacted of (for example a *url.Error's
// URL), and exposing original through either would let a caller walk
// straight past the redaction. errors.Is still finds a sentinel (e.g.
// context.DeadlineExceeded) because Is delegates the identity check to
// original — which that check alone never exposes to the caller.
type redactedError struct {
	msg      string
	original error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Is(target error) bool { return errors.Is(e.original, target) }

// sanitizeRequestErr returns an error safe for do to return: every string
// reachable from it via Error(), errors.Unwrap or errors.As has the
// client's token removed, while errors.Is can still find a sentinel (e.g.
// context.DeadlineExceeded, context.Canceled) anywhere in err's original
// chain. http.Client wraps every transport failure in a *url.Error, so
// that shape is specifically rebuilt with its own Op/URL/Err fields
// redacted — keeping errors.As(&ue) able to find a real, but sanitized,
// *url.Error — rather than collapsed into an opaque redactedError like
// everything else.
func (c *Client) sanitizeRequestErr(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := err.(*url.Error); ok {
		return &url.Error{
			Op:  c.redact(ue.Op),
			URL: c.redact(ue.URL),
			Err: c.sanitizeRequestErr(ue.Err),
		}
	}
	return &redactedError{msg: c.redact(err.Error()), original: err}
}

// request is the only place any Client method makes a request: it applies
// the client's timeout to ctx, sets the auth header, marshals body (when
// non-nil) as the request's JSON payload, issues the request, and (when out
// is non-nil) decodes a 2xx JSON response into out. It returns the
// response's headers (cloned, since resp.Body closes before request
// returns, and so must not be read from or referenced after) so a caller
// that needs pagination (the Link header) can read them.
func (c *Client) request(ctx context.Context, method, path string, body, out any) (http.Header, error) {
	return c.requestWithETag(ctx, method, path, body, out, "")
}

func (c *Client) requestWithETag(ctx context.Context, method, path string, body, out any, etag string) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	var reqBody io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("github: encode request body: %w", err)
		}
		reqBody = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reqBody)
	if err != nil {
		return nil, fmt.Errorf("github: request failed: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	c.requestMu.Lock()
	if wait := c.nextRequest.Sub(c.clockNow()); wait > 0 {
		if err := c.clockWait(ctx, wait); err != nil {
			c.requestMu.Unlock()
			return nil, err
		}
	}
	c.nextRequest = c.clockNow().Add(time.Second)
	c.requestMu.Unlock()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: request failed: %w", c.sanitizeRequestErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		h := resp.Header.Clone()
		h.Set("X-Onrise-Not-Modified", "true")
		return h, nil
	}

	if rl, ok := parseRateLimit(resp, c.clockNow()); ok {
		return nil, rl
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &StatusError{StatusCode: resp.StatusCode, Status: resp.Status}
	}

	headers := resp.Header.Clone()
	if out != nil {
		respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
		if err != nil {
			return nil, fmt.Errorf("github: read response: %w", err)
		}
		if len(respBody) > maxResponseBodyBytes {
			return nil, fmt.Errorf("github: response body exceeds %d bytes", maxResponseBodyBytes)
		}
		if err := json.Unmarshal(respBody, out); err != nil {
			return nil, fmt.Errorf("github: decode response: %w", err)
		}
	}
	return headers, nil
}

// do is a one-line wrapper around request for callers that need neither a
// request body nor response headers.
func (c *Client) do(ctx context.Context, method, path string, out any) error {
	_, err := c.request(ctx, method, path, nil, out)
	return err
}
