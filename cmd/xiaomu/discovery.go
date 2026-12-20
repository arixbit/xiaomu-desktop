package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/egoist/mygo/ui"
)

type discoveryList struct {
	feed          douban.Feed
	loading       bool
	loadingMore   bool
	refreshFailed bool
	moreFailed    bool
	skeletonSince time.Time
	message       string
	selected      int
	grid          ui.GridState
	scroll        ui.ScrollState
	cancel        context.CancelFunc
	gen           uint64
}

const discoveryAutoLoadMargin = 280

type discoveryBrowser struct {
	posters     discoveryPosters
	client      *douban.Client
	tab         string
	hot         discoveryList
	movie       discoveryList
	tv          discoveryList
	show        discoveryList
	animation   discoveryList
	short       discoveryList
	documentary discoveryList
	top250      discoveryList
}

func (d *discoveryBrowser) listFor(kind douban.Kind) *discoveryList {
	switch kind {
	case douban.Movie:
		return &d.movie
	case douban.TV:
		return &d.tv
	case douban.Show:
		return &d.show
	case douban.Animation:
		return &d.animation
	case douban.ShortDrama:
		return &d.short
	case douban.Documentary:
		return &d.documentary
	case douban.Top250:
		return &d.top250
	default:
		return &d.hot
	}
}

func (d *discoveryBrowser) allLists() []*discoveryList {
	return []*discoveryList{
		&d.hot,
		&d.movie,
		&d.tv,
		&d.show,
		&d.animation,
		&d.short,
		&d.documentary,
		&d.top250,
	}
}

func (d *discoveryBrowser) currentKind() douban.Kind {
	switch douban.Kind(d.tab) {
	case douban.Movie, douban.TV, douban.Show, douban.Animation, douban.ShortDrama, douban.Documentary, douban.Top250:
		return douban.Kind(d.tab)
	default:
		return douban.Hot
	}
}

func (d *discoveryBrowser) current() *discoveryList {
	return d.listFor(d.currentKind())
}

func (a *app) initDiscovery() {
	cacheDir := ""
	if sourcePath, err := savedSourcePath(); err == nil {
		cacheDir = filepath.Join(filepath.Dir(sourcePath), "cache", "discovery")
	}
	a.discovery.client = douban.New(cacheDir)
}

func (a *app) stopDiscovery() {
	a.discovery.posters.endFrame()
	for _, list := range a.discovery.allLists() {
		list.gen++
		if list.cancel != nil {
			list.cancel()
			list.cancel = nil
		}
		list.loading = false
		list.loadingMore = false
		list.skeletonSince = time.Time{}
	}
}

