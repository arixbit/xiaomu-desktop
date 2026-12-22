package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/egoist/mygo/ui"
)

const (
	sourcesTwoColumnAt  float32 = 920
	sourcesInspectorW   float32 = 324
	sourcesProfileMaxH  float32 = 304
	sourcesFilterAll    int     = 0
	sourcesFilterPan    int     = 1
	sourcesFilterReg    int     = 2
	sourcesFilterFailed int     = 3
)

type sourcesSiteStats struct {
	healthy        int
	panVisible     int
	regularVisible int
	failed         int
	unsupported    int
}

func (a *app) collectSourcesSiteStats() sourcesSiteStats {
	var st sourcesSiteStats
	for i := range a.library.documents {
		doc := &a.library.documents[i]
		for _, site := range doc.doc.Sites {
			if site.Kind.Unsupported() {
				st.unsupported++
				continue
			}
			entry := library.Entry{Site: site, Config: doc.doc, Line: doc.line}
			if a.isSiteFailed(entry.Key()) {
				st.failed++
				continue
			}
			st.healthy++
			if isPanSiteKind(site.Kind) {
				st.panVisible++
			} else {
				st.regularVisible++
			}
		}
	}
	return st
}

func (a *app) liveSourceChannelCount(index int) int {
	if index < 0 || index >= len(a.live.sources) {
		return 0
	}
	if index == a.live.selectedSource && len(a.live.channels) > 0 {
		return len(a.live.channels)
	}
	src := a.live.sources[index]
	if len(src.Channels) > 0 {
		return len(src.Channels)
	}
	if key := liveSourceCacheKey(src); key != "" {
		if cached := a.activeLiveChannelCache()[key]; len(cached) > 0 {
			return len(cached)
		}
	}
	return 0
}

func (a *app) totalLiveChannelCount() int {
	if len(a.live.sources) == 0 {
		return len(a.live.channels)
	}
	total := 0
	for i := range a.live.sources {
		total += a.liveSourceChannelCount(i)
	}
	return total
}

func (a *app) totalMediaServerCount() int {
	return len(a.media.servers) + len(a.smbServers()) + len(a.openList.servers) + len(a.webdav.servers)
}

func (a *app) liveSourceSubtitle(index int, src iptv.Source) string {
	var parts []string
	if a.live.url != "" {
		lower := strings.ToLower(strings.TrimSpace(src.URL))
		if lower == "" {
			lower = strings.ToLower(strings.TrimSpace(a.live.url))
		}
		switch {
		case strings.Contains(lower, ".m3u"):
			parts = append(parts, "独立 M3U 订阅")
		case strings.Contains(lower, ".txt"):
			parts = append(parts, "独立 TXT 订阅")
		default:
			parts = append(parts, "独立直播订阅")
		}
	} else {
		parts = append(parts, "影视配置附带")
	}
	epg := strings.TrimSpace(src.EPG)
	if epg == "" {
		if key := liveSourceCacheKey(src); key != "" {
			epg = strings.TrimSpace(a.activeLiveEPGCache()[key])
		}
	}
	if epg == "" && index == a.live.selectedSource {
		epg = strings.TrimSpace(a.live.epgURL)
	}
	if epg != "" {
		parts = append(parts, "含 EPG 节目单")
	}
	if n := a.liveSourceChannelCount(index); n > 0 {
		parts = append(parts, fmt.Sprintf("%d 个频道", n))
	}
	return strings.Join(parts, " · ")
}

func (a *app) sourcesUseTwoColumns(c *ui.Context) bool {
	winW, _ := c.Size()
	return winW >= sourcesTwoColumnAt
}

func (a *app) sourcesSiteGridColumns(c *ui.Context, twoCol bool) int {
	winW, _ := c.Size()
	sidebarW := float32(68)
	if !a.sidebarCollapsed && winW >= 820 {
		sidebarW = 196
	}
	avail := winW - sidebarW - 72
	if twoCol {
		avail -= sourcesInspectorW + 14
	}
	switch {
	case avail >= 560:
		return 3
	case avail >= 340:
		return 2
	default:
		return 1
	}
}

