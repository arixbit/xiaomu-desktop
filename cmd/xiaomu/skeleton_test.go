package main

import (
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo/ui"
)

func TestSkeletonPulseFactorAndColumns(t *testing.T) {
	base := time.Unix(1700000000, 0)
	minSeen, maxSeen := float32(2), float32(-1)
	for step := range 30 {
		f := skeletonPulseFactor(base.Add(time.Duration(step) * 50 * time.Millisecond))
		if f < skeletonPulseMin-0.001 || f > skeletonPulseMax+0.001 {
			t.Fatalf("step %d: pulse factor %v outside [%v, %v]", step, f, skeletonPulseMin, skeletonPulseMax)
		}
		minSeen = min(minSeen, f)
		maxSeen = max(maxSeen, f)
	}
	if maxSeen-minSeen < 0.35 {
		t.Fatalf("pulse factor did not breathe across full period: min=%v max=%v", minSeen, maxSeen)
	}
	// Negative Unix timestamps (zero time.Time) must remain in range.
	if f := skeletonPulseFactor(time.Time{}); f < skeletonPulseMin-0.001 || f > skeletonPulseMax+0.001 {
		t.Fatalf("zero-time pulse factor %v outside [%v, %v]", f, skeletonPulseMin, skeletonPulseMax)
	}

	if got := posterGridSkeletonCols(0, 152, 14); got != 1 {
		t.Fatalf("cols(0) = %d, want 1", got)
	}
	if got := posterGridSkeletonCols(318, 152, 14); got != 2 {
		t.Fatalf("cols(318) = %d, want 2", got)
	}
	if got := posterGridSkeletonCols(870, 152, 14); got != 5 {
		t.Fatalf("cols(870) = %d, want 5", got)
	}
}

func testSkeletonApp() *app {
	doc := &config.Config{
		URL:   "https://example.com/config.json",
		Sites: []config.Site{{Key: "s1", Name: "示例站", Type: 1, Kind: config.KindJSON, API: "https://example.com/api"}},
	}
	a := &app{nav: []routeKind{routeHome}}
	a.library = libraryBrowser{
		root:   doc,
		cached: map[string]*config.Config{doc.URL: doc},
	}
	return a
}

func rectDiffers(a, b image.Image, r ui.Rect) bool {
	if a == nil || b == nil {
		return false
	}
	bounds := a.Bounds()
	x0 := max(bounds.Min.X, int(r.X)+2)
	y0 := max(bounds.Min.Y, int(r.Y)+2)
	x1 := min(bounds.Max.X, int(r.X+r.W)-2)
	y1 := min(bounds.Max.Y, int(r.Y+r.H)-2)
	for y := y0; y < y1; y += 6 {
		for x := x0; x < x1; x += 6 {
			r1, g1, b1, a1 := a.At(x, y).RGBA()
			r2, g2, b2, a2 := b.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				return true
			}
		}
	}
	return false
}

func TestDiscoverySkeletonAntiFlashAndLifecycle(t *testing.T) {
	a := testSkeletonApp()
	defer a.close()
	a.discovery.tab = string(douban.Hot)
	a.discovery.hot.loading = true

	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	waitImg := tt.Image()
	waitRect, ok := tt.Find("正在加载豆瓣榜单…")
	if !ok {
		t.Fatal("loading placeholder region missing during anti-flash grace period")
	}
	if tt.HasText("暂无豆瓣榜单") {
		t.Fatal("empty state shown while discovery list is loading")
	}

	// Fast response arriving before skeletonShowDelay never flashes a skeleton.
	tt.Advance(50 * time.Millisecond)
	if rectDiffers(waitImg, tt.Image(), waitRect) {
		t.Fatal("discovery skeleton painted before skeletonShowDelay elapsed")
	}

	// Once loading exceeds skeletonShowDelay, skeleton grid paints in place.
	tt.Advance(skeletonShowDelay)
	skelRect, ok := tt.Find("正在加载豆瓣榜单…")
	if !ok {
		t.Fatal("discovery skeleton missing after skeletonShowDelay")
	}
	if !rectDiffers(waitImg, tt.Image(), skelRect) {
		t.Fatal("discovery skeleton did not paint card placeholders after delay")
	}

	// When subjects arrive, real cards replace the skeleton and settle cleanly.
	a.discovery.hot.feed = douban.Feed{
		Kind:    douban.Hot,
		Updated: time.Now(),
		Subjects: []douban.Subject{
			{ID: "1", Title: "示例热播", Rating: "8.7"},
		},
	}
	a.discovery.hot.loading = false
	tt.Frame()
	if !tt.HasText("示例热播") {
		t.Fatalf("real discovery card missing after load: %v", tt.Texts())
	}
	if _, stillLoading := tt.Find("正在加载豆瓣榜单…"); stillLoading {
		t.Fatal("discovery skeleton remained after data loaded")
	}
	tt.Advance(300 * time.Millisecond)
	if tt.FramePending() {
		t.Fatal("discovery page kept requesting frames after settling")
	}

	// Manual refresh with existing cards must keep real cards visible.
	a.discovery.hot.loading = true
	tt.Advance(skeletonShowDelay + 50*time.Millisecond)
	if !tt.HasText("示例热播") {
		t.Fatal("refreshing existing discovery list hid loaded cards")
	}
	if _, hasSkel := tt.Find("正在加载豆瓣榜单…"); hasSkel {
		t.Fatal("refreshing existing discovery list replaced cards with skeleton")
	}

	// Failure on an empty tab exits loading cleanly into the empty action state.
	a.discovery.tab = string(douban.Movie)
	a.discovery.movie.loading = true
	tt.Frame()
	tt.Advance(skeletonShowDelay + 50*time.Millisecond)
	if _, ok := tt.Find("正在加载豆瓣榜单…"); !ok {
		t.Fatal("movie tab skeleton missing while loading")
	}
	a.discovery.movie.loading = false
	tt.Frame()
	if !tt.HasText("暂无豆瓣榜单") {
		t.Fatalf("empty state missing after failed discovery load: %v", tt.Texts())
	}
}

