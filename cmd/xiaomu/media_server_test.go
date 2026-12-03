package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func newMediaSeriesTestApp(t *testing.T, product mediaserver.Product, count, first int) *app {
	t.Helper()
	items := make([]json.RawMessage, count)
	for i := range items {
		n := i + 1
		items[i] = fmt.Appendf(nil, `{"id":"ep-%d","type":"Episode","name":"片段 %d","seriesId":"series","seriesName":"示例剧","parentIndexNumber":1,"indexNumber":%d}`, n, n, n)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Shows/series/Episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": count})
		default:
			for i, item := range items {
				if r.URL.Path == fmt.Sprintf("/Users/user/Items/ep-%d", i+1) {
					_, _ = w.Write(item)
					return
				}
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	a := &app{
		autoNext: true,
		open:     func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) },
	}
	t.Cleanup(a.close)
	srv := savedMediaServer{ID: "server", BaseURL: server.URL, Product: string(product), UserID: "user", AccessToken: "fixture-token", DeviceID: "device"}
	a.media.servers = []savedMediaServer{srv}
	a.playMediaServerItem(srv, fmt.Sprintf("ep-%d", first), "示例剧", fmt.Sprintf("S01E%02d 片段 %d", first, first), "", srv.origin(), 0)
	if a.player == nil || len(a.mediaPlayback.episodes) != count || !a.hasMediaSeries() {
		t.Fatalf("failed to start media series: player=%v episodes=%d status=%q", a.player != nil, len(a.mediaPlayback.episodes), a.status)
	}
	return a
}

func TestMediaSeriesAutoNext(t *testing.T) {
	t.Run("Jellyfin natural end", func(t *testing.T) {
		a := newMediaSeriesTestApp(t, mediaserver.ProductJellyfin, 2, 1)
		p := a.player
		p.Seek(p.Duration())
		a.advanceEpisode(p, time.Now())
		if a.playingMediaItem != "ep-2" || a.player == p || a.autoNextPending {
			t.Fatalf("natural end did not start the next episode: %q", a.playingMediaItem)
		}
		if len(a.history.entries) != 1 || !a.history.entries[0].finished() || a.history.entries[0].VideoID != "ep-1" {
			t.Fatalf("completed episode history = %+v", a.history.entries)
		}
		a.player.Seek(a.player.Duration())
		a.advanceEpisode(a.player, time.Now())
		if a.playingMediaItem != "ep-2" || a.autoNextPending {
			t.Fatal("last episode advanced past the end of the series")
		}
	})
	t.Run("Emby countdown and play now", func(t *testing.T) {
		a := newMediaSeriesTestApp(t, mediaserver.ProductEmby, 2, 1)
		p := a.player
		p.Seek(p.Duration() - upNextWindow)
		tt := ui.NewTester(a.view, 1120, 760)
		if !tt.HasText("8 秒后播放 S01E02 片段 2") {
			t.Fatalf("countdown missing: %v", tt.Texts())
		}
		if err := tt.Click("立即播放"); err != nil {
			t.Fatal(err)
		}
		if a.playingMediaItem != "ep-2" || a.player == p || a.autoNextPending {
			t.Fatalf("play now did not advance: %q", a.playingMediaItem)
		}
		for _, e := range a.history.entries {
			if e.VideoID == "ep-1" && e.finished() {
				return
			}
		}
		t.Fatalf("play now lost completion: %+v", a.history.entries)
	})
}