// sourcesView is the Sources page: VOD sites + multi-profile switcher +
// cloud-drive authorization, live subscriptions, and user media servers.
func (a *app) sourcesView(c *ui.Context) {
	if a.sourcesTab < 0 || a.sourcesTab > 2 {
		a.sourcesTab = 0
	}
	if a.sourcesSiteFilter < sourcesFilterAll || a.sourcesSiteFilter > sourcesFilterFailed {
		a.sourcesSiteFilter = sourcesFilterAll
	}
	l := &a.library
	p := paletteFor(c)
	stats := a.collectSourcesSiteStats()
	if a.sourcesSiteFilter == sourcesFilterFailed && stats.failed == 0 {
		a.sourcesSiteFilter = sourcesFilterAll
	}
	liveChannels := a.totalLiveChannelCount()
	mediaServers := a.totalMediaServerCount()
	switchingSource := a.running(jobSourceProfile)

	vodTabText := "影视点播"
	if stats.healthy > 0 {
		vodTabText = fmt.Sprintf("影视点播（%d 站）", stats.healthy)
	}
	liveTabText := "直播源"
	if liveChannels > 0 {
		liveTabText = fmt.Sprintf("直播源（%d 频道）", liveChannels)
	}
	mediaTabText := "媒体库"
	if mediaServers > 0 {
		mediaTabText = fmt.Sprintf("媒体库（%d）", mediaServers)
	}

	ui.Column(c).Fill().Gap(12).Children(func() {
		ui.Row(c).FillWidth().Padding(0, scrollGutter, 0, 0).Wrap().Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).Gap(22).AlignItems(ui.End).Children(func() {
				if underlineTab(c, "sources-pillar", "sources-tab-vod", vodTabText, a.sourcesTab == 0).Label("影视点播").Clicked() {
					if a.sourcesTab != 0 {
						a.sourcesTab = 0
						a.clearArmed()
					}
				}
				if underlineTab(c, "sources-pillar", "sources-tab-live", liveTabText, a.sourcesTab == 1).Label("直播源").Clicked() {
					if a.sourcesTab != 1 {
						a.sourcesTab = 1
						a.clearArmed()
					}
				}
				if underlineTab(c, "sources-pillar", "sources-tab-media", mediaTabText, a.sourcesTab == 2).Label("媒体库").Clicked() {
					if a.sourcesTab != 2 {
						a.sourcesTab = 2
						a.clearArmed()
					}
				}
			})
			ui.Row(c).Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
				if a.sourcesTab == 0 {
					if l.root != nil && (a.speedTest.running || len(a.speedTestEntries()) > 0) {
						if a.speedTest.running {
							if glassButton(c, "停止测速").Clicked() {
								a.cancelSourceSpeedTest()
								a.setNotice("已停止测速")
							}
						} else if glassButton(c, "重新测速").Clicked() {
							a.startSourceSpeedTest()
						}
					}
					importBtnLabel := "添加片源"
					if l.root != nil {
						importBtnLabel = "更换片源"
					}
					if primaryButton(c, importBtnLabel).Disabled(switchingSource).Clicked() {
						a.openImportDialog()
					}
				} else if a.sourcesTab == 2 {
					if primaryButton(c, "添加服务器").Clicked() {
						a.openAddMediaServer("")
					}
				} else {
					if a.live.url != "" {
						liveRefreshLabel := "刷新直播"
						if a.running(jobLive) {
							liveRefreshLabel = "刷新中…"
						}
						if glassButton(c, liveRefreshLabel).Disabled(switchingSource || a.running(jobLive)).Clicked() {
							a.refreshLive(a.live.url)
						}
					}
					liveBtnLabel := "添加直播源"
					if a.live.url != "" {
						liveBtnLabel = "更换直播源"
					}
					if primaryButton(c, liveBtnLabel).Disabled(switchingSource).Clicked() {
						a.openLiveDialog()
					}
				}
			})
		})
		if a.speedTest.running {
			banner := ui.Row(c.Key("speed-progress")).FillWidth().Margin(0, scrollGutter, 0, 0).Padding(8, 12).Gap(10).
				AlignItems(ui.Center).Transition(transInlineBanner)
			applyInnerSurface(banner, p, 9).Children(func() {
				loadingIndicator(c, 12, p.accent)
				ui.Text(c, fmt.Sprintf("测速中 %d/%d…", a.speedTest.done, a.speedTest.total)).
					FontSize(listSummaryFontSize).FontFeatures("tnum").TextColor(p.textMuted).ContentTransition(ctNumeric)
				if a.speedTest.total > 0 {
					ui.Progress(c, float64(a.speedTest.done)/float64(a.speedTest.total)).Grow(1).Label("测速进度")
				}
			})
		}
		ui.Box(c.Key("sources-tab-host")).Grow(1).FillWidth().MinHeight(0).Clip().Children(func() {
			ui.Box(c.Key(fmt.Sprintf("sources-tab-%d", a.sourcesTab))).Fill().Transition(transTabPage).Children(func() {
				switch a.sourcesTab {
				case 0:
					a.sourcesVODTab(c, stats)
				case 1:
					a.sourcesLiveTab(c, liveChannels)
				default:
					a.sourcesMediaTab(c)
				}
			})
		})
	})
}