func (a *app) loadDiscoveryTab(force bool) {
	d := &a.discovery
	if d.client == nil || d.tab == "sites" || a.closed {
		return
	}
	kind := d.currentKind()
	list := d.listFor(kind)
	if list.loading || (!force && (list.loadingMore || list.feed.Fresh(time.Now()))) {
		return
	}
	if list.cancel != nil {
		list.cancel()
		list.cancel = nil
	}
	list.gen++
	gen := list.gen
	list.loading, list.loadingMore = true, false
	list.refreshFailed, list.moreFailed = false, false
	list.message, list.selected = "", -1
	list.skeletonSince = time.Time{}
	if force {
		list.scroll.Y = 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	list.cancel = cancel
	client, dispatch, previous := d.client, a.dispatch, list.feed
	update := func(fn func()) {
		guarded := func() {
			if !a.closed && list.gen == gen {
				fn()
			}
		}
		if dispatch == nil {
			guarded()
		} else {
			dispatch(guarded)
		}
	}
	work := func() {
		defer cancel()
		cached := client.Cached(kind)
		if previous.Updated.After(cached.Updated) {
			cached = previous
		}
		if len(cached.Subjects) > 0 {
			update(func() { list.feed = cached })
			if !force && cached.Fresh(time.Now()) {
				update(func() { list.loading, list.cancel = false, nil })
				return
			}
		}
		feed, err := client.Fetch(ctx, kind)
		var cacheErr error
		if err == nil {
			cacheErr = client.Save(feed)
		}
		update(func() {
			list.loading, list.cancel = false, nil
			if err != nil {
				list.refreshFailed = true
				if len(list.feed.Subjects) > 0 {
					list.message = "豆瓣暂时无法更新，正在显示上次的榜单。"
				} else {
					list.message = "豆瓣榜单暂时无法加载，可重试或浏览最近更新。"
				}
				return
			}
			list.feed = feed
			if cacheErr != nil {
				list.message = "榜单已更新，本地缓存保存失败；重启后可重新加载。"
			} else if force {
				a.setNotice("豆瓣榜单已更新")
			}
		})
	}
	if dispatch == nil {
		work()
	} else {
		go work()
	}
}

func (a *app) loadMoreDiscovery() {
	d := &a.discovery
	if d.client == nil || d.tab == "sites" || a.closed {
		return
	}
	kind := d.currentKind()
	list := d.listFor(kind)
	if list.loading || list.loadingMore || !list.feed.HasMore() {
		return
	}
	if list.cancel != nil {
		list.cancel()
		list.cancel = nil
	}
	list.gen++
	gen := list.gen
	list.loadingMore, list.moreFailed, list.message = true, false, ""
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	list.cancel = cancel
	client, dispatch, previous := d.client, a.dispatch, list.feed
	start := previous.Next
	update := func(fn func()) {
		guarded := func() {
			if !a.closed && list.gen == gen {
				fn()
			}
		}
		if dispatch == nil {
			guarded()
		} else {
			dispatch(guarded)
		}
	}
	work := func() {
		defer cancel()
		page, err := client.FetchPage(ctx, kind, start)
		var merged douban.Feed
		var cacheErr error
		if err == nil {
			merged = douban.MergePage(previous, page)
			if len(merged.Subjects) > 0 {
				cacheErr = client.Save(merged)
			}
		}
		update(func() {
			list.loadingMore, list.cancel = false, nil
			if err != nil {
				list.moreFailed = true
				list.message = "加载更多失败，可重试。"
				return
			}
			list.feed = merged
			if cacheErr != nil {
				list.message = "已加载更多，本地缓存保存失败。"
			}
		})
	}
	if dispatch == nil {
		work()
	} else {
		go work()
	}
}

// doubanScore finds a title's score on the cached Douban lists, by exact title.
// Scores are validated when read, so a match is a real score and a miss simply
// means this app does not know one.
func (a *app) doubanScore(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	for _, list := range a.discovery.allLists() {
		for _, subject := range list.feed.Subjects {
			if subject.Title == title && subject.Rating != "" {
				return subject.Rating
			}
		}
	}
	return ""
}

type homeTabSpec struct {
	key   string
	label string
}

// homeTabs are the home page's lists, in the order they show.
var homeTabs = []homeTabSpec{
	{string(douban.Hot), "实时热门"},
	{string(douban.Movie), "热门电影"},
	{string(douban.TV), "热门剧集"},
	{string(douban.Show), "热门综艺"},
	{string(douban.Animation), "热门动漫"},
	{string(douban.ShortDrama), "热门短剧"},
	{string(douban.Documentary), "热门纪录片"},
	{string(douban.Top250), "Top 250"},
	{"sites", "最近更新"},
}

// restoringLibraryConfig reports whether the app is asynchronously restoring a
// saved VOD configuration without a local disk snapshot, so homeView avoids
// flashing the welcome or add-source card before the config returns.
func (a *app) restoringLibraryConfig() bool {
	return a.library.root == nil && a.browser.configURL != "" && a.running(jobConfig) && !a.browser.importOpen
}

// homeView is the first page: the welcome before a source is imported, then
// the H1 focus split (continue watching + followed series) and the Douban
// discovery lists / latest site updates.
func (a *app) homeView(c *ui.Context) {
	cwEntries := a.continueWatching()
	favEntries := a.favorites.entries
	hasCW := len(cwEntries) > 0
	hasFav := len(favEntries) > 0
	restoring := a.restoringLibraryConfig()
	if a.library.root == nil && !restoring && !hasCW && !hasFav {
		a.welcomeView(c)
		return
	}
	// Shortcut rows keep their natural height. The page can scroll even in a
	// small window, while the recommendation grid retains a bounded viewport
	// for its own virtual scrolling.
	width, height := c.Size()
	d := &a.discovery
	list := d.current()
	hasMeta := d.tab != "sites" && !list.feed.Updated.IsZero()
	showMeta := d.tab != "sites" && (hasMeta || list.message == "")
	separateMetaRow := showMeta && width < 1080
	headerReserve := float32(160)
	if separateMetaRow {
		headerReserve = 194
	}
	recommendationHeight := max(float32(300), height-headerReserve)
	tab := 0
	for i, spec := range homeTabs {
		if d.tab == spec.key {
			tab = i
		}
	}
	p := paletteFor(c)
	renderRefreshButton := func() {
		if d.tab == "sites" || list.message != "" {
			return
		}
		tip := "刷新榜单"
		iconColor := p.textMuted
		if list.loading {
			tip = "刷新中…"
			iconColor = p.textFaint
		}
		btn := ui.ButtonBase(c.Key("discovery-refresh")).Size(30, 30).Shrink(0).Radius(8).Center().
			Cursor(ui.CursorPointer).Label("刷新榜单").Tooltip(tip).Disabled(list.loading)
		bg := p.controlBg
		border := p.borderControl
		if btn.Hovered() && !list.loading {
			bg = p.controlHover
			border = ui.RGBA(255, 255, 255, 0.20)
			iconColor = p.text
		}
		animIconColor := animateButtonChrome(btn, "disc-ref", bg, border, iconColor)
		applyPressPose(btn)
		btn.Children(func() {
			if list.loading {
				loadingIndicator(c, 13, p.textMuted)
			} else {
				ui.Icon(c, iconRefresh).Size(14, 14).TextColor(animIconColor).PassThrough()
			}
		})
		if btn.Clicked() {
			a.loadDiscoveryTab(true)
		}
	}
	renderCategoryButton := func() {
		if d.tab == "sites" || list.message != "" {
			return
		}
		btn := ui.Button(c, "全部分类 ›").Key("discovery-categories").Height(30).Padding(0, 10).Radius(8).Shrink(0).
			Cursor(ui.CursorPointer).Tooltip("打开影视分类")
		bg := p.controlBg
		border := p.borderControl
		fg := p.textMuted
		if btn.Hovered() {
			bg = p.accentSoft
			border = ui.RGBA(255, 126, 112, 0.56)
			fg = p.text
		}
		btn.Background(btn.AnimateColor("category-bg", bg, animColor)).
			Border(1, btn.AnimateColor("category-bd", border, animColor)).
			TextColor(animateButtonChrome(btn, "category-fg", bg, border, fg))
		applyPressPose(btn)
		if btn.Clicked() {
			a.push(routeDoubanCategories)
			a.loadDoubanCategory(false)
		}
	}
	renderDiscoveryMeta := func(separateRow bool) {
		if d.tab == "sites" {
			return
		}
		if hasMeta {
			ui.Text(c, "豆瓣榜单 · 更新于 "+list.feed.Updated.Local().Format("01-02 15:04")).
				FontSize(12).TextColor(p.textMuted).SingleLine().Shrink(0)
		}
		if separateRow {
			ui.Spacer(c)
		}
		renderCategoryButton()
		renderRefreshButton()
	}
	renderTabs := func(grow bool) {
		tabsBar := ui.ScrollHorizontal(c).Key("home-discovery-tabs").Label("榜单").
			Gap(14).Scrollbars(false).AlignItems(ui.End)
		if grow {
			tabsBar.Grow(1).MinWidth(0)
		} else {
			tabsBar.FillWidth()
		}
		tabsBar.Children(func() {
			for i, spec := range homeTabs {
				if underlineTab(c, "home-disc", "home-tab-"+spec.key, spec.label, tab == i).Shrink(0).Clicked() {
					if d.tab != spec.key {
						d.tab = spec.key
						a.loadDiscoveryTab(false)
					}
				}
			}
		})
	}
	ui.Scroll(c).Key("home-scroll").Label("首页内容").Fill().Gap(14).ScrollbarStyle(appScrollbar).Children(func() {
		if hasCW || hasFav {
			ui.Column(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
				switch {
				case hasCW && hasFav && width >= 860:
					ui.Row(c).Key("home-focus-split").FillWidth().Gap(14).AlignItems(ui.Start).Children(func() {
						ui.Column(c).Grow(61).MinWidth(0).Children(func() {
							a.homeContinueWatchingSection(c, cwEntries)
						})
						ui.Column(c).Grow(39).MinWidth(0).Children(func() {
							a.homeFavoritesColumn(c)
						})
					})
				case hasCW && hasFav:
					a.homeContinueWatchingSection(c, cwEntries)
					a.favoritesStrip(c)
				case hasCW:
					a.homeContinueWatchingSection(c, cwEntries)
				case hasFav:
					a.favoritesStrip(c)
				}
			})
		}
		if a.library.root == nil {
			if restoring {
				ui.Column(c.Key("home-restore")).FillWidth().Gap(12).Children(func() {
					horizontalTabsSkeleton(c, "home-restore-tabs-skel", []float32{54, 54, 54, 54, 54, 54, 68, 56})
					ui.Column(c.Key("home-restore-host")).FillWidth().Height(recommendationHeight).MinHeight(recommendationHeight).Clip().Children(func() {
						posterGridSkeleton(c, "home-restore-skeleton", "正在恢复片源…", true)
					})
				})
				return
			}
			ui.Box(c).FillWidth().Padding(0, scrollGutter, 0, 0).Children(func() {
				card := ui.Column(c).FillWidth().Padding(20).Gap(12).Radius(14)
				applyPane(card, p, p.paneMat)
				card.Children(func() {
					ui.Text(c, "添加片源，继续观看").FontSize(22).Bold()
					ui.Text(c, "观看记录和追剧仍保存在本机。重新添加片源后即可继续播放，也可直接打开或拖入本地视频文件。").TextColor(p.textMuted)
					ui.Row(c).Gap(10).Children(func() {
						if primaryButton(c, "添加片源").Clicked() {
							a.openImportDialog()
						}
						if glassButton(c, "打开本地视频").Clicked() {
							a.openLocalFileDialog()
						}
					})
				})
			})
			return
		}
		ui.Column(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(0).Children(func() {
			if separateMetaRow {
				renderTabs(false)
			} else {
				ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
					renderTabs(true)
					if showMeta {
						ui.Row(c).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() {
							renderDiscoveryMeta(false)
						})
					}
				})
			}
			if separateMetaRow {
				ui.Row(c).FillWidth().Padding(8, 0, 0, 0).Gap(8).AlignItems(ui.Center).Children(func() {
					renderDiscoveryMeta(true)
				})
			}
		})
		ui.Box(c.Key("home-disc-host")).Label("首页推荐").FillWidth().Height(recommendationHeight).MinHeight(recommendationHeight).Clip().Children(func() {
			ui.Column(c.Key("home-disc-tab-" + d.tab)).Fill().Gap(12).Transition(transTabPage).Children(func() {
				if d.tab == "sites" {
					a.feedView(c)
				} else {
					a.discoveryView(c)
				}
			})
		})
	})
}

