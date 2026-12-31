package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo/ui"
)

func TestPrivateMediaLibrarySidebarAndDirectories(t *testing.T) {
	emby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "fixture-home" {
			t.Error("request missed the home server's token")
			http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/Users/viewer/Views":
			io.WriteString(w, `{"items":[{"name":"动画电影","id":"library","type":"CollectionFolder","collectionType":"movies"},{"name":"纪录片","id":"docs","type":"CollectionFolder","collectionType":"movies"}]}`)
		case "/Users/viewer/Items":
			q := r.URL.Query()
			if q.Get("Recursive") != "false" {
				t.Error("directory request must be non-recursive")
			}
			switch q.Get("ParentId") {
			case "library":
				io.WriteString(w, `{"items":[{"name":"定格动画","id":"subfolder","type":"Folder","isFolder":true}]}`)
			case "subfolder":
				io.WriteString(w, `{"items":[{"name":"纸月亮","id":"movie","type":"Movie"}]}`)
			default:
				http.NotFound(w, r)
			}
		case "/Users/viewer/Items/movie":
			io.WriteString(w, `{"name":"纸月亮","id":"movie","type":"Movie","mediaSources":[{"id":"original","protocol":"File","container":"mp4","supportsDirectPlay":true}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer emby.Close()
	jellyfin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/viewer/Views" || !strings.Contains(r.Header.Get("Authorization"), "fixture-study") {
			t.Errorf("wrong library request on second server: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"items":[{"name":"家庭视频","id":"library","type":"CollectionFolder","collectionType":"homevideos"}]}`)
	}))
	defer jellyfin.Close()

	a := &app{}
	defer a.close()
	var opened string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		opened = raw
		return ui.NewVideoPlayer(&timedVideo{})
	}
	a.library.root = &config.Config{URL: "https://example.com/fixture-config"}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, page shows %v", label, err, tt.Texts())
		}
	}
	root := func(server, folder string) {
		t.Helper()
		if a.route() != routeMedia || a.media.activeID != server || len(a.media.stack) != 1 || a.media.stack[0].ID != "" || !tt.HasText(folder) || tt.HasText("文件夹路径") || tt.HasText("继续观看") {
			t.Fatalf("expected root of %s: stack=%+v, page shows %v", server, a.media.stack, tt.Texts())
		}
		if _, ok := tt.Find("返回"); ok {
			t.Fatal("the sidebar media root should not show a back button")
		}
	}
	if tt.HasText("私人媒体库") {
		t.Fatal("zero servers should hide the sidebar group")
	}
	a.media.servers = []savedMediaServer{{ID: "home", Name: "家庭影院", Product: string(mediaserver.ProductEmby), BaseURL: emby.URL, UserID: "viewer", AccessToken: "fixture-home", DeviceID: "fixture"}}
	tt.Frame()
	following, followingOK := tt.Find("追剧")
	group, groupOK := tt.Find("私人媒体库")
	sidebar, sidebarOK := tt.Find("家庭影院")
	if !followingOK || !groupOK || !sidebarOK || group.Y < following.Y+following.H || sidebar.Y < group.Y+group.H {
		t.Fatalf("single server group should follow 追剧: %v", tt.Texts())
	}
	click("家庭影院")
	root("home", "动画电影")
	first, firstOK := tt.Find("动画电影")
	second, secondOK := tt.Find("纪录片")
	if !firstOK || !secondOK || first.Y != second.Y || first.X+first.W > second.X {
		t.Fatalf("root folders should be tiles on the same row: %+v and %+v", first, second)
	}

	a.media.servers = append(a.media.servers, savedMediaServer{ID: "study", Name: "书房影库", Product: string(mediaserver.ProductJellyfin), BaseURL: jellyfin.URL, UserID: "viewer", AccessToken: "fixture-study", DeviceID: "fixture"})
	tt.Frame()
	click("动画电影")
	if len(a.media.stack) != 2 || !tt.HasText("定格动画") || tt.HasText("纸月亮") {
		t.Fatalf("the only child folder should stay visible as a separate level: %v", tt.Texts())
	}
	click("定格动画")
	if len(a.media.stack) != 3 || !tt.HasText("纸月亮") {
		t.Fatalf("nested folder did not open: %v", tt.Texts())
	}
	click("返回")
	if len(a.media.stack) != 2 || !tt.HasText("定格动画") || tt.HasText("纸月亮") {
		t.Fatalf("the toolbar back button did not return to the parent directory: %v", tt.Texts())
	}
	click("定格动画")
	click("返回到 动画电影")
	if len(a.media.stack) != 2 || !tt.HasText("定格动画") || tt.HasText("纸月亮") {
		t.Fatalf("parent breadcrumb did not return to the parent directory: %v", tt.Texts())
	}
	click("定格动画")
	click("返回到 家庭影院")
	root("home", "动画电影")
	click("动画电影")
	click("定格动画")
	click("纸月亮")
	if a.player == nil || !a.playingMedia || a.playingMediaItem != "movie" || !strings.HasPrefix(playedURL(t, opened), emby.URL+"/Videos/movie/stream.mp4?") {
		t.Fatalf("nested movie did not enter the original playback path: %s", a.status)
	}
	click("返回")
	if !tt.HasText("纸月亮") || len(a.media.stack) != 3 {
		t.Fatalf("returning from playback lost the directory: %v", tt.Texts())
	}
	click("书房影库")
	root("study", "家庭视频")
	if tt.HasText("纸月亮") || tt.HasText("动画电影") {
		t.Fatalf("switched server kept items from the old server: %v", tt.Texts())
	}
	click("家庭影院")
	root("home", "动画电影")
	click("动画电影")
	tt.Key(0, ui.KeyEscape)
	root("home", "动画电影")
	click("首页")
	if a.route() != routeHome || a.media.activeID != "" || len(a.media.stack) != 0 {
		t.Fatal("leaving the media library kept its active directory")
	}
}

