package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo/ui"
)

func TestWholeLibrarySearchStopsPendingPrivateQueries(t *testing.T) {
	for _, withSources := range []bool{false, true} {
		name := "private only"
		if withSources {
			name = "sources finished"
		}
		t.Run(name, func(t *testing.T) {
			var doc *config.Config
			if withSources {
				_, doc = suggestionTestServer(t)
			}
			started, canceled := make(chan struct{}), make(chan struct{})
			slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-r.Context().Done()
				close(canceled)
			}))
			t.Cleanup(slow.Close)
			a := newSuggestionTestApp(t, doc)
			updates := make(chan func(), 16)
			a.dispatch = func(fn func()) { updates <- fn }
			a.smb.servers = []savedSMB{{ID: "share", Address: "smb.example.com", Share: "Videos"}}
			a.storeSMBIndex("share", []smb.FileRef{{Path: "演示电影.mp4"}})
			a.media.servers = []savedMediaServer{privateSearchFixtureServer(slow.URL, "slow")}
			a.browser.query = "演示电影"
			a.searchLibrary()
			wait := time.After(5 * time.Second)
			select {
			case <-started:
			case <-wait:
				t.Fatal("the slow query never started")
			}
			for a.library.search.running || a.privateSearch.pending != 1 {
				select {
				case update := <-updates:
					update()
				case <-wait:
					t.Fatal("the fast results did not settle while the slow library was still running")
				}
			}
			tt := ui.NewTester(a.view, 1120, 760)
			if err := tt.Click("停止"); err != nil {
				t.Fatalf("a pending private query must keep the Stop action available: %v", err)
			}
			select {
			case <-canceled:
			case <-wait:
				t.Fatal("Stop did not cancel the private request")
			}
			if !a.library.search.stopped || a.privateSearch.pending != 0 || len(a.privateSearch.results) != 1 || (withSources && len(a.library.search.groups) != 1) {
				t.Fatal("Stop should retain the partial results from both searches")
			}
		})
	}
}

func TestWholeLibrarySearchStopSurvivesConfigRefresh(t *testing.T) {
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	a.browser.query = "演示电影"
	a.searchLibrary()
	if len(a.library.search.groups) != 1 {
		t.Fatal("the fixture must have a source result before stopping")
	}
	// Show the actual Stop action with a completed batch and an ongoing scan.
	a.library.search.running = true
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}
	a.applyConfigFull(doc.URL, doc, false, true, false, "")
	if s := &a.library.search; s.running || !s.stopped || s.query != "演示电影" || len(s.groups) != 1 {
		t.Fatalf("refresh did not preserve the manually stopped search: %s", s.summary())
	}
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " "), "已停止搜索") {
		t.Fatal("the search must still show its stopped state after refreshing")
	}
}

