package main

import (
	"context"
	"fmt"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/egoist/mygo/ui"
)

type doubanFilterOption struct {
	label string
	value string
	tag   string
}

type doubanCategoryType struct {
	tag        string
	label      string
	genreLabel string
	countries  []doubanFilterOption
	years      []doubanFilterOption
	genres     []doubanFilterOption
}

func doubanFilterOptions(values ...string) []doubanFilterOption {
	options := make([]doubanFilterOption, 0, len(values)+1)
	options = append(options, doubanFilterOption{label: "全部"})
	for _, value := range values {
		options = append(options, doubanFilterOption{label: value, value: value})
	}
	return options
}

var doubanCategoryYears = []doubanFilterOption{
	{label: "全部"},
	{label: "2026", value: "2026,2026"},
	{label: "2025", value: "2025,2025"},
	{label: "2024", value: "2024,2024"},
	{label: "2023", value: "2023,2023"},
	{label: "2022", value: "2022,2022"},
	{label: "2021", value: "2021,2021"},
	{label: "2020", value: "2020,2020"},
	{label: "2019", value: "2019,2019"},
	{label: "2010年代", value: "2010,2019"},
	{label: "2000年代", value: "2000,2009"},
	{label: "90年代", value: "1990,1999"},
	{label: "80年代", value: "1980,1989"},
	{label: "70年代", value: "1970,1979"},
	{label: "60年代", value: "1960,1969"},
	{label: "更早", value: "1,1959"},
}

// doubanCategoryTypes aligns with Douban's "选电影 / 选剧集" categories and only
// keeps verified single-country values, year_range buckets, standard genres,
// and tags-based variety formats recognized by new_search_subjects.
var doubanCategoryTypes = []doubanCategoryType{
	{
		tag:        "电影",
		label:      "电影",
		genreLabel: "题材",
		countries: doubanFilterOptions(
			"中国大陆", "美国", "中国香港", "中国台湾", "日本", "韩国",
			"英国", "法国", "德国", "意大利", "西班牙", "印度", "泰国",
			"俄罗斯", "加拿大", "澳大利亚", "爱尔兰", "瑞典", "巴西", "丹麦",
		),
		years: doubanCategoryYears,
		genres: doubanFilterOptions(
			"剧情", "喜剧", "爱情", "动作", "科幻", "动画", "悬疑", "犯罪",
			"惊悚", "冒险", "奇幻", "恐怖", "战争", "历史", "传记", "家庭",
			"音乐", "歌舞", "武侠", "灾难", "西部", "纪录片", "短片",
		),
	},
	{
		tag:        "电视剧",
		label:      "电视剧",
		genreLabel: "题材",
		countries: doubanFilterOptions(
			"中国大陆", "美国", "韩国", "日本", "英国", "中国香港", "中国台湾",
			"泰国", "法国", "德国", "意大利", "西班牙", "印度",
			"俄罗斯", "加拿大", "澳大利亚", "瑞典", "巴西", "丹麦", "爱尔兰",
		),
		years: doubanCategoryYears,
		genres: doubanFilterOptions(
			"剧情", "喜剧", "爱情", "悬疑", "犯罪", "古装", "武侠", "家庭",
			"科幻", "奇幻", "动作", "冒险", "惊悚", "恐怖", "历史", "战争",
			"传记", "动画", "音乐", "歌舞", "灾难",
		),
	},
	{
		tag:        "综艺",
		label:      "综艺",
		genreLabel: "形态",
		countries: doubanFilterOptions(
			"中国大陆", "韩国", "日本", "美国", "英国", "中国台湾", "中国香港",
		),
		years: doubanCategoryYears,
		genres: []doubanFilterOption{
			{label: "全部"},
			{label: "真人秀", value: "真人秀"},
			{label: "脱口秀", value: "脱口秀"},
			{label: "音乐", value: "音乐"},
			{label: "歌舞", value: "歌舞"},
			{label: "喜剧", value: "喜剧"},
			{label: "访谈", tag: "访谈"},
			{label: "选秀", tag: "选秀"},
			{label: "旅游", tag: "旅游"},
			{label: "亲子", tag: "亲子"},
			{label: "文化", tag: "文化"},
			{label: "职场", tag: "职场"},
			{label: "情感", tag: "情感"},
			{label: "演唱会", tag: "演唱会"},
			{label: "晚会", tag: "晚会"},
			{label: "美食", tag: "美食"},
		},
	},
	{
		tag:        "动画",
		label:      "动漫",
		genreLabel: "题材",
		countries: doubanFilterOptions(
			"日本", "中国大陆", "美国", "法国", "英国", "韩国", "中国香港", "中国台湾", "加拿大",
		),
		years: doubanCategoryYears,
		genres: doubanFilterOptions(
			"剧情", "喜剧", "奇幻", "冒险", "动作", "科幻", "爱情", "悬疑",
			"家庭", "儿童", "战争", "历史", "音乐", "惊悚", "运动", "武侠", "古装",
		),
	},
	{
		tag:        "纪录片",
		label:      "纪录片",
		genreLabel: "题材",
		countries: doubanFilterOptions(
			"中国大陆", "美国", "英国", "日本", "法国", "德国", "韩国",
			"加拿大", "中国香港", "中国台湾", "澳大利亚",
		),
		years: doubanCategoryYears,
		genres: doubanFilterOptions(
			"历史", "传记", "战争", "犯罪", "音乐", "运动", "家庭",
			"冒险", "悬疑", "剧情", "喜剧", "动画", "短片",
		),
	},
}