func TestMediaSeriesRemoteCommands(t *testing.T) {
	a := newMediaSeriesTestApp(t, mediaserver.ProductEmby, 2, 1)
	fake := &recordingNowPlaying{}
	a.nowPlaying = fake
	a.observeNowPlaying()
	const both = mygo.MediaNext | mygo.MediaPrevious
	if commands := fake.info.Commands & both; commands != mygo.MediaNext {
		t.Fatalf("first episode commands = %v", commands)
	}
	a.handleMediaCommand(mygo.MediaNext, 0)
	if a.playingMediaItem != "ep-2" || fake.info.Commands&both != mygo.MediaPrevious {
		t.Fatalf("system next: episode=%q commands=%v", a.playingMediaItem, fake.info.Commands)
	}
	a.handleMediaCommand(mygo.MediaPrevious, 0)
	if a.playingMediaItem != "ep-1" || fake.info.Commands&both != mygo.MediaNext {
		t.Fatalf("system previous: episode=%q commands=%v", a.playingMediaItem, fake.info.Commands)
	}
	a.media.servers[0].UserID = "other-account"
	a.observeNowPlaying()
	a.handleMediaCommand(mygo.MediaNext, 0)
	if a.playingMediaItem != "ep-1" || fake.info.Commands&both != 0 {
		t.Fatalf("system commands survived account change: episode=%q commands=%v", a.playingMediaItem, fake.info.Commands)
	}
}

func TestMediaSeriesPlayerPanelAndActions(t *testing.T) {
	a := newMediaSeriesTestApp(t, mediaserver.ProductJellyfin, 40, 30)
	a.setFullScreen(true)
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}
	currentLabel := "正在播放 S01E30 片段 30"
	if _, ok := tt.Find(currentLabel); !ok {
		t.Fatalf("opening the list did not reveal the playing episode: %v", tt.Texts())
	}
	a.mediaPlayback.list.ScrollTo(0, ui.Start)
	tt.Frame()
	if first, _ := a.mediaPlayback.list.Visible(); first != 0 {
		t.Fatalf("list did not scroll away from the playing episode: first=%d", first)
	}
	tt.Move(380, 390)
	tt.Advance(playerOverlayIdle + time.Second)
	if a.panelWasShown {
		t.Fatal("fullscreen panel did not hide")
	}
	tt.Move(390, 390)
	if _, ok := tt.Find(currentLabel); !ok {
		t.Fatalf("returning to the list did not reveal the playing episode: %v", tt.Texts())
	}
	if err := tt.Click("自动下一集"); err != nil {
		t.Fatal(err)
	}
	p := a.player
	p.Seek(p.Duration())
	a.advanceEpisode(p, time.Now())
	if a.autoNext || a.player != p {
		t.Fatal("the episode panel did not turn off auto-next")
	}
	a.toggleLoop(a.player)
	if !a.playerExtra.loop || a.playerOSD.text != "单集循环已开" {
		t.Fatalf("series loop label = %q", a.playerOSD.text)
	}
	if got := a.currentPlaybackTitle(); got != "示例剧 · S01E30 片段 30" {
		t.Fatalf("screenshot title = %q", got)
	}
}

func TestOpenMediaEpisodePanelFollowsPlayback(t *testing.T) {
	a := newMediaSeriesTestApp(t, mediaserver.ProductJellyfin, 40, 30)
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}
	lastEpisodeKey := a.panelLastEpisodeKey
	if lastEpisodeKey == "" {
		t.Fatal("the open panel did not track the playing episode")
	}
	for _, change := range []struct {
		name string
		play func()
		want int
	}{
		{"next button", func() {
			if err := tt.Click("下一集"); err != nil {
				t.Fatal(err)
			}
		}, 31},
		{"previous media key", func() { a.handleMediaCommand(mygo.MediaPrevious, 0) }, 30},
		{"auto-next", func() { a.player.Seek(a.player.Duration()) }, 31},
	} {
		a.mediaPlayback.list.ScrollTo(0, ui.Start)
		tt.Frame()
		if _, last := a.mediaPlayback.list.Visible(); last >= a.currentMediaEpisodeIndex() {
			t.Fatalf("%s: list did not stay scrolled away from the current episode", change.name)
		}
		change.play()
		tt.Frame()
		first, last := a.mediaPlayback.list.Visible()
		index := change.want - 1
		if !a.panelOpen || a.currentMediaEpisodeIndex() != index || index < first || index > last {
			t.Fatalf("%s: panel open=%v, playing=%q, visible rows=%d–%d, want episode %d visible", change.name, a.panelOpen, a.playingMediaItem, first, last, change.want)
		}
		if key := a.panelLastEpisodeKey; key == "" || key == lastEpisodeKey {
			t.Fatalf("%s: the open panel did not track the new episode", change.name)
		}
		lastEpisodeKey = a.panelLastEpisodeKey
	}
}

