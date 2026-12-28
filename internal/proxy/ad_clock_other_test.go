//go:build !windows

package proxy

import (
	"testing"
	"time"
)

func adLatencyClock(_ *testing.T) func() time.Duration {
	start := time.Now()
	return func() time.Duration { return time.Since(start) }
}
