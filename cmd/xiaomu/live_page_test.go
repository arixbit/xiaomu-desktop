package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/egoist/mygo/ui"
)

func TestLiveDirectMediaSkipsPageResolve(t *testing.T) {
	sniffed := false
	a := &app{
		sniff: func(context.Context, catalog.Playback) (catalog.Playback, error) {
			sniffed = true
			return catalog.Playback{}, fmt.Errorf("direct live must not sniff")
		},
	}
	t.Cleanup(a.close)
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&stillVideo{}) }
	a.live.channels = []iptv.Channel{{
		Name:    "直链频道",
		Streams: []iptv.Stream{{URL: "https://example.com/live.m3u8"}},
	}}
	a.playLiveChannel(0, 0)
	if sniffed || a.player == nil || !a.playingLive || a.running(jobPlay) {
		t.Fatalf("direct stream sniffed=%v player=%v live=%v resolving=%v status=%q", sniffed, a.player != nil, a.playingLive, a.running(jobPlay), a.status)
	}
}

func TestLiveWebviewPrefixSniffsThenPlaysWithHeaders(t *testing.T) {
	var mediaHeaders http.Header
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/watch":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<html><script>startPlayer()</script></html>")
		case "/live.m3u8":
			mu.Lock()
			mediaHeaders = r.Header.Clone()
			mu.Unlock()
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nsegment.ts\n")
		case "/segment.ts":
			fmt.Fprint(w, "local media bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &app{}
	t.Cleanup(a.close)
	a.sniff = func(_ context.Context, play catalog.Playback) (catalog.Playback, error) {
		if play.URL != srv.URL+"/watch" {
			t.Errorf("sniff URL=%q", play.URL)
		}
		return catalog.Playback{
			URL: srv.URL + "/live.m3u8",
			Headers: map[string]string{
				"User-Agent": "LiveSniff/1.0",
				"Referer":    srv.URL + "/watch",
				"Cookie":     "session=fixture",
			},
		}, nil
	}
	a.open = liveFixtureOpen(t)
	a.live.channels = []iptv.Channel{{
		Name: "网页频道",
		Streams: []iptv.Stream{{
			URL:     "webview://" + srv.URL + "/watch",
			Headers: map[string]string{"User-Agent": "ListUA"},
		}},
	}}
	a.playLiveChannel(0, 0)
	if a.player == nil || !a.playingLive || a.live.playingChannel != 0 {
		t.Fatalf("webview live did not start: player=%v live=%v status=%q", a.player != nil, a.playingLive, a.status)
	}
	mu.Lock()
	defer mu.Unlock()
	if mediaHeaders.Get("User-Agent") != "LiveSniff/1.0" || mediaHeaders.Get("Referer") != srv.URL+"/watch" || mediaHeaders.Get("Cookie") != "session=fixture" {
		t.Fatalf("resolved headers lost: %v", mediaHeaders)
	}
}

func TestLivePlainPageFallsBackToSniff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tv/home":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body>player</body></html>")
		case "/stream.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nsegment.ts\n")
		case "/segment.ts":
			fmt.Fprint(w, "local media bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	called := false
	a := &app{}
	t.Cleanup(a.close)
	a.sniff = func(_ context.Context, play catalog.Playback) (catalog.Playback, error) {
		called = true
		if !strings.HasPrefix(play.URL, srv.URL+"/tv/home") {
			t.Errorf("sniff URL=%q", play.URL)
		}
		return catalog.Playback{URL: srv.URL + "/stream.m3u8", Headers: play.Headers}, nil
	}
	a.open = liveFixtureOpen(t)
	a.live.channels = []iptv.Channel{{
		Name:    "网页频道",
		Streams: []iptv.Stream{{URL: srv.URL + "/tv/home?pid=1"}},
	}}
	a.playLiveChannel(0, 0)
	if !called || a.player == nil || !a.playingLive {
		t.Fatalf("plain page fallback called=%v player=%v live=%v status=%q", called, a.player != nil, a.playingLive, a.status)
	}
}

