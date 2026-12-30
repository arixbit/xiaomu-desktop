package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo/ui"
)

func TestSMBExtensionsMatchLocalPlayback(t *testing.T) {
	for _, ext := range playableFileExtensions() {
		if !smb.IsVideo("clip." + ext) {
			t.Fatalf("SMB rejected local extension %s", ext)
		}
	}
	if smb.IsVideo("poster.jpg") || smb.IsVideo("notes.nfo") {
		t.Fatal("non-video was treated as playable")
	}
}

func TestSMBDanmakuUsesFileName(t *testing.T) {
	a := &app{playingSMB: true, playingSMBFile: "剧名.S01E02.1080p.mkv", playingSMBName: "剧名"}
	title, year, episode := a.danmakuTargetMeta()
	if title != "剧名" || episode != 2 || year != "" {
		t.Fatalf("danmaku meta = %q %q %d", title, year, episode)
	}
	a.playingSMBFile = "Example.1x03.mkv"
	title, _, episode = a.danmakuTargetMeta()
	if title != "Example" || episode != 3 {
		t.Fatalf("1x03 meta = %q %d", title, episode)
	}
	if !a.canUseDanmaku() {
		t.Fatal("SMB playback should load danmaku")
	}
}

func TestSMBLibraryPlaybackAndResume(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	share := &smbMem{dirs: map[string][]smbMemItem{
		"": {
			{name: "Movies", dir: true},
			{name: "Other", dir: true},
			{name: "Example.2024.mkv", body: []byte("0123456789abcdef")},
		},
		"Movies": {
			{name: "Show.S01E02.mkv", body: []byte("episode-two")},
			{name: "Show.S01E01.mkv", body: []byte("episode-one")},
		},
		`Other`: {
			{name: "Show.1x03.mkv", body: []byte("episode-three")},
		},
	}}
	dir := t.TempDir()
	var opened []string
	a := &app{persist: true, nav: []routeKind{routeSources}, sourcesTab: 2}
	defer a.close()
	a.smb.path = filepath.Join(dir, "smb.json")
	a.history.path = filepath.Join(dir, "history.json")
	a.smb.dial = func(context.Context, smb.Server) (smb.Session, error) {
		return &smbMemSession{share: share}, nil
	}
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		opened = append(opened, raw)
		return nil, nil
	}

	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if err := tt.Click("添加服务器"); err != nil {
		t.Fatalf("open dialog: %v texts=%v", err, tt.Texts())
	}
	if !tt.HasText("Emby / Jellyfin") || !tt.HasText("SMB") || !tt.HasText("服务器地址") {
		t.Fatalf("server types or default form missing: %v", tt.Texts())
	}
	if err := tt.Click("SMB"); err != nil {
		t.Fatalf("select SMB: %v", err)
	}
	if !tt.HasText("共享名") || !tt.HasText("域") || tt.HasText("服务器地址") {
		t.Fatalf("SMB fields missing: %v", tt.Texts())
	}
	if err := tt.Click("Emby / Jellyfin"); err != nil {
		t.Fatalf("select Emby / Jellyfin: %v", err)
	}
	if !tt.HasText("服务器地址") || tt.HasText("共享名") {
		t.Fatalf("Emby / Jellyfin fields missing: %v", tt.Texts())
	}
	if err := tt.Click("SMB"); err != nil {
		t.Fatalf("reselect SMB: %v", err)
	}
	typeField := func(label, text string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %s: %v texts=%v", label, err, tt.Texts())
		}
		tt.Type(text)
	}
	typeField("SMB 地址", "smb://192.0.2.10/")
	typeField("共享名", "Videos")
	typeField("用户名", "alice")
	typeField("密码", "secret-pass")
	typeField("显示名称（选填）", "书房媒体库")
	typeField("登录域（选填）", "CORP")
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.media.addErr != "" || len(a.smbServers()) != 1 {
		t.Fatalf("connect err=%q servers=%d status=%s", a.media.addErr, len(a.smbServers()), a.status)
	}
	if a.route() != routeSMB || !tt.HasText("Example") || !tt.HasText("Show") || !tt.HasText("电影") || !tt.HasText("剧集") {
		t.Fatalf("works route=%v texts=%v err=%s", a.route(), tt.Texts(), a.smb.err)
	}
	if !tt.HasText("私人媒体库") {
		t.Fatalf("sidebar group missing: %v", tt.Texts())
	}
	a.switchTab(routeHome)
	tt.Frame()
	if err := tt.Click("书房媒体库"); err != nil {
		t.Fatalf("open SMB by its sidebar name: %v texts=%v", err, tt.Texts())
	}
	if a.route() != routeSMB {
		t.Fatalf("sidebar name opened route %v, want SMB", a.route())
	}
	servers, err := readSMBServers(a.smb.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].Name != "书房媒体库" ||
		servers[0].Address != "192.0.2.10" || servers[0].Share != "Videos" || servers[0].Domain != "CORP" {
		t.Fatal("saved SMB entry did not preserve the display name and separate connection fields")
	}
	data, err := os.ReadFile(a.smb.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "secret-pass") || strings.Contains(string(data), "episode") {
		t.Fatalf("credential file = %s", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(a.smb.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("credential mode = %o", info.Mode().Perm())
		}
		index := filepath.Join(dir, "smb-index-"+a.smbServers()[0].ID+".json")
		info, err = os.Stat(index)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("index mode = %o", info.Mode().Perm())
		}
	}
	show, ok := tt.Find("Show")
	if !ok {
		t.Fatal("series card missing")
	}
	tt.ClickAt(show.X+show.W/2, show.Y+show.H/2)
	tt.Frame()
	if len(opened) != 0 || a.playingSMB || !tt.HasText("S01E01") || !tt.HasText("S01E03") {
		t.Fatalf("series click played=%d smb=%v texts=%v", len(opened), a.playingSMB, tt.Texts())
	}
	if err := tt.Click("播放 S01E02  Show.S01E02.mkv"); err != nil {
		t.Fatalf("play episode: %v texts=%v", err, tt.Texts())
	}
	if len(opened) != 1 || !a.playingSMB || a.playingSMBEpisode != "S01E02" {
		t.Fatalf("play opened=%d smb=%v episode=%s status=%s", len(opened), a.playingSMB, a.playingSMBEpisode, a.status)
	}
	if strings.Contains(opened[0], "secret-pass") || strings.Contains(opened[0], "Show.S01E02") {
		t.Fatalf("playback url leaked a secret or path: %s", opened[0])
	}
	res, err := http.Get(opened[0])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(body) != "episode-two" || res.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("proxy status=%d body=%q", res.StatusCode, body)
	}
	title, _, episode := a.danmakuTargetMeta()
	if title != "Show" || episode != 2 {
		t.Fatalf("playing danmaku = %q %d", title, episode)
	}
	a.player = &unknownSizeMediaPlayer{pos: 15 * time.Second, dur: time.Minute}
	a.recordHistory(a.player, time.Now())
	a.flushHistory()
	if len(a.history.entries) != 1 || a.history.entries[0].Kind != historyKindNAS || a.history.entries[0].VideoID != `Movies\Show.S01E02.mkv` {
		t.Fatalf("history = %+v", a.history.entries)
	}
	if entry := a.history.entries[0]; entry.NASShare != "Videos" || entry.ConfigURL != "smb://192.0.2.10/Videos" {
		t.Fatalf("history share = %q, address = %q", entry.NASShare, entry.ConfigURL)
	}
	hist, err := os.ReadFile(a.history.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hist), "secret-pass") {
		t.Fatalf("history leaked the password: %s", hist)
	}
	a.leavePlayer()
	a.resume(a.history.entries[0])
	if len(opened) != 2 || a.resumeAt != 15*time.Second || a.playingSMBPath != `Movies\Show.S01E02.mkv` {
		t.Fatalf("resume opened=%d at=%s path=%s status=%s", len(opened), a.resumeAt, a.playingSMBPath, a.status)
	}

	a.leavePlayer()
	tt.Frame()
	if err := tt.Click("文件夹"); err != nil {
		t.Fatalf("folders: %v texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("Movies") || tt.HasText("Show.S01E01.mkv") {
		t.Fatalf("folder root = %v err=%s", tt.Texts(), a.smb.err)
	}
	if err := tt.Click("Movies"); err != nil {
		t.Fatalf("enter folder: %v texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("Show.S01E01.mkv") {
		t.Fatalf("folder listing = %v err=%s", tt.Texts(), a.smb.err)
	}

	id := a.smbServers()[0].ID
	a.openAddSMB(id)
	if a.media.addName != "书房媒体库" || a.media.addShare != "Videos" || a.media.addPass != "" {
		t.Fatal("reconnect did not restore the display name and share without pre-filling the password")
	}
	a.removeSMB(id)
	if a.historyAvailable(a.history.entries[0]) {
		t.Fatal("removed share still looks available")
	}
}

func TestSMBSeriesPlaybackFromHistoryAndFailedAutoNext(t *testing.T) {
	const srvID = "fixture-share"
	files := []smb.FileRef{
		{Path: `Example\01.mkv`},
		{Path: `Example\02.mkv`},
		{Path: `Example\03.mkv`},
		{Path: `Movie.mkv`},
	}
	share := &smbMem{dirs: map[string][]smbMemItem{
		"Example": {
			{name: "01.mkv", body: []byte("first")},
			{name: "02.mkv", body: []byte("second")},
		},
		"": {{name: "Movie.mkv", body: []byte("movie")}},
	}}
	a := &app{nav: []routeKind{routeHome}, autoNext: true}
	defer a.close()
	a.smb.path = filepath.Join(t.TempDir(), "smb.json")
	if err := a.saveSMBServers([]savedSMB{{ID: srvID, Address: "192.0.2.12", Share: "Videos"}}); err != nil {
		t.Fatal(err)
	}
	a.storeSMBIndex(srvID, files)
	a.smb = smbUI{path: a.smb.path, dial: func(context.Context, smb.Server) (smb.Session, error) {
		return &smbMemSession{share: share}, nil
	}}
	a.restoreSMB()
	a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) {
		return &unknownSizeMediaPlayer{}, nil
	}

	entry := historyEntry{Kind: historyKindNAS, SiteKey: srvID, VideoID: files[0].Path, Position: 12, Duration: 60}
	a.resume(entry)
	if !a.hasSMBSeries() || a.currentSMBEpisodeIndex() != 0 || a.resumeAt != 12*time.Second ||
		a.smb.activeID != "" || a.smbPlayback.work.Title != "Example" {
		t.Fatalf("resume from home: index=%d at=%s series=%+v", a.currentSMBEpisodeIndex(), a.resumeAt, a.smbPlayback.work)
	}

	a.panelOpen, a.panelTouched, a.panelSkipOpen = true, true, true
	list := a.smbPlayback.list
	oldToken := a.playingSMBToken
	a.playSMBEpisode(1, false)
	if a.currentSMBEpisodeIndex() != 1 || a.playingSMBToken == oldToken || a.resumeAt != 0 ||
		a.smbPlayback.list != list || !a.panelOpen || !a.panelTouched || !a.panelSkipOpen {
		t.Fatalf("switch index=%d at=%s panel=%v status=%q", a.currentSMBEpisodeIndex(), a.resumeAt, a.panelOpen, a.status)
	}

	player := &unknownSizeMediaPlayer{pos: 45 * time.Second, dur: 60 * time.Second}
	a.player = player
	a.playSMBEpisode(2, true)
	if a.player != player || a.currentSMBEpisodeIndex() != 1 || a.autoNextPending ||
		!a.autoNextCanceled || a.smbPlayback.list != list || !a.panelOpen {
		t.Fatalf("failed auto-next: index=%d pending=%v canceled=%v status=%q", a.currentSMBEpisodeIndex(), a.autoNextPending, a.autoNextCanceled, a.status)
	}
	a.recordHistory(player, time.Now().Add(2*time.Second))
	if len(a.history.entries) == 0 || a.history.entries[0].VideoID != files[1].Path || !a.history.entries[0].finished() {
		t.Fatalf("failed auto-next lost completion: %+v", a.history.entries)
	}
	player.pos = 15 * time.Second
	a.recordHistory(player, time.Now().Add(3*time.Second))
	if entry := a.history.entries[0]; entry.Position != 15 || entry.finished() {
		t.Fatalf("seek back did not resume progress recording: %+v", entry)
	}

	entry.Position = entry.Duration
	a.resume(entry)
	if a.currentSMBEpisodeIndex() != 1 || a.resumeAt != 0 {
		t.Fatalf("resume after a completed episode: index=%d at=%s", a.currentSMBEpisodeIndex(), a.resumeAt)
	}
	a.resume(historyEntry{Kind: historyKindNAS, SiteKey: srvID, VideoID: files[3].Path, Name: "Movie"})
	if a.hasSMBSeries() || a.playingSMBPath != files[3].Path {
		t.Fatalf("standalone replay: path=%q series=%v", a.playingSMBPath, a.hasSMBSeries())
	}
}