func (a *app) sourcesVODTab(c *ui.Context, stats sourcesSiteStats) {
	p := paletteFor(c)
	twoCol := a.sourcesUseTwoColumns(c)
	cols := a.sourcesSiteGridColumns(c, twoCol)

	renderInspector := func() {
		a.sourceProfilesPanel(c, false, 0)
		panCard := ui.Column(c).FillWidth().Padding(15, 16).Gap(10)
		applySurface(panCard, p, 14).Children(func() {
			a.panCredentialsSection(c)
		})
	}

	if twoCol {
		ui.Row(c).Fill().Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() {
				a.sourcesSitesPanel(c, stats, cols, true)
			})
			ui.Scroll(c).Key("sources-vod-inspector").Width(sourcesInspectorW).FillHeight().Gap(12).ScrollbarStyle(appScrollbar).Children(renderInspector)
		})
		return
	}

	ui.Scroll(c).Key("sources-scroll-vod").Grow(1).FillWidth().MinHeight(0).Padding(0, scrollGutter, 0, 0).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
		a.sourcesSitesPanel(c, stats, cols, false)
		renderInspector()
	})
}

func (a *app) sourcesSitesPanel(c *ui.Context, stats sourcesSiteStats, cols int, fillHeight bool) {
	l := &a.library
	p := paletteFor(c)
	card := ui.Column(c).FillWidth().Clip()
	if fillHeight {
		card.FillHeight().MinHeight(0)
	}
	applySurface(card, p, 14).Children(func() {
		// Toolbar header
		ui.Column(c).FillWidth().Padding(14, 18, 0, 18).Gap(10).Children(func() {
			ui.Row(c).FillWidth().Wrap().Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "可用站点").FontSize(15.5).Bold()
					ui.Text(c, "点击站点直接进入分类浏览").FontSize(12).TextColor(p.textFaint)
				})
				if stats.healthy > 1 && a.sourcesSiteFilter != sourcesFilterFailed {
					sortText := "默认顺序"
					if a.sourcesSortByLatency {
						sortText = "延迟从快到慢"
					}
					sortBtn := ui.ButtonBase(c.Key("sources-sort-latency")).Padding(4, 9).Radius(7).Cursor(ui.CursorPointer).Label("切换排序")
					bg := p.surfaceSubtle
					bd := p.border
					fg := p.textMuted
					if a.sourcesSortByLatency {
						bg = p.accentSoft
						bd = p.accentBorder
						fg = p.accentLightText
					} else if sortBtn.Hovered() {
						bg = p.surfaceHover
						bd = p.borderControl
						fg = p.text
					}
					animFg := animateButtonChrome(sortBtn, "sort-btn", bg, bd, fg)
					applyPressPose(sortBtn)
					sortBtn.Children(func() {
						ui.Text(c, sortText).FontSize(11.5).TextColor(animFg).SingleLine().PassThrough()
					})
					if sortBtn.Clicked() {
						a.sourcesSortByLatency = !a.sourcesSortByLatency
					}
				}
			})

			ui.Row(c).FillWidth().Wrap().Gap(18).AlignItems(ui.End).Children(func() {
				if underlineTab(c, "sources-filter", "sources-filter-all", fmt.Sprintf("全部 (%d)", stats.healthy), a.sourcesSiteFilter == sourcesFilterAll).Label("全部").Clicked() {
					a.sourcesSiteFilter = sourcesFilterAll
				}
				if underlineTab(c, "sources-filter", "sources-filter-pan", fmt.Sprintf("网盘站 (%d)", stats.panVisible), a.sourcesSiteFilter == sourcesFilterPan).Label("网盘站").Clicked() {
					a.sourcesSiteFilter = sourcesFilterPan
				}
				if underlineTab(c, "sources-filter", "sources-filter-regular", fmt.Sprintf("常规站 (%d)", stats.regularVisible), a.sourcesSiteFilter == sourcesFilterReg).Label("常规站").Clicked() {
					a.sourcesSiteFilter = sourcesFilterReg
				}
				if stats.failed > 0 || a.sourcesSiteFilter == sourcesFilterFailed {
					if underlineTab(c, "sources-filter", "sources-filter-failed", fmt.Sprintf("失效 (%d)", stats.failed), a.sourcesSiteFilter == sourcesFilterFailed).Label("失效").Clicked() {
						a.sourcesSiteFilter = sourcesFilterFailed
					}
				}
			})
		})
		ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()

		// Scrollable sites body
		renderBody := func() {
			if a.running(jobConfig) && l.root == nil {
				ui.Row(c.Key("config-loading-row")).Padding(24, 0).Gap(8).Center().Transition(transInlineBanner).Children(func() {
					loadingIndicator(c, 14, p.accent)
					ui.Text(c, "正在加载影视配置…").FontSize(13).TextColor(p.textMuted)
				})
				return
			}
			if l.root == nil && len(l.documents) == 0 {
				ui.Column(c).FillWidth().Padding(40, 20).Gap(10).Center().Children(func() {
					ui.Text(c, "还没有导入影视片源").FontSize(15.5).Bold()
					ui.Text(c, "点击右上角「添加片源」粘贴配置地址，小幕会自动识别并测速所有可用站点。").
						FontSize(12.5).TextColor(p.textMuted)
					if primaryButton(c, "添加片源").Label("空态添加片源").Disabled(a.running(jobSourceProfile)).Clicked() {
						a.openImportDialog()
					}
				})
				return
			}

			multiLine := len(l.documents) > 1
			renderedSites := 0
			for i := range l.documents {
				renderedSites += a.documentSites(c, &l.documents[i], cols, multiLine)
			}

			if renderedSites == 0 {
				var title, sub string
				switch {
				case a.sourcesSiteFilter == sourcesFilterFailed:
					title = "当前没有失效站点"
					sub = "所有站点均正常响应。"
				case stats.healthy == 0 && stats.failed > 0:
					title = "当前没有可用站点"
					sub = "可切换至「失效」标签查看详情，或点击右上角「重新测速」复检。"
				case a.sourcesSiteFilter == sourcesFilterPan:
					title = "当前片源中没有可用的网盘站点"
					sub = "导入包含夸克 / 阿里云盘 / UC 站点的配置后，会在这里自动分类展示。"
				case a.sourcesSiteFilter == sourcesFilterReg:
					title = "当前片源中没有可用的常规站点"
				default:
					title = "当前配置暂无可用站点"
				}
				ui.Column(c).FillWidth().Padding(36, 16).Gap(6).Center().Children(func() {
					ui.Text(c, title).FontSize(14).Bold()
					if sub != "" {
						ui.Text(c, sub).FontSize(12.5).TextColor(p.textMuted)
					}
				})
			}
		}

		if fillHeight {
			ui.Scroll(c).Key("sources-sites-scroll").Grow(1).FillWidth().MinHeight(0).Padding(14, 18, 16, 18).Gap(14).ScrollbarStyle(appScrollbar).Children(renderBody)
		} else {
			ui.Column(c).FillWidth().Padding(14, 18, 16, 18).Gap(14).Children(renderBody)
		}

		// Compact bottom legend & status bar
		if l.root != nil || len(l.documents) > 0 {
			ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
			ui.Row(c).FillWidth().Padding(9, 18).Wrap().Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).
				Background(ui.RGBA(0, 0, 0, 0.12)).Children(func() {
				ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
					siteLegendItem(c, p.success, "<300ms 极快")
					siteLegendItem(c, ui.Hex("#64c98b"), "正常")
					siteLegendItem(c, p.warning, "≥1.2s 偏慢")
				})
				var parts []string
				parts = append(parts, fmt.Sprintf("可用 %d 站", stats.healthy))
				if stats.failed > 0 {
					parts = append(parts, fmt.Sprintf("%d 个失效站点", stats.failed))
				}
				if stats.unsupported > 0 {
					parts = append(parts, fmt.Sprintf("%d 个暂不兼容站点", stats.unsupported))
				}
				ui.Text(c, strings.Join(parts, " · ")).FontSize(11.5).FontFeatures("tnum").TextColor(p.textFaint)
			})
		}
	})
}

