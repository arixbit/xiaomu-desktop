package main

import (
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/config"
)

func BenchmarkApplyStreamedLibraryEvents10k(b *testing.B) {
	doc, events := makeBenchLibraryEvents(100, 100)
	a := &app{library: libraryBrowser{root: doc, cached: map[string]*config.Config{}}}
	defer a.close()
	s := &a.library.search

	for b.Loop() {
		a.startScan(s, "合成", false)
		// Four source replies per UI publication, regardless of host timing.
		for i := 0; i < len(events); i += 4 {
			a.applyLibraryEvents(s, events[i:min(i+4, len(events))])
		}
		if len(s.items) != 10000 || len(s.groups) != 100 {
			b.Fatalf("got %d results in %d groups", len(s.items), len(s.groups))
		}
	}
}
