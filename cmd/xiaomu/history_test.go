package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestHistoryStoreKeepsNewestEntryOfEachTitle(t *testing.T) {
	var h historyStore
	h.note(historyEntry{Name: "示例", Episode: "第1集"})
	h.note(historyEntry{Name: "别的片"})
	h.note(historyEntry{Name: "《示例》", Episode: "第2集"})
	if len(h.entries) != 2 || h.entries[0].Episode != "第2集" || h.entries[1].Name != "别的片" {
		t.Fatalf("same title was not replaced and moved first: %+v", h.entries)
	}
	h.remove(5)
	h.remove(-1)
	if len(h.entries) != 2 {
		t.Fatal("removing a missing row changed the history")
	}
	h.remove(0)
	if len(h.entries) != 1 || h.entries[0].Name != "别的片" {
		t.Fatalf("remove: %+v", h.entries)
	}
	for i := range historyLimit + 5 {
		h.note(historyEntry{Name: fmt.Sprintf("片%d", i)})
	}
	if len(h.entries) != historyLimit || h.entries[0].Name != fmt.Sprintf("片%d", historyLimit+4) {
		t.Fatalf("limit: %d entries, first %q", len(h.entries), h.entries[0].Name)
	}
}

func TestHistoryFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	if entries, err := readHistory(path); err != nil || entries != nil {
		t.Fatalf("missing file: %v %v", entries, err)
	}
	memory := historyStore{}
	memory.note(historyEntry{Name: "示例"})
	if err := memory.flush(); err != nil {
		t.Fatalf("memory-only history should not write: %v", err)
	}
	want := historyEntry{
		Name: "示例", ConfigURL: "https://example.com/config.json", EntryKey: "key", SiteKey: "a",
		VideoID: "7", Line: "线路一", Episode: "第2集", Position: 30, Duration: 600,
		Updated: time.Date(2026, 11, 12, 20, 0, 0, 0, time.UTC),
	}
	h := historyStore{path: path}
	h.note(want)
	if err := h.flush(); err != nil || h.dirty {
		t.Fatalf("flush: %v dirty=%v", err, h.dirty)
	}
	got, err := readHistory(path)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHistory(path); err == nil {
		t.Fatal("a broken file was read as empty history")
	}
}

func TestHistoryDoesNotOverwriteUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	path := filepath.Join(dir, "history.json")
	const unreadable = `[{"name":"旧记录"}`
	if err := os.WriteFile(path, []byte(unreadable), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &app{}
	a.restoreHistory()
	if a.status == "" {
		t.Fatal("loading invalid history did not report an error")
	}
	a.history.note(historyEntry{Name: "本次播放"})
	a.flushHistory()

	data, err := os.ReadFile(path)
	if err != nil || string(data) != unreadable {
		t.Fatalf("invalid history was modified: %q, %v", data, err)
	}
}