func TestMediaLibrarySkeletonAntiFlashAndLifecycle(t *testing.T) {
	a := testSkeletonApp()
	defer a.close()
	a.dispatch = func(fn func()) { fn() }
	a.media.servers = []savedMediaServer{{
		ID:          "srv1",
		Name:        "家庭影音",
		BaseURL:     "https://emby.example.com",
		Product:     string(mediaserver.ProductEmby),
		UserID:      "u1",
		AccessToken: "tok",
	}}
	a.media.activeID = "srv1"
	a.media.stack = []mediaCrumb{{Title: "家庭影音", Sort: mediaserver.SortName}}
	a.nav = []routeKind{routeMedia}

	release := make(chan struct{})
	a.run(jobMediaBrowse, "读取媒体库", func(ctx context.Context) (jobResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return jobResult{}, ctx.Err()
		}
		return jobResult{}, nil
	}, nil)

	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	waitImg := tt.Image()
	waitRect, ok := tt.Find("正在读取媒体库…")
	if !ok {
		t.Fatal("media wait placeholder missing")
	}

	tt.Advance(50 * time.Millisecond)
	if rectDiffers(waitImg, tt.Image(), waitRect) {
		t.Fatal("media skeleton painted before skeletonShowDelay elapsed")
	}

	tt.Advance(skeletonShowDelay)
	skelRect, ok := tt.Find("正在读取媒体库…")
	if !ok {
		t.Fatal("media skeleton missing after skeletonShowDelay")
	}
	if !rectDiffers(waitImg, tt.Image(), skelRect) {
		t.Fatal("media skeleton did not paint card placeholders")
	}

	// Pagination while items already exist must not replace existing cards.
	a.media.items = []mediaserver.Item{{ID: "lib1", Name: "电影库", Folder: true, Type: "CollectionFolder"}}
	tt.Frame()
	if !tt.HasText("电影库") {
		t.Fatalf("loaded media library card missing: %v", tt.Texts())
	}
	if _, hasSkel := tt.Find("正在读取媒体库…"); hasSkel {
		t.Fatal("media skeleton appeared while items were already present")
	}

	close(release)
	a.cancelJob(jobMediaBrowse)
	tt.Advance(300 * time.Millisecond)
	if tt.FramePending() {
		t.Fatal("media library kept requesting frames after load completed")
	}
}

