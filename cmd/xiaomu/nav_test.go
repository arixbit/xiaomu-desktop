package main

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestSidebarAbout(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	for _, width := range []int{1120, 640, 560} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			a := &app{}
			t.Cleanup(a.close)
			tt := ui.NewTester(a.view, width, 420)
			tt.SetTitleBar(ui.TitleBar{Height: 32, Bottom: 32, Right: 138})
			tt.Frame()
			btn, ok := tt.Find("关于小幕")
			if ok != (runtime.GOOS == "windows" && width >= sidebarRailAt) {
				t.Fatalf("unexpected About entry on %s: %v", runtime.GOOS, ok)
			}
			if !ok {
				return
			}
			x, y := btn.X+6, btn.Y+btn.H/2
			side, ok := tt.Find("拖动窗口（侧边栏）")
			if !ok || btn.X+btn.W >= side.X+side.W {
				t.Fatalf("About covers the drag area: button=%+v sidebar=%+v", btn, side)
			}
			tt.ClickAt(side.X+side.W-4, y)
			if tt.HasText("GitHub 项目主页") {
				t.Fatal("empty sidebar space opened About")
			}
			tt.Move(x, y)
			if tt.Cursor() != ui.CursorPointer {
				t.Fatal("logo is not clickable")
			}
			tt.ClickAt(x, y)
			tt.Advance(time.Second)
			if err := tt.Click("GitHub 项目主页"); err != nil {
				t.Fatal(err)
			}
			if urls := tt.OpenedURLs(); len(urls) != 1 || urls[0] != "https://github.com/arixbit/xiaomu-desktop" {
				t.Fatalf("opened URLs: %v", urls)
			}
			tt.Key(0, ui.KeyEscape)
			tt.Advance(time.Second)
			if tt.HasText("GitHub 项目主页") {
				t.Fatal("Escape did not dismiss About")
			}
			if err := tt.Click("小幕"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if err := tt.Click("关闭"); err != nil {
				t.Fatal(err)
			}
			if tt.HasText("GitHub 项目主页") || a.route() != routeHome {
				t.Fatal("About did not return to the original page")
			}
		})
	}
}

func TestRootPagesHideBackButton(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	for _, tab := range tabs {
		t.Run(tab.label, func(t *testing.T) {
			a := newSuggestionTestApp(t, doc)
			a.nav = []routeKind{tab.kind}
			tt := ui.NewTester(a.view, 1120, 760)
			if _, ok := tt.Find("返回"); ok {
				t.Fatal("root page offers a back button without a previous page")
			}
		})
	}
}

func TestToolbarBackPreservesSearchThenDisappearsAtRoot(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("片名"); err != nil {
		t.Fatal(err)
	}
	tt.Type("演示电影")
	tt.Key(0, ui.KeyEnter)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	if a.route() != routeDetail {
		t.Fatal("search result did not open its detail")
	}
	if err := tt.Click("返回"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeSearch || a.browser.query != "演示电影" || len(a.library.search.items) != 1 {
		t.Fatalf("returning from detail lost the search: route=%v query=%q items=%d", a.route(), a.browser.query, len(a.library.search.items))
	}
	if err := tt.Click("返回"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeHome {
		t.Fatal("second back did not return home")
	}
	if _, ok := tt.Find("返回"); ok {
		t.Fatal("back button remained on the home page")
	}
}

func TestToolbarSearchLayoutSurvivesResizeAndNavigation(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.SetTitleBar(dragBar)
	if err := tt.Click("片名"); err != nil {
		t.Fatal(err)
	}
	tt.Type("演示")
	for _, width := range []int{640, 900, 1120, 1568, 640} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			tt.SetSize(width, 760)
			search, ok := tt.Find("片名")
			if !ok {
				t.Fatal("search disappeared after resize")
			}
			bar, ok := tt.Find("拖动窗口")
			if !ok {
				t.Fatal("toolbar lost its drag area")
			}
			if search.X < bar.X || search.X+search.W > bar.X+bar.W+1 || search.H < 40 {
				t.Fatalf("search is clipped or too short: search=%+v bar=%+v", search, bar)
			}
			if math.Abs(float64(search.X+search.W/2-bar.X-bar.W/2)) > 1 {
				t.Fatalf("search is not centered over the content: search=%+v bar=%+v", search, bar)
			}
			if width < 1000 {
				if search.Y < bar.Y+bar.H || math.Abs(float64(search.W-bar.W)) > 1 {
					t.Fatalf("narrow search should fill a row below navigation: search=%+v bar=%+v", search, bar)
				}
			} else if search.Y < bar.Y || search.Y+search.H > bar.Y+bar.H || search.W < 480 || search.W > 560 {
				t.Fatalf("wide search should fit the toolbar: search=%+v bar=%+v", search, bar)
			}
			if !tt.Focused("片名") || a.browser.query != "演示" || !tt.HasText("演示电影") {
				t.Fatal("resize lost search focus, text or suggestions")
			}
			// A secondary page must leave the search in the same position.
			a.push(routeSearch)
			tt.Frame()
			withBack, _ := tt.Find("片名")
			back, ok := tt.Find("返回")
			if !ok || withBack != search {
				t.Fatal("secondary navigation moved the search or hid back")
			}
			if back.X < withBack.X+withBack.W && back.X+back.W > withBack.X && back.Y < withBack.Y+withBack.H && back.Y+back.H > withBack.Y {
				t.Fatal("back overlaps the search")
			}
			a.nav = []routeKind{routeHome}
			tt.Frame()
		})
	}
}