func TestHistoryProgress(t *testing.T) {
	tests := []struct {
		name  string
		entry historyEntry
		want  string
	}{
		{"watching", historyEntry{Episode: "第2集", Position: 30, Duration: 600}, "第2集 · 看到 00:30 / 10:00"},
		{"unknown length", historyEntry{Position: 30}, "正片 · 看到 00:30"},
		{"finished", historyEntry{Episode: "第2集", Position: 597, Duration: 600}, "第2集 · 已看完"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.entry.progress(); got != tt.want {
				t.Fatalf("progress() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRemovedLocalHistoryDoesNotOfferCoverMatch(t *testing.T) {
	a := &app{}
	defer a.close()
	a.nav = []routeKind{routeHome, routeHistory}
	path := filepath.Join(t.TempDir(), "missing.mp4")
	a.history.note(historyEntry{
		Name:     "已移除视频",
		Kind:     historyKindLocal,
		VideoID:  path,
		Position: 30,
		Duration: 600,
	})
	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("文件已移除") {
		t.Fatalf("removed local history should explain the missing source: %v", tt.Texts())
	}
	if tt.HasText("匹配封面 已移除视频") || tt.HasText("继续播放 已移除视频") {
		t.Fatalf("removed local history exposed an unusable action: %v", tt.Texts())
	}
}

func TestResumePoint(t *testing.T) {
	detail := catalog.Detail{Sources: []catalog.Source{
		{Name: "线路一", Episodes: []catalog.Episode{{Name: "第1集"}, {Name: "第2集"}, {Name: "第3集"}}},
		{Name: "线路二", Episodes: []catalog.Episode{{Name: "01"}, {Name: "02"}}},
	}}
	tests := []struct {
		name    string
		entry   historyEntry
		line    int
		episode string
		at      time.Duration
		ok      bool
	}{
		{"same episode", historyEntry{Line: "线路一", Episode: "第2集", Position: 30, Duration: 600}, 0, "第2集", 30 * time.Second, true},
		{"other line", historyEntry{Line: "线路二", Episode: "02", Position: 30}, 1, "02", 30 * time.Second, true},
		{"finished moves on", historyEntry{Line: "线路一", Episode: "第2集", Position: 598, Duration: 600}, 0, "第3集", 0, true},
		{"finished last has no next", historyEntry{Line: "线路一", Episode: "第3集", Position: 600, Duration: 600}, 0, "", 0, false},
		{"line renamed", historyEntry{Line: "旧线路", Episode: "第2集", Position: 30}, 0, "第2集", 30 * time.Second, true},
		{"episode renamed", historyEntry{Line: "旧线路", Episode: "2", Position: 30}, 0, "第2集", 30 * time.Second, true},
		{"nothing matches", historyEntry{Line: "旧线路", Episode: "正片", Position: 30}, 0, "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line, episode, at, ok := resumePoint(detail, tt.entry)
			if line != tt.line || episode.Name != tt.episode || at != tt.at || ok != tt.ok {
				t.Fatalf("got line=%d episode=%q at=%v ok=%v", line, episode.Name, at, ok)
			}
		})
	}
	if _, _, _, ok := resumePoint(catalog.Detail{}, historyEntry{Episode: "第1集"}); ok {
		t.Fatal("a title without episodes has nowhere to resume")
	}
}

func TestFindEntry(t *testing.T) {
	doc := &config.Config{URL: "https://example.com/config.json", Sites: []config.Site{
		{Key: "a", API: "https://example.com/a"},
		{Key: "b", API: "https://example.com/b"},
	}}
	recorded := library.Entry{Site: doc.Sites[1], Config: doc}
	tests := []struct {
		name  string
		entry historyEntry
		want  string
		ok    bool
	}{
		{"same site", historyEntry{EntryKey: recorded.Key(), SiteKey: "b"}, "b", true},
		{"address changed", historyEntry{EntryKey: "stale", SiteKey: "b"}, "b", true},
		{"site gone", historyEntry{EntryKey: "stale", SiteKey: "c"}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry, ok := findEntry(doc, tt.entry)
			if ok != tt.ok || entry.Site.Key != tt.want {
				t.Fatalf("got %q ok=%v", entry.Site.Key, ok)
			}
		})
	}
}

func TestGroupTitles(t *testing.T) {
	doc := &config.Config{URL: "https://example.com/config.json"}
	item := func(site, id, name string) library.Item {
		return library.Item{
			Entry: library.Entry{Site: config.Site{Key: site, Name: site}, Config: doc},
			Video: catalog.Video{ID: catalog.ID(id), Name: name},
		}
	}
	groups := groupTitles([]library.Item{
		item("甲", "1", "示例"),
		item("甲", "2", "EXAMPLE"),
		item("乙", "3", " 《示例》 "),
		item("乙", "4", "example"),
		item("甲", "5", ""),
		item("乙", "6", ""),
	})
	var got []string
	for _, g := range groups {
		got = append(got, fmt.Sprintf("%d:%s", len(g.items), g.origin()))
	}
	want := []string{"2:2 个来源", "2:2 个来源", "1:甲", "1:乙"}
	if !reflect.DeepEqual(got, want) || groups[0].name != "示例" {
		t.Fatalf("groups %v (first %q), want %v", got, groups[0].name, want)
	}
}

// A play-history row starts the recorded episode at its position, asking the
// site again for the media address; once the source is removed it cannot.
func TestResumeFromHistory(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case r.URL.Path == "/config":
			fmt.Fprint(w, `{"sites":[{"key":"a","name":"来源甲","type":1,"api":"/a"}]}`)
		case r.URL.Path == "/two.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, "episode two")
		case query.Get("ac") == "list":
			fmt.Fprint(w, `{"class":[{"type_id":1,"type_name":"电影"}]}`)
		case query.Get("ids") == "7":
			fmt.Fprintf(w, `{"list":[{"vod_name":"示例","vod_play_from":"线路一","vod_play_url":%q}]}`,
				"第1集$"+srv.URL+"/one.mp4#第2集$"+srv.URL+"/two.mp4")
		default:
			fmt.Fprint(w, `{"pagecount":1,"list":[]}`)
		}
	}))
	defer srv.Close()
	a := &app{}
	defer a.close()
	a.loadConfig(srv.URL + "/config")
	root := a.library.root
	if root == nil {
		t.Fatalf("config did not load: %s", a.status)
	}
	entry := library.Entry{Site: root.Sites[0], Config: root}
	a.history.note(historyEntry{
		Name: "示例", ConfigURL: configURL(entry), EntryKey: entryKey(entry), SiteKey: "a", Origin: entry.Label(),
		VideoID: "7", Line: "线路一", Episode: "第2集", Position: 30, Duration: 600, Updated: time.Now(),
	})
	var played []string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		resp, err := http.Get(raw)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		played = append(played, string(body))
		return ui.NewVideoPlayer(&stillVideo{})
	}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v; status %s; texts %v", label, err, a.status, tt.Texts())
		}
	}
	click("历史")
	if !tt.HasText("第2集 · 看到 00:30 / 10:00") || !tt.HasText("来源甲") {
		t.Fatalf("history row: %v", tt.Texts())
	}
	click("继续播放 示例")
	if a.player == nil || a.title == nil || a.title.name != "示例" {
		t.Fatalf("resume did not open the player: status %s", a.status)
	}
	if len(played) != 1 || played[0] != "episode two" || a.playingSource != "线路一" || a.playingEpisode != "第2集" {
		t.Fatalf("played %v at %s/%s", played, a.playingSource, a.playingEpisode)
	}
	if a.resumeAt != 30*time.Second && a.lastPosition != 30*time.Second {
		t.Fatalf("position not restored: resumeAt=%v last=%v", a.resumeAt, a.lastPosition)
	}
	click("返回")
	if a.player != nil || a.title != nil || a.route() != routeHistory {
		t.Fatalf("back from a resumed title: route=%v title=%v", a.route(), a.title)
	}
	a.removeConfig()
	tt.Frame()
	if !tt.HasText("片源已移除") {
		t.Fatalf("removed source not marked: %v", tt.Texts())
	}
	_ = tt.Click("继续播放 示例") // disabled: nothing should play
	a.resume(a.history.entries[0])
	if len(played) != 1 || a.player != nil {
		t.Fatalf("an entry without its source played: %v", played)
	}
	click("移除 示例")
	if len(a.history.entries) != 0 || !tt.HasText("还没有播放记录") {
		t.Fatalf("remove: %v", tt.Texts())
	}
}

