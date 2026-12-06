package main

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/library"
)

func TestIncrementalSearchGroupingMatchesFullRebuild(t *testing.T) {
	doc, events := makeBenchLibraryEvents(40, 100)
	fast := &app{library: libraryBrowser{root: doc}}
	defer fast.close()
	reference := &app{library: libraryBrowser{root: doc}}
	defer reference.close()
	s, baseline := &fast.library.search, &reference.library.search
	s.query, baseline.query = " 合成 ", " 合成 "
	s.selected, baseline.selected = -1, -1
	fast.privateSearch.results = make([]privateSearchResult, 1)
	reference.privateSearch.results = make([]privateSearchResult, 1)

	// The seeded replies interleave all three ranks. Include names that are
	// equivalent after trimming and case folding, plus late unusual keys.
	rng := rand.New(rand.NewPCG(42, 78))
	titles := []string{"合成", "《合成》", "合成 1", "合成 X", "合成 x", "Étoile", " étoile ", "其他"}
	for i := range events {
		for j := range events[i].Result.Page.Videos {
			video := &events[i].Result.Page.Videos[j]
			if i == len(events)-3 && j == 1 {
				continue
			}
			video.Name = titles[rng.IntN(len(titles))]
			if i == len(events)-3 && j == 0 {
				video.Name = ""
				// Keep a regular name that equals the synthetic unnamed key.
				events[i].Result.Page.Videos[1].Name = "\x00" + itemKey(library.Item{
					Entry: events[i].Result.Target.Entry, Video: *video,
				})
			}
			if i == len(events)-2 && j == 0 {
				video.Name = fmt.Sprintf("合成 %d", j)
			}
		}
	}
	var retained, wantRetained []titleGroup
	apply := func(batch []library.Event) {
		t.Helper()
		baseline.groupQuery = ""
		fast.applyLibraryEvents(s, batch)
		reference.applyLibraryEvents(baseline, batch)
		if !reflect.DeepEqual(s.groups, baseline.groups) ||
			!reflect.DeepEqual(s.items, baseline.items) ||
			!reflect.DeepEqual(s.groupIndex, baseline.groupIndex) ||
			s.selected != baseline.selected {
			t.Fatal("incremental result order, group index or selection differs from full rebuild")
		}
		if !reflect.DeepEqual(retained, wantRetained) {
			t.Fatal("updating results mutated a previously published group snapshot")
		}
	}
	for i := range events {
		apply(events[i : i+1])
		if i == 3 {
			if s.incremental == nil {
				t.Fatal("valid search did not use the incremental path")
			}
			s.selected, baseline.selected = len(s.groups), len(s.groups)
			retained = s.groups
			wantRetained = slices.Clone(retained)
			for j := range wantRetained {
				wantRetained[j].items = slices.Clone(wantRetained[j].items)
			}
		}
	}

	// Simulate an externally restored or seeded result followed by a new
	// reply. The stale length invalidates any cached group metadata.
	extra := library.Item{Entry: events[0].Result.Target.Entry, Video: catalog.Video{ID: "outside", Name: "合成 3"}}
	s.items = append(s.items, extra)
	baseline.items = append(baseline.items, extra)
	_, extraEvents := makeBenchLibraryEvents(1, 1)
	extraEvents[0].Result.Page.Videos[0].ID = "outside-2"
	apply(extraEvents)
}
