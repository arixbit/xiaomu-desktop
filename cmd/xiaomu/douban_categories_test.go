package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/egoist/mygo/ui"
)

func TestDoubanCategoryEntryKeepsHomeAndLoadsFilters(t *testing.T) {
	isolatePosterCache(t)
	img := fixPNG(t, 48, 72)
	posters := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Write(img)
	}))
	defer posters.Close()

	var categoryRequests int
	var lastQuery struct {
		tags, genres, countries, yearRange, sort string
	}
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		categoryRequests++
		q := r.URL.Query()
		lastQuery.tags = q.Get("tags")
		lastQuery.genres = q.Get("genres")
		lastQuery.countries = q.Get("countries")
		lastQuery.yearRange = q.Get("year_range")
		lastQuery.sort = q.Get("sort")
		switch {
		case lastQuery.tags == "电视剧" && lastQuery.countries == "韩国" && lastQuery.yearRange == "2025,2025" && lastQuery.genres == "悬疑":
			fmt.Fprintf(w, `{"data":[{"id":"tv-combo","title":"2025韩国悬疑剧","cover":"%s/tv.jpg","rate":"8.9"}]}`, posters.URL)
		case lastQuery.tags == "电视剧" && lastQuery.countries == "" && lastQuery.yearRange == "2025,2025" && lastQuery.genres == "悬疑":
			fmt.Fprintf(w, `{"data":[{"id":"tv-clear-country","title":"2025全部地区悬疑剧","cover":"%s/tv.jpg","rate":"8.7"}]}`, posters.URL)
		case lastQuery.tags == "电视剧" && lastQuery.countries == "" && lastQuery.yearRange == "" && lastQuery.genres == "悬疑":
			fmt.Fprintf(w, `{"data":[{"id":"tv-clear-year","title":"不限年份悬疑剧","cover":"%s/tv.jpg","rate":"8.6"}]}`, posters.URL)
		case lastQuery.tags == "电视剧":
			fmt.Fprintf(w, `{"data":[{"id":"tv-1","title":"演示剧集","cover":"%s/tv.jpg","rate":"8.5"}]}`, posters.URL)
		case lastQuery.tags == "综艺,访谈":
			fmt.Fprintf(w, `{"data":[{"id":"show-talk","title":"演示访谈综艺","cover":"%s/show.jpg","rate":"8.6"}]}`, posters.URL)
		case lastQuery.tags == "综艺":
			fmt.Fprintf(w, `{"data":[{"id":"show-1","title":"演示综艺","cover":"%s/show.jpg","rate":"8.4"}]}`, posters.URL)
		case lastQuery.tags == "动画":
			fmt.Fprintf(w, `{"data":[{"id":"anime-1","title":"演示动漫","cover":"%s/anime.jpg","rate":"8.8"}]}`, posters.URL)
		case lastQuery.tags == "纪录片":
			fmt.Fprintf(w, `{"data":[{"id":"doc-1","title":"演示纪录片","cover":"%s/doc.jpg","rate":"9.0"}]}`, posters.URL)
		default:
			fmt.Fprintf(w, `{"data":[{"id":"movie-1","title":"演示电影","cover":"%s/movie.jpg","rate":"8.6"}]}`, posters.URL)
		}
	})
	a := &app{}
	a.library.root = &config.Config{URL: "https://example.com/config"}
	a.library.cached = map[string]*config.Config{}
	a.discovery.client = client
	a.discovery.tab = string(douban.Hot)
	a.discovery.hot.feed = douban.Feed{Kind: douban.Hot, Updated: time.Now(), Subjects: []douban.Subject{{ID: "hot", Title: "首页演示"}}}
	defer a.close()

	tt := ui.NewTester(a.view, 1120, 760)
	if _, ok := tt.Find("刷新榜单"); !ok {
		t.Fatal("home refresh button disappeared")
	}
	if category, ok := tt.Find("全部分类 ›"); !ok || category.W < 50 {
		t.Fatalf("home category entry has no visible label-sized layout: %+v", category)
	}
	if err := tt.Click("全部分类 ›"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeDoubanCategories || categoryRequests != 1 {
		t.Fatalf("route=%v categoryRequests=%d", a.route(), categoryRequests)
	}
	if !tt.HasText("演示电影") || !tt.HasText("全部") || lastQuery.tags != "电影" || lastQuery.sort != "U" {
		t.Fatalf("initial category request=%+v texts=%v", lastQuery, tt.Texts())
	}
	if all, ok := tt.Find("全部地区"); !ok || all.W < 20 {
		t.Fatalf("category country all filter has no visible label-sized layout: %+v", all)
	}

	// Switch to TV and combine country + year + genre dimensions.
	if err := tt.Click("电视剧"); err != nil {
		t.Fatal(err)
	}
	if categoryRequests != 2 || lastQuery.tags != "电视剧" || lastQuery.countries != "" || lastQuery.yearRange != "" || lastQuery.genres != "" {
		t.Fatalf("tv category request=%+v requests=%d", lastQuery, categoryRequests)
	}
	if err := tt.Click("韩国"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("2025"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("悬疑"); err != nil {
		t.Fatal(err)
	}
	if categoryRequests != 5 || lastQuery.tags != "电视剧" || lastQuery.countries != "韩国" || lastQuery.yearRange != "2025,2025" || lastQuery.genres != "悬疑" || lastQuery.sort != "U" {
		t.Fatalf("combined tv filter=%+v requests=%d", lastQuery, categoryRequests)
	}
	if !tt.HasText("2025韩国悬疑剧") {
		t.Fatalf("combined result missing: %v", tt.Texts())
	}

	// Active tabs must expose selected state.
	for _, selectedName := range []string{"韩国", "2025", "悬疑"} {
		info, ok := tt.AccessByRole(ui.RoleTab, selectedName)
		if !ok || !info.Selected {
			t.Fatalf("filter %q should be marked selected: ok=%v info=%+v", selectedName, ok, info)
		}
	}

	// Clear country, then clear year, then clear genre independently.
	if err := tt.Click("全部地区"); err != nil {
		t.Fatal(err)
	}
	if categoryRequests != 6 || lastQuery.tags != "电视剧" || lastQuery.countries != "" || lastQuery.yearRange != "2025,2025" || lastQuery.genres != "悬疑" {
		t.Fatalf("clearing country should keep year and genre: %+v requests=%d", lastQuery, categoryRequests)
	}
	if !tt.HasText("2025全部地区悬疑剧") {
		t.Fatalf("cleared-country result missing: %v", tt.Texts())
	}
	if err := tt.Click("全部年份"); err != nil {
		t.Fatal(err)
	}
	if categoryRequests != 7 || lastQuery.tags != "电视剧" || lastQuery.countries != "" || lastQuery.yearRange != "" || lastQuery.genres != "悬疑" {
		t.Fatalf("clearing year should keep genre: %+v requests=%d", lastQuery, categoryRequests)
	}
	if !tt.HasText("不限年份悬疑剧") {
		t.Fatalf("cleared-year result missing: %v", tt.Texts())
	}
	if err := tt.Click("全部题材"); err != nil {
		t.Fatal(err)
	}
	if a.doubanCategory.filter() != (douban.CategoryFilter{Tags: "电视剧", Sort: "U"}) {
		t.Fatalf("clearing genre should reset to default tv filter: %+v", a.doubanCategory.filter())
	}
	if !tt.HasText("演示剧集") {
		t.Fatalf("cleared-genre result missing: %v", tt.Texts())
	}

	// Verify variety formats (both genres-backed and tags-backed) and reset on primary type switch.
	if err := tt.Click("2025"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("综艺"); err != nil {
		t.Fatal(err)
	}
	if lastQuery.tags != "综艺" || lastQuery.countries != "" || lastQuery.yearRange != "" || lastQuery.genres != "" {
		t.Fatalf("switching to variety did not reset filters: %+v", lastQuery)
	}
	if a.doubanCategory.countryIndex != 0 || a.doubanCategory.yearIndex != 0 || a.doubanCategory.genreIndex != 0 {
		t.Fatalf("browser indices not reset: %+v", a.doubanCategory)
	}
	if err := tt.Click("真人秀"); err != nil {
		t.Fatal(err)
	}
	if lastQuery.tags != "综艺" || lastQuery.genres != "真人秀" {
		t.Fatalf("variety genre-backed format=%+v", lastQuery)
	}
	if err := tt.Click("访谈"); err != nil {
		t.Fatal(err)
	}
	if lastQuery.tags != "综艺,访谈" || lastQuery.genres != "" || !tt.HasText("演示访谈综艺") {
		t.Fatalf("variety tags-backed format=%+v texts=%v", lastQuery, tt.Texts())
	}
	if err := tt.Click("全部形态"); err != nil {
		t.Fatal(err)
	}
	if got := a.doubanCategory.filter(); got != (douban.CategoryFilter{Tags: "综艺", Sort: "U"}) {
		t.Fatalf("clearing variety format left stale filter: %+v", got)
	}

	// Verify remaining primary types (动漫 -> 动画, 纪录片 -> 纪录片).
	if err := tt.Click("动漫"); err != nil {
		t.Fatal(err)
	}
	if lastQuery.tags != "动画" || !tt.HasText("演示动漫") {
		t.Fatalf("anime type request=%+v texts=%v", lastQuery, tt.Texts())
	}
	if err := tt.Click("纪录片"); err != nil {
		t.Fatal(err)
	}
	if lastQuery.tags != "纪录片" || !tt.HasText("演示纪录片") {
		t.Fatalf("documentary type request=%+v texts=%v", lastQuery, tt.Texts())
	}

	if err := tt.Click("返回"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeHome || !tt.HasText("首页演示") || !tt.HasText("刷新榜单") {
		t.Fatalf("home style/state not restored: route=%v texts=%v", a.route(), tt.Texts())
	}
}

func TestDoubanCategoryEntryStaysBesideHomeRefresh(t *testing.T) {
	for _, width := range []int{1360, 1120, 960, 640} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			a := &app{}
			a.library.root = &config.Config{URL: "https://example.com/config"}
			a.library.cached = map[string]*config.Config{}
			a.discovery.tab = string(douban.Hot)
			a.discovery.hot.feed = douban.Feed{Kind: douban.Hot, Updated: time.Now(), Subjects: []douban.Subject{{ID: "hot", Title: "首页演示"}}}
			defer a.close()
			tt := ui.NewTester(a.view, width, 700)
			category, ok := tt.Find("全部分类 ›")
			if !ok {
				t.Fatal("category entry is missing")
			}
			refresh, ok := tt.Find("刷新榜单")
			if !ok {
				t.Fatal("home refresh is missing")
			}
			if category.X+category.W > refresh.X+1 || category.Y+category.H < refresh.Y || category.Y > refresh.Y+refresh.H {
				t.Fatalf("category entry is not beside refresh: category=%+v refresh=%+v", category, refresh)
			}
			if refresh.X+refresh.W > float32(width)+1 {
				t.Fatalf("refresh overflows window: refresh=%+v", refresh)
			}
		})
	}
}

func TestDoubanCategoryEmptyResponseShowsEmptyStateWithoutRefetchLoop(t *testing.T) {
	var requests int
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		requests++
		fmt.Fprint(w, `{"data":[]}`)
	})
	a := &app{}
	a.library.root = &config.Config{URL: "https://example.com/config"}
	a.library.cached = map[string]*config.Config{}
	a.discovery.client = client
	a.discovery.tab = string(douban.Hot)
	a.discovery.hot.feed = douban.Feed{Kind: douban.Hot, Updated: time.Now(), Subjects: []douban.Subject{{ID: "hot", Title: "首页演示"}}}
	defer a.close()

	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("全部分类 ›"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if requests != 1 {
		t.Fatalf("empty category should not re-fetch on subsequent frames: requests=%d", requests)
	}
	if !tt.HasText("暂无分类结果") || tt.HasText("豆瓣分类暂时无法加载") || tt.HasText("本地缓存保存失败") {
		t.Fatalf("empty category should use clean empty state: %v", tt.Texts())
	}
}