func TestRecordHistoryNotesOftenAndSavesNowAndThen(t *testing.T) {
	a := newPlayerTestApp(t)
	path := filepath.Join(t.TempDir(), "history.json")
	a.history.path = path
	saved := func() string {
		t.Helper()
		entries, err := readHistory(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			return fmt.Sprint(len(entries), " entries")
		}
		return entries[0].Episode
	}
	start := time.Date(2026, 11, 12, 20, 0, 0, 0, time.UTC)
	a.recordHistory(a.player, start)
	if len(a.history.entries) != 1 || saved() != "第1集" {
		t.Fatalf("first note should be saved at once: %+v", a.history.entries)
	}
	a.playingEpisode = "第2集"
	a.recordHistory(a.player, start.Add(500*time.Millisecond))
	if a.history.entries[0].Episode != "第1集" {
		t.Fatal("noted more than once a second")
	}
	a.recordHistory(a.player, start.Add(2*time.Second))
	if a.history.entries[0].Episode != "第2集" || saved() != "第1集" {
		t.Fatalf("noted %q, saved %q", a.history.entries[0].Episode, saved())
	}
	a.recordHistory(a.player, start.Add(historySaveGap+time.Second))
	if saved() != "第2集" {
		t.Fatalf("not saved after %v", historySaveGap)
	}
	a.playingLive = true
	a.history.entries = nil
	a.recordHistory(a.player, start.Add(time.Minute))
	if len(a.history.entries) != 0 {
		t.Fatal("live playback was recorded")
	}
}

func TestReadHistoryKeepsSMBEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	raw := `[
		{"name":"局域网电影.mp4","config_url":"smb://192.0.2.10/Movies","site_key":"nas","kind":"nas","nas_share":"Movies","origin":"内网盘","video_id":"movie.mp4","line":"192.0.2.10","episode":"正片","position":120,"duration":600},
		{"name":"旧版NAS.mp4","config_url":"smb://192.0.2.10/Movies","site_key":"nas","origin":"内网盘","video_id":"old.mp4","line":"192.0.2.10","episode":"正片","position":60,"duration":600},
		{"name":"站点片","config_url":"https://example.com/config.json","site_key":"nas","kind":"site","video_id":"7","line":"线路一","episode":"第2集","position":30,"duration":600}
	]`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readHistory(path)
	if err != nil {
		t.Fatalf("readHistory failed on SMB records: %v", err)
	}
	if len(got) != 3 || got[2].Name != "站点片" || !got[0].isNAS() || !got[1].isNAS() {
		t.Fatalf("readHistory = %+v, want both SMB entries and the site entry", got)
	}
	a := &app{}
	defer a.close()
	if a.historyAvailable(got[0]) {
		t.Fatal("SMB entry should stay unavailable until that share is saved")
	}
	a.history.entries = got
	if entries := a.continueWatching(); len(entries) != 1 || entries[0].Name != "站点片" {
		t.Fatalf("continue watching = %+v, want only the site until the share exists", entries)
	}
	if entries := continueWatchingEntries(got); len(entries) != 3 {
		t.Fatalf("continueWatchingEntries = %+v, want SMB entries kept", entries)
	}
}