func siteLegendItem(c *ui.Context, dotColor ui.Color, label string) {
	p := paletteFor(c)
	ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(dotColor).PassThrough()
		ui.Text(c, label).FontSize(11).TextColor(p.textFaint).SingleLine()
	})
}

func (a *app) sourcesLiveTab(c *ui.Context, liveChannels int) {
	p := paletteFor(c)
	twoCol := a.sourcesUseTwoColumns(c)

	renderMain := func(fillHeight bool) {
		if len(a.live.sources) == 0 {
			emptyCard := ui.Column(c).FillWidth().Padding(40, 24).Gap(10).Center()
			if fillHeight {
				emptyCard.FillHeight()
			}
			applySurface(emptyCard, p, 14).Children(func() {
				ui.Text(c, "还没有可用的直播来源").FontSize(16).Bold()
				ui.Text(c, "添加 M3U / M3U8 或 TXT 频道表地址，即可在「直播」页分组看电视。").
					FontSize(13).TextColor(p.textMuted)
				if primaryButton(c, "添加直播源").Label("空态添加直播源").Disabled(a.running(jobSourceProfile)).Clicked() {
					a.openLiveDialog()
				}
			})
			return
		}

		card := ui.Column(c).FillWidth().Clip()
		if fillHeight {
			card.FillHeight().MinHeight(0)
		}
		applySurface(card, p, 14).Children(func() {
			ui.Row(c).FillWidth().Padding(14, 18).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Grow(1).MinWidth(0).Children(func() {
					ui.Text(c, fmt.Sprintf("已识别的直播来源（%d 个）", len(a.live.sources))).FontSize(15.5).Bold().SingleLine()
					if liveChannels > 0 {
						ui.Text(c, fmt.Sprintf("%d 频道", liveChannels)).
							Padding(2, 8).Radius(99).FontSize(11).Bold().FontFeatures("tnum").
							Background(ui.RGBA(63, 185, 106, 0.16)).
							Border(1, ui.RGBA(63, 185, 106, 0.36)).
							TextColor(p.successText).SingleLine().ContentTransition(ctNumeric)
					}
				})
				goLive := ui.ButtonBase(c.Key("sources-go-live")).Padding(4, 6).Radius(6).Cursor(ui.CursorPointer).Label("前往直播")
				fg := p.textMuted
				if goLive.Hovered() {
					fg = p.text
				}
				animGoLiveFg := goLive.AnimateColor("go-live-fg", fg, animColor)
				applyPressPose(goLive)
				goLive.Children(func() {
					ui.Text(c, "前往直播 ›").FontSize(12).TextColor(animGoLiveFg).SingleLine().PassThrough()
				})
				if goLive.Clicked() {
					a.switchTab(routeLive)
				}
			})
			ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()

			renderRows := func() {
				for i, src := range a.live.sources {
					active := i == a.live.selectedSource
					name := strings.TrimSpace(src.Name)
					if name == "" {
						name = fmt.Sprintf("直播来源 %d", i+1)
					}
					row := ui.Row(c).Key(fmt.Sprintf("live-src-%d", i)).FillWidth().Padding(11, 14).Gap(12).AlignItems(ui.Center)
					applyInnerSurface(row, p, 10)
					rowBorder := p.border
					if active {
						rowBorder = p.accentBorder
					}
					row.Border(1, row.AnimateColor("lsrc-bd", rowBorder, animColor))
					row.Children(func() {
						dotColor := p.success
						if active {
							dotColor = p.accent
						}
						animDot := row.AnimateColor("lsrc-dot", dotColor, animColor)
						ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
							ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
								ui.Box(c).Size(7, 7).Radius(4).Background(animDot).PassThrough()
								ui.Text(c, name).FontSize(13.5).Bold().SingleLine()
								if active {
									specMicroBadge(c, "当前源", true)
								}
							})
							ui.Text(c, a.liveSourceSubtitle(i, src)).FontSize(12).TextColor(p.textMuted).SingleLine()
						})
						if glassButton(c.Key(fmt.Sprintf("enter-live-%d", i)), "进入直播").Padding(6, 14).Label("进入直播 " + name).Clicked() {
							a.enterLiveSource(i)
						}
					})
				}
			}

			if fillHeight {
				ui.Scroll(c).Key("sources-live-list-scroll").Grow(1).FillWidth().MinHeight(0).Padding(14, 18, 18, 18).Gap(8).ScrollbarStyle(appScrollbar).Children(renderRows)
			} else {
				ui.Column(c).FillWidth().Padding(14, 18, 18, 18).Gap(8).Children(renderRows)
			}
		})
	}

	renderInspector := func() {
		a.sourceProfilesPanel(c, true, liveChannels)
	}

	if twoCol {
		ui.Row(c).Fill().Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() {
				renderMain(true)
			})
			ui.Scroll(c).Key("sources-live-inspector").Width(sourcesInspectorW).FillHeight().Gap(12).ScrollbarStyle(appScrollbar).Children(renderInspector)
		})
		return
	}

	ui.Scroll(c).Key("sources-scroll-live").Grow(1).FillWidth().MinHeight(0).Padding(0, scrollGutter, 0, 0).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
		renderMain(false)
		renderInspector()
	})
}

