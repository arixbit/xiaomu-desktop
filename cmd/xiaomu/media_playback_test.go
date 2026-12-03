package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo/ui"
)

func TestPrivateMediaSeriesPlayback(t *testing.T) {
	for _, product := range []mediaserver.Product{mediaserver.ProductEmby, mediaserver.ProductJellyfin} {
		t.Run(string(product), func(t *testing.T) {
			testPrivateMediaSeriesPlayback(t, product)
		})
	}
}

func testPrivateMediaSeriesPlayback(t *testing.T, product mediaserver.Product) {
	const (
		seriesName = "灯塔日记"
		token      = "fixture-media-viewer"
		s1e1       = `{"Id":"s1e1","Type":"Episode","Name":"初到海岸","SeriesId":"series","SeriesName":"灯塔日记","ParentIndexNumber":1,"IndexNumber":1}`
		s2e1       = `{"Id":"s2e1","Type":"Episode","Name":"雾中来信","SeriesId":"series","SeriesName":"灯塔日记","ParentIndexNumber":2,"IndexNumber":1}`
		s2e2       = `{"Id":"s2e2","Type":"Episode","Name":"归航","SeriesId":"series","SeriesName":"灯塔日记","ParentIndexNumber":2,"IndexNumber":2}`
		movie      = `{"Id":"movie","Type":"Movie","Name":"纸月亮","ProductionYear":2024}`
	)
	var listRequests atomic.Int32
	var failStream atomic.Bool
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorized := r.Header.Get("X-Emby-Token") == token
		if product == mediaserver.ProductJellyfin {
			authorized = strings.Contains(r.Header.Get("Authorization"), `Token="`+token+`"`) && r.Header.Get("X-Emby-Token") == ""
		}
		if !authorized || r.URL.Query().Has("api_key") {
			t.Errorf("%s missed the original account's header authorization", r.URL.Path)
			http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
			return
		}
		writePlayItem := func(item string) {
			io.WriteString(w, strings.TrimSuffix(item, "}")+`,"MediaSources":[{"Id":"original","Protocol":"File","Container":"mp4","SupportsDirectPlay":true}]}`)
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/Users/viewer/Views":
			io.WriteString(w, `{"Items":[{"Id":"library","Type":"CollectionFolder","Name":"影视库"}]}`)
		case "/Users/viewer/Items":
			if q.Get("Recursive") != "false" {
				t.Error("private library directories must stay non-recursive")
			}
			switch q.Get("ParentId") {
			case "library":
				io.WriteString(w, `{"Items":[{"Id":"series","Type":"Series","Name":"灯塔日记"},`+movie+`]}`)
			case "series":
				io.WriteString(w, `{"Items":[{"Id":"season1","Type":"Season","Name":"第一季"}]}`)
			case "season1":
				io.WriteString(w, `{"Items":[`+s1e1+`]}`)
			default:
				http.NotFound(w, r)
			}
		case "/Shows/series/Episodes":
			if q.Get("UserId") != "viewer" || q.Get("IsMissing") != "false" {
				t.Errorf("unexpected episode query: %v", q)
			}
			if listRequests.Add(1) == 1 {
				http.Error(w, "fixture list failure", http.StatusServiceUnavailable)
				return
			}
			// Return seasons out of order across two pages, including an unavailable episode.
			switch q.Get("StartIndex") {
			case "0":
				io.WriteString(w, `{"TotalRecordCount":4,"Items":[`+s2e2+`,{"Id":"future","Type":"Episode","Name":"未播出","LocationType":"Virtual"}]}`)
			case "2":
				io.WriteString(w, `{"TotalRecordCount":4,"Items":[`+s2e1+","+s1e1+`]}`)
			default:
				t.Errorf("unexpected episode start index: %v", q)
				http.NotFound(w, r)
			}
		case "/Users/viewer/Items/s1e1":
			writePlayItem(s1e1)
		case "/Users/viewer/Items/s2e1":
			writePlayItem(s2e1)
		case "/Users/viewer/Items/s2e2":
			writePlayItem(s2e2)
		case "/Users/viewer/Items/movie":
			writePlayItem(movie)
		case "/Videos/s1e1/stream.mp4", "/Videos/s2e1/stream.mp4", "/Videos/s2e2/stream.mp4", "/Videos/movie/stream.mp4":
			if q.Get("static") != "true" || q.Get("MediaSourceId") != "original" {
				t.Errorf("not using the original stream: %v", q)
			}
			if strings.HasPrefix(r.URL.Path, "/Videos/s2e1/") && failStream.Swap(false) {
				http.Error(w, "fixture stream failure", http.StatusBadGateway)
				return
			}
			io.WriteString(w, r.URL.Path)
		default:
			t.Errorf("unexpected media request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer media.Close()
	comments := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Emby-Authorization") != "" || r.Header.Get("X-Emby-Token") != "" || len(r.Cookies()) != 0 {
			t.Error("private media credentials reached the danmaku service")
		}
		if r.URL.Path == "/api/v2/search/episodes" {
			q := r.URL.Query()
			switch q.Get("anime") + " / " + q.Get("episode") {
			case "灯塔日记 / 1":
				io.WriteString(w, `{"animes":[{"animeId":"s1","animeTitle":"灯塔日记","episodes":[{"episodeId":"wrong-season","episodeTitle":"S02E01 雾中来信"},{"episodeId":"d11","episodeTitle":"S01E01 初到海岸"}]}]}`)
			case "灯塔日记 第2季 / 1", "灯塔日记 第2季 / 2":
				io.WriteString(w, `{"animes":[{"animeId":"s2","animeTitle":"灯塔日记 第二季","episodes":[{"episodeId":"d21","episodeTitle":"第1集 雾中来信"},{"episodeId":"d22","episodeTitle":"第2集 归航"}]}]}`)
			case "纸月亮 / ":
				io.WriteString(w, `{"animes":[{"animeId":"movie","animeTitle":"纸月亮（2024）","episodes":[{"episodeId":"dm","episodeTitle":"正片"}]}]}`)
			default:
				t.Errorf("unexpected danmaku query: %v", q)
				io.WriteString(w, `{"animes":[]}`)
			}
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v2/comment/")
		switch id {
		case "d11", "d21", "d22", "dm":
			fmt.Fprintf(w, `{"comments":[{"p":"0,5,16777215,0","m":%q}]}`, id)
		default:
			t.Errorf("incorrect danmaku track: %s", id)
			http.NotFound(w, r)
		}
	}))
	defer comments.Close()

	srv := savedMediaServer{ID: "media", Name: "家庭影院", Product: string(product), BaseURL: media.URL, ServerID: "fixture-server", UserID: "viewer", AccessToken: token, DeviceID: "fixture"}
	decoy := srv
	decoy.ID, decoy.Name, decoy.UserID, decoy.AccessToken = "other", "其他账号", "other-user", "fixture-other"
	a := &app{preferences: defaultPlayerPreferences()}
	defer a.close()
	a.history.path = filepath.Join(t.TempDir(), "history.json")
	a.media.servers = []savedMediaServer{decoy, srv}
	a.library.root = &config.Config{URL: "https://example.com/fixture-config"}
	a.preferences.Danmaku.API = comments.URL
	var stream string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		client := &http.Client{Timeout: 5 * time.Second}
		res, err := client.Get(raw)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fixture stream returned %s", res.Status)
		}
		data, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, err
		}
		stream = string(data)
		return ui.NewVideoPlayer(&timedVideo{})
	}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, page shows %v", label, err, tt.Texts())
		}
	}
	assertPlaying := func(item, danmakuID string) {
		t.Helper()
		if a.player == nil || a.playingMediaItem != item || a.playingMediaUser != srv.UserID || stream != "/Videos/"+item+"/stream.mp4" {
			t.Fatalf("playing %q as %q via %q, want %q as %q", a.playingMediaItem, a.playingMediaUser, stream, item, srv.UserID)
		}
		if danmakuID != "" && (a.danmaku.selected == nil || a.danmaku.selected.ID != danmakuID || len(a.danmaku.comments) != 1 || a.danmaku.comments[0].Text != danmakuID) {
			t.Fatalf("%s loaded the wrong danmaku: selected=%+v message=%s", item, a.danmaku.selected, a.danmaku.message)
		}
	}

	for _, label := range []string{srv.Name, "影视库", seriesName, "第一季", "初到海岸"} {
		click(label)
	}
	assertPlaying("s1e1", "")
	if a.preferences.Danmaku.Enabled || len(a.danmaku.comments) != 0 {
		t.Fatal("private playback must respect the saved danmaku setting")
	}
	tt.Key(0, ui.KeyD)
	assertPlaying("s1e1", "d11")
	click("弹幕")
	click("换集/搜片")
	if !a.danmaku.open || !tt.HasText("弹幕设置") {
		t.Fatalf("private media did not open the existing search and settings: %v", tt.Texts())
	}
	click("完成")
	click("选集")
	click("重新读取分集")
	if _, visible := tt.Find("正在播放 S01E01 初到海岸"); !visible || !tt.HasText("共 3 集") || tt.HasText("未播出") {
		t.Fatalf("expected an active episode and three playable entries: %v", tt.Texts())
	}
	start := a.player
	start.Pause()
	start.Seek(17 * time.Second)
	failStream.Store(true)
	click("播放 S02E01 雾中来信")
	assertPlaying("s1e1", "d11")
	if a.player != start || !a.panelOpen || !strings.Contains(a.status, "502") {
		t.Fatalf("a failed episode switch lost the active player or picker: %q", a.status)
	}
	click("播放 S02E01 雾中来信")
	assertPlaying("s2e1", "d21")
	if a.route() != routeMedia || len(a.media.stack) != 4 || !a.panelOpen || listRequests.Load() != 3 {
		t.Fatal("switching episodes lost the current directory, picker, or loaded list")
	}
	if _, visible := tt.Find("正在播放 S02E01 雾中来信"); !visible {
		t.Fatalf("picker did not highlight the new episode: %v", tt.Texts())
	}
	click("下一集")
	assertPlaying("s2e2", "d22")
	click("上一集")
	assertPlaying("s2e1", "d21")
	a.player.Pause()
	a.player.Seek(27 * time.Second)
	tt.Advance(2 * time.Second)
	tt.Frame()
	click("返回")
	entries, err := readHistory(a.history.path)
	if err != nil {
		t.Fatal(err)
	}
	for id, at := range map[string]float64{"s1e1": 17, "s2e1": 27} {
		found := false
		for _, e := range entries {
			if e.dedupKey() == mediaHistoryKey(srv.historyKey(), srv.UserID, id) {
				found = e.isMedia() && e.Position >= at
				break
			}
		}
		if !found {
			t.Fatalf("did not save %s under its original account at %.0f seconds: %+v", id, at, entries)
		}
	}
	click("首页")
	click("续播 " + seriesName)
	assertPlaying("s2e1", "d21")
	if a.playbackPosition() < 27*time.Second {
		t.Fatalf("home resumed at %s, want at least 27s", a.playbackPosition())
	}
	click("选集")
	if _, visible := tt.Find("正在播放 S02E01 雾中来信"); !visible || listRequests.Load() != 5 {
		t.Fatalf("home resume did not restore the series list: %v", tt.Texts())
	}
	click("返回")
	click(srv.Name)
	click("影视库")
	click("纸月亮")
	assertPlaying("movie", "dm")
	if tt.HasText("选集") || listRequests.Load() != 5 {
		t.Fatalf("a movie should only offer danmaku: %v", tt.Texts())
	}
}