func TestMediaPosterRequestUsesHeaderNotURL(t *testing.T) {
	const token = "poster-test-token"
	var gotAuth, gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotURL = r.URL.String()
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"></svg>`)
	}))
	defer srv.Close()

	a := &app{}
	a.media.servers = []savedMediaServer{{
		ID:          "server-1",
		Name:        "示例库",
		BaseURL:     srv.URL,
		Product:     string(mediaserver.ProductJellyfin),
		UserID:      "user-1",
		Username:    "alice",
		AccessToken: token,
		DeviceID:    "device-1",
	}}
	a.syncMediaPosterAuth()
	t.Cleanup(resetMediaPosterAuth)

	req, err := http.NewRequest(http.MethodGet, stampMediaPosterURL(srv.URL+"/Items/movie-1/Images/Primary?maxHeight=480&quality=80", "server-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (posterRoundTripper{}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(gotAuth, `Token="`+token+`"`) {
		t.Fatalf("poster auth = %q", gotAuth)
	}
	if strings.Contains(gotURL, token) || strings.Contains(strings.ToLower(gotURL), "api_key") {
		t.Fatalf("token leaked into image url %s", gotURL)
	}
}

func TestMediaHistoryStaysWithItsAccount(t *testing.T) {
	a := &app{}
	a.media.servers = []savedMediaServer{{
		ID:          "server-1",
		BaseURL:     "https://media.example.com:8096",
		Product:     string(mediaserver.ProductJellyfin),
		UserID:      "user-a",
		AccessToken: "token-a",
		ServerID:    "srv-guid-1",
		DeviceID:    "dev-1",
	}}
	entry := historyEntry{Kind: historyKindMedia, SiteKey: "srv-guid-1", MediaUser: "user-a", VideoID: "movie-1", Name: "示例"}
	if !a.historyAvailable(entry) {
		t.Fatal("the recording account's entry should be available")
	}

	// Re-login with another account on the same saved server.
	a.media.servers[0].UserID = "user-b"
	a.media.servers[0].AccessToken = "token-b"
	if a.historyAvailable(entry) {
		t.Fatal("the previous account's entry must not be available to the new account")
	}
	a.resumeMedia(entry)
	if !strings.Contains(a.status, "另一个账号") {
		t.Fatalf("resume status = %q", a.status)
	}
	other := entry
	other.MediaUser = "user-b"
	if entry.dedupKey() == other.dedupKey() {
		t.Fatal("history keys collide across accounts")
	}
	if !a.historyAvailable(other) {
		t.Fatal("the new account's own entry should be available")
	}

	// Display follows the same identity: the old account's title is hidden.
	a.history.entries = []historyEntry{entry, other}
	cw := a.continueWatching()
	if len(cw) != 1 || cw[0].MediaUser != "user-b" {
		t.Fatalf("continue watching = %+v", cw)
	}

	// Deleting and re-adding the same server (new local id, same server
	// id and account) recovers the entry.
	a.media.servers = []savedMediaServer{{
		ID:          "server-2",
		BaseURL:     "https://media.example.com:8096",
		Product:     string(mediaserver.ProductJellyfin),
		UserID:      "user-a",
		AccessToken: "token-a2",
		ServerID:    "srv-guid-1",
		DeviceID:    "dev-2",
	}}
	if !a.historyAvailable(entry) {
		t.Fatal("re-adding the same server and account should recover its history")
	}
	if srv, ok := a.mediaServerByHistoryKey(entry.SiteKey); !ok || srv.ID != "server-2" {
		t.Fatalf("history key lookup = %+v, %v", srv, ok)
	}
}

