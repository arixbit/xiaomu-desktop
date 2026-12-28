package proxy

import (
	"slices"
	"testing"
	"time"
)

func TestTimelineMapSpecExampleAndBoundaries(t *testing.T) {
	// Spec example: 300s original, remove [0,15) and [135,150), playback 270s.
	tm := NewTimelineMap(300*time.Second, []RemovedRange{
		{Start: 0, End: 15 * time.Second, Score: 100, Reasons: []string{AdReasonStrongPath, AdReasonIntroShort}},
		{Start: 135 * time.Second, End: 150 * time.Second, Score: 100, Reasons: []string{AdReasonExplicitCue}},
	})

	if tm.OrigDuration() != 300*time.Second || tm.PlaybackDuration() != 270*time.Second || tm.RemovedDuration() != 30*time.Second {
		t.Fatalf("unexpected durations: orig=%s pb=%s removed=%s", tm.OrigDuration(), tm.PlaybackDuration(), tm.RemovedDuration())
	}
	if tm.IsIdentity() {
		t.Fatal("expected non-identity map")
	}

	cases := []struct {
		name string
		orig time.Duration
		pb   time.Duration
	}{
		{"negative orig clamped", -5 * time.Second, 0},
		{"inside intro ad", 7 * time.Second, 0},
		{"start kept", 15 * time.Second, 0},
		{"mid before second ad", 100 * time.Second, 85 * time.Second},
		{"start second ad seam", 135 * time.Second, 120 * time.Second},
		{"inside second ad", 140 * time.Second, 120 * time.Second},
		{"right after second ad", 150 * time.Second, 120 * time.Second},
		{"near end", 299 * time.Second, 269 * time.Second},
		{"at end", 300 * time.Second, 270 * time.Second},
		{"past end clamped", 400 * time.Second, 270 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tm.OrigToPlayback(tc.orig); got != tc.pb {
				t.Fatalf("OrigToPlayback(%s) = %s, want %s", tc.orig, got, tc.pb)
			}
		})
	}

	// Reverse mapping at seams picks the start of the kept segment on the right.
	if got := tm.PlaybackToOrig(0); got != 15*time.Second {
		t.Fatalf("PlaybackToOrig(0) = %s, want 15s", got)
	}
	if got := tm.PlaybackToOrig(120 * time.Second); got != 150*time.Second {
		t.Fatalf("PlaybackToOrig(120s) = %s, want 150s", got)
	}
	if got := tm.PlaybackToOrig(-2 * time.Second); got != 15*time.Second {
		t.Fatalf("PlaybackToOrig(-2s) = %s, want 15s", got)
	}
	if got := tm.PlaybackToOrig(999 * time.Second); got != 300*time.Second {
		t.Fatalf("PlaybackToOrig(999s) = %s, want 300s", got)
	}

	// V1 plan A: Playback and Content are identical with clamping.
	if got := tm.PlaybackToContent(42 * time.Second); got != 42*time.Second {
		t.Fatalf("PlaybackToContent(42s) = %s", got)
	}
	if got := tm.ContentToPlayback(42 * time.Second); got != 42*time.Second {
		t.Fatalf("ContentToPlayback(42s) = %s", got)
	}
	if got := tm.PlaybackToContent(500 * time.Second); got != 270*time.Second {
		t.Fatalf("PlaybackToContent clamp = %s, want 270s", got)
	}
	if got := tm.ContentToPlayback(-1 * time.Second); got != 0 {
		t.Fatalf("ContentToPlayback clamp = %s, want 0", got)
	}
}