func TestHistoryViewClearUndoAndUnavailableActions(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	now := time.Now()
	a := &app{nav: []routeKind{routeHistory}}
	defer a.close()
	a.library.root = &config.Config{URL: "https://example.com/current.json"}
	a.history.note(historyEntry{
		Name: "更早影片", ConfigURL: "https://example.com/removed.json", EntryKey: "old", SiteKey: "s1",
		Kind: historyKindSite, Origin: "旧站点", VideoID: "1", Episode: "正片", Position: 120, Duration: 600,
		Updated: now.Add(-48 * time.Hour),
	})
	a.history.note(historyEntry{
		Name: "今日影片", ConfigURL: "https://example.com/current.json", EntryKey: "cur", SiteKey: "s2",
		Kind: historyKindSite, Origin: "当前站点", VideoID: "2", Episode: "第1集", Position: 60, Duration: 600,
		Updated: now,
	})

	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("观看记录仅保存在本机") || !tt.HasText("今天") || !tt.HasText("更早") {
		t.Fatalf("history header/groups missing: %v", tt.Texts())
	}
	if _, ok := tt.Find("继续播放 今日影片"); !ok {
		t.Fatalf("resume button missing for available entry: %v", tt.Texts())
	}
	if _, ok := tt.Find("搜片库 更早影片"); !ok {
		t.Fatalf("search fallback button missing for removed source entry: %v", tt.Texts())
	}
	// Single row remove + undo restores entry.
	if err := tt.Click("移除 更早影片"); err != nil {
		t.Fatalf("remove button click failed: %v", err)
	}
	if len(a.history.entries) != 1 {
		t.Fatalf("entries after remove = %d, want 1", len(a.history.entries))
	}
	if err := tt.Click("撤销"); err != nil {
		t.Fatalf("undo remove failed: %v (texts=%v)", err, tt.Texts())
	}
	if len(a.history.entries) != 2 {
		t.Fatalf("entries after undo remove = %d, want 2", len(a.history.entries))
	}
	// Two-step clear history + undo restores all entries.
	if err := tt.Click("清空历史"); err != nil {
		t.Fatalf("first click clear history failed: %v", err)
	}
	if len(a.history.entries) != 2 {
		t.Fatal("first click should only arm confirmation, not clear history")
	}
	if err := tt.Click("确认清空？"); err != nil {
		t.Fatalf("second click confirm clear failed: %v (texts=%v)", err, tt.Texts())
	}
	if len(a.history.entries) != 0 || !tt.HasText("还没有播放记录") {
		t.Fatalf("history not cleared after confirm: len=%d texts=%v", len(a.history.entries), tt.Texts())
	}
	if err := tt.Click("撤销"); err != nil {
		t.Fatalf("undo clear history failed: %v (texts=%v)", err, tt.Texts())
	}
	if len(a.history.entries) != 2 {
		t.Fatalf("entries after undo clear = %d, want 2", len(a.history.entries))
	}
}

func TestHistoryViewClearPreservesHiddenMediaEntries(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	a := &app{nav: []routeKind{routeHistory}}
	defer a.close()
	a.media.servers = []savedMediaServer{{ID: "saved", ServerID: "server", UserID: "current"}}
	a.history.path = filepath.Join(t.TempDir(), "history.json")
	now := time.Now().UTC()
	removedServer := historyEntry{Kind: historyKindMedia, SiteKey: "removed", MediaUser: "current", VideoID: "movie", Name: "已移除服务器的影片", Updated: now.Add(-3 * time.Minute)}
	currentAccount := historyEntry{Kind: historyKindMedia, SiteKey: "server", MediaUser: "current", VideoID: "movie", Name: "当前账号的影片", Updated: now.Add(-2 * time.Minute)}
	otherAccount := historyEntry{Kind: historyKindMedia, SiteKey: "server", MediaUser: "other", VideoID: "movie", Name: "其他账号的影片", Updated: now.Add(-time.Minute)}
	site := historyEntry{Kind: historyKindSite, Name: "普通片源的影片", Updated: now}
	a.history.note(removedServer)
	a.history.note(currentAccount)
	a.history.note(otherAccount)
	a.history.note(site)

	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText(currentAccount.Name) || !tt.HasText(site.Name) || tt.HasText(otherAccount.Name) || tt.HasText(removedServer.Name) {
		t.Fatalf("unexpected history visibility: %v", tt.Texts())
	}
	if err := tt.Click("清空历史"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("确认清空？"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("还没有播放记录") || tt.HasText("清空历史") {
		t.Fatalf("history with only hidden entries should show the empty state: %v", tt.Texts())
	}
	if got, err := readHistory(a.history.path); err != nil || !reflect.DeepEqual(got, []historyEntry{otherAccount, removedServer}) {
		t.Fatalf("saved history after clear = %+v, %v", got, err)
	}
	if err := tt.Click("撤销"); err != nil {
		t.Fatal(err)
	}
	want := []historyEntry{site, otherAccount, currentAccount, removedServer}
	if !reflect.DeepEqual(a.history.entries, want) {
		t.Fatalf("history after undo = %+v, want %+v", a.history.entries, want)
	}
	if got, err := readHistory(a.history.path); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("saved history after undo = %+v, %v", got, err)
	}
}