type doubanCategoryBrowser struct {
	typeIndex     int
	countryIndex  int
	yearIndex     int
	genreIndex    int
	feed          douban.CategoryFeed
	loading       bool
	loadingMore   bool
	moreFailed    bool
	message       string
	skeletonSince time.Time
	selected      int
	grid          ui.GridState
	scroll        ui.ScrollState
	lastScrollY   float32
	cancel        context.CancelFunc
	gen           uint64
}

func clampFilterIndex(index, count int) int {
	if index < 0 || index >= count {
		return 0
	}
	return index
}

func (b *doubanCategoryBrowser) filter() douban.CategoryFilter {
	typeIndex := clampFilterIndex(b.typeIndex, len(doubanCategoryTypes))
	spec := doubanCategoryTypes[typeIndex]
	countryIndex := clampFilterIndex(b.countryIndex, len(spec.countries))
	yearIndex := clampFilterIndex(b.yearIndex, len(spec.years))
	genreIndex := clampFilterIndex(b.genreIndex, len(spec.genres))
	genreOption := spec.genres[genreIndex]
	tags := spec.tag
	if genreOption.tag != "" {
		tags += "," + genreOption.tag
	}
	return douban.CategoryFilter{
		Tags:      tags,
		Genres:    genreOption.value,
		Countries: spec.countries[countryIndex].value,
		YearRange: spec.years[yearIndex].value,
		Sort:      "U",
	}
}

func (b *doubanCategoryBrowser) ensureSelection() {
	b.typeIndex = clampFilterIndex(b.typeIndex, len(doubanCategoryTypes))
	spec := doubanCategoryTypes[b.typeIndex]
	b.countryIndex = clampFilterIndex(b.countryIndex, len(spec.countries))
	b.yearIndex = clampFilterIndex(b.yearIndex, len(spec.years))
	b.genreIndex = clampFilterIndex(b.genreIndex, len(spec.genres))
}

func (a *app) stopDoubanCategory() {
	b := &a.doubanCategory
	b.gen++
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	b.loading = false
	b.loadingMore = false
	b.moreFailed = false
	b.message = ""
}

func (a *app) changeDoubanCategoryType(typeIndex int) {
	a.changeDoubanCategory(typeIndex, 0, 0, 0)
}

func (a *app) changeDoubanCategory(typeIndex, countryIndex, yearIndex, genreIndex int) {
	b := &a.doubanCategory
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	b.gen++
	b.typeIndex = typeIndex
	b.countryIndex = countryIndex
	b.yearIndex = yearIndex
	b.genreIndex = genreIndex
	b.ensureSelection()
	b.feed = douban.CategoryFeed{}
	b.loading = false
	b.loadingMore = false
	b.moreFailed = false
	b.message = ""
	b.scroll.Y = 0
	b.lastScrollY = 0
	b.skeletonSince = time.Time{}
	a.loadDoubanCategory(false)
}

