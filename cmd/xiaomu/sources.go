package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/egoist/mygo/ui"
)

const (
	sourcesFilterAll    int = 0
	sourcesFilterPan    int = 1
	sourcesFilterReg    int = 2
	sourcesFilterFailed int = 3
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

func (a *app) sourcesContentWidth(c *ui.Context) float32 {
	winW, _ := c.Size()
	sidebarW := float32(68)
	if !a.sidebarCollapsed && winW >= 820 {
		sidebarW = 196
	}
	return max(float32(320), winW-sidebarW-56)
}

func (a *app) sourcesProfileGridColumns(c *ui.Context, count int) int {
	avail := a.sourcesContentWidth(c)
	switch {
	case avail >= 900 && count >= 3:
		return 3
	case avail >= 560:
		return 2
	default:
		return 1
	}
}

func (a *app) sourcesPanGridColumns(c *ui.Context) int {
	avail := a.sourcesContentWidth(c)
	switch {
	case avail >= 780:
		return 4
	case avail >= 460:
		return 2
	default:
		return 1
	}
}

func (a *app) sourcesSiteGridColumns(c *ui.Context) int {
	avail := a.sourcesContentWidth(c)
	switch {
	case avail >= 960:
		return 4
	case avail >= 680:
		return 3
	case avail >= 420:
		return 2
	default:
		return 1
	}
}

// sourcesView is the Sources page: a flat, canvas-aligned single-column flow
// matching Xiaomu's Home/Live/History visual language (no floating outer boxes).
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

// sourcesVODTab lays out VOD management in user-priority order directly on the
// gradient canvas: 1. Source Profiles -> 2. Cloud Drive Auth -> 3. Quiet Sites Overview.
func (a *app) sourcesVODTab(c *ui.Context, stats sourcesSiteStats) {
	p := paletteFor(c)
	l := &a.library
	ui.Scroll(c).Key("sources-scroll-vod").Grow(1).FillWidth().MinHeight(0).
		Padding(4, scrollGutter, 28, 0).Gap(22).ScrollbarStyle(appScrollbar).Children(func() {
		// 1. Primary hero: saved VOD configurations with one-click in-place switching.
		a.sourceProfilesSection(c, false, 0)

		if a.running(jobConfig) && l.root == nil {
			ui.Row(c.Key("config-loading-row")).Gap(8).AlignItems(ui.Center).Transition(transInlineBanner).Children(func() {
				loadingIndicator(c, 13, p.accent)
				ui.Text(c, "正在加载影视配置…").FontSize(12.5).TextColor(p.textMuted)
			})
		}

		// 2. Secondary hero: cloud-drive original-quality authorization.
		ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
		a.panCredentialsSection(c)

		// 3. Quiet overview: sites included in the active VOD configuration.
		if l.root != nil || len(l.documents) > 0 {
			ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
			a.sourcesSitesOverviewSection(c, stats)
		}
	})
}

func (a *app) sourcesLiveTab(c *ui.Context, liveChannels int) {
	p := paletteFor(c)
	ui.Scroll(c).Key("sources-scroll-live").Grow(1).FillWidth().MinHeight(0).
		Padding(4, scrollGutter, 28, 0).Gap(22).ScrollbarStyle(appScrollbar).Children(func() {
		// 1. Live source configurations (same direct card grid).
		a.sourceProfilesSection(c, true, liveChannels)

		// 2. Recognized live sources or friendly empty state.
		ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
		if len(a.live.sources) == 0 {
			emptyBox := ui.Column(c).FillWidth().Padding(36, 20).Gap(10).Center()
			applyInteractiveSurface(emptyBox, p, 12, false).Children(func() {
				ui.Text(c, "还没有可用的直播来源").FontSize(16).Bold()
				ui.Text(c, "添加 M3U / M3U8 或 TXT 频道表地址，即可在「直播」页分组看电视。").
					FontSize(13).TextColor(p.textMuted)
				if primaryButton(c, "添加直播源").Label("空态添加直播源").Disabled(a.running(jobSourceProfile)).Clicked() {
					a.openLiveDialog()
				}
			})
			return
		}

		ui.Column(c).FillWidth().Gap(12).Children(func() {
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Grow(1).MinWidth(0).Children(func() {
					ui.Text(c, fmt.Sprintf("已识别的直播来源（%d 个）", len(a.live.sources))).FontSize(15).Bold().SingleLine()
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

			ui.Column(c).FillWidth().Gap(8).Children(func() {
				for i, src := range a.live.sources {
					active := i == a.live.selectedSource
					name := strings.TrimSpace(src.Name)
					if name == "" {
						name = fmt.Sprintf("直播来源 %d", i+1)
					}
					row := ui.Row(c).Key(fmt.Sprintf("live-src-%d", i)).FillWidth().Padding(12, 15).Gap(12).AlignItems(ui.Center)
					applyInteractiveSurface(row, p, 11, row.Hovered())
					if active {
						row.Border(1, p.accentBorder)
					}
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
			})
		})
	})
}

// sourceProfilesSection renders saved VOD or Live configurations directly on
// the gradient canvas as a flat 2/3-column grid of single-layer cards.
func (a *app) sourceProfilesSection(c *ui.Context, live bool, liveChannels int) {
	p := paletteFor(c)
	profiles, currentURL, currentAssets := a.sourceProfiles.VODProfiles, a.browser.configURL, a.browser.assets
	title := "片源配置"
	emptyHeadline := "还没有添加影视片源"
	emptyBody := "支持单仓、多仓 JSON 配置地址，可同时保存多个片源随时一键切换。"
	if live {
		profiles, currentURL, currentAssets = a.sourceProfiles.LiveProfiles, a.live.url, ""
		title = "直播源配置"
		emptyHeadline = "还没有添加"
		emptyBody = "支持 M3U / M3U8、TXT 频道表；若未单独添加，自动继承影视配置中附带的直播来源。"
	}
	if !live && currentURL == "" && a.library.root != nil {
		currentURL = a.library.root.URL
	}

	// Preserve original order so switching profiles never jumps cards around.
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

	ui.Column(c).FillWidth().Gap(12).Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).Wrap().Gap(9).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(15).Bold().SingleLine()
				switch {
				case len(items) > 1:
					ui.Text(c, fmt.Sprintf("%d 个配置 · 点击任意卡片原位切换", len(items))).
						FontSize(12).FontFeatures("tnum").TextColor(p.textFaint)
				case len(items) == 1:
					ui.Text(c, "1 个配置 · 添加备用后可随时一键切换").
						FontSize(12).FontFeatures("tnum").TextColor(p.textFaint)
				case live && len(a.live.sources) > 0:
					ui.Text(c, fmt.Sprintf("来自影视配置 · %d 个直播来源", len(a.live.sources))).
						FontSize(12).TextColor(p.textMuted)
				default:
					ui.Text(c, "导入后即可在首页与搜索中跨站看片").
						FontSize(12).TextColor(p.textFaint)
				}
			})
			addBtn := ui.ButtonBase(c.Key(fmt.Sprintf("add-backup-%t", live))).Padding(4, 9).Radius(7).Cursor(ui.CursorPointer).
				Label("添加备用").Disabled(busy)
			if addBtn.Hovered() && !busy {
				addBtn.Background(p.accentSoft)
			}
			applyPressPose(addBtn)
			addBtn.Children(func() {
				ui.Text(c, "+ 添加备用").FontSize(12).Bold().TextColor(p.accentLightText).SingleLine().PassThrough()
			})
			if addBtn.Clicked() {
				a.openSourceBackupDialog(live)
			}
		})

		if len(items) == 0 {
			if live && len(a.live.sources) > 0 {
				note := "自动继承影视配置中附带的直播来源；如需独立订阅可点击右上角「添加直播源」。"
				if liveChannels > 0 {
					note = fmt.Sprintf("当前继承 %d 个频道 · 如需独立订阅可点击右上角「添加直播源」。", liveChannels)
				}
				ui.Text(c, note).FontSize(12).TextColor(p.textFaint)
				return
			}
			emptyBox := ui.Column(c).FillWidth().Padding(28, 20).Gap(10).Center()
			applyInteractiveSurface(emptyBox, p, 12, false).Children(func() {
				ui.Text(c, emptyHeadline).FontSize(15).Bold()
				ui.Text(c, emptyBody).FontSize(12.5).TextColor(p.textMuted)
				if !live {
					if primaryButton(c, "添加片源").Label("空态添加片源").Disabled(busy).Clicked() {
						a.openImportDialog()
					}
				}
			})
			return
		}

		cols := a.sourcesProfileGridColumns(c, len(items))
		ui.Column(c).FillWidth().Gap(10).Children(func() {
			for start := 0; start < len(items); start += cols {
				end := min(start+cols, len(items))
				ui.Row(c).Key(fmt.Sprintf("prof-row-%t-%d", live, start)).FillWidth().Gap(10).Children(func() {
					for i := start; i < end; i++ {
						prof := items[i]
						isActive := prof.URL == currentURL
						isSwitching := switching && a.sourcesSwitchingURL == prof.URL
						if isActive {
							a.renderActiveProfileCard(c, live, prof, busy)
						} else {
							a.renderInactiveProfileCard(c, live, prof, busy, isSwitching)
						}
					}
					for pad := end - start; pad < cols; pad++ {
						ui.Box(c).Grow(1).MinWidth(0).PassThrough()
					}
				})
			}
		})

		if live {
			ui.Text(c, "支持 M3U / M3U8、TXT 频道表；若未单独添加，自动继承影视配置中附带的直播来源。").
				FontSize(11.5).TextColor(p.textFaint)
		}
	})
}

