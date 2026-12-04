package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
)

func TestDetailKeepsKnownSourcesWhileConfigRefreshRestartsLookup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"list":[]}`)
	}))
	t.Cleanup(server.Close)
	const name = "山间来信"
	doc := &config.Config{URL: server.URL + "/config"}
	for _, key := range []string{"seed", "found", "removed"} {
		doc.Sites = append(doc.Sites, config.Site{Key: key, Kind: config.KindJSON, API: server.URL + "/" + key})
	}
	result := func(site config.Site) library.Item {
		return library.Item{
			Entry: library.Entry{Config: doc, Site: site},
			Video: catalog.Video{ID: "1", Name: name},
		}
	}
	a := &app{
		nav:     []routeKind{routeHome, routeSearch, routeDetail},
		library: libraryBrowser{root: doc},
		title: &titlePage{
			name:       name,
			seeds:      []library.Item{result(doc.Sites[0]), result(doc.Sites[2])},
			sourceScan: &libraryScan{query: name, running: true, items: []library.Item{result(doc.Sites[1])}},
		},
	}
	updates := make(chan func(), 16)
	a.dispatch = func(update func()) { updates <- update }
	t.Cleanup(a.close)
	// Inspect the UI state before any of the reissued searches publish a reply.
	check := func(current *config.Config, want ...string) {
		t.Helper()
		a.applyLibraryConfigMode(current.URL, current, nil, nil, nil, true)
		var keys []string
		for _, item := range a.candidates() {
			if item.Entry.Config != current {
				t.Fatalf("candidate %q did not keep a valid refreshed configuration", item.Entry.Site.Key)
			}
			keys = append(keys, item.Entry.Site.Key)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, want) {
			t.Fatalf("candidates while the restarted lookup is pending: got %v, want %v", keys, want)
		}
		if !a.title.sourceScan.running || a.title.item.Entry.Config != nil {
			t.Fatal("expected the detail's lookup to resume before any item opens")
		}
	}
	unchanged := *doc
	check(&unchanged, "found", "removed", "seed")
	updated := unchanged
	updated.Sites = updated.Sites[:2]
	check(&updated, "found", "seed")
}

func TestDetailKeepsKnownDepotSourcesWhileConfigRefreshRestartsLookup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"list":[]}`)
	}))
	t.Cleanup(server.Close)
	const name = "山间来信"
	const lineName = "示例线路"
	leaf := &config.Config{URL: server.URL + "/leaf", Sites: []config.Site{{
		Key: "known", Kind: config.KindJSON, API: server.URL + "/site",
	}}}
	depot := &config.Config{URL: server.URL + "/depot", Lines: []config.Line{{Name: lineName, URL: leaf.URL}}}
	alias := server.URL + "/redirected-depot"
	root := &config.Config{URL: server.URL + "/root", Lines: []config.Line{{Name: "外层线路", URL: alias}}}
	a := &app{
		nav:     []routeKind{routeHome, routeSearch, routeDetail},
		library: libraryBrowser{root: root, cached: map[string]*config.Config{alias: depot, leaf.URL: leaf}},
		title: &titlePage{
			name: name,
			seeds: []library.Item{{
				Entry: library.Entry{Config: leaf, Site: leaf.Sites[0], Line: lineName},
				Video: catalog.Video{ID: "1", Name: name},
			}},
			sourceScan: &libraryScan{query: name, running: true},
		},
	}
	updates := make(chan func(), 16)
	a.dispatch = func(update func()) { updates <- update }
	t.Cleanup(a.close)
	unchanged := *root
	a.applyLibraryConfigMode(root.URL, &unchanged, nil, nil, nil, true)
	got := a.candidates()
	if len(got) != 1 || got[0].Entry.Config != leaf || got[0].Entry.Line != lineName {
		t.Fatal("refresh lost the known source from the unchanged depot while its configuration was loading")
	}
	if len(a.library.cached) != 0 {
		t.Fatal("the restarted lookup should fetch the depot configurations again")
	}
}
