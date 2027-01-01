package llm

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// MaxRetryAfter bounds how long a server can delay one retry. The header is
// useful when a server reports a real recovery window, but an unbounded value
// would leave the turn unresponsive even though cancellation still works.
const MaxRetryAfter = 2 * time.Minute

// ParseRetryAfter reads the HTTP Retry-After header. It accepts both forms
// from RFC 9110: delay seconds and an HTTP date. Invalid, past, and empty
// values return zero so the caller keeps its normal retry delay.
func ParseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	var delay time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		delay = time.Duration(seconds) * time.Second
	} else {
		when, err := http.ParseTime(value)
		if err != nil {
			return 0
		}
		delay = when.Sub(now)
		if delay <= 0 {
			return 0
		}
	}
	if delay > MaxRetryAfter {
		return MaxRetryAfter
	}
	return delay
}