func TestMediaPosterAuthStaysOffRedirectedHost(t *testing.T) {
	const token = "poster-redirect-token"
	var otherAuth, otherEmbyAuth, otherEmbyToken string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherAuth = r.Header.Get("Authorization")
		otherEmbyAuth = r.Header.Get("X-Emby-Authorization")
		otherEmbyToken = r.Header.Get("X-Emby-Token")
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"></svg>`)
	}))
	defer other.Close()
	var originAuth string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originAuth = r.Header.Get("Authorization")
		http.Redirect(w, r, other.URL+"/poster.svg", http.StatusFound)
	}))
	defer origin.Close()

	a := &app{}
	a.media.servers = []savedMediaServer{{
		ID:          "server-1",
		BaseURL:     origin.URL,
		Product:     string(mediaserver.ProductEmby),
		UserID:      "user-1",
		AccessToken: token,
		DeviceID:    "device-1",
	}}
	a.syncMediaPosterAuth()
	t.Cleanup(resetMediaPosterAuth)

	req, err := http.NewRequest(http.MethodGet, stampMediaPosterURL(origin.URL+"/Items/movie-1/Images/Primary", "server-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (posterRoundTripper{}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(originAuth, token) {
		t.Fatalf("origin did not get poster auth: %q", originAuth)
	}
	if otherAuth != "" || otherEmbyAuth != "" || otherEmbyToken != "" {
		t.Fatalf("poster auth followed a redirect to another host: %q %q %q", otherAuth, otherEmbyAuth, otherEmbyToken)
	}
}

