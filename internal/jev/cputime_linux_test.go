package jev

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// threadCPUTime is the CPU time used so far by the current OS thread; the
// caller must hold runtime.LockOSThread. `go test ./...` runs other packages on
// the same CPUs, and the wall clock would charge the code for waiting on them.
func threadCPUTime(t testing.TB) time.Duration {
	t.Helper()
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts); err != nil {
		t.Fatalf("clock_gettime: %v", err)
	}
	return time.Duration(ts.Nano())
}