// sourceProfilesPanel renders the unified multi-source radio switcher for VOD
// or Live configurations. Items preserve their order when switching so users
// with 3+ sources can compare and toggle reliably without layout jumps.
func (a *app) sourceProfilesPanel(c *ui.Context, live bool, liveChannels int) {
	p := paletteFor(c)
	profiles, currentURL, currentAssets := a.sourceProfiles.VODProfiles, a.browser.configURL, a.browser.assets
	title := "片源配置"
	emptyText := "还没有添加影视配置"
	if live {
		profiles, currentURL, currentAssets = a.sourceProfiles.LiveProfiles, a.live.url, ""
		title = "直播源配置"
		emptyText = "还没有添加"
	}
	if !live && currentURL == "" && a.library.root != nil {
		currentURL = a.library.root.URL
	}

	// Build a stable ordered slice that always includes currentURL if active.
	items := make([]sourceProfile, 0, len(profiles)+1)
	hasCurrent := false
	for _, prof := range profiles {
		if prof.URL == "" {
			continue
		}
		if prof.URL == currentURL {
			hasCurrent = true
			if !live && prof.Assets == "" && currentAssets != "" {
				prof.Assets = currentAssets
			}
		}
		items = append(items, prof)
	}
	if currentURL != "" && !hasCurrent {
		items = append([]sourceProfile{{URL: currentURL, Assets: currentAssets}}, items...)
	}

	busy := a.running(jobSourceProfile) || a.running(jobConfig) || a.running(jobLive)
	switching := a.running(jobSourceProfile)

	card := ui.Column(c).FillWidth().Padding(15, 16).Gap(11)
	applySurface(card, p, 14).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(14).Bold().SingleLine()
				if len(items) > 0 {
					ui.Text(c, fmt.Sprintf("%d 个", len(items))).
						Padding(2, 7).Radius(99).FontSize(10.5).Bold().FontFeatures("tnum").
						Background(p.surfaceSubtle).Border(1, p.border).TextColor(p.textMuted).SingleLine()
				}
			})
			addBtn := ui.ButtonBase(c.Key(fmt.Sprintf("add-backup-%t", live))).Padding(3, 7).Radius(6).Cursor(ui.CursorPointer).
				Label("添加备用").Disabled(busy)
			addFg := p.accentLightText
			if addBtn.Hovered() && !busy {
				addBtn.Background(p.accentSoft)
			}
			applyPressPose(addBtn)
			addBtn.Children(func() {
				ui.Text(c, "+ 添加备用").FontSize(11.5).Bold().TextColor(addFg).SingleLine().PassThrough()
			})
			if addBtn.Clicked() {
				a.openSourceBackupDialog(live)
			}
		})

		if live && currentURL == "" && len(a.live.sources) > 0 {
			inherited := ui.Column(c).FillWidth().Padding(10, 12).Gap(4)
			applyInnerSurface(inherited, p, 10).Children(func() {
				ui.Text(c, fmt.Sprintf("来自影视配置 · %d 个直播来源", len(a.live.sources))).FontSize(12.5).Bold()
				if liveChannels > 0 {
					ui.Text(c, fmt.Sprintf("当前可用 %d 个频道 · 独立添加直播源后可覆盖或随时切换", liveChannels)).
						FontSize(11.5).TextColor(p.textMuted)
				}
			})
		}

		if len(items) == 0 {
			if !(live && len(a.live.sources) > 0) {
				emptyBox := ui.Column(c).FillWidth().Padding(14, 12).Gap(6).Center()
				applyInnerSurface(emptyBox, p, 10).Children(func() {
					ui.Text(c, emptyText).FontSize(12.5).TextColor(p.textMuted)
				})
			}
		} else {
			listBox := ui.Column(c).FillWidth().Clip()
			applyInnerSurface(listBox, p, 11).Children(func() {
				ui.Scroll(c).Key(fmt.Sprintf("profile-scroll-%t", live)).FillWidth().MaxHeight(sourcesProfileMaxH).ScrollbarStyle(appScrollbar).Children(func() {
					for idx, prof := range items {
						if idx > 0 {
							ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
						}
						isActive := prof.URL == currentURL
						isSwitching := switching && a.sourcesSwitchingURL == prof.URL
						if isActive {
							a.renderActiveProfileRow(c, live, prof, busy)
						} else {
							a.renderInactiveProfileRow(c, live, prof, busy, isSwitching)
						}
					}
				})
				if len(items) > 1 {
					ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
					hint := "点击任意配置一键切换"
					if len(items) > 4 {
						hint = "点击任意配置切换 · 列表可滚动"
					}
					ui.Row(c).FillWidth().Padding(6, 12).Background(ui.RGBA(0, 0, 0, 0.14)).Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, hint).FontSize(11).TextColor(p.textFaint)
						ui.Text(c, fmt.Sprintf("共 %d 源", len(items))).FontSize(11).FontFeatures("tnum").TextColor(p.textFaint)
					})
				}
			})
		}

		if live {
			ui.Text(c, "支持 M3U / M3U8、TXT 频道表；若未单独添加，自动继承影视配置中附带的直播来源。").
				FontSize(11.5).TextColor(p.textFaint)
		}
	})
}

