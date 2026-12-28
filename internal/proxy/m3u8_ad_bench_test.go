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
	now := adLatencyClock(t)
	const warmup, samples = 100, 1000
	type workload struct {
		label string
		raw   []byte
		want  AdStatus
		durs  []time.Duration
	}
	cases := []workload{
		{label: "600-no-hit", raw: buildSyntheticVOD(600, false), want: AdStatusNoAds},
		{label: "600-multi-hit", raw: buildSyntheticVOD(600, true), want: AdStatusFiltered},
		{label: "2400-multi-hit", raw: buildSyntheticVOD(2400, true), want: AdStatusFiltered},
	}
	for i := range cases {
		cases[i].durs = make([]time.Duration, samples)
	}
	// Interleave sizes so their percentiles cover the same runner load.
	// Rotate the first case to avoid always measuring one size after another.
	for i := range warmup + samples {
		for j := range cases {
			c := &cases[(i+j)%len(cases)]
			start := now()
			_, plan := FilterVODPlaylist(c.raw, testAdBaseURL, "perf", policy)
			elapsed := now() - start
			if plan.Status != c.want {
				t.Fatalf("%s iteration %d status=%s reason=%s", c.label, i, plan.Status, plan.BypassReason)
			}
			if i >= warmup {
				c.durs[i-warmup] = elapsed
			}
		}
	}
	percentiles := func(c workload) time.Duration {
		slices.Sort(c.durs)
		p50, p95 := c.durs[samples/2], c.durs[(samples*95)/100]
		allocs := testing.AllocsPerRun(50, func() {
			_, _ = FilterVODPlaylist(c.raw, testAdBaseURL, "perf", policy)
		})
		t.Logf("%s: go=%s os/arch=%s/%s cpus=%d samples=%d p50=%s p95=%s allocs=%.0f",
			c.label, runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), samples, p50, p95, allocs)
		return p95
	}

	p95NoHit := percentiles(cases[0])
	p95Multi := percentiles(cases[1])
	p95Long := percentiles(cases[2])

	if !testRaceEnabled {
		if p95NoHit >= 2*time.Millisecond {
			t.Fatalf("600-no-hit P95 %s >= 2ms target", p95NoHit)
		}
		if p95Multi >= 2*time.Millisecond {
			t.Fatalf("600-multi-hit P95 %s >= 2ms target", p95Multi)
		}
	} else {
		t.Logf("skipping strict 2ms wall-clock assertion under -race")
	}
	// Guard against obvious quadratic growth: 4x segments should stay well under 12x P95.
	ratio := float64(p95Long) / float64(max(p95Multi, time.Nanosecond))
	if ratio > 12 {
		t.Fatalf("2400/600 P95 scaling ratio %.2fx suggests superlinear growth (%s vs %s)", ratio, p95Long, p95Multi)
	}
}