func TestDetailSkeletonPreservesKnownInfoAndLimitsLayoutJump(t *testing.T) {
	a := testSkeletonApp()
	defer a.close()
	a.nav = []routeKind{routeHome, routeDetail}
	a.title = &titlePage{
		name:   "示例影片",
		score:  "8.9",
		failed: map[string]string{},
	}
	a.library.search.running = true
	a.library.search.query = "示例影片"

	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()

	// Known info (title, score, favorite button) renders immediately alongside skeletons.
	if !tt.HasText("示例影片") || !tt.HasText("豆瓣 8.9") || !tt.HasText("加入追剧") {
		t.Fatalf("detail loading view hid already-known info: %v", tt.Texts())
	}
	if _, ok := tt.Find("正在查找来源…"); !ok {
		t.Fatal("detail source chip skeleton missing while searching")
	}
	if _, ok := tt.Find("正在加载选集…"); !ok {
		t.Fatal("detail playback skeleton missing while loading")
	}

	titleBefore, okT := tt.Find("示例影片")
	sourcesBefore, okS := tt.Find("片源")
	if !okT || !okS {
		t.Fatalf("missing detail anchors: title=%v sources=%v", okT, okS)
	}
	if sourcesBefore.Y-titleBefore.Y >= 300 {
		t.Fatalf("detail hero skeleton taller than poster budget: title=%+v sources=%+v", titleBefore, sourcesBefore)
	}

	// Simulate real detail arriving and verify skeletons vanish with minimal header shift.
	entry := library.Entry{Site: a.library.root.Sites[0], Config: a.library.root}
	item := library.Item{Entry: entry, Video: catalog.Video{ID: "v1", Name: "示例影片", Remarks: "更新至20集"}}
	a.library.search.running = false
	a.title.seeds = []library.Item{item}
	a.title.item = item
	a.title.detail = &catalog.Detail{
		Name:    "示例影片",
		Year:    "2026",
		Type:    "科幻",
		Content: "这是一段两行左右的影片简介，用于验证骨架屏切换为真实内容时页面主体位置基本保持稳定。",
		Sources: []catalog.Source{{
			Name: "主线路",
			Episodes: []catalog.Episode{
				{Name: "第1集", ID: "1"},
				{Name: "第2集", ID: "2"},
				{Name: "第3集", ID: "3"},
			},
		}},
	}
	tt.Frame()
	if !tt.HasText("立即播放") || !tt.HasText("2026 · 科幻 · 更新至20集") {
		t.Fatalf("real detail content missing after load: %v", tt.Texts())
	}
	if _, ok := tt.Find("正在加载选集…"); ok {
		t.Fatal("detail playback skeleton remained after detail loaded")
	}
	if _, ok := tt.Find("正在查找来源…"); ok {
		t.Fatal("detail source skeleton remained after search completed")
	}
	sourcesAfter, ok := tt.Find("片源")
	if !ok {
		t.Fatal("sources header missing after detail loaded")
	}
	if jump := absf(sourcesAfter.Y - sourcesBefore.Y); jump > 32 {
		t.Fatalf("sources header shifted too much between skeleton and real detail: before=%.1f after=%.1f (diff=%.1f)",
			sourcesBefore.Y, sourcesAfter.Y, jump)
	}

	// Switching source after detail already loaded must not revert to skeletons.
	a.dispatch = func(fn func()) { fn() }
	a.title.pending = item
	done := make(chan struct{})
	a.run(jobTitle, "读取影片详情", func(ctx context.Context) (jobResult, error) {
		select {
		case <-done:
		case <-ctx.Done():
			return jobResult{}, ctx.Err()
		}
		return jobResult{}, nil
	}, nil)
	tt.Frame()
	if _, ok := tt.Find("正在加载选集…"); ok {
		t.Fatal("switching source on loaded detail reverted to playback skeleton")
	}
	close(done)
	a.cancelJob(jobTitle)

	// When loading stops with no detail and no candidates, skeletons disappear cleanly.
	a.title.detail = nil
	a.title.seeds = nil
	a.title.item = library.Item{}
	tt.Frame()
	if _, ok := tt.Find("正在加载选集…"); ok {
		t.Fatal("detail skeleton stayed visible after load failed with no candidates")
	}
	if !tt.HasText("片库里没有找到《示例影片》。") {
		t.Fatalf("not-found message missing after failed search: %v", tt.Texts())
	}
}