func TestSMBReconnectScopesIdentityAndRevokesOldPlayback(t *testing.T) {
	for _, tc := range []struct {
		name            string
		edit            func(*mediaServerUI)
		replaceIdentity bool
	}{
		{name: "display name and password", edit: func(m *mediaServerUI) { m.addName, m.addPass = "书房", "updated" }},
		{name: "host", edit: func(m *mediaServerUI) { m.addURL = "192.0.2.20" }, replaceIdentity: true},
		{name: "share", edit: func(m *mediaServerUI) { m.addShare = "Archive" }, replaceIdentity: true},
		{name: "account", edit: func(m *mediaServerUI) { m.addUser = "bob" }, replaceIdentity: true},
		{name: "domain", edit: func(m *mediaServerUI) { m.addDomain = "OTHER" }, replaceIdentity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{}
			t.Cleanup(a.close)
			dir := t.TempDir()
			a.smb.path = filepath.Join(dir, "smb.json")
			a.history.path = filepath.Join(dir, "history.json")
			srv := savedSMB{ID: "fixture-old", Address: "192.0.2.10", Share: "Videos", User: "alice", Domain: "CORP"}
			a.smb.servers = []savedSMB{srv}
			a.smb.dial = func(ctx context.Context, connect smb.Server) (smb.Session, error) {
				return &smbMemSession{share: &smbMem{dirs: map[string][]smbMemItem{
					"": {{name: "Example.mkv", body: []byte("fixture")}},
				}}}, nil
			}
			a.storeSMBIndex(srv.ID, []smb.FileRef{{Path: "Example.mkv"}})
			entry := historyEntry{Kind: historyKindNAS, SiteKey: srv.ID, ConfigURL: srv.server().URL(), VideoID: "Example.mkv", Position: 10}
			legacy := entry
			legacy.SiteKey = historyKindNAS
			a.history.entries = []historyEntry{entry, legacy}
			pxy, err := a.ensureSMBProxy()
			if err != nil {
				t.Fatal(err)
			}
			token, err := pxy.IssueSMBFile(srv.ID, "Example.mkv")
			if err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Timeout: time.Second}
			readStatus := func() int {
				t.Helper()
				response, err := client.Get(pxy.WrapSMB(token))
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				_, _ = io.Copy(io.Discard, response.Body)
				return response.StatusCode
			}
			if got := readStatus(); got != http.StatusOK {
				t.Fatalf("fixture returned %d", got)
			}
			a.openAddSMB(srv.ID)
			tc.edit(&a.media)
			a.submitSMB()
			servers := a.smbServers()
			if a.media.addErr != "" || len(servers) != 1 {
				t.Fatalf("reconnect failed: %q, servers=%d", a.media.addErr, len(servers))
			}
			if (servers[0].ID != srv.ID) != tc.replaceIdentity {
				t.Fatalf("unexpected reconnect identity %q", servers[0].ID)
			}
			if a.smb.activeID != servers[0].ID || !a.smb.haveIndex[servers[0].ID] {
				t.Fatal("newly saved share did not become active and receive its index")
			}
			if a.historyAvailable(entry) == tc.replaceIdentity || len(a.history.entries) != 2 || a.history.entries[0].Position != 10 {
				t.Fatal("history followed a different identity or was lost")
			}
			if tc.replaceIdentity {
				if readStatus() != http.StatusForbidden {
					t.Fatal("old playback token survived replacement")
				}
				if _, err := os.Stat(smbIndexPath(a.smb.path, srv.ID)); !os.IsNotExist(err) || a.smb.haveIndex[srv.ID] {
					t.Fatal("old playback index survived replacement")
				}
				if a.historyAvailable(a.history.entries[1]) {
					t.Fatal("legacy history followed a different identity")
				}
			} else if !a.smb.haveIndex[srv.ID] || readStatus() != http.StatusOK || !a.historyAvailable(legacy) {
				t.Fatal("same-target reconnect discarded history, index or token")
			}
		})
	}
}