func (a *app) loadDoubanCategory(force bool) {
	b := &a.doubanCategory
	if a.discovery.client == nil || a.closed || a.route() != routeDoubanCategories {
		return
	}
	b.ensureSelection()
	filter := b.filter()
	if b.loading || (!force && b.feed.Filter.Equal(filter) && b.feed.Fresh(time.Now())) {
		return
	}
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	b.gen++
	gen := b.gen
	b.loading = true
	b.loadingMore = false
	b.moreFailed = false
	b.message = ""
	b.skeletonSince = time.Time{}
	b.selected = -1
	if force {
		b.scroll.Y = 0
		b.lastScrollY = 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	b.cancel = cancel
	client, dispatch, previous := a.discovery.client, a.dispatch, b.feed
	if !previous.Filter.Equal(filter) {
		previous = douban.CategoryFeed{}
	}
	update := func(fn func()) {
		guarded := func() {
			if !a.closed && b.gen == gen {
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
		cached := client.CachedCategory(filter)
		if previous.Updated.After(cached.Updated) {
			cached = previous
		}
		if len(cached.Subjects) > 0 {
			update(func() { b.feed = cached })
			if !force && cached.Fresh(time.Now()) {
				update(func() { b.loading, b.cancel = false, nil })
				return
			}
		}
		page, err := client.FetchCategoryPage(ctx, filter, 0)
		var cacheErr error
		var feed douban.CategoryFeed
		if err == nil {
			feed = douban.MergeCategoryPage(douban.CategoryFeed{}, page)
			if len(feed.Subjects) > 0 {
				cacheErr = client.SaveCategory(feed)
			}
		}
		update(func() {
			b.loading, b.cancel = false, nil
			if err != nil {
				if len(b.feed.Subjects) > 0 {
					b.message = "豆瓣分类暂时无法更新，正在显示上次结果。"
				} else {
					b.message = "豆瓣分类暂时无法加载，可重试。"
				}
				return
			}
			b.feed = feed
			if cacheErr != nil {
				b.message = "分类已更新，本地缓存保存失败。"
			} else if force {
				a.setNotice("豆瓣分类已更新")
			}
		})
	}
	if dispatch == nil {
		work()
	} else {
		go work()
	}
}

func (a *app) loadMoreDoubanCategory() {
	b := &a.doubanCategory
	if a.discovery.client == nil || a.closed || a.route() != routeDoubanCategories || b.loading || b.loadingMore || b.moreFailed || !b.feed.HasMore {
		return
	}
	b.gen++
	gen := b.gen
	b.loadingMore = true
	b.moreFailed = false
	b.message = ""
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	b.cancel = cancel
	client, dispatch, previous := a.discovery.client, a.dispatch, b.feed
	filter := b.filter()
	start := previous.Next
	update := func(fn func()) {
		guarded := func() {
			if !a.closed && b.gen == gen {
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
		page, err := client.FetchCategoryPage(ctx, filter, start)
		var merged douban.CategoryFeed
		var cacheErr error
		if err == nil {
			merged = douban.MergeCategoryPage(previous, page)
			if len(merged.Subjects) > 0 {
				cacheErr = client.SaveCategory(merged)
			}
		}
		update(func() {
			b.loadingMore, b.cancel = false, nil
			if err != nil {
				b.moreFailed = true
				b.message = "加载更多失败，可重试。"
				return
			}
			b.feed = merged
			if cacheErr != nil {
				b.message = "已加载更多，本地缓存保存失败。"
			}
		})
	}
	if dispatch == nil {
		work()
	} else {
		go work()
	}
}

func (a *app) renderDoubanFilterRow(c *ui.Context, p appPalette, typeTag, dimKey, rowLabel string, options []doubanFilterOption, selectedIndex int, onSelect func(int)) {
	ui.Row(c.Key("douban-category-row-"+dimKey)).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Text(c, rowLabel).Width(32).Shrink(0).FontSize(12).TextColor(p.textFaint).SingleLine()
		ui.ScrollHorizontal(c.Key("douban-category-" + dimKey + "-" + typeTag)).Label(rowLabel).Grow(1).MinWidth(0).Gap(6).Scrollbars(false).AlignItems(ui.Center).Children(func() {
			for i, option := range options {
				selected := i == selectedIndex
				btn := ui.Button(c, option.label).
					Key("douban-category-"+dimKey+"-"+typeTag+"-"+option.label).
					Padding(4, 10).Radius(7).FontSize(12.5).Shrink(0).
					Cursor(ui.CursorPointer).
					Role(ui.RoleTab).AccessSelected(selected)
				if option.value == "" && option.tag == "" {
					btn.Label("全部" + rowLabel)
				}
				bg, border, fg := ui.Transparent, ui.Transparent, p.textMuted
				if selected {
					bg, border, fg = p.accentSoft, p.accentBorder, p.accentText
				} else if btn.Hovered() {
					bg, border, fg = p.surfaceHover, p.borderControl, p.text
				}
				btn.Background(btn.AnimateColor("category-filter-bg", bg, animColor)).
					Border(1, btn.AnimateColor("category-filter-bd", border, animColor)).
					TextColor(animateButtonChrome(btn, "category-filter-fg", bg, border, fg))
				applyPressPose(btn)
				if btn.Clicked() && selectedIndex != i {
					onSelect(i)
				}
			}
		})
	})
}

func (a *app) doubanCategoryView(c *ui.Context) {
	b := &a.doubanCategory
	b.ensureSelection()
	if !b.feed.Filter.Equal(b.filter()) && !b.loading && b.message == "" {
		a.loadDoubanCategory(false)
	}
	p := paletteFor(c)
	spec := doubanCategoryTypes[b.typeIndex]

	// Keep the filter rows anchored above a single vertical scroller (the poster
	// grid) so the page never shows competing vertical scrollbars.
	ui.Column(c.Key("douban-category-page")).Label("豆瓣分类").Fill().Gap(10).Children(func() {
		ui.Row(c.Key("douban-category-toolbar")).FillWidth().Padding(0, scrollGutter, 0, 0).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.ScrollHorizontal(c.Key("douban-category-types")).Label("内容类型").Grow(1).MinWidth(0).Gap(18).Scrollbars(false).AlignItems(ui.Center).Children(func() {
				for i, item := range doubanCategoryTypes {
					if underlineTab(c, "douban-category-type", item.tag, item.label, i == b.typeIndex).Shrink(0).Clicked() {
						if b.typeIndex == i {
							continue
						}
						a.changeDoubanCategoryType(i)
					}
				}
			})

			refresh := ui.ButtonBase(c.Key("douban-category-refresh")).Size(30, 30).Shrink(0).Radius(8).Center().
				Cursor(ui.CursorPointer).Label("刷新分类").Tooltip("刷新分类")
			bg, border, fg := p.controlBg, p.borderControl, p.textMuted
			if refresh.Hovered() {
				bg, border, fg = p.controlHover, ui.RGBA(255, 255, 255, 0.20), p.text
			}
			refresh.Background(refresh.AnimateColor("category-refresh-bg", bg, animColor)).
				Border(1, refresh.AnimateColor("category-refresh-bd", border, animColor)).
				TextColor(animateButtonChrome(refresh, "category-refresh-fg", bg, border, fg))
			applyPressPose(refresh).Children(func() {
				if b.loading {
					loadingIndicator(c, 13, p.textMuted)
				} else {
					ui.Icon(c, iconRefresh).Size(14, 14).TextColor(fg).PassThrough()
				}
			})
			if refresh.Clicked() && !b.loading {
				a.loadDoubanCategory(true)
			}
		})

		ui.Column(c.Key("douban-category-filters")).FillWidth().Gap(6).Children(func() {
			a.renderDoubanFilterRow(c, p, spec.tag, "country", "地区", spec.countries, b.countryIndex, func(i int) {
				a.changeDoubanCategory(b.typeIndex, i, b.yearIndex, b.genreIndex)
			})
			a.renderDoubanFilterRow(c, p, spec.tag, "year", "年份", spec.years, b.yearIndex, func(i int) {
				a.changeDoubanCategory(b.typeIndex, b.countryIndex, i, b.genreIndex)
			})
			a.renderDoubanFilterRow(c, p, spec.tag, "genre", spec.genreLabel, spec.genres, b.genreIndex, func(i int) {
				a.changeDoubanCategory(b.typeIndex, b.countryIndex, b.yearIndex, i)
			})
		})

		if b.message != "" && len(b.feed.Subjects) > 0 {
			ui.Row(c.Key("douban-category-message")).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, b.message).FontSize(13).Grow(1)
				if glassButton(c, "重试").Disabled(b.loading || b.loadingMore).Clicked() {
					if b.moreFailed && b.feed.HasMore {
						a.loadMoreDoubanCategory()
					} else {
						a.loadDoubanCategory(true)
					}
				}
			})
		}

		ui.Column(c.Key("douban-category-grid-host")).Label("影视列表").FillWidth().Grow(1).MinHeight(0).Gap(8).Clip().Children(func() {
			if len(b.feed.Subjects) == 0 {
				if b.loading {
					if skeletonReady(c, &b.skeletonSince, true, skeletonShowDelay) {
						posterGridSkeleton(c, "douban-category-skeleton", "正在加载分类…", true)
					} else {
						ui.Box(c.Key("douban-category-wait")).Grow(1).FillWidth().Label("正在加载分类…").PassThrough()
					}
				} else if b.message != "" {
					emptyStateWithAction(c, "豆瓣分类暂时无法加载", b.message, "重试", func() { a.loadDoubanCategory(true) })
				} else {
					emptyStateWithAction(c, "暂无分类结果", "可切换其他分类后重试。", "重试", func() { a.loadDoubanCategory(true) })
				}
				return
			}
			b.skeletonSince = time.Time{}
			b.grid.Selected = &b.selected
			b.grid.Key = func(i int) any { return b.feed.Subjects[i].ID }
			b.grid.Label = func(i int) string { return "查找影片 " + b.feed.Subjects[i].Title }
			grid := ui.GridView(c.Key("douban-category-grid"), &b.grid, len(b.feed.Subjects), 152, 252, func(i int) {
				subject := b.feed.Subjects[i]
				card := a.videoCard(c, catalog.Video{ID: catalog.ID(subject.ID), Name: subject.Title, Pic: subject.Cover, Remarks: subject.Episodes}, discoveryBadge(douban.Movie, subject), false)
				if card.Clicked() {
					a.openTitleWithScore(subject.Title, subject.Cover, nil, subject.Rating)
				}
			}).Gap(14).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Grow(1).FillWidth().TrackScroll(&b.scroll)
			grid.HandleInput(func(event ui.InputEvent) bool {
				if !scrollPastHomeListEnd(event, &b.scroll) || !b.canAutoLoadMore() {
					return false
				}
				a.loadMoreDoubanCategory()
				return true
			})
			if grid.Submitted() && b.selected >= 0 && b.selected < len(b.feed.Subjects) {
				subject := b.feed.Subjects[b.selected]
				b.selected = -1
				a.openTitleWithScore(subject.Title, subject.Cover, nil, subject.Rating)
			}
			if scrolledNearHomeListEnd(&b.scroll, &b.lastScrollY) && b.canAutoLoadMore() {
				a.loadMoreDoubanCategory()
			}
			// Keep a stable footer whenever another page exists. The footer must
			// remain in the layout even when the grid can scroll. Otherwise the
			// button's own height changes scroll.MaxY, which makes the button
			// repeatedly mount and unmount during hover-triggered repaints.
			if b.feed.HasMore {
				ui.Row(c.Key("douban-category-load-more")).FillWidth().Height(34).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() {
					if b.loadingMore {
						ui.Spacer(c)
						loadingIndicator(c, 12, p.textMuted)
						ui.Text(c, fmt.Sprintf("正在加载更多…（已显示 %d 条）", len(b.feed.Subjects))).FontSize(13).TextColor(p.textMuted).ContentTransition(ctNumeric)
						ui.Spacer(c)
						return
					}
					if b.scroll.MaxY > 0 {
						return
					}
					ui.Spacer(c)
					if glassButton(c, "加载更多").Clicked() {
						a.loadMoreDoubanCategory()
					}
					ui.Spacer(c)
				})
			}
		})
	})
}

func (b *doubanCategoryBrowser) canAutoLoadMore() bool {
	return !b.loading && !b.loadingMore && !b.moreFailed && b.feed.HasMore
}
