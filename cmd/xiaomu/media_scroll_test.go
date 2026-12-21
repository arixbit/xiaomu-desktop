package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo/ui"
)

func TestPrivateMediaLibraryLoadsMoreOnScroll(t *testing.T) {
	// The server caps the page size and returns one entry without an ID.
	// Neither the displayed item count nor the requested limit is its stride.
	const pageSize, total = 37, 88
	var movieRequests, secondPageRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/viewer/Views":
			io.WriteString(w, `{"Items":[{"Name":"动画电影","Id":"movies","Type":"CollectionFolder"},{"Name":"短片","Id":"shorts","Type":"CollectionFolder"}]}`)
		case "/Users/viewer/Items":
			q := r.URL.Query()
			start, err := strconv.Atoi(q.Get("StartIndex"))
			if err != nil || start < 0 || q.Get("Limit") != strconv.Itoa(mediaPageSize) {
				t.Errorf("invalid page query: %v", q)
				http.Error(w, "invalid query", http.StatusBadRequest)
				return
			}
			if q.Get("ParentId") == "shorts" && start < 3 {
				fmt.Fprintf(w, `{"TotalRecordCount":3,"Items":[{"Id":"%s","Type":"Movie","Name":"短片 %d"}]}`, []string{"", "short-1", "short-2"}[start], start)
				return
			}
			movieRequests.Add(1)
			if q.Get("ParentId") != "movies" || start%pageSize != 0 || start >= total {
				t.Errorf("unexpected movie page: %v", q)
				http.Error(w, "unexpected page", http.StatusBadRequest)
				return
			}
			if start == pageSize && secondPageRequests.Add(1) == 1 {
				http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
				return
			}
			items := make([]map[string]string, 0, pageSize)
			for i := start; i < min(start+pageSize, total); i++ {
				id := strconv.Itoa(i)
				if i == 1 {
					id = ""
				}
				items = append(items, map[string]string{"Id": id, "Type": "Movie", "Name": fmt.Sprintf("影片 %02d", i)})
			}
			json.NewEncoder(w).Encode(map[string]any{"TotalRecordCount": total, "Items": items})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	a := &app{}
	defer a.close()
	a.library.root = &config.Config{URL: "https://example.com/fixture-config"}
	a.media.servers = []savedMediaServer{{ID: "home", Name: "家庭影院", BaseURL: server.URL, Product: string(mediaserver.ProductEmby), UserID: "viewer", AccessToken: "fixture"}}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, page shows %v", label, err, tt.Texts())
		}
		tt.Frame()
	}
	checkMovies := func(want int, requests int32) {
		t.Helper()
		if len(a.media.items) != want || movieRequests.Load() != requests {
			t.Fatalf("got %d movies after %d requests, want %d after %d requests; scroll=%v/%v", len(a.media.items), movieRequests.Load(), want, requests, a.media.scroll.Y, a.media.scroll.MaxY)
		}
		for i, item := range a.media.items {
			id := i
			if i >= 1 {
				id++
			}
			if item.ID != strconv.Itoa(id) {
				t.Fatalf("movie %d should have ID %d, got %q", i, id, item.ID)
			}
		}
	}
	click("家庭影院")
	click("进入 动画电影")
	checkMovies(pageSize-1, 1)
	if tt.HasText("上一页") || tt.HasText("下一页") {
		t.Fatal("manual paging buttons are still visible")
	}
	first, ok := tt.Find("播放 影片 00")
	if !ok || a.media.scroll.MaxY < 600 {
		t.Fatalf("fixture should span multiple screens; first=%+v, maxY=%v", first, a.media.scroll.MaxY)
	}
	scroll := func(dy float32) {
		tt.Scroll(first.X+first.W/2, first.Y+first.H/2, 0, dy)
		tt.Frame()
	}
	scroll(a.media.scroll.MaxY - 190)
	checkMovies(pageSize-1, 1)
	scroll(500)
	checkMovies(pageSize-1, 2)
	if !tt.HasText("重试") {
		t.Fatalf("failed page should offer a retry: %v", tt.Texts())
	}
	before := a.media.scroll.Y
	click("重试")
	checkMovies(2*pageSize-1, 3)
	if delta := a.media.scroll.Y - before; delta < -1 || delta > 1 {
		t.Fatalf("appending moved the scroll position from %v to %v", before, a.media.scroll.Y)
	}
	scroll(a.media.scroll.MaxY)
	checkMovies(total-1, 4)
	scroll(a.media.scroll.MaxY)
	scroll(500)
	checkMovies(total-1, 4)
	if !tt.HasText("影片 87") || tt.HasText("加载更多…") || tt.HasText("重试") {
		t.Fatalf("reaching the end should show the last movie: %v", tt.Texts())
	}

	// Hold a completed request's UI update until another directory opens on
	// the same server. This also checks that short pages fill the viewport.
	click("返回到 家庭影院")
	click("进入 动画电影")
	checkMovies(pageSize-1, 5)
	updates := make(chan func(), 1)
	a.dispatch = func(update func()) { updates <- update }
	scroll(a.media.scroll.MaxY)
	var finish func()
	select {
	case finish = <-updates:
	case <-time.After(3 * time.Second):
		t.Fatal("scrolling to the bottom did not request another page")
	}
	checkMovies(pageSize-1, 6)
	if !tt.HasText("加载更多…") {
		t.Fatalf("missing loading status: %v", tt.Texts())
	}
	scroll(500)
	checkMovies(pageSize-1, 6)
	a.dispatch = nil
	click("返回到 家庭影院")
	click("进入 短片")
	finish()
	for range 5 {
		tt.Frame()
	}
	if a.media.scroll.Y != 0 || len(a.media.items) != 2 || !tt.HasText("短片 1") || !tt.HasText("短片 2") || tt.HasText("影片 37") {
		t.Fatalf("new directory should start at the top and show only its own pages: %v", tt.Texts())
	}
}