func TestSearchShortcutAndEscape(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	a.nav = []routeKind{routeHome, routeSearch}
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Key(ui.Cmd, ui.KeyK)
	if !tt.Focused("片名") {
		t.Fatal("Cmd+K did not focus the library search")
	}
	tt.Type("演示")
	if !tt.HasText("演示电影") {
		t.Fatal("search suggestions are missing")
	}
	tt.Key(0, ui.KeyEscape)
	if tt.HasText("演示电影") || !tt.Focused("片名") || a.route() != routeSearch {
		t.Fatal("first Escape must close only suggestions")
	}
	tt.Key(0, ui.KeyEscape)
	if tt.Focused("片名") || a.route() != routeSearch || a.browser.query != "演示" {
		t.Fatal("second Escape must leave the search field without navigating or clearing text")
	}
	tt.Key(0, ui.KeyEscape)
	if a.route() != routeHome {
		t.Fatal("third Escape must return to the previous page")
	}
}

func TestSearchShortcutRespectsDialog(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	a.linkOpen = true
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("地址"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Cmd, ui.KeyK)
	if !tt.Focused("地址") || tt.Focused("片名") || !a.linkOpen {
		t.Fatal("Cmd+K stole focus from a dialog")
	}
}

func TestSearchShortcutSelectsExistingQuery(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Type("旧片名")
	if a.browser.query != "旧片名" {
		t.Fatalf("query=%q", a.browser.query)
	}
	// While already focused, Cmd+K selects the query so typing replaces it.
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Type("新片名")
	if a.browser.query != "新片名" {
		t.Fatalf("Cmd+K while focused did not select existing query: query=%q", a.browser.query)
	}
	// Leave search, then press Cmd+K again: typing replaces the old query.
	tt.Key(0, ui.KeyEscape)
	tt.Key(0, ui.KeyEscape)
	if tt.Focused("片名") {
		t.Fatal("search stayed focused after Escape")
	}
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Type("替换片名")
	if a.browser.query != "替换片名" {
		t.Fatalf("Cmd+K after blur did not select existing query: query=%q", a.browser.query)
	}
}

func TestHomeScrollbarClearance(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	a.favorites.entries = []favoriteEntry{{Name: "追剧样本", EpisodeCount: 12, LatestEpisode: "第12集"}}
	a.history.note(historyEntry{Name: "在看样本", Episode: "第1集", Position: 60, Duration: 1800})
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()

	scroll, ok := tt.Find("首页内容")
	if !ok {
		t.Fatal("home scroll container missing")
	}
	maxContentRight := scroll.X + scroll.W - appScrollbar.TrackWidth
	for _, label := range []string{"全部追剧", "刷新榜单"} {
		rect, found := tt.Find(label)
		if !found {
			t.Fatalf("%s missing on home page", label)
		}
		if rect.X+rect.W > maxContentRight+0.5 {
			t.Fatalf("%s overlaps home scrollbar track: rect=%+v maxRight=%v scroll=%+v", label, rect, maxContentRight, scroll)
		}
	}
}