func TestDoubanCategoryUnusableItemsShowEmptyStateWithoutRefetchLoop(t *testing.T) {
	var requests int
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		requests++
		fmt.Fprint(w, `{"data":[{"id":"missing-title","title":""},{"id":"","title":"没有 ID"}]}`)
	})
	a := &app{
		nav:     []routeKind{routeHome, routeDoubanCategories},
		library: libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
	}
	a.discovery.client = client
	defer a.close()

	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	tt.Frame()
	if requests != 1 {
		t.Fatalf("unusable items should not re-fetch on subsequent frames: requests=%d", requests)
	}
	if !tt.HasText("暂无分类结果") || tt.HasText("豆瓣分类暂时无法加载") || tt.HasText("本地缓存保存失败") {
		t.Fatalf("unusable items should use clean empty state: %v", tt.Texts())
	}
}

func TestDoubanCategoryRateLimitShowsErrorInsteadOfEmptySuccess(t *testing.T) {
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"r":1,"msg":"检测到有异常请求从您的IP发出，请登录再试!"}`)
	})
	a := &app{
		nav:     []routeKind{routeHome, routeDoubanCategories},
		library: libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
	}
	a.discovery.client = client
	defer a.close()

	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("豆瓣分类暂时无法加载") || !tt.HasText("豆瓣分类暂时无法加载，可重试。") || !tt.HasText("重试") {
		t.Fatalf("rate limit should show dedicated error state with retry: %v", tt.Texts())
	}
	if tt.HasText("暂无分类结果") {
		t.Fatalf("rate limit must not show normal empty state: %v", tt.Texts())
	}
}

func TestAppCloseCancelsInFlightDoubanCategoryRequest(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		close(started)
		<-r.Context().Done()
		close(canceled)
	})
	a := &app{
		nav:      []routeKind{routeHome, routeDoubanCategories},
		library:  libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
		dispatch: func(fn func()) {},
	}
	a.discovery.client = client

	a.loadDoubanCategory(true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("category request did not start")
	}

	a.close()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("app.close did not cancel in-flight douban category request")
	}
}

func TestDoubanCategoryToolbarOmitsRedundantTitle(t *testing.T) {
	a := &app{nav: []routeKind{routeHome, routeDoubanCategories}}
	if got := a.toolbarTitle(); got != "" {
		t.Fatalf("toolbar title=%q", got)
	}
}

// Evidence boundary: doubanCategoryView fixes the filter rows inside a
// non-scrolling outer ui.Column so ui.GridView is the sole vertical scroller.
// ui.Tester exposes layout geometry and alignment rather than scrollbar counts,
// so this test asserts row stacking, alignment, and viewport bounds without
// fabricating scrollbar assertions.
func TestDoubanCategoryTypesAlignWithRefreshAndFilterRowsStackCleanly(t *testing.T) {
	for _, tc := range []struct {
		name      string
		width     int
		collapsed bool
	}{
		{name: "wide", width: 1120, collapsed: false},
		{name: "collapsed", width: 960, collapsed: true},
		{name: "narrow", width: 640, collapsed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{
				nav:              []routeKind{routeHome, routeDoubanCategories},
				library:          libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
				sidebarCollapsed: tc.collapsed,
			}
			a.doubanCategory.feed = douban.CategoryFeed{
				Filter:   a.doubanCategory.filter(),
				Updated:  time.Now(),
				Subjects: []douban.Subject{{ID: "demo", Title: "演示片"}},
			}
			defer a.close()

			tt := ui.NewTester(a.view, tc.width, 760)
			refresh, ok := tt.Find("刷新分类")
			if !ok {
				t.Fatal("category refresh button is missing")
			}
			if refresh.X+refresh.W > float32(tc.width)+1 {
				t.Fatalf("refresh overflows window width %d: %+v", tc.width, refresh)
			}
			for _, label := range []string{"电影", "电视剧", "综艺", "动漫", "纪录片"} {
				tab, ok := tt.Find(label)
				if !ok {
					t.Fatalf("category tab %q is missing", label)
				}
				center := tab.Y + tab.H/2
				refreshCenter := refresh.Y + refresh.H/2
				if center < refreshCenter-10 || center > refreshCenter+10 {
					t.Fatalf("category tab %q is not aligned with refresh: tab=%+v refresh=%+v", label, tab, refresh)
				}
			}

			countryAll, ok := tt.Find("全部地区")
			if !ok {
				t.Fatal("country row is missing")
			}
			yearAll, ok := tt.Find("全部年份")
			if !ok {
				t.Fatal("year row is missing")
			}
			genreAll, ok := tt.Find("全部题材")
			if !ok {
				t.Fatal("genre row is missing")
			}
			card, ok := tt.Find("演示片")
			if !ok {
				t.Fatal("poster card is missing")
			}
			if !(refresh.Y+refresh.H <= countryAll.Y+2 && countryAll.Y+countryAll.H <= yearAll.Y+2 && yearAll.Y+yearAll.H <= genreAll.Y+2 && genreAll.Y+genreAll.H <= card.Y+2) {
				t.Fatalf("filter rows do not stack cleanly above grid: refresh=%+v country=%+v year=%+v genre=%+v card=%+v", refresh, countryAll, yearAll, genreAll, card)
			}
		})
	}
}

func TestDoubanCategoryRefreshFailureStopsPaging(t *testing.T) {
	var requests int
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Query().Get("start") != "0" {
			t.Error("paged the stale category")
		}
		if requests == 1 {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"new","title":"新分类结果"}]}`)
	})
	a := &app{
		nav:     []routeKind{routeHome, routeDoubanCategories},
		library: libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
	}
	defer a.close()
	a.discovery.client = client
	b := &a.doubanCategory
	b.feed = douban.CategoryFeed{
		Filter: b.filter(), Updated: time.Now(), Next: 1, HasMore: true,
		Subjects: []douban.Subject{{ID: "old", Title: "旧分类结果"}},
	}
	a.loadDoubanCategory(true)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if requests != 1 || !tt.HasText("旧分类结果") || !tt.HasText("重试") {
		t.Fatalf("lost refresh failure: requests=%d texts=%v", requests, tt.Texts())
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if requests != 2 || !tt.HasText("新分类结果") {
		t.Fatal("retry did not refresh the first page")
	}
}