func TestSMBReconnectSaveFailureKeepsPreviousShare(t *testing.T) {
	a := &app{}
	t.Cleanup(a.close)
	a.smb.path = t.TempDir() // An atomic file rename cannot replace this directory.
	srv := savedSMB{ID: "fixture-old", Address: "192.0.2.10", Share: "Videos", User: "alice"}
	a.smb.servers = []savedSMB{srv}
	a.smb.activeID = srv.ID
	a.smb.dial = func(context.Context, smb.Server) (smb.Session, error) {
		return &smbMemSession{share: &smbMem{}}, nil
	}
	entry := historyEntry{Kind: historyKindNAS, SiteKey: historyKindNAS, ConfigURL: srv.server().URL(), VideoID: "Example.mkv"}
	a.history.entries = []historyEntry{entry}
	a.openAddSMB(srv.ID)
	a.media.addUser = "bob"
	a.submitSMB()
	if a.media.addErr == "" || !a.media.addOpen {
		t.Fatal("a failed write closed the reconnect form as though it succeeded")
	}
	if found := a.smbServers(); len(found) != 1 || found[0] != srv || a.smb.activeID != srv.ID {
		t.Fatal("failed save changed the saved or active share")
	}
	if len(a.history.entries) != 1 || !a.historyAvailable(a.history.entries[0]) {
		t.Fatal("failed save made existing history unavailable")
	}
}