func TestSkeletonHonorsReduceMotionAndPreferences(t *testing.T) {
	dumpDir := os.Getenv("XIAOMU_SKELETON_SNAP_DIR")
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Discovery skeleton under ReduceMotion must stay completely idle.
	t.Run("discovery-reduce-motion", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.discovery.tab = string(douban.Hot)
		a.discovery.hot.loading = true
		tt := ui.NewTester(a.view, 1120, 760)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		tt.Advance(skeletonShowDelay + 300*time.Millisecond)
		if _, ok := tt.Find("正在加载豆瓣榜单…"); !ok {
			t.Fatal("discovery skeleton missing under ReduceMotion")
		}
		if tt.FramePending() {
			t.Fatal("discovery skeleton scheduled animation frames under ReduceMotion")
		}
		if dumpDir != "" {
			saveTestPNG(t, filepath.Join(dumpDir, "discovery-skeleton-rm.png"), tt.Image())
		}
	})

	// 2. Detail skeleton under ReduceMotion, ReduceTransparency, HighContrast & narrow breakpoints.
	for _, tc := range []struct {
		name  string
		w, h  int
		prefs ui.Preferences
	}{
		{"detail-wide-normal", 1120, 760, ui.Preferences{}},
		{"detail-wide-rm", 1120, 760, ui.Preferences{ReduceMotion: true}},
		{"detail-wide-rt-hc", 1120, 760, ui.Preferences{ReduceMotion: true, ReduceTransparency: true, HighContrast: true}},
		{"detail-compact-rm", 640, 420, ui.Preferences{ReduceMotion: true}},
		{"detail-rail-rm", 540, 420, ui.Preferences{ReduceMotion: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testSkeletonApp()
			defer a.close()
			a.nav = []routeKind{routeHome, routeDetail}
			a.title = &titlePage{name: "示例影片", score: "8.8", failed: map[string]string{}}
			a.library.search.running = true
			a.library.search.query = "示例影片"

			tt := ui.NewTester(a.view, tc.w, tc.h)
			tt.SetPreferences(tc.prefs)
			tt.Frame()
			tt.Advance(500 * time.Millisecond) // allow one-shot theme/preference transitions to settle
			pb, ok := tt.Find("正在加载选集…")
			if !ok {
				t.Fatalf("%s: detail playback skeleton missing", tc.name)
			}
			if pb.X+pb.W > float32(tc.w) {
				t.Fatalf("%s: detail playback skeleton overflowed width: %+v (w=%d)", tc.name, pb, tc.w)
			}
			if dumpDir != "" {
				saveTestPNG(t, filepath.Join(dumpDir, tc.name+".png"), tt.Image())
			}
			if tc.prefs.ReduceMotion {
				if tt.FramePending() {
					t.Fatalf("%s: detail skeleton scheduled frames under ReduceMotion", tc.name)
				}
				tt.Advance(time.Second)
				if tt.FramePending() {
					t.Fatalf("%s: detail skeleton kept requesting frames under ReduceMotion", tc.name)
				}
			}
		})
	}

	// 3. Media library skeleton under ReduceMotion + visual dump.
	t.Run("media-reduce-motion", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.dispatch = func(fn func()) { fn() }
		a.media.servers = []savedMediaServer{{ID: "srv1", Name: "家庭影音", BaseURL: "https://emby.example.com"}}
		a.media.activeID = "srv1"
		a.media.stack = []mediaCrumb{
			{Title: "家庭影音", Sort: mediaserver.SortName},
			{ID: "movies", Title: "电影库", Sort: mediaserver.SortName},
		}
		a.nav = []routeKind{routeMedia}
		done := make(chan struct{})
		defer close(done)
		a.run(jobMediaBrowse, "读取媒体库", func(ctx context.Context) (jobResult, error) {
			select {
			case <-done:
			case <-ctx.Done():
				return jobResult{}, ctx.Err()
			}
			return jobResult{}, nil
		}, nil)

		tt := ui.NewTester(a.view, 1120, 760)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		tt.Advance(skeletonShowDelay + 300*time.Millisecond)
		if _, ok := tt.Find("正在读取媒体库…"); !ok {
			t.Fatal("media library skeleton missing under ReduceMotion")
		}
		if tt.FramePending() {
			t.Fatal("media library skeleton scheduled frames under ReduceMotion")
		}
		if dumpDir != "" {
			saveTestPNG(t, filepath.Join(dumpDir, "media-skeleton-rm.png"), tt.Image())
		}
	})

	if dumpDir != "" {
		// Also capture normal dark discovery skeleton snapshot for visual inspection.
		a := testSkeletonApp()
		defer a.close()
		a.discovery.tab = string(douban.Hot)
		a.discovery.hot.loading = true
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		tt.Advance(skeletonShowDelay + 250*time.Millisecond)
		saveTestPNG(t, filepath.Join(dumpDir, "discovery-skeleton-wide.png"), tt.Image())
	}
}