func TestDoubanCategoryLoadMoreStaysStableDuringHoverRepaints(t *testing.T) {
	var requests int
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		items := make([]string, 0, douban.CategoryPageSize)
		for i := 0; i < douban.CategoryPageSize; i++ {
			items = append(items, fmt.Sprintf(`{"id":"hover-%d","title":"悬停测试-%d","rate":"8.1"}`, i, i))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(items, ","))
	})
	a := &app{
		nav:     []routeKind{routeHome, routeDoubanCategories},
		library: libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
	}
	a.discovery.client = client
	defer a.close()

	// A tall viewport skips one repeated page. A second repeat must stop
	// automatic paging, including on subsequent hover repaints.
	a.changeDoubanCategory(0, 0, 0, 0)
	if !a.doubanCategory.feed.HasMore {
		t.Fatalf("fixture should expose another page: %+v", a.doubanCategory.feed)
	}
	tt := ui.NewTester(a.view, 1360, 1600)
	tt.Frame()
	initial, ok := tt.Find("影视列表")
	if !ok {
		t.Fatal("grid not found")
	}
	assertStable := func(where string) {
		t.Helper()
		if requests != 3 || a.doubanCategory.feed.HasMore || tt.HasText("加载更多") {
			t.Fatalf("pagination did not settle %s: requests=%d", where, requests)
		}
		if rect, ok := tt.Find("影视列表"); !ok || rect != initial {
			t.Fatalf("grid moved %s: %v -> %v", where, initial, rect)
		}
	}
	assertStable("at rest")

	for _, target := range []string{"电视剧", "悬停测试-0"} {
		rect, ok := tt.Find(target)
		if !ok {
			t.Fatalf("hover target %q is missing: %v", target, tt.Texts())
		}
		tt.Move(rect.X+rect.W/2, rect.Y+rect.H/2)
		for frame := 0; frame < 6; frame++ {
			tt.Advance(60 * time.Millisecond)
			assertStable(fmt.Sprintf("while hovering %q frame %d", target, frame))
		}
	}
}

