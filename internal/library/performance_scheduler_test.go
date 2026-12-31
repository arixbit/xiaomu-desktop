package library

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
)

const benchmarkScanQuery = "示例"

func benchmarkScanVideos(n int) []catalog.Video {
	videos := make([]catalog.Video, n)
	for i := range videos {
		videos[i] = catalog.Video{
			ID:      catalog.ID(fmt.Sprint(i + 1)),
			Name:    fmt.Sprintf("示例影片 %03d", i+1),
			Pic:     fmt.Sprintf("https://example.com/posters/%03d.jpg", i+1),
			Remarks: "更新至第12集",
		}
	}
	return videos
}

// Build several depot lines with repeated latency classes, a preferred site,
// and both script and CMS entries where the benchmark uses cached data.
func benchmarkScanDepot(base string, siteCount int, mixed bool) (*config.Config, Options) {
	root := &config.Config{URL: base + "/depot.json"}
	options := Options{
		Query:         benchmarkScanQuery,
		Interactive:   true,
		Cached:        make(map[string]*config.Config),
		Latency:       make(map[string]time.Duration),
		PreferredKeys: make(map[string]bool),
	}
	ext := `{"rule":"` + strings.Repeat("fixture-", 64) + `"}`
	for line := range 4 {
		name := fmt.Sprintf("示例线路 %d", line)
		url := fmt.Sprintf("%s/config/%d.json", base, line)
		doc := &config.Config{URL: url}
		root.Lines = append(root.Lines, config.Line{Name: name, URL: url})
		options.Cached[url] = doc
		for i := line; i < siteCount; i += 4 {
			site := config.Site{
				Key:  fmt.Sprintf("site-%03d", i),
				Kind: config.KindJSON,
				API:  fmt.Sprintf("%s/api/%03d", base, i),
				Ext:  ext,
			}
			if mixed && i%5 == 0 {
				site.Kind = config.KindXBPQ
			}
			doc.Sites = append(doc.Sites, site)
			key := (Entry{Site: site, Config: doc}).Key()
			if i%3 != 0 {
				options.Latency[key] = time.Duration(i%7+1) * 100 * time.Millisecond
			}
			if i == 5 {
				options.PreferredKeys[key] = true
			}
		}
	}
	return root, options
}

func benchmarkScan(b *testing.B, root *config.Config, options Options, sites, videosPerSite int, wantCached bool) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		var last Event
		var results, videos int
		var resultErr error
		var timingMismatch bool
		err := Scan(b.Context(), root, options, func(event Event) {
			last = event
			if event.Err != nil && resultErr == nil {
				resultErr = event.Err
			}
			if event.Result != nil {
				results++
				videos += len(event.Result.Page.Videos)
				timingMismatch = timingMismatch || (event.Duration == 0) != wantCached
			}
		})
		if err != nil || resultErr != nil || timingMismatch || results != sites || videos != sites*videosPerSite || last.Completed != sites || last.Failed != 0 || last.Cooling != 0 {
			b.Fatalf("Scan err=%v, result err=%v, timing mismatch=%v, results=%d, videos=%d, progress=%+v", err, resultErr, timingMismatch, results, videos, last)
		}
	}
}

func BenchmarkLibraryScanCachedSearch(b *testing.B) {
	const videosPerSite = 24
	for _, sites := range []int{32, 128, 256} {
		b.Run(fmt.Sprint(sites), func(b *testing.B) {
			root, options := benchmarkScanDepot("https://example.com", sites, true)
			now := time.Now()
			options.SearchCache = &SearchCache{clock: func() time.Time { return now }}
			page := catalog.Page{Videos: benchmarkScanVideos(videosPerSite)}
			for _, line := range root.Lines {
				doc := options.Cached[line.URL]
				for _, site := range doc.Sites {
					entry := Entry{Site: site, Config: doc}
					options.SearchCache.put(searchKey{origin: entry.Key(), kind: site.Kind, query: options.Query, page: 1}, page, nil)
				}
			}
			benchmarkScan(b, root, options, sites, videosPerSite, true)
		})
	}
}

// Buffered continuations use the same scheduler without network or search
// cache cost. The largest case measures queue scaling, not a typical depot.
func BenchmarkLibraryScanBufferedFeed(b *testing.B) {
	const videosPerSite = 12
	for _, sites := range []int{32, 256, 1024} {
		b.Run(fmt.Sprint(sites), func(b *testing.B) {
			root, options := benchmarkScanDepot("https://example.com", sites, true)
			options.Query = ""
			buffered := catalog.Page{Videos: benchmarkScanVideos(videosPerSite)}
			for _, line := range root.Lines {
				doc := options.Cached[line.URL]
				for _, site := range doc.Sites {
					entry := Entry{Site: site, Config: doc}
					options.More = append(options.More, Target{Entry: entry, Page: 1, buffered: buffered})
				}
			}
			benchmarkScan(b, root, options, sites, videosPerSite, true)
		})
	}
}

func BenchmarkLibraryScanLocalHTTP(b *testing.B) {
	const videosPerSite = 24
	for _, sites := range []int{32, 128} {
		b.Run(fmt.Sprint(sites), func(b *testing.B) {
			body, err := json.Marshal(struct {
				PageCount string          `json:"pagecount"`
				List      []catalog.Video `json:"list"`
			}{PageCount: "1", List: benchmarkScanVideos(videosPerSite)})
			if err != nil {
				b.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("wd") != benchmarkScanQuery {
					http.Error(w, "unexpected query", http.StatusBadRequest)
					return
				}
				timer := time.NewTimer(2 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-r.Context().Done():
					return
				case <-timer.C:
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			b.Cleanup(srv.Close)
			root, options := benchmarkScanDepot(srv.URL, sites, false)
			benchmarkScan(b, root, options, sites, videosPerSite, false)
		})
	}
}