func TestFeedAndSearchSkeletonKeepScanBarAndClearOnFirstResult(t *testing.T) {
	dumpDir := os.Getenv("XIAOMU_SKELETON_SNAP_DIR")
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Home latest updates ("最近更新") 0-result window keeps scanBar + shows skeleton after delay.
	t.Run("feed", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.discovery.tab = "sites"
		a.library.feed.running = true
		a.library.feed.progress = library.Event{Completed: 1, Total: 8}

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		waitImg := tt.Image()
		waitRect, ok := tt.Find("正在汇集影片…")
		if !ok {
			t.Fatal("feed wait placeholder missing")
		}
		if !tt.HasText("停止") {
			t.Fatalf("scanBar stop action missing while feed scanning: %v", tt.Texts())
		}

		tt.Advance(50 * time.Millisecond)
		if rectDiffers(waitImg, tt.Image(), waitRect) {
			t.Fatal("feed skeleton painted before skeletonShowDelay elapsed")
		}

		tt.Advance(skeletonShowDelay)
		skelRect, ok := tt.Find("正在汇集影片…")
		if !ok || !rectDiffers(waitImg, tt.Image(), skelRect) {
			t.Fatal("feed skeleton did not paint after skeletonShowDelay")
		}
		if dumpDir != "" {
			saveTestPNG(t, filepath.Join(dumpDir, "feed-skeleton.png"), tt.Image())
		}

		// First batch arrives: skeleton disappears immediately, real grid renders.
		entry := library.Entry{Site: a.library.root.Sites[0], Config: a.library.root}
		a.library.feed.items = []library.Item{{Entry: entry, Video: catalog.Video{ID: "1", Name: "新更剧集"}}}
		a.library.feed.groups = groupTitles(a.library.feed.items)
		tt.Frame()
		if !tt.HasText("新更剧集") {
			t.Fatalf("feed card missing after results arrived: %v", tt.Texts())
		}
		if _, hasSkel := tt.Find("正在汇集影片…"); hasSkel {
			t.Fatal("feed skeleton remained after items arrived")
		}
		a.library.feed.running = false
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		if tt.FramePending() {
			t.Fatal("feed page kept requesting frames after settling")
		}
	})

	// 2. Cross-site search ("搜索结果") 0-result window.
	t.Run("search", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.nav = []routeKind{routeHome, routeSearch}
		a.library.search.query = "流浪地球"
		a.library.search.running = true
		a.library.search.progress = library.Event{Completed: 2, Total: 12}

		tt := ui.NewTester(a.view, 1120, 760)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		waitImg := tt.Image()
		waitRect, ok := tt.Find("正在搜索影片…")
		if !ok {
			t.Fatal("search wait placeholder missing")
		}
		if !tt.HasText("停止") {
			t.Fatalf("scanBar missing on search view: %v", tt.Texts())
		}

		tt.Advance(50 * time.Millisecond)
		if rectDiffers(waitImg, tt.Image(), waitRect) {
			t.Fatal("search skeleton painted before skeletonShowDelay")
		}

		tt.Advance(skeletonShowDelay + 350*time.Millisecond)
		skelRect, ok := tt.Find("正在搜索影片…")
		if !ok || !rectDiffers(waitImg, tt.Image(), skelRect) {
			t.Fatal("search skeleton did not paint after delay")
		}
		if dumpDir != "" {
			saveTestPNG(t, filepath.Join(dumpDir, "search-skeleton.png"), tt.Image())
		}
		if tt.FramePending() {
			t.Fatal("search skeleton scheduled frames under ReduceMotion")
		}

		// Search finishes with 0 matches: exits skeleton to empty state.
		a.library.search.running = false
		a.library.search.progress.Total = 1
		a.library.search.progress.Completed = 1
		tt.Frame()
		if !tt.HasText("没有找到匹配的影片") {
			t.Fatalf("search empty state missing after 0-result completion: %v", tt.Texts())
		}
		if _, hasSkel := tt.Find("正在搜索影片…"); hasSkel {
			t.Fatal("search skeleton remained after search ended")
		}
	})
}