func TestMediaPosterAuthStaysOnServerPath(t *testing.T) {
	const token = "poster-path-token"
	var keptAuth, escapedAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Items/keep/Images/Primary":
			http.Redirect(w, r, "/emby/poster.svg", http.StatusFound)
		case "/emby/Items/escape/Images/Primary":
			http.Redirect(w, r, "/other/poster.svg", http.StatusFound)
		case "/emby/poster.svg":
			keptAuth = r.Header.Get("X-Emby-Token")
			w.Header().Set("Content-Type", "image/svg+xml")
			io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"></svg>`)
		case "/other/poster.svg":
			escapedAuth = r.Header.Get("X-Emby-Token")
			w.Header().Set("Content-Type", "image/svg+xml")
			io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"></svg>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &app{}
	a.media.servers = []savedMediaServer{{
		ID:          "server-1",
		BaseURL:     srv.URL + "/emby",
		Product:     string(mediaserver.ProductEmby),
		UserID:      "user-1",
		AccessToken: token,
		DeviceID:    "device-1",
	}}
	a.syncMediaPosterAuth()
	t.Cleanup(resetMediaPosterAuth)

	for _, item := range []string{"keep", "escape"} {
		raw := stampMediaPosterURL(srv.URL+"/emby/Items/"+item+"/Images/Primary", "server-1")
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (posterRoundTripper{}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if keptAuth != token {
		t.Fatalf("redirect within the server path lost auth: %q", keptAuth)
	}
	if escapedAuth != "" {
		t.Fatalf("poster auth followed a redirect outside the server path: %q", escapedAuth)
	}
}

func TestMediaPosterAuthDoesNotCollide(t *testing.T) {
	a := &app{}
	a.media.servers = []savedMediaServer{
		{ID: "acct-a", BaseURL: "https://media.example.com:8096", Product: string(mediaserver.ProductJellyfin), UserID: "user-a", AccessToken: "token-acct-a", DeviceID: "dev-a"},
		{ID: "acct-b", BaseURL: "https://media.example.com:8096", Product: string(mediaserver.ProductJellyfin), UserID: "user-b", AccessToken: "token-acct-b", DeviceID: "dev-b"},
		{ID: "emby-path", BaseURL: "https://media.example.com:8096/emby", Product: string(mediaserver.ProductEmby), UserID: "user-e", AccessToken: "token-emby-path", DeviceID: "dev-e"},
		{ID: "jf-path", BaseURL: "https://media.example.com:8096/jellyfin", Product: string(mediaserver.ProductJellyfin), UserID: "user-j", AccessToken: "token-jf-path", DeviceID: "dev-j"},
		{ID: "other-port", BaseURL: "https://media.example.com:8920", Product: string(mediaserver.ProductJellyfin), UserID: "user-p", AccessToken: "token-other-port", DeviceID: "dev-p"},
	}
	a.syncMediaPosterAuth()
	t.Cleanup(resetMediaPosterAuth)

	assertPosterToken(t, "https://media.example.com:8096/Items/1/Images/Primary?xiaomu_server=acct-a", "token-acct-a")
	assertPosterToken(t, "https://media.example.com:8096/Items/1/Images/Primary?xiaomu_server=acct-b", "token-acct-b")
	assertPosterToken(t, "https://media.example.com:8096/emby/Items/1/Images/Primary?xiaomu_server=emby-path", "token-emby-path")
	assertPosterToken(t, "https://media.example.com:8096/jellyfin/Items/1/Images/Primary?xiaomu_server=jf-path", "token-jf-path")
	assertPosterToken(t, "https://media.example.com:8920/Items/1/Images/Primary?xiaomu_server=other-port", "token-other-port")
	// Unstamped URLs never borrow a token, even on a saved server's address:
	// an ordinary source poster can live on the same host.
	for _, raw := range []string{
		"https://media.example.com:8096/Items/1/Images/Primary",
		"https://media.example.com:8096/emby/Items/1/Images/Primary",
		"https://media.example.com:8096/jellyfin/Items/1/Images/Primary?maxHeight=480",
		"https://media.example.com:8920/Items/1/Images/Primary",
	} {
		if headers := posterHeadersFor(t, raw); len(headers) != 0 {
			t.Fatalf("unstamped url %s borrowed auth: %#v", raw, headers)
		}
	}
	if headers := posterHeadersFor(t, "https://other.example.com/Items/1/Images/Primary?xiaomu_server=acct-a"); len(headers) != 0 {
		t.Fatalf("server id on another host leaked auth: %#v", headers)
	}
	if headers := posterHeadersFor(t, "http://media.example.com:8096/Items/1/Images/Primary?xiaomu_server=acct-a"); len(headers) != 0 {
		t.Fatalf("http request used the https server token: %#v", headers)
	}
	if headers := posterHeadersFor(t, "https://media.example.com:8096/emby/Items/1/Images/Primary?xiaomu_server=acct-a"); len(headers) != 0 {
		t.Fatalf("root account token was sent to the /emby server: %#v", headers)
	}

	var gotAuth, gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotURL = r.URL.RequestURI()
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"></svg>`)
	}))
	defer srv.Close()
	b := &app{}
	b.media.servers = []savedMediaServer{{
		ID: "local-1", BaseURL: srv.URL, Product: string(mediaserver.ProductJellyfin),
		UserID: "user-1", AccessToken: "token-local-1", DeviceID: "dev-1",
	}, {
		ID: "local-2", BaseURL: srv.URL, Product: string(mediaserver.ProductJellyfin),
		UserID: "user-2", AccessToken: "token-local-2", DeviceID: "dev-2",
	}}
	b.syncMediaPosterAuth()
	raw := stampMediaPosterURL(srv.URL+"/Items/movie-1/Images/Primary?maxHeight=480&quality=80", "local-2")
	if strings.Contains(raw, "token-local-2") {
		t.Fatalf("stamp put the token in the url: %s", raw)
	}
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (posterRoundTripper{}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(gotAuth, `Token="token-local-2"`) || strings.Contains(gotAuth, "token-local-1") {
		t.Fatalf("upstream auth = %q", gotAuth)
	}
	if strings.Contains(gotURL, "xiaomu_server") || strings.Contains(gotURL, "token-local") {
		t.Fatalf("selector or token leaked upstream: %s", gotURL)
	}
}

func posterHeadersFor(t *testing.T, raw string) map[string]string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return mediaPosterHeaders(u)
}