func TestSMBLegacyHistoryRequiresUniqueEndpoint(t *testing.T) {
	a := &app{}
	t.Cleanup(a.close)
	primary := savedSMB{ID: "first", Address: "nas.example.com", Share: "Videos", User: "alice"}
	secondary := savedSMB{ID: "second", Address: "nas.example.com", Share: "Videos", User: "bob"}
	legacy := historyEntry{Kind: historyKindNAS, SiteKey: historyKindNAS, ConfigURL: "smb://NAS.example.com:445/Videos", VideoID: "Example.mkv"}
	a.smb.servers = []savedSMB{primary}
	if srv, ok := a.smbServerForHistory(legacy); !ok || srv.ID != primary.ID {
		t.Fatal("legacy history did not resolve its unique known endpoint")
	}
	stale := legacy
	stale.SiteKey = "missing"
	if a.historyAvailable(stale) {
		t.Fatal("explicit history fell back to a different ID")
	}
	stale.SiteKey = primary.ID
	stale.NASShare = "Another"
	if a.historyAvailable(stale) {
		t.Fatal("an explicit history ID overrode the recorded share")
	}
	a.smb.servers = append(a.smb.servers, secondary)
	a.history.entries = []historyEntry{legacy}
	if a.historyAvailable(legacy) {
		t.Fatal("legacy history selected one of several accounts")
	}
	a.removeSMB(secondary.ID)
	if len(a.history.entries) != 1 || a.historyAvailable(a.history.entries[0]) {
		t.Fatal("removing one account rebound previously ambiguous history")
	}
}

