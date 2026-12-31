package library

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/config"
)

func TestScanQueueMatchesLinearOrdering(t *testing.T) {
	for seed := range 24 {
		random := rand.New(rand.NewPCG(uint64(seed), 0))
		options := Options{PreferredKeys: map[string]bool{}, Latency: map[string]time.Duration{}}
		var input []task
		var configs []*config.Config
		for i := range 8 {
			// Distinct document objects can share the same origin URL.
			configs = append(configs, &config.Config{URL: fmt.Sprintf("https://example.com/config/%d", i%4)})
		}
		kinds := []config.Kind{config.KindJSON, config.KindAList, config.KindXBPQ, config.KindDRPY2}
		latencies := []time.Duration{-1, 0, time.Millisecond, unknownLatencyThreshold, 5 * time.Second}
		for i := range 180 {
			if i%13 == 0 {
				input = append(input, task{url: fmt.Sprintf("https://example.com/depot/%d", i), depth: i % 5})
				continue
			}
			entry := Entry{Config: configs[random.IntN(len(configs))], Site: config.Site{
				Key:  fmt.Sprintf("site-%d", i%17),
				Kind: kinds[random.IntN(len(kinds))],
			}}
			if random.IntN(4) == 0 {
				options.PreferredKeys[entry.Key()] = true
			}
			if random.IntN(4) != 0 {
				options.Latency[entry.Key()] = latencies[random.IntN(len(latencies))]
			}
			input = append(input, task{target: &Target{Entry: entry, Page: i + 1}})
		}

		var queue scanQueue
		var pending []task
		served := map[string]int{}
		step := 0
		dispatch := func(runningDocs, docLimit int, allowScript, send bool) {
			step++
			wantIndex := linearScanNext(pending, options, served, runningDocs, docLimit, allowScript)
			got, ready := queue.next(runningDocs, docLimit, allowScript)
			if ready != (wantIndex >= 0) || queue.empty() != (len(pending) == 0) {
				t.Fatalf("seed %d step %d: ready=%v, pending=%d, want index=%d", seed, step, ready, len(pending), wantIndex)
			}
			if !ready {
				return
			}
			want := pending[wantIndex]
			if want.target == nil {
				if got != want {
					t.Fatalf("seed %d step %d: got %+v, want document %+v", seed, step, got, want)
				}
			} else if got.target == nil || got.target.Page != want.target.Page || got.entryKey != want.target.Entry.Key() {
				t.Fatalf("seed %d step %d: got %+v, want site %+v", seed, step, got.target, want.target)
			}
			if !send {
				return
			}
			queue.dispatched(got)
			pending = append(pending[:wantIndex], pending[wantIndex+1:]...)
			if want.target != nil {
				served[want.target.Entry.Config.URL]++
			}
		}
		for _, work := range input {
			pending = append(pending, work)
			if work.target == nil {
				queue.docs = append(queue.docs, work)
			} else {
				queue.addSite(*work.target, work.target.Entry.Key(), options)
			}
			for range random.IntN(4) {
				dispatch(random.IntN(4), 2, random.IntN(3) == 0, random.IntN(5) != 0)
			}
		}
		for len(pending) > 0 {
			dispatch(0, 2, true, true)
		}
		dispatch(0, 2, true, false)
	}
}

// linearScanNext is the original dispatcher, kept as the reference for
// priority, document admission and tie order in queue comparisons.
func linearScanNext(queue []task, options Options, served map[string]int, runningDocs, docLimit int, allowScript bool) int {
	docIndex, siteIndex := -1, -1
	for i, candidate := range queue {
		if candidate.target == nil {
			if docIndex < 0 {
				docIndex = i
			}
			continue
		}
		if !allowScript && isScriptSite(candidate.target.Entry.Site.Kind) {
			continue
		}
		if siteIndex < 0 || betterSiteTask(candidate, queue[siteIndex], options, served) {
			siteIndex = i
		}
	}
	if docIndex >= 0 && (siteIndex < 0 || runningDocs < docLimit) {
		return docIndex
	}
	return siteIndex
}

func betterSiteTask(a, b task, options Options, served map[string]int) bool {
	keyA, keyB := a.target.Entry.Key(), b.target.Entry.Key()
	prefA, prefB := options.PreferredKeys[keyA], options.PreferredKeys[keyB]
	if prefA != prefB {
		return prefA
	}
	priA, priB := taskPriority(a), taskPriority(b)
	if priA != priB {
		return priA < priB
	}
	latA, hasLatA := options.Latency[keyA]
	latB, hasLatB := options.Latency[keyB]
	if hasLatA || hasLatB {
		effA := unknownLatencyThreshold
		if hasLatA && latA > 0 {
			effA = latA
		}
		effB := unknownLatencyThreshold
		if hasLatB && latB > 0 {
			effB = latB
		}
		if effA != effB {
			return effA < effB
		}
	}
	return served[a.target.Entry.Config.URL] < served[b.target.Entry.Config.URL]
}