func TestSidebarPlacesSourcesManagementWithBottomUtilities(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()

	fav, ok := tt.Find("追剧")
	if !ok {
		t.Fatal("追剧 missing")
	}
	sources, ok := tt.Find("片源管理")
	if !ok {
		t.Fatal("片源管理 missing")
	}
	openFile, ok := tt.Find("打开文件")
	if !ok {
		t.Fatal("打开文件 missing")
	}
	if sources.Y-fav.Y-fav.H < 100 {
		t.Fatalf("片源管理 should be separated into the bottom group below spacer: fav=%+v sources=%+v", fav, sources)
	}
	if sources.Y+sources.H > openFile.Y+0.5 || openFile.Y-(sources.Y+sources.H) > 12 {
		t.Fatalf("片源管理 should sit directly above 打开文件: sources=%+v openFile=%+v", sources, openFile)
	}
	if err := tt.Click("片源管理"); err != nil {
		t.Fatal(err)
	}
	if a.route() != routeSources || a.pageTitle() != "片源管理" {
		t.Fatalf("clicking 片源管理 did not open sources page: route=%v title=%q", a.route(), a.pageTitle())
	}
}

func TestSidebarLayoutManualCollapse(t *testing.T) {
	t.Parallel()
	a := &app{}
	for _, tc := range []struct {
		winW      float32
		collapsed bool
		wantW     float32
		wantRail  bool
	}{
		{1120, false, sidebarWidth, false},
		{1120, true, sidebarRailWidth, true},
		{700, false, sidebarCompactWidth, false},
		{700, true, sidebarRailWidth, true},
		{560, false, sidebarRailWidth, true},
		{560, true, sidebarRailWidth, true},
	} {
		a.sidebarCollapsed = tc.collapsed
		w, rail := a.sidebarLayout(tc.winW)
		if w != tc.wantW || rail != tc.wantRail {
			t.Fatalf("winW=%v collapsed=%v: got (%v,%v), want (%v,%v)",
				tc.winW, tc.collapsed, w, rail, tc.wantW, tc.wantRail)
		}
	}
}

func TestSidebarManualCollapseToggle(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()

	if err := tt.Click("收起侧边栏"); err != nil {
		t.Fatal(err)
	}
	if !a.sidebarCollapsed {
		t.Fatal("clicking 收起侧边栏 did not collapse")
	}
	tt.Advance(500 * time.Millisecond)
	// Rail keeps every entry reachable by its label (tooltip).
	for _, label := range []string{"展开侧边栏", "首页", "直播", "历史", "追剧", "片源管理", "打开文件", "打开链接"} {
		if _, ok := tt.Find(label); !ok {
			t.Fatalf("rail is missing %s", label)
		}
	}
	if err := tt.Click("展开侧边栏"); err != nil {
		t.Fatal(err)
	}
	if a.sidebarCollapsed {
		t.Fatal("clicking 展开侧边栏 did not expand")
	}
	tt.Advance(500 * time.Millisecond)
	if _, ok := tt.Find("收起侧边栏"); !ok {
		t.Fatal("expanded sidebar lost its collapse toggle")
	}
}

func TestSidebarCollapseShortcut(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyBackslash)
	if !a.sidebarCollapsed {
		t.Fatal("Cmd+\\ did not collapse the sidebar")
	}
	tt.Advance(500 * time.Millisecond)
	tt.Key(ui.Cmd, ui.KeyBackslash)
	if a.sidebarCollapsed {
		t.Fatal("Cmd+\\ did not expand the sidebar")
	}
	tt.Advance(500 * time.Millisecond)

	// A focused text field keeps the key.
	if err := tt.Click("片名"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Cmd, ui.KeyBackslash)
	if a.sidebarCollapsed {
		t.Fatal("Cmd+\\ toggled the sidebar while typing in search")
	}
}

func TestSidebarNarrowWindowStillRails(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 560, 760)
	tt.Frame()

	if _, ok := tt.Find("展开侧边栏"); !ok {
		t.Fatal("narrow window did not force the icon rail")
	}
	// Toggling under a forced rail must not latch the manual preference:
	// widening the window expands again.
	if err := tt.Click("展开侧边栏"); err != nil {
		t.Fatal(err)
	}
	if a.sidebarCollapsed {
		t.Fatal("toggle under forced rail latched the manual preference")
	}
	tt.SetSize(1120, 760)
	tt.Frame()
	if _, ok := tt.Find("收起侧边栏"); !ok {
		t.Fatal("widening the window did not expand the sidebar")
	}
}