func (a *app) renderActiveProfileCard(c *ui.Context, live bool, prof sourceProfile, busy bool) {
	p := paletteFor(c)
	key := fmt.Sprintf("profile-active-%t-%s", live, prof.URL)
	card := ui.Row(c.Key(key)).Grow(1).MinWidth(0).Clip()
	applyInteractiveSurface(card, p, 12, false)
	card.Background(ui.RGBA(255, 90, 64, 0.085)).Border(1, p.accentBorder)
	card.Children(func() {
		// Rounded coral rail matching the active sidebar item.
		ui.Box(c).Width(3).FillHeight().Margin(10, 0, 10, 2).Radius(2).Background(p.accent).PassThrough()
		ui.Column(c).Grow(1).MinWidth(0).Padding(12, 14, 10, 11).Gap(9).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(14, 14).Radius(7).Background(p.accent).Center().PassThrough().Children(func() {
					ui.Box(c).Size(5, 5).Radius(3).Background(p.accentText).PassThrough()
				})
				ui.Text(c, sourceProfileDisplayName(prof)).FontSize(13.5).Bold().SingleLine().Grow(1).MinWidth(0)
				specMicroBadge(c, "使用中", true)
			})
			ui.Column(c).FillWidth().Padding(0, 0, 0, 22).Gap(3).Children(func() {
				ui.Text(c, prof.URL).FontSize(11.5).TextColor(p.textMuted).SingleLine().Selectable()
				if !live && prof.Assets != "" {
					ui.Text(c, "脚本依赖目录："+prof.Assets).FontSize(11).TextColor(p.textFaint).SingleLine()
				}
			})
			ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.06)).PassThrough()
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "当前生效配置").FontSize(11.5).TextColor(p.textFaint).SingleLine()
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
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
	})
}