func TestLiveSkeletonHandlesChannelLoadAndColdRestore(t *testing.T) {
	dumpDir := os.Getenv("XIAOMU_SKELETON_SNAP_DIR")
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Restoring a live configuration and then reading its first channel list.
	t.Run("channels-loading", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		finishJob := skeletonTestDispatch(t, a)
		a.nav = []routeKind{routeLive}
		a.live.url = "https://example.com/live.json"

		done := make(chan struct{})
		a.run(jobLive, "导入直播", func(ctx context.Context) (jobResult, error) {
			select {
			case <-done:
			case <-ctx.Done():
				return jobResult{}, ctx.Err()
			}
			return jobResult{apply: func() {
				channels := []iptv.Channel{{Name: "CCTV-1 综合", Group: "央视", Streams: []iptv.Stream{{URL: "https://example.com/1.m3u8"}}}}
				a.applyLiveImport(a.live.url, []iptv.Source{{Name: "默认直播源", Channels: channels}}, true)
			}}, nil
		}, nil)

		tt := ui.NewTester(a.view, 1120, 760)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		waitImg := tt.Image()
		waitRect, ok := tt.Find("正在加载频道…")
		if !ok {
			t.Fatal("live wait placeholder missing")
		}

		tt.Advance(50 * time.Millisecond)
		if rectDiffers(waitImg, tt.Image(), waitRect) {
			t.Fatal("live skeleton painted before skeletonShowDelay")
		}

		tt.Advance(skeletonShowDelay + 350*time.Millisecond)
		skelRect, ok := tt.Find("正在加载频道…")
		if !ok || !rectDiffers(waitImg, tt.Image(), skelRect) {
			t.Fatal("live skeleton did not paint channel placeholders")
		}
		if dumpDir != "" {
			saveTestPNG(t, filepath.Join(dumpDir, "live-skeleton-wide.png"), tt.Image())
		}
		if tt.FramePending() {
			t.Fatal("live skeleton scheduled frames under ReduceMotion")
		}

		close(done)
		finishJob()
		tt.Frame()
		tt.Advance(110 * time.Millisecond) // Let any exit fade finish before the delay could show a new skeleton.
		top := ui.Rect{X: skelRect.X, Y: skelRect.Y, W: skelRect.W, H: min(72, skelRect.H)}
		if !a.running(jobLive) || !rectDiffers(waitImg, tt.Image(), top) {
			t.Fatal("live skeleton disappeared between config restore and channel load")
		}
		finishJob()
		tt.Frame()
		if !tt.HasText("CCTV-1 综合") {
			t.Fatalf("live channel missing after load: %v", tt.Texts())
		}
		groupRect, ok := tt.Find("全部频道")
		if !ok || groupRect.Y < skelRect.Y-2 || groupRect.Y > skelRect.Y+2 {
			t.Fatalf("live group sidebar starts at %v, want Y near skeleton Y=%v", groupRect, skelRect.Y)
		}
		if _, hasSkel := tt.Find("正在加载频道…"); hasSkel {
			t.Fatal("live skeleton remained after channels loaded")
		}
		tt.Advance(400 * time.Millisecond)
		if tt.FramePending() {
			t.Fatal("live page kept requesting frames after settling")
		}
	})

	// 2. Cold start restoring standalone live URL with no disk cache must not flash empty add-live state.
	t.Run("cold-restore-no-flash", func(t *testing.T) {
		a := &app{nav: []routeKind{routeLive}}
		defer a.close()
		finishJob := skeletonTestDispatch(t, a)
		a.live.url = "https://example.com/channels.m3u"

		done := make(chan struct{})
		a.run(jobLive, "导入直播", func(ctx context.Context) (jobResult, error) {
			select {
			case <-done:
			case <-ctx.Done():
				return jobResult{}, ctx.Err()
			}
			return jobResult{}, errors.New("频道表暂不可用")
		}, nil)

		tt := ui.NewTester(a.view, 540, 420)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		if tt.HasText("添加直播源，开始看电视") {
			t.Fatal("flashed empty add-live state while restoring saved live URL")
		}
		tt.Advance(skeletonShowDelay + 350*time.Millisecond)
		skel, ok := tt.Find("正在加载频道…")
		if !ok {
			t.Fatal("cold live restore skeleton missing")
		}
		if skel.X+skel.W > 540 {
			t.Fatalf("narrow live skeleton overflowed window: %+v", skel)
		}
		if tt.FramePending() {
			t.Fatal("narrow live skeleton scheduled frames under ReduceMotion")
		}

		// A failed restore falls back to empty add-live guidance.
		close(done)
		finishJob()
		tt.Frame()
		if !tt.HasText("添加直播源，开始看电视") {
			t.Fatalf("empty live guidance missing after failed restore: %v", tt.Texts())
		}
	})
}

