package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo/ui"
)

func privateSearchFixtureServer(base, id string) savedMediaServer {
	return savedMediaServer{
		ID: id, Name: id, BaseURL: base + "/" + id,
		Product: string(mediaserver.ProductEmby), UserID: "viewer", AccessToken: "fixture",
	}
}

func writePrivateSearchFixture(w http.ResponseWriter, title string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"Items": []map[string]string{{"Id": "movie", "Type": "Movie", "Name": title}},
	})
}

func TestPrivateSearchProgressAndStaleResults(t *testing.T) {
	slowStarted, slowCanceled, releaseSlow := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		term := r.URL.Query().Get("SearchTerm")
		source := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)[0]
		switch source {
		case "offline":
			http.Error(w, "fixture failure", http.StatusServiceUnavailable)
		case "slow":
			if term == "旧词" {
				close(slowStarted)
				<-r.Context().Done()
				close(slowCanceled)
				return
			}
			select {
			case <-releaseSlow:
			case <-r.Context().Done():
				return
			}
			writePrivateSearchFixture(w, term+" · 慢库")
		default:
			writePrivateSearchFixture(w, term+" · 快库")
		}
	}))
	defer server.Close()
	updates := make(chan func(), 20)
	a := &app{dispatch: func(update func()) { updates <- update }}
	defer a.close()
	a.media.servers = []savedMediaServer{
		privateSearchFixtureServer(server.URL, "slow"),
		privateSearchFixtureServer(server.URL, "fast"),
	}
	a.browser.query = "旧词"
	a.searchLibrary()
	wait := time.After(5 * time.Second)
	select {
	case <-slowStarted:
	case <-wait:
		t.Fatal("the slow server was never queried")
	}
	var staleResult, staleDone func()
	select {
	case staleResult = <-updates:
	case <-wait:
		t.Fatal("the fast server waited for the slow one")
	}
	select {
	case staleDone = <-updates:
	case <-wait:
		t.Fatal("the fast server did not finish")
	}

	a.media.servers = append(a.media.servers, privateSearchFixtureServer(server.URL, "offline"))
	a.browser.query = "新词"
	a.searchLibrary()
	select {
	case <-slowCanceled:
	case <-wait:
		t.Fatal("submitting a new term did not cancel the old HTTP request")
	}
	applyUntil := func(done func() bool) {
		t.Helper()
		for !done() {
			select {
			case update := <-updates:
				update()
			case <-wait:
				t.Fatal("timed out waiting for private search updates")
			}
		}
	}
	s := &a.privateSearch
	applyUntil(func() bool { return s.pending == 1 })
	if len(s.results) != 1 || s.results[0].title() != "新词 · 快库" || len(s.issues) != 1 || !strings.HasPrefix(s.issues[0].text, "offline · Emby：") {
		t.Fatal("fast matches and the failed source should appear while the slow source is pending")
	}
	staleResult()
	staleDone()
	if len(s.results) != 1 || s.pending != 1 || s.term != "新词" {
		t.Fatal("a completed update from the old search changed the new search")
	}
	close(releaseSlow)
	applyUntil(func() bool { return s.pending == 0 })
	if len(s.results) != 2 || s.results[1].title() != "新词 · 慢库" || len(s.issues) != 1 {
		t.Fatal("slow matches should arrive after fast ones, with the failed source still visible")
	}
}

func TestPrivateSearchCancellationAndWorkerLimit(t *testing.T) {
	for _, action := range []string{"leave search", "close"} {
		t.Run(action, func(t *testing.T) {
			started, canceled := make(chan struct{}, 10), make(chan struct{}, 10)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				started <- struct{}{}
				<-r.Context().Done()
				canceled <- struct{}{}
			}))
			defer server.Close()
			a := &app{dispatch: func(func()) {}}
			defer func() {
				if !a.closed {
					a.close()
				}
			}()
			for _, id := range []string{"one", "two", "three", "four", "five", "six"} {
				a.media.servers = append(a.media.servers, privateSearchFixtureServer(server.URL, id))
			}
			a.browser.query = "夹具"
			a.searchLibrary()
			wait := time.After(5 * time.Second)
			for range privateSearchWorkers {
				select {
				case <-started:
				case <-wait:
					t.Fatal("worker pool did not start multiple servers concurrently")
				}
			}
			if action == "close" {
				a.close()
			} else {
				a.goBack()
			}
			for range privateSearchWorkers {
				select {
				case <-canceled:
				case <-wait:
					t.Fatal("in-flight requests were not canceled")
				}
			}
			if got := requests.Load(); got != privateSearchWorkers {
				t.Fatalf("got %d requests with a limit of %d, remaining requests should be canceled in the queue", got, privateSearchWorkers)
			}
		})
	}
}