func (a *app) renderInactiveProfileCard(c *ui.Context, live bool, prof sourceProfile, busy, isSwitching bool) {
	p := paletteFor(c)
	key := fmt.Sprintf("source-backup-%t-%s", live, prof.URL)
	card := ui.Column(c.Key(key)).Grow(1).MinWidth(0).Clip()
	hovered := card.Hovered() && !busy
	applyInteractiveSurface(card, p, 12, hovered)
	if isSwitching {
		card.Border(1, p.accentBorder)
	}
	card.Children(func() {
		// Upper body is the primary one-click switch button (sibling to remove footer).
		btn := ui.ButtonBase(c.Key("enable")).FillWidth().Padding(12, 14, 10, 14).Gap(9).
			AlignItems(ui.Start).Cursor(ui.CursorPointer).Label("启用 " + prof.URL).Disabled(busy)
		applyPressPose(btn)
		btn.Children(func() {
			if isSwitching {
				ui.Box(c).Padding(2, 0, 0, 0).PassThrough().Children(func() {
					loadingIndicator(c, 13, p.accent)
				})
			} else {
				ringBorder := ui.RGBA(255, 255, 255, 0.25)
				if hovered || btn.Hovered() {
					ringBorder = p.accentLightText
				}
				ui.Box(c).Margin(2, 0, 0, 0).Size(14, 14).Radius(7).Border(1.5, ringBorder).PassThrough()
			}
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).PassThrough().Children(func() {
				ui.Text(c, sourceProfileDisplayName(prof)).FontSize(13.5).Bold().TextColor(p.text).SingleLine().PassThrough()
				ui.Text(c, shortDisplayURL(prof.URL)).FontSize(11.5).TextColor(p.textFaint).SingleLine().PassThrough()
				if !live && prof.Assets != "" {
					ui.Text(c, "脚本目录："+prof.Assets).FontSize(11).TextColor(p.textFaint).SingleLine().PassThrough()
				}
			})
		})
		if btn.Clicked() {
			a.clearArmed()
			a.activateSourceProfile(live, prof)
		}

		ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.06)).PassThrough()
		ui.Row(c).FillWidth().Padding(6, 12, 8, 14).Gap(8).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			statusText := "点击切换为此源"
			statusColor := p.textFaint
			if isSwitching {
				statusText = "切换中…"
				statusColor = p.accentLightText
			} else if hovered || btn.Hovered() {
				statusColor = p.accentLightText
			}
			ui.Text(c, statusText).FontSize(11.5).TextColor(statusColor).SingleLine()
			if !busy && a.armedDangerButtonStyled(c, key, "移除备用", "确认移除？", "", 3, 9, 11.5) {
				if err := a.removeSourceProfile(live, prof.URL); err != nil {
					a.setBackgroundError("移除备用源失败：" + err.Error())
				} else {
					a.setNotice("已移除备用源")
				}
			}
		})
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