func TestHomeColdStartRestoreSkeletonPreventsWelcomeFlash(t *testing.T) {
	dumpDir := os.Getenv("XIAOMU_SKELETON_SNAP_DIR")
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Cold start without history/favorites restores saved config URL without flashing welcomeView.
	t.Run("no-history", func(t *testing.T) {
		a := &app{nav: []routeKind{routeHome}}
		defer a.close()
		finishJob := skeletonTestDispatch(t, a)
		a.browser.configURL = "https://example.com/config.json"

		done := make(chan struct{})
		a.run(jobConfig, "加载配置", func(ctx context.Context) (jobResult, error) {
			select {
			case <-done:
			case <-ctx.Done():
				return jobResult{}, ctx.Err()
			}
			return jobResult{}, errors.New("配置暂不可用")
		}, nil)

		tt := ui.NewTester(a.view, 1120, 760)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		if tt.HasText("开始播放") {
			t.Fatal("flashed welcomeView while restoring saved config")
		}
		if _, ok := tt.Find("正在恢复片源…"); !ok {
			t.Fatal("home restore skeleton missing during cold config restore")
		}
		tt.Advance(400 * time.Millisecond)
		if dumpDir != "" {
			saveTestPNG(t, filepath.Join(dumpDir, "home-restore-skeleton.png"), tt.Image())
		}
		if tt.FramePending() {
			t.Fatal("home restore skeleton scheduled frames under ReduceMotion")
		}

		// Opening the import dialog must not suppress welcome under the dialog.
		a.browser.importOpen = true
		tt.Frame()
		if _, ok := tt.Find("正在恢复片源…"); ok {
			t.Fatal("home restore skeleton remained while import dialog was open")
		}
		a.browser.importOpen = false

		// Once restore stops without a loaded root, welcomeView returns cleanly.
		close(done)
		finishJob()
		tt.Frame()
		if !tt.HasText("开始播放") {
			t.Fatalf("welcomeView missing after failed cold restore: %v", tt.Texts())
		}
	})

	// 2. Cold start with local watch history keeps Continue Watching visible and replaces the add-source card.
	t.Run("with-history", func(t *testing.T) {
		a := &app{nav: []routeKind{routeHome}}
		defer a.close()
		finishJob := skeletonTestDispatch(t, a)
		a.browser.configURL = "https://example.com/config.json"
		a.history.note(historyEntry{Name: "在看剧集", Episode: "第2集", Position: 120, Duration: 2400, Updated: time.Now()})

		a.run(jobConfig, "加载配置", func(ctx context.Context) (jobResult, error) {
			<-ctx.Done()
			return jobResult{}, ctx.Err()
		}, nil)

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if !tt.HasText("继续观看") || !tt.HasText("在看剧集") {
			t.Fatalf("continue watching section hidden during cold restore: %v", tt.Texts())
		}
		if tt.HasText("添加片源，继续观看") {
			t.Fatal("flashed add-source card while restoring saved config")
		}
		if _, ok := tt.Find("正在恢复片源…"); !ok {
			t.Fatal("restore skeleton missing below continue watching")
		}
		a.cancelJob(jobConfig)
		finishJob()
	})
}

func skeletonTestDispatch(t *testing.T, a *app) func() {
	t.Helper()
	updates := make(chan func(), 4)
	a.dispatch = func(fn func()) { updates <- fn }
	return func() {
		t.Helper()
		select {
		case finish := <-updates:
			finish()
		case <-time.After(3 * time.Second):
			t.Fatal("job callback did not arrive")
		}
	}
}

type stubSiteSession struct {
	gate <-chan struct{}
	page catalog.Page
	err  error
}

func (stubSiteSession) Home(context.Context) (catalog.Page, error) {
	return catalog.Page{}, nil
}
func (s stubSiteSession) Category(ctx context.Context, _ string, _ int) (catalog.Page, error) {
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return catalog.Page{}, ctx.Err()
		}
	}
	return s.page, s.err
}
func (stubSiteSession) Search(context.Context, string, int) (catalog.Page, error) {
	return catalog.Page{}, nil
}
func (stubSiteSession) Detail(context.Context, string) (catalog.Detail, error) {
	return catalog.Detail{}, nil
}
func (stubSiteSession) Play(context.Context, string, catalog.Episode) (catalog.Playback, error) {
	return catalog.Playback{}, nil
}
func (stubSiteSession) Close() {}

