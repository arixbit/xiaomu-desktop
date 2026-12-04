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
	a.media.addKind = addKindSMB
	tt.Frame()
	if !tt.HasText("共享名") || !tt.HasText("域") || tt.HasText("服务器地址") {
		t.Fatalf("SMB fields missing: %v", tt.Texts())
	}
	typeField := func(label, text string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %s: %v texts=%v", label, err, tt.Texts())
		}
		tt.Type(text)
	}
	typeField("地址", "192.0.2.10")
	typeField("共享名", "Videos")
	typeField("用户名", "alice")
	typeField("密码", "secret-pass")
	typeField("域", "CORP")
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
	a.removeSMB(id)
	if a.historyAvailable(a.history.entries[0]) {
		t.Fatal("removed share still looks available")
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
