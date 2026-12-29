//go:build !linux && !windows

package jev

import (
	"testing"
	"time"
)

var wallStart = time.Now()

// threadCPUTime falls back to the wall clock where the thread clock is not
// portable.
func threadCPUTime(testing.TB) time.Duration { return time.Since(wallStart) }
