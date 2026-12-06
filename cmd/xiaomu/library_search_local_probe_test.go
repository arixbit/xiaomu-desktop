package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
)

// BenchmarkWholeLibrarySearchLocalHTTP exercises the desktop's normal source
// search and UI publication path. It excludes paint and private-library I/O.
func BenchmarkWholeLibrarySearchLocalHTTP(b *testing.B) {
	const sites, perSite, query = 100, 100, "合成"
	bodies := make([][]byte, sites)
	for site := range bodies {
		page := struct {
			PageCount int             `json:"pagecount"`
			List      []catalog.Video `json:"list"`
		}{PageCount: 1, List: make([]catalog.Video, perSite)}
		for i := range page.List {
			page.List[i] = catalog.Video{ID: catalog.ID(strconv.Itoa(i)), Name: fmt.Sprintf("%s %d-%d", query, site, i)}
		}
		var err error
		bodies[site], err = json.Marshal(page)
		if err != nil {
			b.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/site/"))
		if err != nil || i < 0 || i >= len(bodies) || r.URL.Query().Get("wd") != query {
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		timer := time.NewTimer(3 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bodies[i])
	}))
	b.Cleanup(server.Close)

	doc := &config.Config{URL: server.URL + "/config", Sites: make([]config.Site, sites)}
	ext := strings.Repeat("x", 512)
	for i := range doc.Sites {
		id := strconv.Itoa(i)
		doc.Sites[i] = config.Site{Key: id, API: server.URL + "/site/" + id, Kind: config.KindJSON, Type: 1, Ext: ext}
	}

	var first, completed time.Duration
	b.ReportAllocs()
	for b.Loop() {
		nextFirst, nextCompleted := benchmarkDesktopSearch(b, doc, query, sites, perSite)
		first += nextFirst
		completed += nextCompleted
	}
	b.ReportMetric(float64(first.Nanoseconds())/float64(b.N), "first-ns/op")
	b.ReportMetric(float64(completed.Nanoseconds())/float64(b.N), "complete-ns/op")
}

func benchmarkDesktopSearch(b *testing.B, doc *config.Config, query string, sites, perSite int) (time.Duration, time.Duration) {
	b.Helper()
	ctx, cancel := context.WithTimeout(b.Context(), 3*time.Second)
	defer cancel()
	callbacks := make(chan func(), 2*sites)
	a := &app{
		library: libraryBrowser{root: doc, cached: map[string]*config.Config{}},
		dispatch: func(fn func()) {
			select {
			case callbacks <- fn:
			case <-ctx.Done():
			}
		},
	}
	defer a.close()
	s := &a.library.search
	start := time.Now()
	a.startScan(s, query, false)
	var first time.Duration
	for s.running {
		select {
		case callback := <-callbacks:
			callback()
			if first == 0 && len(s.groups) > 0 {
				first = time.Since(start)
			}
		case <-ctx.Done():
			b.Fatalf("search timed out at %d/%d sites: %v", s.progress.Completed, sites, ctx.Err())
		}
	}
	completed := time.Since(start)
	if first == 0 || s.stopped || s.progress.Completed != sites || s.progress.Total != sites ||
		s.progress.Failed != 0 || s.progress.Cooling != 0 || len(s.items) != sites*perSite || len(s.groups) != sites*perSite {
		b.Fatalf("incomplete search: first=%v, stopped=%t, sites=%d/%d, failed=%d, cooling=%d, items=%d, groups=%d",
			first, s.stopped, s.progress.Completed, s.progress.Total, s.progress.Failed, s.progress.Cooling, len(s.items), len(s.groups))
	}
	return first, completed
}
