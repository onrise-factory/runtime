package github

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"
)

// maxRetryAfterSeconds is the largest Retry-After value, in seconds, that
// can be converted to a time.Duration (int64 nanoseconds) without
// overflow. A value beyond this is treated as unparseable rather than
// silently wrapping into a bogus (possibly negative) reset time.
const maxRetryAfterSeconds = math.MaxInt64 / int64(time.Second)

// RateLimitError is returned by any Client method whose response is rate
// limited. Reset is when the limit is expected to clear.
type RateLimitError struct{ Reset time.Time }

// Error returns "github: rate limited until <Reset, RFC3339>".
func (e *RateLimitError) Error() string {
	return fmt.Sprintf("github: rate limited until %s", e.Reset.Format(time.RFC3339))
}

// StatusError is returned for any other non-2xx response (not rate
// limited, not decodable as a GitHub error GetIssue otherwise handles).
// Its Error() string carries only the HTTP status, never the response
// body, so a body that happened to echo request state can never leak
// through it.
type StatusError struct {
	StatusCode int
	Status     string
}

// Error returns "github: unexpected status <Status>".
func (e *StatusError) Error() string {
	return fmt.Sprintf("github: unexpected status %s", e.Status)
}

// parseRateLimit reports whether resp matches the rate-limit shape: status
// 403 or 429, with either (a) X-RateLimit-Remaining: 0 and a present
// X-RateLimit-Reset, or (b) a present Retry-After. When it matches, it
// returns the *RateLimitError whose Reset comes from X-RateLimit-Reset
// (Unix seconds) if that was present and parseable, otherwise from
// Retry-After (an integer number of seconds from now, or an HTTP date).
func parseRateLimit(resp *http.Response, now time.Time) (*RateLimitError, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return nil, false
	}

	resetFromHeader, haveResetHeader := rateLimitResetHeader(resp)
	retryAfter := resp.Header.Get("Retry-After")

	shapeMatches := (resp.Header.Get("X-RateLimit-Remaining") == "0" && haveResetHeader) || retryAfter != ""
	if !shapeMatches {
		return nil, false
	}

	if haveResetHeader {
		return &RateLimitError{Reset: resetFromHeader}, true
	}
	if reset, ok := parseRetryAfter(retryAfter, now); ok {
		return &RateLimitError{Reset: reset}, true
	}
	return nil, false
}

// rateLimitResetHeader parses X-RateLimit-Reset as Unix seconds.
func rateLimitResetHeader(resp *http.Response) (time.Time, bool) {
	raw := resp.Header.Get("X-RateLimit-Reset")
	if raw == "" {
		return time.Time{}, false
	}
	secs, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(secs, 0), true
}

// parseRetryAfter parses Retry-After as either an integer number of
// seconds relative to now, or an HTTP date. A seconds value that would
// overflow time.Duration (or is negative) is treated as unparseable.
func parseRetryAfter(raw string, now time.Time) (time.Time, bool) {
	if secs, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if secs < 0 || secs > maxRetryAfterSeconds {
			return time.Time{}, false
		}
		return now.Add(time.Duration(secs) * time.Second), true
	}
	if when, err := http.ParseTime(raw); err == nil {
		return when, true
	}
	return time.Time{}, false
}
