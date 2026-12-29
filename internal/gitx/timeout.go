package gitx

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"
)

// NetworkTimeout picks the limit for a git network operation.
// A positive seconds value wins. Otherwise HIVEMIND_GIT_TIMEOUT (Go duration
// like 3m, or a number of seconds) is used. The default is 2 minutes.
func NetworkTimeout(seconds int) time.Duration {
	if seconds >= 15 && seconds <= 3600 {
		return time.Duration(seconds) * time.Second
	}
	if raw := strings.TrimSpace(os.Getenv("HIVEMIND_GIT_TIMEOUT")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 15*time.Second && d <= time.Hour {
			return d
		}
		if n, err := strconv.Atoi(raw); err == nil && n >= 15 && n <= 3600 {
			return time.Duration(n) * time.Second
		}
	}
	return 2 * time.Minute
}

// fetchTimeout is replaced in tests.
var fetchTimeout = func() time.Duration { return NetworkTimeout(0) }

// runFetch runs a best-effort fetch with its own limit. A remote that accepts
// the connection and never answers would otherwise hold the whole run.
func runFetch(ctx context.Context, g Git, dir string, args ...string) error {
	fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout())
	defer cancel()
	_, err := g.Run(fetchCtx, dir, append([]string{"fetch"}, args...)...)
	return err
}
