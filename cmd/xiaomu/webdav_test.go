package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/arixbit/xiaomu-desktop/internal/webdav"
	"github.com/egoist/mygo/ui"
)

func TestWebDAVSourceManagement(t *testing.T) {
	a := &app{nav: []routeKind{routeSources}, sourcesTab: 2}
	defer a.close()
	tester := ui.NewTester(a.view, 640, 420)
	tester.Frame()
	for _, kind := range []string{"WebDAV", "OpenList"} {
		if err := tester.Click("添加服务器"); err != nil {
			t.Fatal(err)
		}
		if err := tester.Click(kind); err != nil {
			t.Fatal(err)
		}
		for _, label := range []string{"服务器地址", "用户名", "密码", "连接"} {
			if err := tester.Click(label); err != nil {
				t.Fatalf("%s form: %v", kind, err)
			}
		}
		if a.media.addErr == "" {
			t.Fatalf("%s form accepted an empty server address", kind)
		}
		if err := tester.Click("取消"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebDAVBrowseIndexAndPlayback(t *testing.T) {
	const (
		user = "fixture-user"
		pass = "fixture-password"
		body = "0123456789"
	)
	prop := func(href, resource string) string {
		return fmt.Sprintf("<response><href>%s</href><propstat><status>HTTP/1.1 200 OK</status><prop><resourcetype>%s</resourcetype><getcontentlength>10</getcontentlength></prop></propstat></response>", href, resource)
	}
	var folderReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, password, _ := r.BasicAuth()
		if name != user || password != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/dav/":
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprint(w, `<multistatus xmlns="DAV:">`+prop("/dav/", "<collection/>")+prop("/dav/Movies/", "<collection/>")+prop("/dav/Ignore.txt", "")+"</multistatus>")
		case r.Method == "PROPFIND" && r.URL.Path == "/dav/Movies/":
			folderReads.Add(1)
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprint(w, `<multistatus xmlns="DAV:">`+prop("/dav/Movies/", "<collection/>")+prop("/dav/Movies/Example%20Film.mp4", "")+"</multistatus>")
		case r.Method == http.MethodGet && r.URL.Path == "/dav/Movies/Example Film.mp4":
			http.ServeContent(w, r, "Example Film.mp4", time.Time{}, strings.NewReader(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var opened string
	a := &app{nav: []routeKind{routeSources}, sourcesTab: 2}
	defer a.close()
	a.webdav.path = filepath.Join(t.TempDir(), "webdav.json")
	a.openMPV = func(raw string, _ mpvplayer.OpenOptions) (mediaPlayer, error) {
		opened = raw
		return &unknownSizeMediaPlayer{}, nil
	}
	a.openAddWebDAV("")
	a.media.addURL, a.media.addUser, a.media.addPass = "“"+srv.URL+"/dav”", user, pass
	a.submitFileServer()
	if a.media.addErr != "" || a.route() != routeWebDAV || len(a.webdav.servers) != 1 || a.media.addPass != "" {
		t.Fatalf("connect failed: route=%d error=%s", a.route(), a.media.addErr)
	}
	if entries := a.webdav.entries; len(entries) != 1 || entries[0].Path != "Movies" || !entries[0].IsDir {
		t.Fatalf("root entries = %+v", entries)
	}
	if folderReads.Load() != 0 || len(a.webdav.indexes) != 0 {
		t.Fatal("connecting must not start a recursive scan")
	}
	tester := ui.NewTester(a.view, 640, 420)
	tester.Frame()
	if err := tester.Click("Movies 文件夹"); err != nil {
		t.Fatal(err)
	}
	if entries := a.webdav.entries; len(entries) != 1 || entries[0].Name != "Example Film.mp4" {
		t.Fatalf("folder entries = %+v", entries)
	}
	if err := tester.Click("扫描此目录"); err != nil {
		t.Fatal(err)
	}
	if got := a.webdav.indexes[a.webdav.active.ID]; got.Root != "Movies" || len(got.Files) != 1 {
		t.Fatalf("directory scan = %+v, want one movie under Movies", got)
	}
	a.webdav.query = "eXample"
	tester.Frame()
	if err := tester.Click("搜索"); err != nil {
		t.Fatal(err)
	}
	if matches := a.webdav.matches; len(matches) != 1 || matches[0].Path != "Movies/Example Film.mp4" {
		t.Fatalf("matches = %+v", matches)
	}
	if err := tester.Click("Example Film.mp4 Movies"); err != nil {
		t.Fatal(err)
	}
	local, err := url.Parse(opened)
	if err != nil || local.Path != "/webdav" || len(local.Query()) != 1 || local.Query().Get("token") == "" || strings.Contains(opened, pass) {
		t.Fatal("player did not receive a token-only URL")
	}
	for _, part := range []struct{ request, want string }{{"bytes=0-2", "012"}, {"bytes=7-", "789"}, {"bytes=1-3", "123"}} {
		req, err := http.NewRequest(http.MethodGet, opened, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", part.request)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusPartialContent || string(got) != part.want {
			t.Fatalf("%s: status=%d body=%q err=%v", part.request, resp.StatusCode, got, err)
		}
	}

	if info, err := os.Stat(a.webdav.path); err != nil || (!windowsOS && info.Mode().Perm()&0o077 != 0) {
		t.Fatalf("credential file mode or read failure: %v, %v", info, err)
	}
	index, err := os.ReadFile(a.webDAVIndexPath(a.webdav.active.ID))
	if err != nil || strings.Contains(string(index), pass) || strings.Contains(string(index), user) {
		t.Fatal("index missing or contains credentials")
	}
	restored := &app{nav: []routeKind{routeSources}}
	defer restored.close()
	restored.webdav.path = a.webdav.path
	restored.restoreWebDAV()
	if len(restored.webdav.servers) != 1 {
		t.Fatal("saved server could not be restored")
	}
	restored.openWebDAV(restored.webdav.servers[0])
	restored.webdav.query = "film"
	restored.searchWebDAV()
	if len(restored.webdav.matches) != 1 {
		t.Fatal("saved index could not be searched")
	}
	a.removeWebDAV(a.webdav.active)
	if a.player != nil || a.route() != routeSources || len(a.webdav.servers) != 0 {
		t.Fatal("removing the active server must close playback and directory")
	}
	resp, err := http.Get(opened)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("closed playback token status = %d", resp.StatusCode)
	}

}

func TestWebDAVScanLimit(t *testing.T) {
	list := func(_ context.Context, dir string) ([]webdav.Entry, error) {
		switch dir {
		case "":
			return []webdav.Entry{{Name: "subdir", Path: "subdir", IsDir: true}, {Name: "Third.mp4", Path: "Third.mp4"}}, nil
		case "subdir":
			return []webdav.Entry{{Name: "First.mp4", Path: "subdir/First.mp4"}, {Name: "Second.mp4", Path: "subdir/Second.mp4"}}, nil
		default:
			t.Fatalf("unexpected scan path %q", dir)
			return nil, nil
		}
	}
	index, err := scanWebDAV(t.Context(), "", list, 2, func(int, int) {})
	if err != nil || !index.Truncated || len(index.Files) != 2 || index.Files[1].Path != "subdir/Second.mp4" {
		t.Fatalf("limited index = %+v, err = %v", index, err)
	}
}

func TestWebDAVScanSkipsFailedChildren(t *testing.T) {
	list := func(_ context.Context, dir string) ([]webdav.Entry, error) {
		switch dir {
		case "Library":
			return []webdav.Entry{
				{Name: "offline", Path: "Library/offline", IsDir: true},
				{Name: "slow", Path: "Library/slow", IsDir: true},
				{Name: "Example.mp4", Path: "Library/Example.mp4"},
			}, nil
		case "Library/offline":
			return nil, errors.New("HTTP 502")
		case "Library/slow":
			return nil, context.DeadlineExceeded
		default:
			t.Fatalf("unexpected listing of %q", dir)
			return nil, nil
		}
	}
	var dirs, videos int
	index, err := scanWebDAV(t.Context(), "Library", list, 50, func(d, v int) {
		dirs, videos = d, v
	})
	if err != nil || index.Skipped != 2 || len(index.Files) != 1 || dirs != 3 || videos != 1 {
		t.Fatalf("partial scan = %+v; dirs=%d videos=%d err=%v", index, dirs, videos, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	index, err = scanWebDAV(ctx, "Library", list, 50, func(_, _ int) { cancel() })
	if !errors.Is(err, context.Canceled) || len(index.Files) != 0 {
		t.Fatalf("canceled scan = %+v, err=%v", index, err)
	}
}