func TestPrivateMediaLibraryAuthErrorOffersRelogin(t *testing.T) {
	a := &app{}
	defer a.close()
	a.media.servers = []savedMediaServer{{
		ID:          "home",
		Name:        "家庭影院",
		Product:     string(mediaserver.ProductEmby),
		BaseURL:     "https://example.com/emby",
		Username:    "viewer",
		AccessToken: "expired-token",
	}}
	a.media.activeID = "home"
	a.media.stack = []mediaCrumb{{Title: "家庭影院"}}
	a.media.err = "读取媒体库失败：登录已失效，请重新登录"
	a.nav = []routeKind{routeHome, routeMedia}
	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("重新登录") || !tt.HasText("重试") {
		t.Fatalf("auth failure should offer relogin and retry: %v", tt.Texts())
	}
	if err := tt.Click("重新登录"); err != nil {
		t.Fatal(err)
	}
	if !a.media.addOpen || a.media.replaceID != "home" {
		t.Fatalf("relogin did not open the active server dialog: addOpen=%v replaceID=%q", a.media.addOpen, a.media.replaceID)
	}
}

func TestHomeContinueWatchingResumesPrivateMediaLocalAndSite(t *testing.T) {
	const embyToken = "fixture-viewer"
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/viewer/Items/movie":
			if r.Header.Get("X-Emby-Token") != embyToken {
				t.Error("resume requested the media item under the wrong account")
				http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"name":"纸月亮","id":"movie","type":"Movie","mediaSources":[{"id":"original","protocol":"File","container":"mp4","supportsDirectPlay":true}]}`)
		case "/cms":
			fmt.Fprintf(w, `{"list":[{"vod_id":7,"vod_name":"山间来信","vod_play_from":"示例线路","vod_play_url":"第1集$http://%s/site.mp4"}]}`, r.Host)
		case "/site.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "site.mp4", time.Time{}, strings.NewReader("0000ftypisom"))
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "海岸散步.mp4")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := &app{}
	defer a.close()
	a.history.path = filepath.Join(dir, "history.json")
	server := savedMediaServer{ID: "home", ServerID: "emby-home", Name: "家庭影院", Product: string(mediaserver.ProductEmby), BaseURL: host.URL, UserID: "viewer", AccessToken: embyToken, DeviceID: "fixture"}
	decoyServer := server
	// A stable key takes precedence over a local ID shared by another server.
	decoyServer.ID, decoyServer.ServerID, decoyServer.Name = server.historyKey(), "different-server", "其他库"
	decoyServer.UserID = "removed-user"
	decoyAccount := server
	decoyAccount.ID, decoyAccount.Name, decoyAccount.UserID, decoyAccount.AccessToken = "other-account", "另一个账号", "other-user", "fixture-other"
	a.media.servers = []savedMediaServer{decoyServer, decoyAccount, server}
	doc := &config.Config{URL: "https://example.com/fixture-config", Sites: []config.Site{{Key: "source", Name: "离线片源", Type: 1, Kind: config.KindJSON, API: host.URL + "/cms"}}}
	a.library.root = doc
	a.library.cached = map[string]*config.Config{doc.URL: doc}
	site := historyEntry{Kind: historyKindSite, Name: "山间来信", ConfigURL: doc.URL, Origin: "离线片源", SiteKey: "source", VideoID: "7", Line: "示例线路", Episode: "第1集", Position: 18, Duration: 60}
	local := historyEntry{Kind: historyKindLocal, Name: "海岸散步", Origin: localHistoryOrigin(path), VideoID: path, Position: 12, Duration: 60}
	media := historyEntry{Kind: historyKindMedia, Name: "纸月亮", SiteKey: server.historyKey(), MediaUser: server.UserID, VideoID: "movie", Episode: "正片", Position: 27, Duration: 60}
	a.history.note(site)
	a.history.note(local)
	a.history.note(media) // An older entry without Origin still uses its saved server's name.
	wrongAccount := media
	wrongAccount.Name, wrongAccount.MediaUser = "旧账号的记录", "removed-user"
	a.history.note(wrongAccount)
	wrongServer := media
	wrongServer.Name, wrongServer.SiteKey = "旧服务器的记录", "removed-server"
	a.history.note(wrongServer)

	var opened string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		opened = playedURL(t, raw)
		if a.proxy != nil && strings.HasPrefix(raw, a.proxy.Base()) && strings.HasSuffix(opened, "/site.mp4") {
			req, _ := http.NewRequest(http.MethodGet, raw, nil)
			req.Header.Set("Range", "bytes=0-1")
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}
		return ui.NewVideoPlayer(&timedVideo{})
	}
	a.openLocal = func(raw string) (*ui.VideoPlayer, error) {
		opened = raw
		return ui.NewVideoPlayer(&timedVideo{})
	}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, page shows %v", label, err, tt.Texts())
		}
	}
	if !tt.HasText("1/3") || tt.HasText(wrongAccount.Name) || tt.HasText(wrongServer.Name) {
		t.Fatalf("home should expose only the three available entries: %v", tt.Texts())
	}
	click("下一部继续观看")
	click("上一部继续观看")
	for i, tc := range []struct {
		entry  historyEntry
		origin string
		target string
	}{
		{media, server.Name, host.URL + "/Videos/movie/stream.mp4?"},
		{local, local.Origin, path},
		{site, site.Origin, host.URL + "/site.mp4"},
	} {
		if i > 0 {
			click("下一部继续观看")
		}
		progress := tc.entry.progress() + " · " + tc.origin
		if _, ok := tt.Find(progress); !ok {
			t.Fatalf("missing progress line %q: %v", progress, tt.Texts())
		}
		opened = ""
		click("续播 " + tc.entry.Name)
		if a.player == nil || !strings.HasPrefix(opened, tc.target) || a.playbackPosition().Seconds() < tc.entry.Position {
			t.Fatalf("%s resumed target %q at %v: %s", tc.entry.Name, opened, a.playbackPosition(), a.status)
		}
		// Advance the UI clock so the normal player history recorder writes a newer position.
		tt.Advance(3 * time.Second)
		tt.Frame()
		tt.Move(500, 300)
		click("返回")
		saved, err := readHistory(a.history.path)
		if err != nil {
			t.Fatal(err)
		}
		var match historyEntry
		for _, e := range saved {
			if e.dedupKey() == tc.entry.dedupKey() {
				match = e
				break
			}
		}
		if match.Kind != tc.entry.Kind || match.SiteKey != tc.entry.SiteKey || match.MediaUser != tc.entry.MediaUser || match.VideoID != tc.entry.VideoID || match.Position <= tc.entry.Position {
			t.Fatalf("%s lost its source or new position: %+v", tc.entry.Name, match)
		}
		t.Logf("%s -> %s, resumed at %.0fs, saved %.1fs", tc.entry.Name, tc.origin, tc.entry.Position, match.Position)
	}
}