func TestSiteOpenPushesImmediatelyWithSkeletonAndRecoversOnFailure(t *testing.T) {
	dumpDir := os.Getenv("XIAOMU_SKELETON_SNAP_DIR")
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	a := testSkeletonApp()
	defer a.close()
	finishSiteJob := skeletonTestDispatch(t, a)
	a.nav = []routeKind{routeSources}
	// Use an unreachable reserved host with a buffered dispatch so openSite's
	// push-before-fetch and failure recovery are exercised end-to-end offline.
	a.library.root.Sites[0].API = "http://127.0.0.1:1/api"
	a.library.documents = []libraryDocument{{doc: a.library.root, open: true}}

	tt := ui.NewTester(a.view, 1120, 760)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if err := tt.Click("示例站"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeSite || !a.running(jobSite) {
		t.Fatalf("site click did not push routeSite immediately: route=%v running=%v", a.route(), a.running(jobSite))
	}
	if !tt.HasText("示例站") {
		t.Fatalf("site route did not show title immediately: texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("正在读取站点影片…"); !ok {
		t.Fatal("site open skeleton missing on initial push")
	}
	tt.Advance(450 * time.Millisecond)
	if dumpDir != "" {
		saveTestPNG(t, filepath.Join(dumpDir, "site-open-skeleton.png"), tt.Image())
	}
	if tt.FramePending() {
		t.Fatal("site open skeleton scheduled frames under ReduceMotion")
	}

	// Deliver the failed openSite callback and verify actionable retry state.
	finishSiteJob()
	tt.Frame()
	if _, ok := tt.Find("正在读取站点影片…"); ok {
		t.Fatal("site skeleton remained after open failed")
	}
	if !tt.HasText("站点暂时无法读取") || !tt.HasText("重试") {
		t.Fatalf("site failure state missing retry action: %v", tt.Texts())
	}

	// Category switch clears stale cards, updates active tab immediately, and honors anti-flash delay.
	catGate := make(chan struct{})
	a.browser.siteErr = ""
	a.browser.session = stubSiteSession{
		gate: catGate,
		err:  errors.New("分类暂不可用"),
	}
	a.browser.categories = []catalog.Category{{ID: "1", Name: "电影"}, {ID: "2", Name: "剧集"}}
	a.browser.category = "1"
	a.browser.page = 1
	a.browser.results = catalog.Page{Videos: []catalog.Video{{ID: "v1", Name: "旧分类影片"}}}
	tt.Frame()
	tt.Advance(200 * time.Millisecond) // allow previous open-skeleton exit fade to finish
	if !tt.HasText("旧分类影片") {
		t.Fatalf("initial category card missing: %v", tt.Texts())
	}

	if err := tt.Click("剧集"); err != nil {
		t.Fatalf("click category tab 剧集: %v", err)
	}
	if a.browser.category != "2" || !a.running(jobSite) {
		t.Fatalf("category switch did not start cleanly: cat=%q running=%v", a.browser.category, a.running(jobSite))
	}
	waitImg := tt.Image()
	waitRect, ok := tt.Find("正在读取影片…")
	if !ok {
		t.Fatal("category switch wait placeholder missing")
	}
	if tt.HasText("旧分类影片") {
		t.Fatal("stale videos remained after switching category")
	}
	// Compare the upper grid band (above the bottom-right status toast overlay)
	// to verify the skeleton itself does not paint before skeletonShowDelay.
	upperBand := ui.Rect{X: waitRect.X, Y: waitRect.Y, W: waitRect.W, H: min(waitRect.H, 240)}
	tt.Advance(50 * time.Millisecond)
	if rectDiffers(waitImg, tt.Image(), upperBand) {
		t.Fatal("category switch skeleton painted before skeletonShowDelay")
	}
	tt.Advance(skeletonShowDelay + 350*time.Millisecond)
	skelRect, ok := tt.Find("正在读取影片…")
	if !ok || !rectDiffers(waitImg, tt.Image(), ui.Rect{X: skelRect.X, Y: skelRect.Y, W: skelRect.W, H: min(skelRect.H, 240)}) {
		t.Fatal("category switch skeleton did not paint after delay")
	}
	if tt.FramePending() {
		t.Fatal("category switch skeleton scheduled frames under ReduceMotion")
	}

	close(catGate)
	finishSiteJob()
	tt.Frame()
	for attempt := range 2 {
		if !tt.HasText("站点暂时无法读取") || !tt.HasText("重试") {
			t.Fatalf("category failure %d lost inline retry: %v", attempt+1, tt.Texts())
		}
		if attempt == 0 {
			if err := tt.Click("重试"); err != nil {
				t.Fatal(err)
			}
			finishSiteJob()
			tt.Frame()
		}
	}

	a.browser.session = stubSiteSession{page: catalog.Page{Videos: []catalog.Video{{ID: "v2", Name: "新分类剧集"}}}}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	finishSiteJob()
	tt.Frame()
	if !tt.HasText("新分类剧集") || tt.HasText("重试") || a.browser.category != "2" || a.browser.page != 1 {
		t.Fatalf("successful retry did not replace loading state: %v", tt.Texts())
	}

	a.browser.session = stubSiteSession{gate: make(chan struct{})}
	if err := tt.Click("电影"); err != nil {
		t.Fatal(err)
	}
	a.cancelJobs()
	finishSiteJob()
	tt.Frame()
	if !tt.HasText("影片尚未加载") || !tt.HasText("重试") || a.browser.category != "1" {
		t.Fatalf("canceled category load lost its retry: %v", tt.Texts())
	}
}
