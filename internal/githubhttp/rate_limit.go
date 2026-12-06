package githubhttp

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logRateLimit = logger.ForFile()

// ParseRateLimitResetHeader parses the Unix-timestamp value of the
// X-RateLimit-Reset HTTP header into a time.Time.
// Returns zero time when the header value is absent or malformed.
func ParseRateLimitResetHeader(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		logRateLimit.Printf("Failed to parse X-RateLimit-Reset header (length=%d)", len(value))
		return time.Time{}
	}
	reset := time.Unix(unix, 0)
	logRateLimit.Printf("Parsed X-RateLimit-Reset: resetAt=%s", reset.UTC().Format(time.RFC3339))
	return reset
}

// ParseRateLimitResetFromText attempts to extract a reset timestamp from
// GitHub rate-limit error text such as "API rate limit exceeded [rate reset in 42s]".
// Returns zero time when the value cannot be parsed or is 0 seconds.
func ParseRateLimitResetFromText(text string) time.Time {
	lower := strings.ToLower(text)
	idx := strings.Index(lower, "rate reset in ")
	if idx < 0 {
		logRateLimit.Printf("ParseRateLimitResetFromText: no reset time pattern found (length=%d)", len(text))
		return time.Time{}
	}
	rest := text[idx+len("rate reset in "):]
	end := strings.IndexAny(rest, "s])")
	if end < 0 {
		return time.Time{}
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(rest[:end]), 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}
	}
	resetAt := time.Now().Add(time.Duration(secs) * time.Second)
	logRateLimit.Printf("Parsed rate limit reset time from text: resetIn=%ds, resetAt=%s", secs, resetAt.UTC().Format(time.RFC3339))
	return resetAt
}

// IsRateLimitText returns true when the message indicates a GitHub rate-limit error.
func IsRateLimitText(text string) bool {
	lower := strings.ToLower(text)
	isRateLimit := strings.Contains(lower, "rate limit exceeded") ||
		(strings.Contains(lower, "rate limit") && strings.Contains(lower, "403")) ||
		strings.Contains(lower, "api rate limit") ||
		strings.Contains(lower, "secondary rate limit") ||
		strings.Contains(lower, "too many requests")
	if isRateLimit {
		logRateLimit.Printf("IsRateLimitText: detected rate-limit indicator (length=%d)", len(text))
	}
	return isRateLimit
}

// RateLimitSignal reports whether an HTTP response indicates an upstream rate limit.
// It returns the reset and remaining header values for downstream retry and logging.
func RateLimitSignal(resp *http.Response) (bool, string, string) {
	if resp == nil {
		logRateLimit.Print("RateLimitSignal: nil response, no rate-limit signal")
		return false, "", ""
	}
	is429 := resp.StatusCode == http.StatusTooManyRequests
	remaining := resp.Header.Get("X-Ratelimit-Remaining")
	limited := is429 || remaining == "0"
	if limited {
		logRateLimit.Printf("RateLimitSignal: rate limit detected, statusCode=%d", resp.StatusCode)
	}
	return limited, resp.Header.Get("X-Ratelimit-Reset"), remaining
}
