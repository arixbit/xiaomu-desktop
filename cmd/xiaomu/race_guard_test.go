package main

import "testing"

// skipRenderOnlyUnderRace skips pure single-threaded headless UI software-render
// tests under -race, where MyGo's software rasterizer/blur loop incurs ~13x TSan
// overhead without testing application concurrency. Tests that exercise goroutines,
// httptest, proxy, background jobs, or dispatch must NEVER call this helper.
func skipRenderOnlyUnderRace(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("single-threaded software UI render test skipped under -race")
	}
}
