package proxy

import (
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// Like Go's testing package, use the performance counter on Windows.
// A single playlist often finishes within one time.Now clock tick.
func adLatencyClock(t *testing.T) func() time.Duration {
	kernel := syscall.NewLazyDLL("kernel32.dll")
	counter := kernel.NewProc("QueryPerformanceCounter")
	frequency := kernel.NewProc("QueryPerformanceFrequency")
	var hz, ticks int64
	if ok, _, err := frequency.Call(uintptr(unsafe.Pointer(&hz))); ok == 0 || hz <= 0 {
		t.Fatalf("QueryPerformanceFrequency: %v (frequency=%d)", err, hz)
	}
	read := func() int64 {
		if ok, _, err := counter.Call(uintptr(unsafe.Pointer(&ticks))); ok == 0 {
			t.Fatalf("QueryPerformanceCounter: %v", err)
		}
		return ticks
	}
	start := read()
	return func() time.Duration {
		delta := read() - start
		return time.Duration(delta/hz)*time.Second + time.Duration(delta%hz)*time.Second/time.Duration(hz)
	}
}
