package proxy

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func buildSyntheticVOD(segCount int, multiHit bool) []byte {
	var b strings.Builder
	b.Grow(segCount * 48)
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n")
	if multiHit {
		// Intro ad (12s) + 3 mid-roll CUE ads (12s each) = 48s total (< 90s each, < 40%).
		b.WriteString("#EXTINF:6.0,\n/ads/open_1.ts\n#EXTINF:6.0,\n/ads/open_2.ts\n#EXT-X-DISCONTINUITY\n")
	}
	hits := map[int]int{}
	if multiHit {
		hits[segCount/4] = 1
		hits[segCount/2] = 2
		hits[(segCount*3)/4] = 3
	}
	mainIdx := 1
	for i := 0; i < segCount; i++ {
		if h, ok := hits[i]; ok {
			fmt.Fprintf(&b, "#EXT-X-CUE-OUT:12.0\n#EXTINF:6.0,\nhttps://ad.example.org/spot/%d_a.ts\n#EXTINF:6.0,\nhttps://ad.example.org/spot/%d_b.ts\n#EXT-X-CUE-IN\n", h, h)
			continue
		}
		fmt.Fprintf(&b, "#EXTINF:6.0,\nseg_%04d.ts\n", mainIdx)
		mainIdx++
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return []byte(b.String())
}

func BenchmarkAdFilter600NoHit(b *testing.B) {
	raw := buildSyntheticVOD(600, false)
	policy := AdPolicy{Enabled: true, SiteID: "site:bench", Version: 1}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, plan := FilterVODPlaylist(raw, testAdBaseURL, "bench", policy)
		if plan.Status != AdStatusNoAds {
			b.Fatalf("unexpected status: %s (%s)", plan.Status, plan.BypassReason)
		}
	}
}

func BenchmarkAdFilter600MultiHit(b *testing.B) {
	raw := buildSyntheticVOD(600, true)
	policy := AdPolicy{Enabled: true, SiteID: "site:bench", Version: 1}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, plan := FilterVODPlaylist(raw, testAdBaseURL, "bench", policy)
		if plan.Status != AdStatusFiltered {
			b.Fatalf("unexpected status: %s (%s)", plan.Status, plan.BypassReason)
		}
	}
}

func BenchmarkAdFilter2400Scaling(b *testing.B) {
	raw := buildSyntheticVOD(2400, true)
	policy := AdPolicy{Enabled: true, SiteID: "site:bench", Version: 1}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, plan := FilterVODPlaylist(raw, testAdBaseURL, "bench", policy)
		if plan.Status != AdStatusFiltered {
			b.Fatalf("unexpected status: %s (%s)", plan.Status, plan.BypassReason)
		}
	}
}

func TestAdFilterLatencyPercentiles(t *testing.T) {
	policy := AdPolicy{Enabled: true, SiteID: "site:bench", Version: 1}
	measure := func(label string, segCount int, multiHit bool, wantStatus AdStatus) (p50, p95 time.Duration, allocs float64) {
		raw := buildSyntheticVOD(segCount, multiHit)
		// Warmup
		for i := 0; i < 100; i++ {
			_, plan := FilterVODPlaylist(raw, testAdBaseURL, "warm", policy)
			if plan.Status != wantStatus {
				t.Fatalf("%s warmup status=%s reason=%s", label, plan.Status, plan.BypassReason)
			}
		}
		const samples = 1000
		durs := make([]time.Duration, samples)
		for i := 0; i < samples; i++ {
			start := time.Now()
			_, plan := FilterVODPlaylist(raw, testAdBaseURL, "perf", policy)
			durs[i] = time.Since(start)
			if plan.Status != wantStatus {
				t.Fatalf("%s sample %d status=%s reason=%s", label, i, plan.Status, plan.BypassReason)
			}
		}
		slices.Sort(durs)
		p50 = durs[samples/2]
		p95 = durs[(samples*95)/100]
		allocs = testing.AllocsPerRun(50, func() {
			_, _ = FilterVODPlaylist(raw, testAdBaseURL, "perf", policy)
		})
		t.Logf("%s: go=%s os/arch=%s/%s cpus=%d samples=%d p50=%s p95=%s allocs=%.0f",
			label, runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), samples, p50, p95, allocs)
		return p50, p95, allocs
	}

	_, p95NoHit, _ := measure("600-no-hit", 600, false, AdStatusNoAds)
	_, p95Multi, _ := measure("600-multi-hit", 600, true, AdStatusFiltered)
	_, p95Long, _ := measure("2400-multi-hit", 2400, true, AdStatusFiltered)

	// v5 rewrites one playlist when playback opens. The old 2ms gate
	// belonged to a removed scorer and fails on small CI hosts, where
	// these lists measure about 3–16ms at p95. Keep a wide ceiling so a
	// real blow-up still fails, and use the ratio below for scaling.
	if !testRaceEnabled {
		if p95NoHit >= 30*time.Millisecond {
			t.Fatalf("600-no-hit P95 %s >= 30ms budget", p95NoHit)
		}
		if p95Multi >= 80*time.Millisecond {
			t.Fatalf("600-multi-hit P95 %s >= 80ms budget", p95Multi)
		}
	} else {
		t.Logf("skipping strict wall-clock assertion under -race")
	}
	// Guard against obvious quadratic growth: 4x segments should stay well under 12x P95.
	ratio := float64(p95Long) / float64(max(p95Multi, time.Nanosecond))
	if ratio > 12 {
		t.Fatalf("2400/600 P95 scaling ratio %.2fx suggests superlinear growth (%s vs %s)", ratio, p95Long, p95Multi)
	}
}