// sourcesSitesOverviewSection renders the sites included in the active VOD
// configuration as a calm, low-contrast reference section below configs & pan auth.
func (a *app) sourcesSitesOverviewSection(c *ui.Context, stats sourcesSiteStats) {
	l := &a.library
	p := paletteFor(c)
	cols := a.sourcesSiteGridColumns(c)

	ui.Column(c).FillWidth().Gap(10).Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(12).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).Gap(16).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "可用站点").Padding(0, 0, 4, 0).FontSize(14).Bold().TextColor(p.textMuted).SingleLine()
				ui.Row(c).Gap(14).AlignItems(ui.End).Children(func() {
					if underlineTab(c, "sources-filter", "sources-filter-all", fmt.Sprintf("全部 (%d)", stats.healthy), a.sourcesSiteFilter == sourcesFilterAll).Label("全部").Clicked() {
						a.sourcesSiteFilter = sourcesFilterAll
						a.sourcesSitesCollapsed = false
					}
					if underlineTab(c, "sources-filter", "sources-filter-pan", fmt.Sprintf("网盘站 (%d)", stats.panVisible), a.sourcesSiteFilter == sourcesFilterPan).Label("网盘站").Clicked() {
						a.sourcesSiteFilter = sourcesFilterPan
						a.sourcesSitesCollapsed = false
					}
					if underlineTab(c, "sources-filter", "sources-filter-regular", fmt.Sprintf("常规站 (%d)", stats.regularVisible), a.sourcesSiteFilter == sourcesFilterReg).Label("常规站").Clicked() {
						a.sourcesSiteFilter = sourcesFilterReg
						a.sourcesSitesCollapsed = false
					}
					if stats.failed > 0 || a.sourcesSiteFilter == sourcesFilterFailed {
						if underlineTab(c, "sources-filter", "sources-filter-failed", fmt.Sprintf("失效 (%d)", stats.failed), a.sourcesSiteFilter == sourcesFilterFailed).Label("失效").Clicked() {
							a.sourcesSiteFilter = sourcesFilterFailed
							a.sourcesSitesCollapsed = false
						}
					}
				})
			})
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				if !a.sourcesSitesCollapsed && a.sourcesSiteFilter == sourcesFilterFailed && stats.failed > 0 {
					recoverAllBtn := ui.ButtonBase(c.Key("sources-recover-all")).Padding(4, 10).Radius(7).Cursor(ui.CursorPointer).Label("全部恢复")
					rBg := p.surfaceSubtle
					rBorder := p.border
					rFg := p.textMuted
					if recoverAllBtn.Hovered() {
						rBg = p.surfaceHover
						rBorder = p.borderControl
						rFg = p.text
					}
					animRFg := animateButtonChrome(recoverAllBtn, "src-rec-all", rBg, rBorder, rFg)
					applyPressPose(recoverAllBtn)
					recoverAllBtn.Children(func() {
						ui.Text(c, "全部恢复").FontSize(11.5).TextColor(animRFg).SingleLine().PassThrough()
					})
					if recoverAllBtn.Clicked() {
						count := stats.failed
						a.clearSiteHealth()
						a.sourcesSiteFilter = sourcesFilterAll
						a.setNotice(fmt.Sprintf("已恢复 %d 个失效站点", count))
					}
				}
				if !a.sourcesSitesCollapsed && stats.healthy > 1 && a.sourcesSiteFilter != sourcesFilterFailed {
					sortText := "默认顺序"
					if a.sourcesSortByLatency {
						sortText = "延迟从快到慢"
					}
					sortBtn := ui.ButtonBase(c.Key("sources-sort-latency")).Padding(4, 8).Radius(7).Cursor(ui.CursorPointer).Label("切换排序")
					fg := p.textFaint
					if a.sourcesSortByLatency {
						fg = p.accentLightText
						sortBtn.Background(p.accentSoft)
					} else if sortBtn.Hovered() {
						fg = p.text
						sortBtn.Background(p.surfaceHover)
					}
					applyPressPose(sortBtn)
					sortBtn.Children(func() {
						ui.Text(c, sortText).FontSize(11.5).TextColor(fg).SingleLine().PassThrough()
					})
					if sortBtn.Clicked() {
						a.sourcesSortByLatency = !a.sourcesSortByLatency
					}
				}
				collapseText := "收起站点"
				if a.sourcesSitesCollapsed {
					collapseText = "展开站点"
				}
				cBtn := ui.ButtonBase(c.Key("sources-sites-collapse")).Padding(4, 8).Radius(7).Cursor(ui.CursorPointer).Label(collapseText)
				cFg := p.textFaint
				if cBtn.Hovered() {
					cFg = p.text
					cBtn.Background(p.surfaceHover)
				}
				applyPressPose(cBtn)
				cBtn.Children(func() {
					ui.Text(c, collapseText).FontSize(11.5).TextColor(cFg).SingleLine().PassThrough()
				})
				if cBtn.Clicked() {
					a.sourcesSitesCollapsed = !a.sourcesSitesCollapsed
				}
			})
		})

		if a.sourcesSitesCollapsed {
			return
		}

		multiLine := len(l.documents) > 1
		renderedSites := 0
		if a.sourcesSiteFilter == sourcesFilterFailed && stats.failed > 0 {
			now := time.Now()
			minRemain := 30 * time.Second
			for i := range l.documents {
				doc := &l.documents[i]
				for _, site := range doc.doc.Sites {
					if site.Kind.Unsupported() {
						continue
					}
					entry := library.Entry{Site: site, Config: doc.doc, Line: doc.line}
					if _, rem, failed := a.siteHealthInfo(entry.Key(), now); failed && rem < minRemain {
						minRemain = rem
					}
				}
			}
			c.After(max(time.Second, minRemain))
		}
		ui.Column(c).FillWidth().Gap(14).Children(func() {
			for i := range l.documents {
				renderedSites += a.documentSites(c, &l.documents[i], cols, multiLine)
			}
		})

		if renderedSites == 0 {
			var msg string
			switch {
			case a.sourcesSiteFilter == sourcesFilterFailed:
				msg = "当前没有失效站点。"
			case stats.healthy == 0 && stats.failed > 0:
				msg = "当前没有可用站点，可切换「失效」查看详情，或点击右上角「重新测速」复检。"
			case a.sourcesSiteFilter == sourcesFilterPan:
				msg = "当前片源中没有可用的网盘站点。"
			case a.sourcesSiteFilter == sourcesFilterReg:
				msg = "当前片源中没有可用的常规站点。"
			default:
				msg = "当前配置暂无可用站点。"
			}
			ui.Text(c, msg).FontSize(12.5).TextColor(p.textFaint)
		}

		// Quiet canvas footnote — no heavy footer bar.
		ui.Row(c).FillWidth().Padding(4, 0, 0, 0).Wrap().Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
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
			parts = append(parts, "首页与搜索自动聚合，点击站点可浏览分类")
			ui.Text(c, strings.Join(parts, " · ")).FontSize(11.5).FontFeatures("tnum").TextColor(p.textFaint)
		})
	})
}