func TestDoubanCategoryPaginationPreservesActiveMultiFilters(t *testing.T) {
	var starts []string
	var lastQuery string
	client, _ := metadataTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/j/new_search_subjects" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		start := q.Get("start")
		starts = append(starts, start)
		lastQuery = r.URL.RawQuery
		if start == "0" {
			var items []string
			for i := 0; i < douban.CategoryPageSize; i++ {
				items = append(items, fmt.Sprintf(`{"id":"m-%d","title":"影片-%d","rate":"8.1"}`, i, i))
			}
			fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(items, ","))
			return
		}
		if len(starts) == 2 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"m-next","title":"第二页影片","rate":"8.5"}]}`)
	})
	a := &app{
		nav:     []routeKind{routeHome, routeDoubanCategories},
		library: libraryBrowser{root: &config.Config{URL: "https://example.com/config"}},
	}
	a.discovery.client = client
	defer a.close()

	a.changeDoubanCategory(0, 1, 2, 1) // 电影 + 中国大陆 + 2025 + 剧情
	if len(a.doubanCategory.feed.Subjects) != douban.CategoryPageSize || !a.doubanCategory.feed.HasMore {
		t.Fatalf("first page=%+v", a.doubanCategory.feed)
	}
	tt := ui.NewTester(a.view, 1728, 1084)
	tt.Frame()
	if len(starts) != 2 || starts[0] != "0" || starts[1] != "20" {
		t.Fatalf("starts=%v", starts)
	}
	if !tt.HasText("加载更多失败") || len(a.doubanCategory.feed.Subjects) != douban.CategoryPageSize {
		t.Fatal("failed automatic page must preserve the first page and offer a retry")
	}
	tt.Advance(300 * time.Millisecond)
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if len(starts) != 3 || starts[2] != "20" {
		t.Fatalf("retry fetched the wrong page: %v", starts)
	}
	if !strings.Contains(lastQuery, "countries=") || !strings.Contains(lastQuery, "year_range=2025%2C2025") || !strings.Contains(lastQuery, "genres=") {
		t.Fatalf("pagination query lost active filters: %q", lastQuery)
	}
	if len(a.doubanCategory.feed.Subjects) != douban.CategoryPageSize+1 || a.doubanCategory.feed.HasMore {
		t.Fatalf("merged feed=%+v", a.doubanCategory.feed)
	}
}

func TestDoubanCategoryCatalogCoversAllPrimaryTypesAndValidValues(t *testing.T) {
	wantTypes := []struct {
		label string
		tag   string
	}{
		{label: "电影", tag: "电影"},
		{label: "电视剧", tag: "电视剧"},
		{label: "综艺", tag: "综艺"},
		{label: "动漫", tag: "动画"},
		{label: "纪录片", tag: "纪录片"},
	}
	if len(doubanCategoryTypes) != len(wantTypes) {
		t.Fatalf("types=%d want %d", len(doubanCategoryTypes), len(wantTypes))
	}
	bannedCountries := map[string]bool{"华语": true, "欧美": true, "国外": true}
	for i, spec := range doubanCategoryTypes {
		if spec.label != wantTypes[i].label || spec.tag != wantTypes[i].tag {
			t.Fatalf("type[%d]=%+v want %+v", i, spec, wantTypes[i])
		}
		if spec.genreLabel == "" {
			t.Fatalf("type %+v missing genreLabel", spec)
		}
		for name, options := range map[string][]doubanFilterOption{
			"countries": spec.countries,
			"years":     spec.years,
			"genres":    spec.genres,
		} {
			if len(options) < 5 {
				t.Fatalf("type %q %s has too few options: %d", spec.label, name, len(options))
			}
			if options[0].label != "全部" || options[0].value != "" || options[0].tag != "" {
				t.Fatalf("type %q %s first option must be 全部 with empty value/tag: %+v", spec.label, name, options[0])
			}
			seen := map[string]bool{}
			for _, opt := range options[1:] {
				if opt.label == "" || (opt.value == "" && opt.tag == "") {
					t.Fatalf("type %q %s invalid option: %+v", spec.label, name, opt)
				}
				if seen[opt.label] {
					t.Fatalf("type %q %s duplicate option %q", spec.label, name, opt.label)
				}
				seen[opt.label] = true
				if name == "countries" && (bannedCountries[opt.label] || bannedCountries[opt.value] || strings.Contains(opt.value, ",")) {
					t.Fatalf("type %q country %+v must be verified single country", spec.label, opt)
				}
				if name == "years" && strings.Count(opt.value, ",") != 1 {
					t.Fatalf("type %q invalid year_range %q", spec.label, opt.value)
				}
			}
		}
	}

	// Verify year range includes 2026, 2019, 60年代, 更早.
	yearMap := map[string]string{}
	for _, opt := range doubanCategoryYears {
		yearMap[opt.label] = opt.value
	}
	for label, wantRange := range map[string]string{
		"2026": "2026,2026",
		"2019": "2019,2019",
		"60年代": "1960,1969",
		"更早":   "1,1959",
	} {
		if yearMap[label] != wantRange {
			t.Fatalf("year %q=%q want %q", label, yearMap[label], wantRange)
		}
	}

	// Verify variety formats contain only verified real variety formats, excluding mixed genres and empty tags.
	variety := doubanCategoryTypes[2]
	formatSet := map[string]doubanFilterOption{}
	for _, opt := range variety.genres[1:] {
		formatSet[opt.label] = opt
	}
	for _, required := range []string{"真人秀", "脱口秀", "音乐", "歌舞", "喜剧", "访谈", "选秀", "旅游", "亲子", "文化", "职场", "情感", "演唱会", "晚会", "美食"} {
		if _, ok := formatSet[required]; !ok {
			t.Fatalf("variety formats missing %q", required)
		}
	}
	for _, forbidden := range []string{"爱情", "家庭", "运动", "纪录片", "萌宠", "养成"} {
		if _, ok := formatSet[forbidden]; ok {
			t.Fatalf("variety formats should not include %q", forbidden)
		}
	}
}

func TestDoubanCategoryVarietyFormatFilterMappings(t *testing.T) {
	varietyIndex := -1
	for i, spec := range doubanCategoryTypes {
		if spec.tag == "综艺" {
			varietyIndex = i
			break
		}
	}
	if varietyIndex < 0 {
		t.Fatal("variety type spec not found")
	}

	want := map[string]douban.CategoryFilter{
		"全部":  {Tags: "综艺", Sort: "U"},
		"真人秀": {Tags: "综艺", Genres: "真人秀", Sort: "U"},
		"脱口秀": {Tags: "综艺", Genres: "脱口秀", Sort: "U"},
		"音乐":  {Tags: "综艺", Genres: "音乐", Sort: "U"},
		"歌舞":  {Tags: "综艺", Genres: "歌舞", Sort: "U"},
		"喜剧":  {Tags: "综艺", Genres: "喜剧", Sort: "U"},
		"访谈":  {Tags: "综艺,访谈", Sort: "U"},
		"选秀":  {Tags: "综艺,选秀", Sort: "U"},
		"旅游":  {Tags: "综艺,旅游", Sort: "U"},
		"亲子":  {Tags: "综艺,亲子", Sort: "U"},
		"文化":  {Tags: "综艺,文化", Sort: "U"},
		"职场":  {Tags: "综艺,职场", Sort: "U"},
		"情感":  {Tags: "综艺,情感", Sort: "U"},
		"演唱会": {Tags: "综艺,演唱会", Sort: "U"},
		"晚会":  {Tags: "综艺,晚会", Sort: "U"},
		"美食":  {Tags: "综艺,美食", Sort: "U"},
	}

	options := doubanCategoryTypes[varietyIndex].genres
	if len(options) != len(want) {
		t.Fatalf("variety options count=%d want %d", len(options), len(want))
	}
	for i, opt := range options {
		expected, ok := want[opt.label]
		if !ok {
			t.Fatalf("unexpected variety option %q", opt.label)
		}
		browser := doubanCategoryBrowser{typeIndex: varietyIndex, genreIndex: i}
		if got := browser.filter(); got != expected {
			t.Fatalf("variety format %q filter=%+v want %+v", opt.label, got, expected)
		}
		// Ensure combining with country and year keeps Tags/Genres mapping intact.
		browser.countryIndex = 1
		browser.yearIndex = 1
		combinedExpected := expected
		combinedExpected.Countries = doubanCategoryTypes[varietyIndex].countries[1].value
		combinedExpected.YearRange = doubanCategoryTypes[varietyIndex].years[1].value
		if got := browser.filter(); got != combinedExpected {
			t.Fatalf("variety format %q combined filter=%+v want %+v", opt.label, got, combinedExpected)
		}
	}
}
