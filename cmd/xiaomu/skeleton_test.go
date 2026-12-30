package main

import (
	"context"
	"errors"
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
	t.Parallel()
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

func TestDiscoveryAndFeedSkeletonLifecycle(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	t.Run("discovery", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.discovery.tab = string(douban.Hot)
		a.discovery.hot.loading = true

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("正在加载豆瓣榜单…"); !ok {
			t.Fatal("loading placeholder missing")
		}
		if tt.HasText("暂无豆瓣榜单") {
			t.Fatal("empty state shown while discovery list is loading")
		}
		tt.Advance(skeletonShowDelay)
		if _, ok := tt.Find("正在加载豆瓣榜单…"); !ok {
			t.Fatal("discovery skeleton missing after skeletonShowDelay")
		}

		a.discovery.hot.feed = douban.Feed{
			Kind:     douban.Hot,
			Updated:  time.Now(),
			Subjects: []douban.Subject{{ID: "1", Title: "示例热播", Rating: "8.7"}},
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

		// Manual refresh with existing cards keeps real cards visible.
		a.discovery.hot.loading = true
		tt.Advance(skeletonShowDelay + 50*time.Millisecond)
		if !tt.HasText("示例热播") {
			t.Fatal("refreshing existing discovery list hid loaded cards")
		}
		if _, hasSkel := tt.Find("正在加载豆瓣榜单…"); hasSkel {
			t.Fatal("refreshing existing discovery list replaced cards with skeleton")
		}
	})

	t.Run("feed-and-search", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.discovery.tab = "sites"
		a.library.feed.running = true
		a.library.feed.progress = library.Event{Completed: 1, Total: 8}

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("正在汇集影片…"); !ok || !tt.HasText("停止") {
			t.Fatalf("feed skeleton or scanBar stop missing: %v", tt.Texts())
		}
		entry := library.Entry{Site: a.library.root.Sites[0], Config: a.library.root}
		a.library.feed.items = []library.Item{{Entry: entry, Video: catalog.Video{ID: "1", Name: "新更剧集"}}}
		a.library.feed.groups = groupTitles(a.library.feed.items)
		a.library.feed.running = false
		tt.Frame()
		if !tt.HasText("新更剧集") {
			t.Fatalf("feed card missing after results arrived: %v", tt.Texts())
		}
		if _, hasSkel := tt.Find("正在汇集影片…"); hasSkel {
			t.Fatal("feed skeleton remained after items arrived")
		}

		// Search 0-result completion transitions cleanly to empty state.
		a.nav = []routeKind{routeHome, routeSearch}
		a.library.search.query = "流浪地球"
		a.library.search.running = true
		a.library.search.progress = library.Event{Completed: 2, Total: 12}
		tt.Frame()
		if _, ok := tt.Find("正在搜索影片…"); !ok {
			t.Fatal("search skeleton missing")
		}
		a.library.search.running = false
		a.library.search.progress.Total = 1
		a.library.search.progress.Completed = 1
		tt.Frame()
		if !tt.HasText("没有找到匹配的影片") {
			t.Fatalf("search empty state missing after 0-result completion: %v", tt.Texts())
		}
	})

	t.Run("detail-preserves-known-info", func(t *testing.T) {
		a := testSkeletonApp()
		defer a.close()
		a.nav = []routeKind{routeHome, routeDetail}
		a.title = &titlePage{name: "示例影片", score: "8.9", failed: map[string]string{}}
		a.library.search.running = true
		a.library.search.query = "示例影片"

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if !tt.HasText("示例影片") || !tt.HasText("豆瓣 8.9") || !tt.HasText("加入追剧") {
			t.Fatalf("detail loading view hid already-known info: %v", tt.Texts())
		}
		if _, ok := tt.Find("正在查找来源…"); !ok {
			t.Fatal("detail source chip skeleton missing while searching")
		}
		if _, ok := tt.Find("正在加载选集…"); !ok {
			t.Fatal("detail playback skeleton missing while loading")
		}

		entry := library.Entry{Site: a.library.root.Sites[0], Config: a.library.root}
		item := library.Item{Entry: entry, Video: catalog.Video{ID: "v1", Name: "示例影片"}}
		a.library.search.running = false
		a.title.seeds = []library.Item{item}
		a.title.item = item
		a.title.detail = &catalog.Detail{
			Name:    "示例影片",
			Sources: []catalog.Source{{Name: "主线路", Episodes: []catalog.Episode{{Name: "第1集", ID: "1"}}}},
		}
		tt.Frame()
		if !tt.HasText("立即播放") {
			t.Fatalf("real detail content missing after load: %v", tt.Texts())
		}
		if _, ok := tt.Find("正在加载选集…"); ok {
			t.Fatal("detail playback skeleton remained after detail loaded")
		}
	})
}

