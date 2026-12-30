package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo/ui"
)

func TestPrivateSearchSMBUI(t *testing.T) {
	t.Parallel()
	north := savedSMB{ID: "north", Address: "north.example.com", Share: "Videos", Name: "家庭共享"}
	south := savedSMB{ID: "south", Address: "south.example.com", Share: "Videos", Name: "家庭共享"}
	unindexed := savedSMB{ID: "unindexed", Address: "unindexed.example.com", Share: "Videos", Name: "待索引共享"}
	const movie = "月影.2024.mkv"
	const series = "山间来信"
	const firstEpisode = "01 湖畔微光.mkv"
	const secondEpisode = "02 晚风归途.mkv"
	shares := map[string]*smbMem{
		north.Address: {dirs: map[string][]smbMemItem{
			"": {{name: movie, body: []byte("north movie")}},
			series: {
				{name: firstEpisode, body: []byte("first episode")},
				{name: secondEpisode, body: []byte("second episode")},
			},
		}},
		south.Address: {dirs: map[string][]smbMemItem{"": {{name: movie, body: []byte("south movie")}}}},
	}

	a := &app{}
	t.Cleanup(a.close)
	a.smb.path = filepath.Join(t.TempDir(), "smb.json")
	if err := a.saveSMBServers([]savedSMB{north, south, unindexed}); err != nil {
		t.Fatal(err)
	}
	a.storeSMBIndex(north.ID, []smb.FileRef{
		{Path: movie}, {Path: series + "\\" + firstEpisode}, {Path: series + "\\" + secondEpisode},
	})
	a.storeSMBIndex(south.ID, []smb.FileRef{{Path: movie}})
	a.smb = smbUI{path: a.smb.path}
	a.restoreSMB()
	dials := 0
	a.smb.dial = func(_ context.Context, srv smb.Server) (smb.Session, error) {
		dials++
		share := shares[srv.Address]
		if share == nil {
			t.Error("search tried to connect to an unindexed share")
			return nil, io.EOF
		}
		return &smbMemSession{share: share}, nil
	}
	var opened string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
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
	readOpened := func(want string) {
		t.Helper()
		client := &http.Client{Timeout: 2 * time.Second}
		res, err := client.Get(opened)
		if err != nil {
			t.Fatal("could not read fixture playback")
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK || string(body) != want {
			t.Fatalf("fixture playback did not reach %q (status %d)", want, res.StatusCode)
		}
	}
	labels := map[string]string{}
	result := func(title string, share savedSMB) string { return title + " · SMB · " + labels[share.ID] }

	if a.library.root != nil || !tt.HasText("私人媒体库") {
		t.Fatal("fixture must have private libraries and no source configuration")
	}
	if _, found := tt.Find("搜索私人媒体库"); found {
		t.Fatal("the private library sidebar should list libraries without a separate search entry")
	}
	click("片名")
	tt.Type("月影")
	click("提交全库搜索")
	if !tt.HasText("1 个私人库未能完整搜索") || strings.Contains(strings.Join(tt.Texts(), " "), "待索引共享：尚未建立索引") {
		t.Fatalf("the unavailable share should have a collapsed summary: %v", tt.Texts())
	}
	click("查看私人库错误详情")
	if a.route() != routeSearch || !strings.Contains(strings.Join(tt.Texts(), " "), "待索引共享：尚未建立索引") || dials != 0 {
		t.Fatalf("search must use local indexes and explain unavailable shares: %v", tt.Texts())
	}
	click("收起私人库错误详情")
	for _, match := range a.privateSearch.results {
		labels[match.source.smbID] = match.source.label
	}
	if labels[north.ID] == "" || labels[south.ID] == "" || labels[north.ID] == labels[south.ID] {
		t.Fatal("results from shares with the same display name must show distinct origins")
	}
	for _, entry := range []struct {
		share savedSMB
		body  string
	}{{north, "north movie"}, {south, "south movie"}} {
		click(result("月影", entry.share))
		if a.player == nil || !a.playingSMB || a.playingSMBServer != entry.share.ID || a.playingSMBPath != movie {
			t.Fatal("clicking a duplicate movie opened the wrong copy")
		}
		readOpened(entry.body)
		click("返回")
	}
	click("片名")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type(series)
	tt.Key(0, ui.KeyEnter)
	if len(a.privateSearch.results) != 1 {
		t.Fatalf("search by Chinese series title returned %d results, want 1", len(a.privateSearch.results))
	}
	click(result(series, north))
	if a.player != nil || !tt.HasText(firstEpisode) || !tt.HasText(secondEpisode) {
		t.Fatalf("series click must open the existing episode selector: %v", tt.Texts())
	}
	click("播放 第2集  " + secondEpisode)
	if a.player == nil || a.playingSMBServer != north.ID || a.playingSMBEpisode != "第2集" {
		t.Fatal("episode click did not play from the matching share")
	}
	readOpened("second episode")
	click("返回")
	click("返回")
	if a.privateSearch.term != series || !tt.HasText(result(series, north)) {
		t.Fatal("returning from episodes lost the current search")
	}

	a.openSMB(north.ID)
	tt.Frame()
	if a.route() != routeSMB {
		t.Fatal("the SMB library did not open")
	}
	if _, found := tt.Find("搜索当前库"); found {
		t.Fatal("the SMB page offers a separate search")
	}
	tt.Key(ui.Cmd, ui.KeyK)
	if !tt.Focused("片名") {
		t.Fatal("Cmd+K must focus the whole-library search on an SMB page")
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type(strings.TrimSuffix(secondEpisode, ".mkv"))
	tt.Key(0, ui.KeyEnter)
	if a.route() != routeSearch || len(a.privateSearch.results) != 1 {
		t.Fatalf("the toolbar did not find the episode filename from the SMB page: %v", tt.Texts())
	}
	click(result(series, north))
	if !tt.HasText(firstEpisode) || !tt.HasText(secondEpisode) {
		t.Fatal("an episode filename match did not open the whole series")
	}
}

func TestWholeLibrarySearchMixedResultsUI(t *testing.T) {
	const title = "演示电影"
	const embyName, jellyfinName = "东侧影院", "西侧剧库"
	const embyUser, jellyfinUser = "emby-viewer", "jellyfin-viewer"
	const embyToken, jellyfinToken = "test-emby", "test-jellyfin"
	const movie = `{"Id":"shared-id","Type":"Movie","Name":"演示电影","MediaSources":[{"Id":"original","Protocol":"File","Container":"mp4","SupportsDirectPlay":true}]}`
	const series = `{"Id":"shared-id","Type":"Series","Name":"演示电影"}`
	const episode = `{"Id":"episode-1","Type":"Episode","Name":"第一站","SeriesId":"shared-id","SeriesName":"演示电影","ParentIndexNumber":1,"IndexNumber":1}`
	emby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != embyToken {
			t.Error("Emby request used the wrong account")
			http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/Users/emby-viewer/Views":
			_, _ = io.WriteString(w, `{"Items":[{"Id":"movies","Type":"CollectionFolder","Name":"电影收藏"}]}`)
		case "/Users/emby-viewer/Items":
			q := r.URL.Query()
			if q.Get("ParentId") == "movies" && !q.Has("SearchTerm") {
				_, _ = io.WriteString(w, `{"Items":[`+movie+`]}`)
				return
			}
			if q.Get("UserId") != "" || q.Get("SearchTerm") != title || q.Has("ParentId") {
				t.Error("unexpected Emby whole-library search parameters")
			}
			_, _ = io.WriteString(w, `{"Items":[`+movie+`]}`)
		case "/Users/emby-viewer/Items/shared-id":
			_, _ = io.WriteString(w, movie)
		default:
			http.NotFound(w, r)
		}
	}))
	defer emby.Close()
	jellyfin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Authorization"), `Token="`+jellyfinToken+`"`) {
			t.Error("Jellyfin request used the wrong account")
			http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/Items":
			if q.Get("UserId") != jellyfinUser || q.Get("SearchTerm") != title || q.Has("ParentId") {
				t.Error("unexpected Jellyfin whole-library search parameters")
			}
			_, _ = io.WriteString(w, `{"Items":[`+series+`]}`)
		case "/Users/jellyfin-viewer/Views":
			_, _ = io.WriteString(w, `{"Items":[{"Id":"shows","Type":"CollectionFolder","Name":"剧集收藏"}]}`)
		case "/Users/jellyfin-viewer/Items":
			switch q.Get("ParentId") {
			case "shows":
				_, _ = io.WriteString(w, `{"Items":[`+series+`]}`)
			default:
				http.NotFound(w, r)
			}
		case "/Shows/shared-id/Episodes":
			_, _ = io.WriteString(w, `{"Items":[`+episode+`]}`)
		case "/Users/jellyfin-viewer/Items/episode-1":
			_, _ = io.WriteString(w, strings.TrimSuffix(episode, "}")+`,"MediaSources":[{"Id":"original","Protocol":"File","Container":"mp4","SupportsDirectPlay":true}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer jellyfin.Close()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	a.smb.servers = []savedSMB{{ID: "share", Name: "示例来源", Address: "smb.example.com", Share: "Videos"}}
	a.storeSMBIndex("share", []smb.FileRef{{Path: title + ".mp4"}})
	a.media.servers = []savedMediaServer{
		{ID: "emby", Name: embyName, Product: string(mediaserver.ProductEmby), BaseURL: emby.URL, UserID: embyUser, AccessToken: embyToken, DeviceID: "test-device"},
		{ID: "jellyfin", Name: jellyfinName, Product: string(mediaserver.ProductJellyfin), BaseURL: jellyfin.URL, UserID: jellyfinUser, AccessToken: jellyfinToken, DeviceID: "test-device"},
	}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, page shows %v", label, err, tt.Texts())
		}
	}
	embyCard := title + " · " + embyName + " · Emby"
	jellyfinCard := title + " · " + jellyfinName + " · Jellyfin"
	click("片名")
	tt.Type(title)
	click("提交全库搜索")
	const sourceCard = title + " · 示例来源"
	const smbCard = title + " · SMB · 示例来源"
	if a.route() != routeSearch || !tt.HasText(embyCard) || !tt.HasText(jellyfinCard) || !tt.HasText(sourceCard) || !tt.HasText(smbCard) || !tt.HasText("SMB · 示例来源") {
		t.Fatalf("mixed results should distinguish SMB from a same-named site: %v", tt.Texts())
	}
	search := &a.library.search
	if search.grid.Label(0) != smbCard || search.grid.Label(len(a.privateSearch.results)) != sourceCard {
		t.Fatal("keyboard selection must distinguish the same-titled SMB and site cards")
	}
	poster, _ := tt.Find(sourceCard)
	tt.ClickAt(poster.X+poster.W/2, poster.Y+poster.H/2)
	if a.route() != routeDetail || a.title == nil || a.title.detail == nil {
		t.Fatal("the CMS result should open the existing source detail page")
	}
	click("返回")
	click(embyCard)
	if a.player == nil || !a.playingMedia || a.playingMediaUser != embyUser || a.playingMediaItem != "shared-id" {
		t.Fatal("the Emby result did not play under the original account and item")
	}
	click("返回")
	click(jellyfinCard)
	if a.player != nil || !tt.HasText("第一站") {
		t.Fatalf("the Jellyfin result did not open its episodes: %v", tt.Texts())
	}
	click("播放 S01E01 第一站")
	if a.player == nil || !a.playingMedia || a.playingMediaUser != jellyfinUser || a.playingMediaItem != "episode-1" {
		t.Fatal("the Jellyfin episode did not play under the original account and item")
	}
	click("返回")
	click("返回")
	if !tt.HasText(embyCard) || !tt.HasText(jellyfinCard) {
		t.Fatal("returning from media episodes lost the results")
	}
	for _, library := range []struct{ server, collection string }{
		{embyName, "电影收藏"}, {jellyfinName, "剧集收藏"},
	} {
		click(library.server)
		click(library.collection)
		if a.route() != routeMedia || len(a.media.stack) != 2 {
			t.Fatalf("the %s library did not open: %v", library.server, tt.Texts())
		}
		if _, found := tt.Find("搜索当前库"); found {
			t.Fatalf("the %s library offers a separate search", library.server)
		}
		click("片名")
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(title)
		click("提交全库搜索")
		if a.route() != routeSearch || !tt.HasText(embyCard) || !tt.HasText(jellyfinCard) || !tt.HasText(sourceCard) || !tt.HasText(smbCard) {
			t.Fatalf("search from the %s library did not include all sources: %v", library.server, tt.Texts())
		}
	}
}