func TestTimelineMapTailRemovalMonotonicityAndRoundTrip(t *testing.T) {
	removed := []RemovedRange{
		{Start: 0, End: 10 * time.Second, Score: 100, Reasons: []string{AdReasonExplicitCue}},
		{Start: 60 * time.Second, End: 75 * time.Second, Score: 100, Reasons: []string{AdReasonExplicitCue}},
		{Start: 120 * time.Second, End: 140 * time.Second, Score: 100, Reasons: []string{AdReasonExplicitCue}},
		{Start: 280 * time.Second, End: 300 * time.Second, Score: 100, Reasons: []string{AdReasonExplicitCue}},
	}
	tm := NewTimelineMap(300*time.Second, removed)
	if tm.PlaybackDuration() != 235*time.Second {
		t.Fatalf("playback duration = %s, want 235s", tm.PlaybackDuration())
	}
	// End seam after removed tail maps to original end.
	if got := tm.PlaybackToOrig(235 * time.Second); got != 300*time.Second {
		t.Fatalf("tail seam PlaybackToOrig(235s) = %s, want 300s", got)
	}
	if got := tm.OrigToPlayback(290 * time.Second); got != 235*time.Second {
		t.Fatalf("inside tail OrigToPlayback(290s) = %s, want 235s", got)
	}

	// Verify monotonicity across the full timeline and <1ms round-trip error on non-removed intervals.
	inRemoved := func(d time.Duration) bool {
		for _, r := range removed {
			if d >= r.Start && d < r.End {
				return true
			}
		}
		return false
	}
	var prevPB time.Duration
	for orig := time.Duration(0); orig <= 300*time.Second; orig += 250 * time.Millisecond {
		pb := tm.OrigToPlayback(orig)
		if pb < prevPB {
			t.Fatalf("non-monotonic OrigToPlayback at %s: %s < %s", orig, pb, prevPB)
		}
		prevPB = pb
		if !inRemoved(orig) {
			rt := tm.PlaybackToOrig(pb)
			// At the exact right end of a removed range, round-trip matches orig.
			diff := rt - orig
			if diff < 0 {
				diff = -diff
			}
			if diff >= time.Millisecond {
				t.Fatalf("round-trip error >= 1ms at orig=%s (pb=%s -> rt=%s, diff=%s)", orig, pb, rt, diff)
			}
		}
	}

	var prevOrig time.Duration
	for pb := time.Duration(0); pb <= tm.PlaybackDuration(); pb += 250 * time.Millisecond {
		orig := tm.PlaybackToOrig(pb)
		if orig < prevOrig {
			t.Fatalf("non-monotonic PlaybackToOrig at %s: %s < %s", pb, orig, prevOrig)
		}
		prevOrig = orig
	}
}

func TestTimelineMapIdentityAndImmutability(t *testing.T) {
	empty := NewTimelineMap(120*time.Second, nil)
	if !empty.IsIdentity() || empty.PlaybackDuration() != 120*time.Second || empty.RemovedDuration() != 0 {
		t.Fatalf("identity map mismatch: %+v", empty)
	}
	if empty.OrigToPlayback(45*time.Second) != 45*time.Second || empty.PlaybackToOrig(45*time.Second) != 45*time.Second {
		t.Fatal("identity map altered timestamp")
	}

	src := []RemovedRange{{Start: 5 * time.Second, End: 10 * time.Second, Score: 100, Reasons: []string{AdReasonExplicitCue}}}
	tm := NewTimelineMap(60*time.Second, src)
	// Mutating caller slice must not affect map.
	src[0].Start = 0
	src[0].Reasons[0] = "mutated"
	got := tm.Removed()
	if got[0].Start != 5*time.Second || !slices.Equal(got[0].Reasons, []string{AdReasonExplicitCue}) {
		t.Fatalf("TimelineMap was mutated via caller slice: %+v", got)
	}
	// Mutating returned plan clone must not affect original plan.
	plan := AdPlan{
		PlaybackID:       "p1",
		Status:           AdStatusFiltered,
		OrigDuration:     60 * time.Second,
		PlaybackDuration: 55 * time.Second,
		Removed:          got,
		Timeline:         tm,
	}
	cp := plan.Clone()
	cp.Removed[0].Reasons[0] = "changed"
	if plan.Removed[0].Reasons[0] != AdReasonExplicitCue {
		t.Fatal("AdPlan.Clone shared Reasons backing array")
	}
}