func TestWholeLibrarySearchRefreshFiltersInvalidStoppedResults(t *testing.T) {
	var oldDetails, newDetails, validDetails, removedDetails atomic.Int32
	catalogs := map[string]string{
		"/old":     `[{"vod_id":"old-only","vod_name":"失效电影"},{"vod_id":"old-shared","vod_name":"共同电影"}]`,
		"/new":     `[{"vod_id":"new-only","vod_name":"新电影"}]`,
		"/valid":   `[{"vod_id":"valid-shared","vod_name":"共同电影"}]`,
		"/removed": `[{"vod_id":"removed-only","vod_name":"移除电影"}]`,
	}
	counts := map[string]*atomic.Int32{"/old": &oldDetails, "/new": &newDetails, "/valid": &validDetails, "/removed": &removedDetails}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalog, known := catalogs[r.URL.Path]
		if !known {
			http.NotFound(w, r)
			return
		}
		if id := r.URL.Query().Get("ids"); id != "" {
			counts[r.URL.Path].Add(1)
			play := "正片$http://" + r.Host + "/fixture.mp4"
			fmt.Fprintf(w, `{"list":[{"vod_id":%q,"vod_name":"夹具电影","vod_play_from":"直连","vod_play_url":%q}]}`, id, play)
			return
		}
		fmt.Fprintf(w, `{"pagecount":1,"list":%s}`, catalog)
	}))
	t.Cleanup(server.Close)
	doc := &config.Config{URL: server.URL + "/config", Sites: []config.Site{
		{Key: "moves", Name: "变更站点", Type: 1, Kind: config.KindJSON, API: server.URL + "/old"},
		{Key: "valid", Name: "保留站点", Type: 1, Kind: config.KindJSON, API: server.URL + "/valid"},
		{Key: "removed", Name: "移除站点", Type: 1, Kind: config.KindJSON, API: server.URL + "/removed"},
	}}
	a := newSuggestionTestApp(t, doc)
	a.smb.servers = []savedSMB{{ID: "share", Name: "共享", Address: "smb.example.com", Share: "Videos"}}
	a.storeSMBIndex("share", []smb.FileRef{{Path: "私库电影.mp4"}})
	a.browser.query = "电影"
	a.searchLibrary()
	if len(a.library.search.groups) != 3 || len(a.privateSearch.results) != 1 {
		t.Fatal("the fixture must start with three source cards and one SMB card")
	}
	// Exercise the Stop button once the result batch has arrived.
	a.library.search.running = true
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}

	refreshed := *doc
	refreshed.Sites = append([]config.Site(nil), doc.Sites[:2]...)
	refreshed.Sites[0].API = server.URL + "/new"
	refreshed.Sites[1].Name = "保留站点新名称"
	a.applyConfigFull(refreshed.URL, &refreshed, false, true, false, "")
	tt.Frame()
	if poster, found := tt.Find("失效电影 · 变更站点"); found {
		tt.ClickAt(poster.X+poster.W/2, poster.Y+poster.H/2)
		t.Fatalf("an invalid card survived refresh and accepted a click: old API detail requests=%d, new API detail requests=%d", oldDetails.Load(), newDetails.Load())
	}
	if tt.HasText("移除电影 · 移除站点") || tt.HasText("新电影") {
		t.Fatal("refresh should discard removed cards and leave the search stopped")
	}
	s := &a.library.search
	if s.running || !s.stopped || s.query != "电影" || len(s.groups) != 1 || len(s.groups[0].items) != 1 {
		t.Fatalf("refresh did not keep only the valid source and stopped state: %s", s.summary())
	}
	if !tt.HasText("私库电影 · SMB · 共享") {
		t.Fatal("refresh lost the private result")
	}
	poster, found := tt.Find("共同电影 · 保留站点新名称")
	if !found {
		t.Fatalf("the retained card should use the refreshed site label: %v", tt.Texts())
	}
	tt.ClickAt(poster.X+poster.W/2, poster.Y+poster.H/2)
	if a.route() != routeDetail || a.title == nil || a.title.detail == nil || a.title.item.Entry.Config != &refreshed {
		t.Fatalf("the retained card did not open with the refreshed configuration: route=%v valid API requests=%d", a.route(), validDetails.Load())
	}
	if oldDetails.Load() != 0 || newDetails.Load() != 0 || validDetails.Load() != 1 || removedDetails.Load() != 0 {
		t.Fatalf("unexpected detail requests: old=%d new=%d valid=%d removed=%d", oldDetails.Load(), newDetails.Load(), validDetails.Load(), removedDetails.Load())
	}
}

func TestWholeLibraryStoppedResultsWaitForRefreshedDepot(t *testing.T) {
	release := make(chan struct{})
	var oldRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/depot":
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
			fmt.Fprint(w, `{"sites":[{"key":"moves","type":1,"api":"/new"},{"key":"valid","type":1,"api":"/valid"}]}`)
		case "/old":
			oldRequests.Add(1)
			fallthrough
		default:
			fmt.Fprint(w, `{"list":[]}`)
		}
	}))
	t.Cleanup(server.Close)
	const title = "演示电影"
	const line = "示例线路"
	depot := &config.Config{URL: server.URL + "/depot", Sites: []config.Site{
		{Key: "moves", Type: 1, Kind: config.KindJSON, API: server.URL + "/old"},
		{Key: "valid", Type: 1, Kind: config.KindJSON, API: server.URL + "/valid"},
	}}
	doc := &config.Config{URL: server.URL + "/root", Lines: []config.Line{{Name: line, URL: depot.URL}}}
	a := newSuggestionTestApp(t, doc)
	updates := make(chan func(), 16)
	a.dispatch = func(fn func()) { updates <- fn }
	a.push(routeSearch)
	a.library.cached[depot.URL] = depot
	s := &a.library.search
	s.query, s.stopped = title, true
	for _, site := range depot.Sites {
		s.items = append(s.items, library.Item{
			Entry: library.Entry{Config: depot, Site: site, Line: line},
			Video: catalog.Video{ID: "1", Name: title},
		})
	}
	s.rebuildGroups(nil)

	a.applyConfigFull(doc.URL, doc, false, true, false, "")
	if !s.stopped || s.running || len(s.groups) != 0 {
		t.Fatal("stopped cards cannot be displayed before the refreshed depot confirms their sources")
	}
	close(release)
	wait := time.After(5 * time.Second)
	for a.library.feed.running {
		select {
		case fn := <-updates:
			fn()
		case <-wait:
			t.Fatal("the refreshed depot did not finish loading")
		}
	}
	if !s.stopped || s.running || len(s.groups) != 1 || len(s.groups[0].items) != 1 {
		t.Fatalf("expected only the verified depot match in the stopped results: %s", s.summary())
	}
	entry := s.groups[0].items[0].Entry
	if entry.Config == depot || entry.Site.Key != "valid" || entry.Line != line || oldRequests.Load() != 0 {
		t.Fatal("the retained depot result must use the freshly verified site and line")
	}
}