func discoveryBadge(kind douban.Kind, subject douban.Subject) string {
	if kind == douban.Top250 && subject.Rank > 0 {
		if subject.Rating != "" {
			return fmt.Sprintf("#%d · 豆瓣 %s", subject.Rank, subject.Rating)
		}
		return fmt.Sprintf("#%d", subject.Rank)
	}
	if subject.Rating != "" {
		return fmt.Sprintf("豆瓣 %s", subject.Rating)
	}
	return "暂无评分"
}

const discoveryCardHeight = 252

// Use the actual first visible row to measure the column count. GridView can
// change columns after layout, so don't prefetch across a gap in InView.
func (a *app) discoveryGrid(
	c *ui.Context,
	state *ui.GridState,
	scroll *ui.ScrollState,
	kind douban.Kind,
	subjects []douban.Subject,
) (ui.Element, bool) {
	state.Key = func(i int) any { return subjects[i].ID }
	state.Label = func(i int) string { return "查找影片 " + subjects[i].Title }
	first, next, columns := -1, -1, 0
	var rowY float32
	var gap bool
	render := func(i int) {
		subject := subjects[i]
		card := ui.Box(c)
		visible := card.InView()
		if visible && (next >= 0 && i != next) {
			gap = true
		}

		if visible && !gap {
			y := card.Bounds().Y
			if first < 0 {
				first, rowY = i, y
			}
			if y-rowY < discoveryCardHeight/2 {
				columns++
			}
			next = i + 1
		}

		video := catalog.Video{
			ID:      catalog.ID(subject.ID),
			Name:    subject.Title,
			Remarks: subject.Episodes,
		}
		drawVideoCard(
			c,
			card,
			video,
			discoveryBadge(kind, subject),
			false,
			a.discovery.posters.image(c, subject.Cover, visible && !gap),
		)
		if card.Clicked() {
			a.openTitleWithScore(subject.Title, subject.Cover, nil, subject.Rating)
		}
	}

	grid := ui.GridView(
		c,
		state,
		len(subjects),
		152,
		discoveryCardHeight,
		render,
	).Gap(14).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Grow(1).FillWidth().TrackScroll(scroll)

	motion := ui.Local(grid, "poster-scroll", func() posterScroll { return posterScroll{} })
	layoutReady := first >= 0 && !gap
	// Keep one full row of data beyond the visible cards. Even when fast
	// scrolling pauses image prefetch, the next page can still be needed.
	needsPage := layoutReady && next+columns > len(subjects)
	if motion.paused(c, scroll.Y) || !layoutReady {
		return grid, needsPage
	}

	start, end := next, min(next+columns, len(subjects))
	if motion.up {
		start, end = max(0, first-columns), first
	}
	a.discovery.posters.prefetch(c, subjects[start:end])
	return grid, needsPage
}