func (a *app) renderActiveProfileRow(c *ui.Context, live bool, prof sourceProfile, busy bool) {
	p := paletteFor(c)
	key := fmt.Sprintf("profile-active-%t-%s", live, prof.URL)
	ui.Row(c.Key(key)).FillWidth().Background(ui.RGBA(255, 90, 64, 0.085)).Children(func() {
		// Left coral accent rail marking the active configuration.
		ui.Box(c).Width(3).FillHeight().Margin(8, 0, 8, 2).Radius(2).Background(p.accent).PassThrough()
		ui.Column(c).Grow(1).MinWidth(0).Padding(10, 12, 9, 10).Gap(7).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				// Filled coral radio dot.
				ui.Box(c).Size(13, 13).Radius(7).Background(p.accent).Center().PassThrough().Children(func() {
					ui.Box(c).Size(5, 5).Radius(3).Background(p.accentText).PassThrough()
				})
				ui.Text(c, sourceProfileDisplayName(prof)).FontSize(12.5).Bold().SingleLine().Grow(1).MinWidth(0)
				specMicroBadge(c, "使用中", true)
			})
			ui.Column(c).FillWidth().Padding(0, 0, 0, 21).Gap(3).Children(func() {
				ui.Text(c, prof.URL).FontSize(11.5).TextColor(p.textMuted).Selectable()
				if !live && prof.Assets != "" {
					ui.Text(c, "脚本依赖目录："+prof.Assets).FontSize(11).TextColor(p.textFaint)
				}
			})
			ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.06)).PassThrough()
			ui.Row(c).FillWidth().Padding(0, 0, 0, 21).Gap(6).AlignItems(ui.Center).Justify(ui.End).Children(func() {
				if !live && a.library.root != nil {
					refreshLabel := "刷新配置"
					if a.running(jobConfig) {
						refreshLabel = "刷新中…"
					}
					if ghostButton(c, refreshLabel).Padding(4, 9).FontSize(11.5).Disabled(busy).Clicked() {
						a.refreshConfig(prof.URL)
					}
				}
				if !a.running(jobSourceProfile) {
					if live {
						if a.armedDangerButtonCompact(c, "remove-live", "移除直播源", "确认移除？") {
							a.removeLive()
						}
					} else if a.library.root != nil {
						if a.armedDangerButtonCompact(c, "remove-config", "移除片源", "确认移除？") {
							a.removeConfig()
						}
					}
				}
			})
		})
	})
}