func TestPrivateSearchContinuesWhileOpeningWholeLibraryResults(t *testing.T) {
	for _, action := range []string{"missing movie", "series", "playing movie"} {
		t.Run(action, func(t *testing.T) {
			releaseSlow := make(chan struct{})
			slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-releaseSlow:
					writePrivateSearchFixture(w, "慢库影片")
				case <-r.Context().Done():
				}
			}))
			defer slow.Close()
			updates := make(chan func(), 16)
			a := &app{dispatch: func(update func()) { updates <- update }}
			defer a.close()
			a.media.servers = []savedMediaServer{privateSearchFixtureServer(slow.URL, "slow")}
			a.smb.servers = []savedSMB{{ID: "share", Address: "smb.example.com", Share: "Videos"}}
			share := &smbMem{dirs: map[string][]smbMemItem{}}
			a.smb.dial = func(context.Context, smb.Server) (smb.Session, error) {
				return &smbMemSession{share: share}, nil
			}
			a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
			const movie = "海岸.mp4"
			files := []smb.FileRef{{Path: movie}}
			if action == "series" {
				files = []smb.FileRef{{Path: "海岸.S01E01.mkv"}, {Path: "海岸.S01E02.mkv"}}
			}
			if action == "playing movie" {
				share.dirs[""] = []smbMemItem{{name: movie, body: []byte("fixture")}}
			}
			a.storeSMBIndex("share", files)
			a.browser.query = "海岸"
			a.searchLibrary()
			s := &a.privateSearch

			wait := time.After(5 * time.Second)
			applyUntil := func(done func() bool) {
				t.Helper()
				for !done() {
					select {
					case update := <-updates:
						update()
					case <-wait:
						t.Fatal("timed out waiting for an update")
					}
				}
			}
			applyUntil(func() bool { return s.pending == 1 })
			if len(s.results) != 1 || s.results[0].source.smbID != "share" {
				t.Fatal("the indexed result should arrive before the slow server")
			}
			a.openPrivateSearchResult(s.results[0])
			if action == "series" {
				if a.route() != routePrivateSeries {
					t.Fatal("the series did not open the episode selector")
				}
			} else {
				applyUntil(func() bool { return !a.running(jobPlay) })
				if action == "missing movie" && (a.player != nil || a.route() != routeSearch || !strings.Contains(a.status, "播放失败")) {
					t.Fatal("the unavailable movie should report a playback failure on the search page")
				}
				if action == "playing movie" && (a.player == nil || !a.playingSMB) {
					t.Fatal("the available movie did not open the SMB player")
				}
			}
			if s.pending != 1 {
				t.Fatal("opening a result stopped the remaining library search")
			}
			close(releaseSlow)
			applyUntil(func() bool { return s.pending == 0 })
			if action == "series" {
				a.goBack()
			}
			if action == "playing movie" {
				a.leavePlayer()
			}
			if a.route() != routeSearch || s.term != "海岸" || len(s.results) != 2 || s.results[1].title() != "慢库影片" {
				t.Fatal("the current search should include results that arrived while opening a result")
			}
		})
	}
}

func TestWholeLibrarySearchKeepsSelectionWhenPrivateResultsArrive(t *testing.T) {
	_, doc := suggestionTestServer(t)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
			writePrivateSearchFixture(w, "慢库影片")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	a := newSuggestionTestApp(t, doc)
	updates := make(chan func(), 16)
	a.dispatch = func(fn func()) { updates <- fn }
	a.media.servers = []savedMediaServer{privateSearchFixtureServer(server.URL, "slow")}
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("片名"); err != nil {
		t.Fatal(err)
	}
	tt.Type("演示")
	tt.Key(0, ui.KeyEnter)

	wait := time.After(5 * time.Second)
	applyUntil := func(done func() bool) {
		t.Helper()
		for !done() {
			select {
			case fn := <-updates:
				fn()
				tt.Frame()
			case <-wait:
				t.Fatal("timed out waiting for search results")
			}
		}
	}
	applyUntil(func() bool { return len(a.library.search.groups) == 1 })
	tt.Key(0, ui.KeyDown)
	if a.library.search.selected != 0 {
		t.Fatal("the first result should be selected")
	}
	close(release)
	applyUntil(func() bool { return a.privateSearch.pending == 0 })
	tt.Key(0, ui.KeyEnter)
	if a.route() != routeDetail || a.title == nil || a.title.name != "演示电影" {
		t.Fatalf("a late private result changed the selected source card: route=%v selected=%d groups=%d private=%d texts=%v", a.route(), a.library.search.selected, len(a.library.search.groups), len(a.privateSearch.results), tt.Texts())
	}
}

func TestWholeLibrarySearchIncludesSourcesRestoredAfterSubmit(t *testing.T) {
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, nil)
	a.smb.servers = []savedSMB{{ID: "share", Address: "smb.example.com", Share: "Videos"}}
	a.storeSMBIndex("share", []smb.FileRef{{Path: "演示电影.mp4"}})
	a.browser.query = "演示电影"
	a.searchLibrary()
	a.applyConfigFull(doc.URL, doc, true, false, false, "")
	if a.route() != routeSearch || a.browser.query != "演示电影" || len(a.privateSearch.results) != 1 || len(a.library.search.groups) != 1 {
		t.Fatalf("restoring source configuration should add source results to the current search: route=%v query=%q source query=%q groups=%d private=%d progress=%+v", a.route(), a.browser.query, a.library.search.query, len(a.library.search.groups), len(a.privateSearch.results), a.library.search.progress)
	}
}