func TestLiveVideoPrefixAndSniffFailureFailover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/player":
			fmt.Fprint(w, "<html>dynamic</html>")
		case "/backup.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nsegment.ts\n")
		case "/segment.ts":
			fmt.Fprint(w, "local media bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &app{}
	t.Cleanup(a.close)
	a.sniff = func(context.Context, catalog.Playback) (catalog.Playback, error) {
		return catalog.Playback{}, fmt.Errorf("fixture sniff failed")
	}
	a.open = liveFixtureOpen(t)
	a.live.channels = []iptv.Channel{{
		Name: "多线路",
		Streams: []iptv.Stream{
			{URL: "video://" + srv.URL + "/player"},
			{URL: srv.URL + "/backup.m3u8"},
		},
	}}
	a.playLiveChannel(0, 0)
	if a.player == nil || !a.playingLive || a.live.playingStream != 1 {
		t.Fatalf("failover after sniff failure: player=%v live=%v stream=%d status=%q", a.player != nil, a.playingLive, a.live.playingStream, a.status)
	}
}

func TestLiveSniffCancelAndChannelSwitchCleanup(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/watch"):
			fmt.Fprint(w, "<html>dynamic</html>")
		case strings.HasSuffix(r.URL.Path, ".m3u8"):
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nsegment.ts\n")
		case r.URL.Path == "/segment.ts":
			fmt.Fprint(w, "local media bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &app{}
	t.Cleanup(a.close)
	uiQ := make(chan func(), 8)
	a.dispatch = func(fn func()) { uiQ <- fn }
	a.open = liveFixtureOpen(t)
	a.sniff = func(ctx context.Context, play catalog.Playback) (catalog.Playback, error) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		select {
		case <-canceled:
		default:
			close(canceled)
		}
		return catalog.Playback{}, ctx.Err()
	}
	a.live.channels = []iptv.Channel{
		{Name: "网页频道", Streams: []iptv.Stream{{URL: "webview://" + srv.URL + "/watch/a"}}},
		{Name: "直链频道", Streams: []iptv.Stream{{URL: srv.URL + "/direct.m3u8"}}},
	}

	a.playLiveChannel(0, 0)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("sniff did not start")
	}
	if !a.running(jobPlay) {
		t.Fatal("page resolve job was not running")
	}

	a.playLiveChannel(1, 0)
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("switching channels did not cancel sniff")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case fn := <-uiQ:
			fn()
		default:
			time.Sleep(time.Millisecond)
		}
		if a.player != nil && a.playingLive && a.live.playingChannel == 1 && !a.running(jobPlay) {
			return
		}
	}
	t.Fatalf("channel switch left player=%v live=%v channel=%d resolving=%v status=%q", a.player != nil, a.playingLive, a.live.playingChannel, a.running(jobPlay), a.status)
}

func TestLiveSniffLeavePlayerCancelsResolve(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html>dynamic</html>")
	}))
	defer srv.Close()

	a := &app{}
	t.Cleanup(a.close)
	a.dispatch = func(fn func()) { go fn() }
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&stillVideo{}) }
	a.sniff = func(ctx context.Context, _ catalog.Playback) (catalog.Playback, error) {
		close(started)
		<-ctx.Done()
		return catalog.Playback{}, ctx.Err()
	}
	a.live.channels = []iptv.Channel{{
		Name:    "网页频道",
		Streams: []iptv.Stream{{URL: srv.URL + "/watch"}},
	}}
	a.playLiveChannel(0, 0)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("sniff did not start")
	}
	a.leavePlayer()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.running(jobPlay) && a.player == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("leavePlayer did not cancel resolve: running=%v player=%v status=%q", a.running(jobPlay), a.player != nil, a.status)
}

func liveFixtureOpen(t *testing.T) func(string) (*ui.VideoPlayer, error) {
	t.Helper()
	return func(raw string) (*ui.VideoPlayer, error) {
		response, err := http.Get(raw)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(body), "\n") {
			if !strings.HasPrefix(line, "http://127.0.0.1:") {
				continue
			}
			segment, err := http.Get(line)
			if err != nil {
				return nil, err
			}
			data, _ := io.ReadAll(segment.Body)
			segment.Body.Close()
			if string(data) != "local media bytes" {
				t.Fatalf("segment=%q", data)
			}
		}
		return ui.NewVideoPlayer(&stillVideo{})
	}
}