// discoveryView is a Douban list. Douban names what is popular; choosing a
// poster looks for the title in the user's own library.
func (a *app) discoveryView(c *ui.Context) {
	kind := a.discovery.currentKind()
	list := a.discovery.listFor(kind)
	p := paletteFor(c)
	if list.message != "" {
		ui.Row(c).Key("discovery-message").FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).AlignItems(ui.Center).Transition(transInlineReveal).Children(func() {
			ui.Text(c, list.message).FontSize(13).Grow(1)
			if glassButton(c, "重试").Disabled(list.loading || list.loadingMore).Clicked() {
				if list.moreFailed && list.feed.HasMore() {
					a.loadMoreDiscovery()
				} else {
					a.loadDiscoveryTab(true)
				}
			}
		})
	}
	if len(list.feed.Subjects) == 0 {
		if list.loading {
			if skeletonReady(c, &list.skeletonSince, true, skeletonShowDelay) {
				posterGridSkeleton(c, "discovery-skeleton-"+string(kind), "正在加载豆瓣榜单…", true)
			} else {
				ui.Box(c.Key("discovery-wait-" + string(kind))).Grow(1).FillWidth().Label("正在加载豆瓣榜单…").PassThrough()
			}
		} else {
			list.skeletonSince = time.Time{}
			emptyStateWithAction(c, "暂无豆瓣榜单", "可查看片库最近更新，或直接搜索片名。", "看最近更新", func() {
				a.discovery.tab = "sites"
			})
		}
		return
	}
	list.skeletonSince = time.Time{}
	list.grid.Selected = &list.selected
	grid, needsPage := a.discoveryGrid(
		c.Key("discovery-grid-"+string(kind)),
		&list.grid,
		&list.scroll,
		kind,
		list.feed.Subjects,
	)
	// Arrows move the choice without opening it; a click or Enter opens it.
	if grid.Submitted() && list.selected >= 0 && list.selected < len(list.feed.Subjects) {
		subject := list.feed.Subjects[list.selected]
		list.selected = -1
		a.openTitleWithScore(subject.Title, subject.Cover, nil, subject.Rating)
	}
	if needsPage && !(list.refreshFailed || list.moreFailed) {
		a.loadMoreDiscovery()
	}
	if list.loadingMore {
		ui.Row(c).Key("discovery-load-more").FillWidth().Gap(8).AlignItems(ui.Center).Padding(2, 0).Transition(transInlineBanner).Children(func() {
			ui.Spacer(c)
			loadingIndicator(c, 12, p.textMuted)
			status := "正在加载更多…"
			if list.feed.Total > 0 {
				status = fmt.Sprintf("正在加载更多…（已显示 %d / %d）", len(list.feed.Subjects), list.feed.Total)
			}
			ui.Text(c, status).FontSize(13).FontFeatures("tnum").TextColor(p.textMuted).ContentTransition(ctNumeric)
			ui.Spacer(c)
		})
	}
}

func scrolledNearHomeListEnd(scroll *ui.ScrollState, lastY *float32) bool {
	movedDown := scroll.Y > *lastY
	*lastY = scroll.Y
	return movedDown && scroll.MaxY > 0 && scroll.MaxY-scroll.Y <= discoveryAutoLoadMargin
}

// A deliberate downward scroll can request more even when the list fits in
// the viewport or the previous page did not add another row.
func scrollPastHomeListEnd(event ui.InputEvent, scroll *ui.ScrollState) bool {
	return event.Kind == ui.InputScroll && !event.Momentum && event.Mods&(ui.Shift|ui.Ctrl) == 0 &&
		event.DY > 0 && event.DY >= max(event.DX, -event.DX) && scroll.Y >= scroll.MaxY
}