func (a *app) renderInactiveProfileRow(c *ui.Context, live bool, prof sourceProfile, busy, isSwitching bool) {
	p := paletteFor(c)
	key := fmt.Sprintf("source-backup-%t-%s", live, prof.URL)
	rowBg := ui.Transparent
	if isSwitching {
		rowBg = ui.RGBA(255, 90, 64, 0.06)
	}

	ui.Row(c.Key(key)).FillWidth().Padding(0, 8, 0, 0).Gap(4).AlignItems(ui.Center).Background(rowBg).Children(func() {
		// Primary click target covers radio ring + title + URL (sibling to remove button).
		btn := ui.ButtonBase(c.Key("enable")).Grow(1).MinWidth(0).Padding(9, 8, 9, 13).Gap(8).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("启用 " + prof.URL).Disabled(busy)
		hovered := btn.Hovered() && !busy
		if hovered {
			btn.Background(ui.RGBA(255, 255, 255, 0.055))
		}
		applyPressPose(btn)
		btn.Children(func() {
			if isSwitching {
				loadingIndicator(c, 13, p.accent)
			} else {
				ringBorder := ui.RGBA(255, 255, 255, 0.24)
				if hovered {
					ringBorder = p.accentLightText
				}
				ui.Box(c).Size(13, 13).Radius(7).Border(1.5, ringBorder).PassThrough()
			}
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).PassThrough().Children(func() {
				ui.Text(c, sourceProfileDisplayName(prof)).FontSize(12.5).TextColor(p.text).SingleLine().PassThrough()
				ui.Text(c, shortDisplayURL(prof.URL)).FontSize(11).TextColor(p.textFaint).SingleLine().PassThrough()
				if !live && prof.Assets != "" {
					ui.Text(c, "脚本目录："+prof.Assets).FontSize(10.5).TextColor(p.textFaint).SingleLine().PassThrough()
				}
			})
			if isSwitching {
				ui.Text(c, "切换中…").FontSize(11).TextColor(p.accentLightText).SingleLine().PassThrough()
			} else if hovered {
				ui.Text(c, "切换").Padding(2, 6).Radius(5).FontSize(10.5).Bold().
					Background(p.accentSoft).TextColor(p.accentLightText).SingleLine().PassThrough()
			}
		})
		if btn.Clicked() {
			a.clearArmed()
			a.activateSourceProfile(live, prof)
		}

		if !busy && a.armedDangerButtonStyled(c, key, "移除备用", "确认移除？", "", 4, 8, 11) {
			if err := a.removeSourceProfile(live, prof.URL); err != nil {
				a.setBackgroundError("移除备用源失败：" + err.Error())
			} else {
				a.setNotice("已移除备用源")
			}
		}
	})
}

func (a *app) enterLiveSource(index int) {
	if a.live.selectedSource != index || len(a.live.channels) == 0 {
		a.loadLiveSource(index)
	}
	if a.live.selectedSource < 0 {
		a.live.selectedSource = index
	}
	a.switchTab(routeLive)
}

