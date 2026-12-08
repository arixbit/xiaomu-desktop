package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestOpenListSourcesFormBrowseSearchAndPlayback(t *testing.T) {
	const video = "0123456789abcdefghij"
	var rootReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/files/video.mp4" {
			if r.Header.Get("Referer") != "https://media.example.com/" || r.UserAgent() != "test-media-player" ||
				r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			http.ServeContent(w, r, "video.mp4", time.Time{}, strings.NewReader(video))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/login":
			_, _ = fmt.Fprint(w, `{"code":200,"data":{"token":"fixture-token"}}`)
		case "/api/me":
			_, _ = fmt.Fprint(w, `{"code":200,"data":{"base_path":"/"}}`)
		case "/api/fs/list":
			var req struct {
				Path string
				Page int
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Path == "/" {
				rootReads.Add(1)
				if req.Page == 1 {
					_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":41,"content":[{"name":"poster.png"}]}}`)
				} else {
					_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":41,"content":[{"name":"影片","is_dir":true}]}}`)
				}
			} else if req.Path == "/影片" {
				_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":1,"content":[{"name":"示例.mp4"}]}}`)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api/fs/search":
			_, _ = fmt.Fprint(w, `{"code":200,"data":{"total":1,"content":[{"name":"示例.mp4","parent":"/影片"}]}}`)
		case "/api/fs/get":
			_, _ = fmt.Fprintf(w, `{"code":200,"data":{"name":"示例.mp4","raw_url":"http://%s/files/video.mp4","size":%d,"header":"# 目录说明","headers":{"referer":"https://media.example.com/","user-agent":["test-media-player"],"authorization":"fixture-token","cookie":"opaque=session"}}}`, r.Host, len(video))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var playerURL string
	a := &app{
		nav:        []routeKind{routeSources},
		sourcesTab: 2,
		openList:   openListUI{store: filepath.Join(t.TempDir(), "openlist.json")},
		open: func(target string) (*ui.VideoPlayer, error) {
			playerURL = target
			return ui.NewVideoPlayer(&stillVideo{})
		},
	}
	defer a.close()
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("添加服务器"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("OpenList"); err != nil {
		t.Fatal(err)
	}
	a.media.addURL, a.media.addUser, a.media.addPass = srv.URL, "fixture-viewer", "fixture-password"
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeOpenList || a.openList.session == nil || a.media.addPass != "" {
		t.Fatalf("connection did not open the library: route=%v, status=%s", a.route(), a.status)
	}
	info, err := os.Stat(a.openList.store)
	if err != nil {
		t.Fatal(err)
	}
	if !windowsOS && info.Mode().Perm()&0o077 != 0 {
		t.Errorf("OpenList credentials are readable by other users: %s", info.Mode())
	}
	restored := &app{openList: openListUI{store: a.openList.store}}
	restored.restoreOpenList()
	if len(restored.openList.servers) != 1 || restored.openList.servers[0] != a.openList.servers[0] {
		t.Fatal("local OpenList server did not restore")
	}
	tt.Frame()
	if !tt.HasText("本页的非视频文件已隐藏，后面还有条目") || rootReads.Load() != 1 {
		t.Fatalf("filtered first page = %v, requests = %d", tt.Texts(), rootReads.Load())
	}
	if err := tt.Click("继续查看"); err != nil {
		t.Fatal(err)
	}
	if rootReads.Load() != 2 {
		t.Fatalf("continue made %d root reads, want 2 total", rootReads.Load())
	}
	if err := tt.Click("影片  文件夹"); err != nil {
		t.Fatal(err)
	}
	if len(a.openList.results.Videos) != 1 || a.openList.results.Videos[0].Name != "示例" {
		t.Fatalf("nested folder did not load: %+v", a.openList.results)
	}
	a.openList.queryText = "示例"
	if err := tt.Click("搜索"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("示例  视频"); err != nil {
		t.Fatal(err)
	}
	if a.player == nil || !a.playingDirect || a.playingName != "示例" || playerURL == "" {
		t.Fatal("OpenList search result did not start playback")
	}
	if strings.Contains(playerURL, "fixture-password") || strings.Contains(playerURL, "fixture-token") {
		t.Fatal("OpenList player received credentials")
	}
	for _, tc := range []struct{ request, body string }{
		{"bytes=0-3", "0123"},
		{"bytes=14-18", "efghi"},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, playerURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", tc.request)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent || string(body) != tc.body || readErr != nil {
			t.Fatalf("range %s returned %d %q, %v", tc.request, resp.StatusCode, body, readErr)
		}
	}
	a.removeOpenList(a.openList.server.ID)
	if a.player != nil || a.proxySession != "" || a.openList.session != nil ||
		len(a.openList.servers) != 0 || a.route() != routeSources || !strings.Contains(a.toast.msg, "已移除") {
		t.Fatalf("removal did not clear playback and browsing or report success: route=%v, status=%s", a.route(), a.status)
	}
}

func TestOpenListKeepsInvalidServerStore(t *testing.T) {
	store := filepath.Join(t.TempDir(), "openlist.json")
	const original = "invalid profile"
	if err := os.WriteFile(store, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &app{openList: openListUI{store: store}}
	a.restoreOpenList()
	a.closeOpenList()
	if err := a.saveOpenList([]openListServer{{ID: "fixture", Address: "https://example.com"}}); err == nil {
		t.Fatal("save succeeded after a failed read")
	}
	data, err := os.ReadFile(store)
	if err != nil || string(data) != original {
		t.Fatalf("invalid profile changed after save: %q, %v", data, err)
	}
}