func siteLegendItem(c *ui.Context, dotColor ui.Color, label string) {
	p := paletteFor(c)
	ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(dotColor).PassThrough()
		ui.Text(c, label).FontSize(11).TextColor(p.textFaint).SingleLine()
	})
}

// documentSites renders one line's sites in a quiet, borderless-until-hover grid.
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
		ui.Column(c).FillWidth().Gap(7).Children(func() {
			for start := 0; start < len(visible); start += cols {
				end := min(start+cols, len(visible))
				ui.Row(c).Key(fmt.Sprintf("site-row-%s-%d", document.doc.URL, start)).FillWidth().Gap(9).Children(func() {
					for i := start; i < end; i++ {
						entry := visible[i]
						key := entry.Key()
						info, rem, failed := a.siteHealthInfo(key, time.Now())
						isPan := isPanSiteKind(entry.Site.Kind)
						tileKey := fmt.Sprintf("site-%d-%s", i, entry.Site.Key)
						if failed {
							statusText := "失效"
							if info.Streak > 0 {
								statusText = fmt.Sprintf("失败%d次", info.Streak)
								if remText := formatCooldownRemaining(rem); remText != "" {
									statusText += " · " + remText
								}
							}
							tip := fmt.Sprintf("%s · %s", entry.Site.Name, siteHealthReasonLabel(info.Reason))
							if info.Streak > 0 {
								tip += fmt.Sprintf("（连续 %d 次）", info.Streak)
							}
							if remText := formatCooldownRemaining(rem); remText != "" {
								tip += " · 约 " + remText + " 后自动复检"
							}
							openClicked, recoverClicked := sourceFailedSiteTile(c, tileKey, entry.Site.Name, isPan, statusText, tip)
							if recoverClicked {
								a.markSiteHealthy(key)
								a.setNotice("已恢复站点「" + entry.Site.Name + "」")
							} else if openClicked {
								a.openSite(entry)
							}
							continue
						}
						latencyText := ""
						tier := 0
						if d, ok := a.latency.get(key); ok {
							latencyText = formatLatency(d)
							tier = latencyTier(d.Milliseconds())
						}
						if sourceQuietSiteTile(c, tileKey, entry.Site.Name, isPan, latencyText, tier, false).Clicked() {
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

	if !multiLine {
		renderGrid()
		return len(visible)
	}

	label := fmt.Sprintf("%s · %d 个站点", name, len(visible))
	if a.sourcesSiteFilter != sourcesFilterAll {
		ui.Column(c).Key(document.doc.URL + "-filtered").FillWidth().Gap(7).Children(func() {
			ui.Text(c, label).FontSize(12).TextColor(p.textFaint)
			renderGrid()
		})
		return len(visible)
	}
	ui.Collapsible(c.Key(document.doc.URL), label, &document.open, func() {
		ui.Column(c).FillWidth().Padding(6, 0, 2, 0).Children(renderGrid)
	})
	return len(visible)
}

// sourceQuietSiteTile renders one calm, low-contrast site item so the sites
// overview stays informative without visually competing with source configs.
func sourceQuietSiteTile(c *ui.Context, key, name string, isPan bool, latencyText string, tier int, failed bool) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key(key)).Grow(1).MinWidth(0).Height(35).Padding(0, 10).Gap(7).Radius(8).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(name)
	bg := ui.RGBA(255, 255, 255, 0.036)
	border := ui.Transparent
	dot := ui.Hex("#64c98b")
	nameColor := ui.RGBA(236, 240, 248, 0.86)
	switch {
	case failed:
		bg = ui.RGBA(239, 68, 68, 0.08)
		dot = p.danger
		nameColor = p.dangerLightText
		if btn.Hovered() {
			bg = ui.RGBA(239, 68, 68, 0.15)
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
			bg = ui.RGBA(255, 255, 255, 0.085)
			border = p.border
			nameColor = p.text
		}
	}
	animName := animateButtonChrome(btn, "site-quiet", bg, border, nameColor)
	animDot := btn.AnimateColor("site-quiet-dot", dot, animColor)
	btn.Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(animDot).PassThrough()
		ui.Row(c).Grow(1).MinWidth(0).Gap(5).AlignItems(ui.Center).PassThrough().Children(func() {
			ui.Text(c, name).FontSize(12).TextColor(animName).SingleLine().PassThrough()
			if isPan {
				ui.Text(c, "网盘").Padding(1, 5).Radius(4).FontSize(9.5).Bold().
					Background(p.accentSoft).TextColor(p.accentLightText).SingleLine().PassThrough()
			}
		})
		if latencyText != "" {
			lc := p.textFaint
			switch {
			case failed:
				lc = p.dangerLightText
			case tier == 1:
				lc = p.successText
			case tier == 3:
				lc = p.warning
			}
			ui.Text(c, latencyText).FontSize(11).FontFeatures("tnum").
				TextColor(btn.AnimateColor("site-quiet-lat", lc, animColor)).
				SingleLine().ContentTransition(ctNumeric).PassThrough()
		}
	})
	return applyPressPose(btn)
}

func sourceFailedSiteTile(c *ui.Context, key, name string, isPan bool, statusText, tooltip string) (openClicked, recoverClicked bool) {
	p := paletteFor(c)
	row := ui.Row(c.Key(key+"-row")).Grow(1).MinWidth(0).Height(35).Padding(0, 5, 0, 10).Gap(6).Radius(8).
		AlignItems(ui.Center).Background(ui.RGBA(239, 68, 68, 0.08)).Border(1, ui.Transparent)
	if row.Hovered() {
		row.Background(ui.RGBA(239, 68, 68, 0.14)).Border(1, p.dangerBorder)
	}
	row.Children(func() {
		openBtn := ui.ButtonBase(c.Key(key)).Grow(1).MinWidth(0).FillHeight().Gap(7).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(name).Tooltip(tooltip)
		nameColor := p.dangerLightText
		if openBtn.Hovered() {
			nameColor = p.text
		}
		animName := openBtn.AnimateColor("site-failed-fg", nameColor, animColor)
		openBtn.Children(func() {
			ui.Box(c).Size(6, 6).Radius(3).Background(p.danger).Shrink(0).PassThrough()
			ui.Row(c).Grow(1).MinWidth(0).Gap(5).AlignItems(ui.Center).PassThrough().Children(func() {
				ui.Text(c, name).FontSize(12).TextColor(animName).SingleLine().PassThrough()
				if isPan {
					ui.Text(c, "网盘").Padding(1, 5).Radius(4).FontSize(9.5).Bold().
						Background(p.accentSoft).TextColor(p.accentLightText).SingleLine().PassThrough()
				}
			})
			if statusText != "" {
				ui.Text(c, statusText).FontSize(10.5).FontFeatures("tnum").
					TextColor(p.dangerLightText).SingleLine().Shrink(0).PassThrough()
			}
		})
		openClicked = applyPressPose(openBtn).Clicked()

		recBtn := ui.ButtonBase(c.Key(key+"-recover")).Height(24).Padding(0, 8).Radius(6).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).Shrink(0).Label("恢复 " + name).Tooltip("移出失效列表并允许搜索")
		rBg := ui.RGBA(255, 255, 255, 0.08)
		rBorder := ui.RGBA(255, 255, 255, 0.12)
		rFg := p.textMuted
		if recBtn.Hovered() {
			rBg = ui.RGBA(255, 255, 255, 0.18)
			rBorder = p.borderControl
			rFg = p.text
		}
		animRFg := animateButtonChrome(recBtn, "site-rec", rBg, rBorder, rFg)
		recBtn.Children(func() {
			ui.Text(c, "恢复").FontSize(11).TextColor(animRFg).SingleLine().PassThrough()
		})
		recoverClicked = applyPressPose(recBtn).Clicked()
	})
	return openClicked, recoverClicked
}