func TestSkeletonHonorsReduceMotion(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a := testSkeletonApp()
	defer a.close()
	a.discovery.tab = string(douban.Hot)
	a.discovery.hot.loading = true
	tt := ui.NewTester(a.view, 1120, 760)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Advance(skeletonShowDelay + 200*time.Millisecond)
	if _, ok := tt.Find("正在加载豆瓣榜单…"); !ok {
		t.Fatal("discovery skeleton missing under ReduceMotion")
	}
	if tt.FramePending() {
		t.Fatal("discovery skeleton scheduled animation frames under ReduceMotion")
	}
}

func TestMediaLibrarySkeletonAntiFlashAndLifecycle(t *testing.T) {
	t.Parallel()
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
	if _, ok := tt.Find("正在读取媒体库…"); !ok {
		t.Fatal("media wait placeholder missing")
	}
	tt.Advance(skeletonShowDelay)
	if _, ok := tt.Find("正在读取媒体库…"); !ok {
		t.Fatal("media skeleton missing after skeletonShowDelay")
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

func TestHomeAndLiveColdRestoreSkeletonNoFlash(t *testing.T) {
	t.Parallel()

	t.Run("home-no-welcome-flash", func(t *testing.T) {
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
		close(done)
		finishJob()
		tt.Frame()
		if !tt.HasText("开始播放") {
			t.Fatalf("welcomeView missing after failed cold restore: %v", tt.Texts())
		}
	})

	t.Run("live-channels-and-cold-restore", func(t *testing.T) {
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
		if tt.HasText("添加直播源，开始看电视") {
			t.Fatal("flashed empty add-live state while restoring saved live URL")
		}
		if _, ok := tt.Find("正在加载频道…"); !ok {
			t.Fatal("live wait placeholder missing")
		}
		close(done)
		finishJob()
		finishJob()
		tt.Frame()
		if !tt.HasText("CCTV-1 综合") {
			t.Fatalf("live channel missing after load: %v", tt.Texts())
		}
		if _, hasSkel := tt.Find("正在加载频道…"); hasSkel {
			t.Fatal("live skeleton remained after channels loaded")
		}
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
	t.Parallel()
	a := testSkeletonApp()
	defer a.close()
	finishSiteJob := skeletonTestDispatch(t, a)
	a.nav = []routeKind{routeSources}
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
	if _, ok := tt.Find("正在读取站点影片…"); !ok {
		t.Fatal("site open skeleton missing on initial push")
	}

	finishSiteJob()
	tt.Frame()
	if _, ok := tt.Find("正在读取站点影片…"); ok {
		t.Fatal("site skeleton remained after open failed")
	}
	if !tt.HasText("站点暂时无法读取") || !tt.HasText("重试") {
		t.Fatalf("site failure state missing retry action: %v", tt.Texts())
	}

	// Category switch clears stale cards, retries on failure, and recovers on cancellation.
	catGate := make(chan struct{})
	a.browser.siteErr = ""
	a.browser.session = stubSiteSession{gate: catGate, err: errors.New("分类暂不可用")}
	a.browser.categories = []catalog.Category{{ID: "1", Name: "电影"}, {ID: "2", Name: "剧集"}}
	a.browser.category = "1"
	a.browser.page = 1
	a.browser.results = catalog.Page{Videos: []catalog.Video{{ID: "v1", Name: "旧分类影片"}}}
	tt.Frame()
	if !tt.HasText("旧分类影片") {
		t.Fatalf("initial category card missing: %v", tt.Texts())
	}

	if err := tt.Click("剧集"); err != nil {
		t.Fatalf("click category tab 剧集: %v", err)
	}
	if a.browser.category != "2" || !a.running(jobSite) || tt.HasText("旧分类影片") {
		t.Fatalf("category switch did not start cleanly: cat=%q running=%v", a.browser.category, a.running(jobSite))
	}
	if _, ok := tt.Find("正在读取影片…"); !ok {
		t.Fatal("category switch wait placeholder missing")
	}
	close(catGate)
	finishSiteJob()
	tt.Frame()
	if !tt.HasText("站点暂时无法读取") || !tt.HasText("重试") {
		t.Fatalf("category failure lost inline retry: %v", tt.Texts())
	}

	a.browser.session = stubSiteSession{page: catalog.Page{Videos: []catalog.Video{{ID: "v2", Name: "新分类剧集"}}}}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	finishSiteJob()
	tt.Frame()
	if !tt.HasText("新分类剧集") || tt.HasText("重试") || a.browser.category != "2" {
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
