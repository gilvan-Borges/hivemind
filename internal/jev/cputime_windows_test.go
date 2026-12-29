package jev

import (
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var queryThreadCycleTime = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryThreadCycleTime")

func threadCycles(t testing.TB) uint64 {
	t.Helper()
	var cycles uint64
	if ok, _, err := queryThreadCycleTime.Call(uintptr(windows.CurrentThread()), uintptr(unsafe.Pointer(&cycles))); ok == 0 {
		t.Fatalf("QueryThreadCycleTime: %v", err)
	}
	return cycles
}

// cyclesPerMicro is measured by spinning. An interrupted spin only lowers the
// rate, so the highest one is the closest, and any error left makes the
// measured time longer, never shorter.
var cyclesPerMicro = sync.OnceValue(func() float64 {
	best := 0.0
	for i := 0; i < 10; i++ {
		var a, b uint64
		start := time.Now()
		_, _, _ = queryThreadCycleTime.Call(uintptr(windows.CurrentThread()), uintptr(unsafe.Pointer(&a)))
		for time.Since(start) < 10*time.Millisecond {
		}
		_, _, _ = queryThreadCycleTime.Call(uintptr(windows.CurrentThread()), uintptr(unsafe.Pointer(&b)))
		if rate := float64(b-a) / float64(time.Since(start).Microseconds()); rate > best {
			best = rate
		}
	}
	return best
})

// threadCPUTime is the Windows version of the clock in cputime_linux_test.go.
// GetThreadTimes ticks every 15.6ms, too coarse here, so it counts cycles.
func threadCPUTime(t testing.TB) time.Duration {
	t.Helper()
	perMicro := cyclesPerMicro()
	if perMicro <= 0 {
		t.Fatal("não foi possível calibrar o contador de ciclos")
	}
	return time.Duration(float64(threadCycles(t)) / perMicro * float64(time.Microsecond))
}