// documentSites renders one line's sites in an aligned multi-column tile grid.
func (a *app) documentSites(c *ui.Context, document *libraryDocument, cols int, multiLine bool) int {
	p := paletteFor(c)
	name := document.line
	if name == "" {
		name = "已导入片库"
	}
	var visible []library.Entry
	for _, site := range document.doc.Sites {
		if site.Kind.Unsupported() {
			continue
		}
		entry := library.Entry{Site: site, Config: document.doc, Line: document.line}
		failed := a.isSiteFailed(entry.Key())
		if a.sourcesSiteFilter == sourcesFilterFailed {
			if !failed {
				continue
			}
		} else {
			if failed {
				continue
			}
			isPan := isPanSiteKind(site.Kind)
			if a.sourcesSiteFilter == sourcesFilterPan && !isPan {
				continue
			}
			if a.sourcesSiteFilter == sourcesFilterReg && isPan {
				continue
			}
		}
		visible = append(visible, entry)
	}
	if len(visible) == 0 {
		return 0
	}

	if a.sourcesSortByLatency && a.sourcesSiteFilter != sourcesFilterFailed {
		sort.SliceStable(visible, func(i, j int) bool {
			di, oki := a.latency.get(visible[i].Key())
			dj, okj := a.latency.get(visible[j].Key())
			if oki != okj {
				return oki
			}
			if !oki {
				return false
			}
			return di < dj
		})
	}

	renderGrid := func() {
		if cols < 1 {
			cols = 1
		}
		ui.Column(c).FillWidth().Gap(8).Children(func() {
			for start := 0; start < len(visible); start += cols {
				end := min(start+cols, len(visible))
				ui.Row(c).Key(fmt.Sprintf("site-row-%s-%d", document.doc.URL, start)).FillWidth().Gap(8).Children(func() {
					for i := start; i < end; i++ {
						entry := visible[i]
						key := entry.Key()
						failed := a.isSiteFailed(key)
						isPan := isPanSiteKind(entry.Site.Kind)
						latencyText := ""
						tier := 0
						if failed {
							latencyText = "失效"
						} else if d, ok := a.latency.get(key); ok {
							latencyText = formatLatency(d)
							tier = latencyTier(d.Milliseconds())
						}
						tileKey := fmt.Sprintf("site-%d-%s", i, entry.Site.Key)
						if sourceSiteTile(c, tileKey, entry.Site.Name, isPan, latencyText, tier, failed).Clicked() {
							a.openSite(entry)
						}
					}
					for pad := end - start; pad < cols; pad++ {
						ui.Box(c).Grow(1).MinWidth(0).PassThrough()
					}
				})
			}
		})
	}

	// Single-line configs render the grid directly without a redundant disclosure wrapper.
	if !multiLine {
		renderGrid()
		return len(visible)
	}

	label := fmt.Sprintf("%s · %d 个站点", name, len(visible))
	// When an explicit filter is active, reveal matching sites across collapsed lines.
	if a.sourcesSiteFilter != sourcesFilterAll {
		ui.Column(c).Key(document.doc.URL + "-filtered").FillWidth().Gap(8).Children(func() {
			ui.Text(c, label).FontSize(12).Bold().TextColor(p.textMuted)
			renderGrid()
		})
		return len(visible)
	}
	ui.Collapsible(c.Key(document.doc.URL), label, &document.open, func() {
		ui.Column(c).FillWidth().Padding(6, 0, 2, 0).Children(renderGrid)
	})
	return len(visible)
}

// sourceSiteTile renders one equal-width site card inside the aligned grid:
// left health dot + truncated site name + optional pan badge + right-aligned
// tabular latency.
func sourceSiteTile(c *ui.Context, key, name string, isPan bool, latencyText string, tier int, failed bool) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key(key)).Grow(1).MinWidth(0).Height(42).Padding(0, 11).Gap(8).Radius(10).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(name)
	bg := p.surfaceInner
	border := p.border
	dot := ui.Hex("#64c98b")
	nameColor := p.text
	switch {
	case failed:
		bg = ui.RGBA(239, 68, 68, 0.09)
		border = ui.RGBA(248, 113, 113, 0.28)
		dot = p.danger
		nameColor = p.dangerLightText
		if btn.Hovered() {
			bg = ui.RGBA(239, 68, 68, 0.16)
			border = p.dangerBorder
		}
	default:
		switch tier {
		case 1:
			dot = p.success
		case 3:
			dot = p.warning
		case 0:
			dot = p.textFaint
		}
		if btn.Hovered() {
			bg = p.surfaceHover
			border = p.borderControl
		}
	}
	animName := animateButtonChrome(btn, "site-tile", bg, border, nameColor)
	animDot := btn.AnimateColor("site-tile-dot", dot, animColor)
	btn.Children(func() {
		ui.Box(c).Size(7, 7).Radius(4).Background(animDot).PassThrough()
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).PassThrough().Children(func() {
			ui.Text(c, name).FontSize(12.5).Bold().TextColor(animName).SingleLine().PassThrough()
			if isPan {
				ui.Text(c, "网盘").Padding(1, 5).Radius(4).FontSize(9.5).Bold().
					Background(p.accentSoft).Border(1, ui.RGBA(255, 90, 64, 0.32)).
					TextColor(p.accentLightText).SingleLine().PassThrough()
			}
		})
		if latencyText != "" {
			lc := p.textMuted
			switch {
			case failed:
				lc = p.dangerLightText
			case tier == 1:
				lc = p.successText
			case tier == 3:
				lc = p.warning
			}
			ui.Text(c, latencyText).FontSize(11).FontFeatures("tnum").
				TextColor(btn.AnimateColor("site-tile-lat", lc, animColor)).
				SingleLine().ContentTransition(ctNumeric).PassThrough()
		}
	})
	return applyPressPose(btn)
}