func TestSidebarCollapsedPersists(t *testing.T) {
	t.Parallel()
	a := &app{preferencesPath: filepath.Join(t.TempDir(), "preferences.json")}
	a.toggleSidebar(1120)
	if !a.sidebarCollapsed {
		t.Fatal("toggleSidebar did not collapse")
	}
	p, err := readPlayerPreferences(a.preferencesPath)
	if err != nil {
		t.Fatal(err)
	}
	if !p.SidebarCollapsed {
		t.Fatal("collapsed state was not persisted")
	}
	a.toggleSidebar(1120)
	p, err = readPlayerPreferences(a.preferencesPath)
	if err != nil {
		t.Fatal(err)
	}
	if p.SidebarCollapsed {
		t.Fatal("expanded state was not persisted")
	}
}

func TestSidebarMediaMonogram(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in, want string
	}{
		{"new", "N"},
		{"  emby  ", "E"},
		{"群晖", "群"},
		{"家里NAS", "家"},
		{"", "M"},
		{"   ", "M"},
	} {
		if got := sidebarMediaMonogram(tc.in); got != tc.want {
			t.Fatalf("sidebarMediaMonogram(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSidebarRailPrivateLibrariesUseMonogramBadges(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	a.media.servers = []savedMediaServer{
		{ID: "srv-new", Name: "new"},
		{ID: "srv-nas", Name: "群晖"},
	}
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if !tt.HasText("私人媒体库") {
		t.Fatalf("expanded sidebar missing 私人媒体库 heading: %v", tt.Texts())
	}
	if err := tt.Click("收起侧边栏"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	if tt.HasText("私人媒体库") {
		t.Fatalf("collapsed rail should replace 私人媒体库 text with divider: %v", tt.Texts())
	}
	if !tt.HasText("N") || !tt.HasText("群") {
		t.Fatalf("collapsed rail missing monogram badges: %v", tt.Texts())
	}
	if _, ok := tt.Find("new"); !ok {
		t.Fatal("collapsed rail lost accessible label for server 'new'")
	}
	if _, ok := tt.Find("群晖"); !ok {
		t.Fatal("collapsed rail lost accessible label for server '群晖'")
	}
}

func TestToolbarOmitsTopLevelTabTitles(t *testing.T) {
	t.Parallel()
	_, doc := suggestionTestServer(t)
	a := newSuggestionTestApp(t, doc)
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("收起侧边栏"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(500 * time.Millisecond)

	for _, tc := range []struct {
		route routeKind
		label string
	}{
		{routeHome, "首页"},
		{routeLive, "直播"},
		{routeHistory, "历史"},
		{routeFavorites, "追剧"},
		{routeSources, "片源管理"},
	} {
		a.switchTab(tc.route)
		tt.Frame()
		if got := a.toolbarTitle(); got != "" {
			t.Fatalf("route %v toolbarTitle() = %q, want empty", tc.route, got)
		}
		// Only the sidebar rail button's accessibility label should match;
		// no second heading node should appear in the top toolbar.
		count := 0
		for _, txt := range tt.Texts() {
			if txt == tc.label {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("collapsed rail top-level route %v expected only sidebar label for %q, got %d occurrences: %v", tc.route, tc.label, count, tt.Texts())
		}
		if r, ok := tt.Find(tc.label); !ok || r.X >= 10+sidebarRailWidth {
			t.Fatalf("expected %q only inside sidebar rail, got ok=%v rect=%+v", tc.label, ok, r)
		}
	}

	// Private media library roots omit the toolbar heading too, while
	// deeper folders keep it alongside the back button.
	a.media.stack = []mediaCrumb{{Title: "new"}}
	a.switchTab(routeMedia)
	if got := a.toolbarTitle(); got != "" {
		t.Fatalf("routeMedia root toolbarTitle() = %q, want empty", got)
	}
	a.media.stack = append(a.media.stack, mediaCrumb{ID: "movies", Title: "电影"})
	if got := a.toolbarTitle(); got != "new" {
		t.Fatalf("routeMedia subfolder toolbarTitle() = %q, want new", got)
	}

	// Subpages keep their contextual heading in the toolbar.
	a.push(routeSearch)
	if got := a.toolbarTitle(); got != "搜索结果" {
		t.Fatalf("routeSearch toolbarTitle() = %q, want 搜索结果", got)
	}
}