func assertPosterToken(t *testing.T, raw, token string) {
	t.Helper()
	headers := posterHeadersFor(t, raw)
	blob := headers["Authorization"] + "\n" + headers["X-Emby-Token"] + "\n" + headers["X-Emby-Authorization"]
	if !strings.Contains(blob, token) {
		t.Fatalf("url %s auth = %#v, want %s", raw, headers, token)
	}
	for _, other := range []string{"token-acct-a", "token-acct-b", "token-emby-path", "token-jf-path", "token-other-port"} {
		if other != token && strings.Contains(blob, other) {
			t.Fatalf("url %s also carried %s: %#v", raw, other, headers)
		}
	}
}

func resetMediaPosterAuth() {
	mediaPosterMu.Lock()
	mediaPosterIdx = mediaPosterIndex{}
	mediaPosterMu.Unlock()
}

func TestMediaServerConnectBrowseAndDirectPlay(t *testing.T) {
	const (
		token    = "ui-test-token"
		password = "fixture-password"
	)
	var opened []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, password) || strings.Contains(r.URL.RawQuery, token) {
			http.Error(w, "secret in url", http.StatusBadRequest)
			return
		}
		switch {
		case r.URL.Path == "/System/Info/Public":
			io.WriteString(w, `{"serverName":"示例库","version":"10.10.0","productName":"Jellyfin Server","id":"server-1"}`)
		case r.URL.Path == "/Users/AuthenticateByName":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["Username"] != "alice" || body["Pw"] != password || !strings.HasPrefix(r.Header.Get("Authorization"), "MediaBrowser ") {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"accessToken":"`+token+`","serverId":"server-1","user":{"name":"alice","id":"user-1"}}`)
		case r.URL.Path == "/Users/user-1/Views":
			if !strings.Contains(r.Header.Get("Authorization"), token) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"items":[
				{"name":"故事片","id":"lib-1","collectionType":"movies","type":"CollectionFolder"},
				{"name":"直播","id":"lib-live","collectionType":"livetv","type":"CollectionFolder"}
			],"totalRecordCount":2}`)
		case r.URL.Path == "/Users/user-1/Items" && r.URL.Query().Get("ParentId") == "lib-1":
			io.WriteString(w, `{"items":[{"name":"海边示例","id":"movie-1","type":"Movie","productionYear":2024}],"totalRecordCount":1}`)
		case r.URL.Path == "/Users/user-1/Items/movie-1":
			io.WriteString(w, `{"name":"海边示例","id":"movie-1","type":"Movie","mediaSources":[{"id":"src-1","protocol":"File","container":"mkv","supportsDirectPlay":true,"path":"/media/private/movie.mkv"}]}`)
		case r.URL.Path == "/Sessions/Logout":
			w.WriteHeader(http.StatusNoContent)
		default:
			if strings.Contains(r.URL.Path, "/Images/") {
				w.Header().Set("Content-Type", "image/svg+xml")
				io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"></svg>`)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	a := &app{persist: true}
	defer a.close()
	a.media.path = filepath.Join(dir, "media_servers.json")
	a.history.path = filepath.Join(dir, "history.json")
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		opened = append(opened, raw)
		if a.proxy == nil || !strings.Contains(a.proxy.Header("Authorization"), token) {
			t.Errorf("proxy auth = %q", a.proxy.Header("Authorization"))
		}
		return nil, nil
	}

	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if err := tt.Click("连接 Emby / Jellyfin"); err != nil {
		t.Fatalf("click 连接 Emby / Jellyfin: %v texts=%v", err, tt.Texts())
	}
	if err := tt.Click("服务器地址"); err != nil {
		t.Fatal(err)
	}
	tt.Type(srv.URL)
	if err := tt.Click("用户名"); err != nil {
		t.Fatal(err)
	}
	tt.Type("alice")
	if err := tt.Click("密码"); err != nil {
		t.Fatal(err)
	}
	tt.Type(password)
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	if a.media.addErr != "" || len(a.media.servers) != 1 {
		t.Fatalf("connect err=%q servers=%d status=%s", a.media.addErr, len(a.media.servers), a.status)
	}
	if a.route() != routeSources || !tt.HasText("示例库") || !tt.HasText("Jellyfin") || !tt.HasText("alice") {
		t.Fatalf("server row missing: %v", tt.Texts())
	}
	data, err := os.ReadFile(a.media.path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(a.media.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("credential file mode = %o, want 0600", info.Mode().Perm())
		}
	}
	if strings.Contains(string(data), password) || !strings.Contains(string(data), token) {
		t.Fatalf("saved file leaked the password or dropped the token: %s", data)
	}
	if strings.Contains(a.media.addPass, password) {
		t.Fatal("password stayed in the form")
	}

	if err := tt.Click("进入 示例库"); err != nil {
		t.Fatalf("click 进入: %v texts=%v", err, tt.Texts())
	}
	if a.route() != routeMedia || !tt.HasText("故事片") {
		t.Fatalf("libraries route=%v texts=%v err=%s", a.route(), tt.Texts(), a.media.err)
	}
	for _, it := range a.media.items {
		if it.CollectionType == "livetv" {
			t.Fatalf("live TV library was shown: %+v", a.media.items)
		}
	}
	lib, ok := tt.Find("故事片")
	if !ok {
		t.Fatal("library card missing")
	}
	tt.ClickAt(lib.X+lib.W/2, lib.Y+lib.H/2)
	movie, ok := tt.Find("海边示例")
	if !ok {
		t.Fatalf("movie missing: %v err=%s", tt.Texts(), a.media.err)
	}
	tt.ClickAt(movie.X+movie.W/2, movie.Y+movie.H/2)
	if len(opened) != 1 || a.status != "正在播放" || !a.playingMedia || a.playingMediaItem != "movie-1" {
		t.Fatalf("play opened=%d status=%s media=%v item=%s err=%s", len(opened), a.status, a.playingMedia, a.playingMediaItem, a.media.err)
	}
	target := playedURL(t, opened[0])
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u.Path, "/Videos/movie-1/stream.mkv") || u.Query().Get("static") != "true" || u.Query().Get("MediaSourceId") != "src-1" {
		t.Fatalf("direct play url = %s", target)
	}
	if strings.Contains(target, token) || strings.Contains(target, password) || strings.Contains(target, "/media/private") {
		t.Fatalf("direct play url leaked a secret or filesystem path: %s", target)
	}

	a.player = &unknownSizeMediaPlayer{pos: 15 * time.Second, dur: time.Minute}
	a.recordHistory(a.player, time.Now())
	a.flushHistory()
	if len(a.history.entries) != 1 || a.history.entries[0].Kind != historyKindMedia || a.history.entries[0].VideoID != "movie-1" {
		t.Fatalf("history = %+v", a.history.entries)
	}
	hist, err := os.ReadFile(a.history.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hist), token) || strings.Contains(string(hist), password) {
		t.Fatalf("history leaked a secret: %s", hist)
	}
	a.leavePlayer()
	a.resume(a.history.entries[0])
	if len(opened) != 2 || a.resumeAt != 15*time.Second || a.playingMediaItem != "movie-1" {
		t.Fatalf("resume opened=%d at=%s item=%s status=%s", len(opened), a.resumeAt, a.playingMediaItem, a.status)
	}

	a.leavePlayer()
	tt.Frame()
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("back to libraries: %v texts=%v", err, tt.Texts())
	}
	if !tt.HasText("故事片") || tt.HasText("海边示例") {
		t.Fatalf("did not return to libraries: %v", tt.Texts())
	}
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("back to sources: %v", err)
	}
	if a.route() != routeSources {
		t.Fatalf("route = %v", a.route())
	}
	id := a.media.servers[0].ID
	a.removeMediaServer(id)
	if a.historyAvailable(a.history.entries[0]) {
		t.Fatal("removed server still looks available")
	}
}

func playedURL(t *testing.T, opened string) string {
	t.Helper()
	u, err := url.Parse(opened)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := url.QueryUnescape(u.Query().Get("url"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