func TestSMBAddressInput(t *testing.T) {
	for _, tc := range []struct {
		raw, want, errorText string
	}{
		{raw: " files.example.com ", want: "files.example.com"},
		{raw: "192.0.2.10/", want: "192.0.2.10"},
		{raw: "SMB://files.example.com", want: "files.example.com"},
		{raw: "smb://[2001:db8::1]:445/", want: "[2001:db8::1]:445"},
		{raw: "smb://files.example.com/Videos", errorText: "共享名单独填写"},
		{raw: "smb://user@files.example.com", errorText: "请填写主机名"},
	} {
		got, err := normalizeSMBAddress(tc.raw)
		if tc.errorText != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errorText) {
				t.Errorf("normalizeSMBAddress(%q) error = %v, want %q", tc.raw, err, tc.errorText)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("normalizeSMBAddress(%q) = %q, %v, want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestSMBDialogFitsMinimumWindow(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	a := &app{nav: []routeKind{routeHome}}
	defer a.close()
	a.openAddSMB("")
	tt := ui.NewTester(a.view, 640, 420)
	tt.Frame()
	for _, label := range []string{"SMB 地址", "共享名", "用户名", "密码", "显示名称（选填）", "登录域（选填）", "连接"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %s at minimum window size: %v", label, err)
		}
	}
	if !tt.HasText("请填写地址") {
		t.Fatalf("validation feedback missing: %v", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("cancel at minimum window size: %v", err)
	}
}

func TestSMBSidebarNames(t *testing.T) {
	servers := []savedSMB{
		{ID: "a", Address: "192.0.2.10", Share: "Videos"},
		{ID: "b", Address: "192.0.2.11", Share: "Videos"},
		{ID: "c", Address: "192.0.2.10", Share: "Videos", User: "alice"},
	}
	if smbLabel(servers, servers[0]) == smbLabel(servers, servers[1]) {
		t.Fatalf("duplicate shares were not disambiguated: %q %q", smbLabel(servers, servers[0]), smbLabel(servers, servers[1]))
	}
	if !strings.Contains(smbLabel(servers, servers[0]), "192.0.2.10") || !strings.Contains(smbLabel(servers, servers[2]), "alice") {
		t.Fatalf("labels = %q %q", smbLabel(servers, servers[0]), smbLabel(servers, servers[2]))
	}
}

type smbMemSession struct{ share *smbMem }

func (s *smbMemSession) Mount(context.Context, string) (smb.Share, error) { return s.share, nil }
func (s *smbMemSession) Close() error                                     { return nil }

type smbMem struct {
	dirs map[string][]smbMemItem
}

type smbMemItem struct {
	name string
	dir  bool
	body []byte
}

func (s *smbMem) ReadDir(_ context.Context, dir string) ([]os.FileInfo, error) {
	items := s.dirs[smb.Clean(dir)]
	out := make([]os.FileInfo, len(items))
	for i, item := range items {
		out[i] = smbMemInfo{name: item.name, dir: item.dir, size: int64(len(item.body))}
	}
	return out, nil
}

func (s *smbMem) Open(_ context.Context, name string) (smb.ShareFile, error) {
	name = smb.Clean(name)
	for _, item := range s.dirs[smb.Parent(name)] {
		if item.name == smb.Base(name) && !item.dir {
			return &smbMemFile{data: append([]byte(nil), item.body...)}, nil
		}
	}
	return nil, os.ErrNotExist
}

func (s *smbMem) Unmount(context.Context) error { return nil }

type smbMemInfo struct {
	name string
	dir  bool
	size int64
}

func (m smbMemInfo) Name() string { return m.name }
func (m smbMemInfo) Size() int64  { return m.size }
func (m smbMemInfo) Mode() os.FileMode {
	if m.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (m smbMemInfo) ModTime() time.Time { return time.Time{} }
func (m smbMemInfo) IsDir() bool        { return m.dir }
func (m smbMemInfo) Sys() any           { return nil }

type smbMemFile struct {
	data   []byte
	closed bool
}

func (f *smbMemFile) ReadAt(_ context.Context, p []byte, off int64) (int, error) {
	if f.closed {
		return 0, os.ErrClosed
	}
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if int(off)+n >= len(f.data) {
		return n, io.EOF
	}
	return n, nil
}

func (f *smbMemFile) Stat(context.Context) (os.FileInfo, error) {
	return smbMemInfo{size: int64(len(f.data))}, nil
}

func (f *smbMemFile) Close(context.Context) error {
	f.closed = true
	return nil
}
