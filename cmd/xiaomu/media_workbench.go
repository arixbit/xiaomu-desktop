package main

import (
	"context"
	"embed"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/danmaku"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
)

//go:embed assets/danmaku/*.png
var danmakuMarkFiles embed.FS

var danmakuPlatformMarks = map[string]ui.ImageSource{
	"bilibili": loadDanmakuMark("bilibili.png"),
	"qiyi":     loadDanmakuMark("iqiyi.png"),
	"imgo":     loadDanmakuMark("mango.png"),
	"qq":       loadDanmakuMark("tencent.png"),
	"youku":    loadDanmakuMark("youku.png"),
}

func loadDanmakuMark(name string) ui.ImageSource {
	data, err := danmakuMarkFiles.ReadFile("assets/danmaku/" + name)
	if err != nil {
		return nil
	}
	img, err := ui.DecodeImage(data)
	if err != nil {
		return nil
	}
	return img
}

const (
	danmakuCountPending     = -1
	danmakuCountUnavailable = -2
	danmakuCountWorkers     = 3
)

func (s *danmakuState) resetEpisodeCounts() {
	if s.countCancel != nil {
		s.countCancel()
		s.countCancel = nil
	}
	s.countCtx = nil
	s.countGen++
	s.counting = 0
	s.episodeCounts = nil
}

func (a *app) countDanmakuCandidate(id string) {
	if id == "" || a.closed || a.dispatch == nil {
		return
	}
	s := &a.danmaku
	if s.selected != nil && s.selected.ID == id && len(s.comments) > 0 {
		return
	}
	if s.counting >= danmakuCountWorkers {
		return
	}
	if _, exists := s.episodeCounts[id]; exists {
		return
	}
	client, err := a.danmakuClient()
	if err != nil || client == nil {
		return
	}
	if s.episodeCounts == nil {
		s.episodeCounts = make(map[string]int)
	}
	if s.countCtx == nil {
		s.countCtx, s.countCancel = context.WithCancel(context.Background())
	}
	s.episodeCounts[id] = danmakuCountPending
	s.counting++
	gen := s.countGen
	baseCtx := s.countCtx
	dispatch := a.dispatch
	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		comments, err := client.Comments(ctx, id)
		count := len(comments)
		if err != nil {
			count = danmakuCountUnavailable
		}
		dispatch(func() {
			if a.closed || a.danmaku.countGen != gen {
				return
			}
			a.danmaku.counting--
			if a.danmaku.episodeCounts[id] == danmakuCountPending {
				a.danmaku.episodeCounts[id] = count
			}
		})
	}()
}

const (
	hoverTrayOpenDelay  = 200 * time.Millisecond
	hoverTrayCloseDelay = 180 * time.Millisecond
)

// hoverTrayState drives a non-intrusive hover quick-entry card anchored above
// a single dock icon, with intent delay on enter and bridge grace on leave.
type hoverTrayState struct {
	open        bool
	openAt      time.Time
	closeAt     time.Time
	trayHovered bool
}

func (h *hoverTrayState) close() {
	h.open = false
	h.openAt = time.Time{}
	h.closeAt = time.Time{}
	h.trayHovered = false
}

func (h *hoverTrayState) update(c *ui.Context, btnHovered, suppressed bool) {
	if suppressed {
		h.close()
		return
	}
	now := c.Now()
	if btnHovered || h.trayHovered {
		h.closeAt = time.Time{}
		if !h.open {
			if h.openAt.IsZero() {
				h.openAt = now.Add(hoverTrayOpenDelay)
				c.After(hoverTrayOpenDelay)
			} else if !now.Before(h.openAt) {
				h.open = true
				h.openAt = time.Time{}
			} else {
				c.After(h.openAt.Sub(now))
			}
		}
		return
	}
	h.openAt = time.Time{}
	if !h.open {
		h.closeAt = time.Time{}
		return
	}
	if h.closeAt.IsZero() {
		h.closeAt = now.Add(hoverTrayCloseDelay)
		c.After(hoverTrayCloseDelay)
		return
	}
	if !now.Before(h.closeAt) {
		h.close()
		return
	}
	c.After(h.closeAt.Sub(now))
}

type danmakuPlatform struct {
	key  string
	name string
	mark ui.ImageSource
}

func danmakuPlatformByKey(key string) danmakuPlatform {
	switch key {
	case "imgo":
		return danmakuPlatform{key: "imgo", name: "芒果TV", mark: danmakuPlatformMarks["imgo"]}
	case "qq":
		return danmakuPlatform{key: "qq", name: "腾讯视频", mark: danmakuPlatformMarks["qq"]}
	case "qiyi":
		return danmakuPlatform{key: "qiyi", name: "爱奇艺", mark: danmakuPlatformMarks["qiyi"]}
	case "youku":
		return danmakuPlatform{key: "youku", name: "优酷", mark: danmakuPlatformMarks["youku"]}
	case "bilibili":
		return danmakuPlatform{key: "bilibili", name: "哔哩哔哩", mark: danmakuPlatformMarks["bilibili"]}
	default:
		return danmakuPlatform{key: "other", name: "弹幕源", mark: iconPlatformOther}
	}
}

func danmakuEpisodePlatform(ep danmaku.Episode) danmakuPlatform {
	id := strings.ToLower(strings.TrimSpace(ep.ID))
	switch {
	case strings.HasPrefix(id, "imgo:"):
		return danmakuPlatformByKey("imgo")
	case strings.HasPrefix(id, "qq:"):
		return danmakuPlatformByKey("qq")
	case strings.HasPrefix(id, "qiyi:") || strings.HasPrefix(id, "iqiyi:"):
		return danmakuPlatformByKey("qiyi")
	case strings.HasPrefix(id, "youku:"):
		return danmakuPlatformByKey("youku")
	case strings.HasPrefix(id, "bilibili"):
		return danmakuPlatformByKey("bilibili")
	}
	combined := strings.ToLower(ep.Anime + " " + ep.Name)
	switch {
	case strings.Contains(combined, "from imgo") || strings.Contains(combined, "【芒果") || strings.Contains(combined, "mgtv"):
		return danmakuPlatformByKey("imgo")
	case strings.Contains(combined, "from qq") || strings.Contains(combined, "【腾讯"):
		return danmakuPlatformByKey("qq")
	case strings.Contains(combined, "from qiyi") || strings.Contains(combined, "from iqiyi") ||
		strings.Contains(combined, "【爱奇艺") || strings.Contains(combined, "【qiyi"):
		return danmakuPlatformByKey("qiyi")
	case strings.Contains(combined, "from youku") || strings.Contains(combined, "【优酷"):
		return danmakuPlatformByKey("youku")
	case strings.Contains(combined, "from bilibili") || strings.Contains(combined, "【b站") || strings.Contains(combined, "【bilibili"):
		return danmakuPlatformByKey("bilibili")
	default:
		return danmakuPlatformByKey("other")
	}
}

func danmakuCandidateTitle(ep danmaku.Episode) string {
	anime := strings.TrimSpace(danmakuProviderSuffix.ReplaceAllString(ep.Anime, ""))
	name := strings.TrimSpace(danmakuLeadingTag.ReplaceAllString(ep.Name, ""))
	if anime == "" {
		return strings.TrimSpace(ep.Name)
	}
	if name == "" {
		return anime
	}
	baseAnime := strings.TrimSpace(danmakuYearSuffix.ReplaceAllString(anime, ""))
	if baseAnime != "" && strings.HasPrefix(name, baseAnime) {
		return name
	}
	return anime + " · " + name
}

func formatGroupedInt(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(s[:rem])
	for i := rem; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func (a *app) mediaWorkbenchOpen() bool {
	return a.danmaku.open || a.playerExtra.subOnline.open
}

func (a *app) closeMediaWorkbench() {
	a.danmaku.open = false
	a.playerExtra.subOnline.open = false
}

// danmakuHoverTray renders the lightweight hover quick-entry card above the
// dock's 弹 icon. A transparent bottom padding bridges the gap to the icon so
// moving the pointer upward never flickers or dismisses the card.
func (a *app) danmakuHoverTray(c *ui.Context, anchor ui.Element) {
	h := &a.danmaku.hover
	suppressed := a.mediaWorkbenchOpen() || a.playerPopovers.speed || a.playerPopovers.audio || a.playerPopovers.stream || a.playerPopovers.more
	h.update(c, anchor.Hovered(), suppressed)
	if !h.open {
		h.trayHovered = false
		return
	}
	a.playerOverlay.keepVisible = true
	keyedPopover(c, "hover-danmaku", anchor, &h.open, func(panel ui.Element) {
		bridge := max(float32(10), a.popoverDockOffset(a.player)+2)
		panel.Width(268).Padding(0, 0, bridge, 0).Background(ui.Transparent).NoShadow().
			AttachTo(anchor, ui.AnchorTopEnd, ui.AnchorBottomEnd).AttachEdgeMargin(12).
			Transition(transPopover(6))
		h.trayHovered = panel.Hovered()
		if h.trayHovered {
			a.playerOverlay.keepVisible = true
		}

		card := ui.Column(c).FillWidth().Padding(11, 12, 10, 12).Gap(8).Radius(14).
			Background(playerPopoverBg).Border(1, playerPopoverBorder).
			Shadow(0, 14, 34, 0, ui.RGBA(0, 0, 0, 0.50)).TextColor(playerText)
		card.Children(func() {
			statusText, statusColor := a.danmakuPopoverStatus()
			tagBg := ui.RGBA(255, 255, 255, 0.08)
			if a.preferences.Danmaku.Enabled && len(a.danmaku.comments) > 0 {
				tagBg = ui.RGBA(69, 209, 130, 0.14)
			} else if a.preferences.Danmaku.Enabled && (a.danmaku.failed || (len(a.danmaku.episodes) > 0 && a.danmaku.selected == nil)) {
				tagBg = ui.RGBA(245, 185, 91, 0.16)
			}
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "弹幕").FontSize(12.5).Bold()
				ui.Box(c).Padding(2, 7).Radius(99).Background(tagBg).Children(func() {
					ui.Text(c, statusText).FontSize(10.5).TextColor(statusColor).SingleLine()
				})
				ui.Spacer(c)
				if a.danmaku.failed && !a.running(jobDanmaku) {
					retry := ui.ButtonBase(c.Key("dm-hover-retry")).Padding(2, 7).Radius(7).Center().
						Cursor(ui.CursorPointer).Label("重试获取弹幕").Background(ui.RGBA(255, 255, 255, 0.10))
					applyPressPose(retry)
					retry.Children(func() {
						ui.Text(c, "重试").FontSize(10.5).TextColor(playerText).SingleLine().PassThrough()
					})
					if retry.Clicked() {
						a.loadCurrentDanmaku()
					}
				}
			})

			meta := "单击图标直接开启弹幕，或打开工作台搜片与设置。"
			switch {
			case !a.preferences.Danmaku.Enabled:
			case a.danmaku.selected != nil:
				plat := danmakuEpisodePlatform(*a.danmaku.selected)
				meta = plat.name + " · " + danmakuCandidateTitle(*a.danmaku.selected)
			case a.danmaku.failed:
				meta = "获取弹幕失败，可打开工作台重试或切换服务源。"
			case len(a.danmaku.episodes) > 0:
				meta = "检测到多个平台候选源，打开工作台按平台图标选择。"
			case a.danmaku.message != "":
				meta = a.danmaku.message
			}
			ui.Text(c, meta).FontSize(11.5).TextColor(playerMutedText).MaxLines(2)

			openBtn := ui.ButtonBase(c.Key("dm-hover-open")).FillWidth().Height(30).Padding(0, 10).Gap(4).
				Radius(8.5).Center().Cursor(ui.CursorPointer).Label("打开弹幕匹配与调节")
			bg := playerCoralSoft
			if openBtn.Hovered() {
				bg = ui.RGBA(255, 90, 64, 0.26)
			}
			openBtn.Background(openBtn.AnimateColor("dm-h-open-bg", bg, animColor)).Border(1, playerCoralBorder)
			applyPressPose(openBtn)
			openBtn.Children(func() {
				ui.Text(c, "打开弹幕匹配与调节").FontSize(11.5).Bold().TextColor(ui.RGB(255, 176, 156)).SingleLine().PassThrough()
				ui.Icon(c, iconChevronRight).Size(12, 12).TextColor(ui.RGB(255, 176, 156)).PassThrough()
			})
			if openBtn.Clicked() {
				h.close()
				a.openDanmakuDialog()
			}

			ui.Row(c).FillWidth().Children(func() {
				ui.Text(c, "单击图标或按 D 开关").FontSize(10.5).TextColor(ui.RGBA(248, 249, 255, 0.44)).Grow(1).SingleLine()
				ui.Text(c, "右键直达").FontSize(10.5).TextColor(ui.RGBA(248, 249, 255, 0.44)).SingleLine()
			})
		})
	})
}

// subtitleHoverTray renders the symmetric hover quick-entry card above CC.
func (a *app) subtitleHoverTray(c *ui.Context, anchor ui.Element, p mediaPlayer, tracks []mediaTrack, hasActive bool) {
	h := &a.playerExtra.subHover
	suppressed := a.mediaWorkbenchOpen() || a.playerPopovers.speed || a.playerPopovers.audio || a.playerPopovers.stream || a.playerPopovers.more
	h.update(c, anchor.Hovered(), suppressed)
	if !h.open {
		h.trayHovered = false
		return
	}
	a.playerOverlay.keepVisible = true
	keyedPopover(c, "hover-subtitle", anchor, &h.open, func(panel ui.Element) {
		bridge := max(float32(10), a.popoverDockOffset(p)+2)
		panel.Width(268).Padding(0, 0, bridge, 0).Background(ui.Transparent).NoShadow().
			AttachTo(anchor, ui.AnchorTopEnd, ui.AnchorBottomEnd).AttachEdgeMargin(12).
			Transition(transPopover(6))
		h.trayHovered = panel.Hovered()
		if h.trayHovered {
			a.playerOverlay.keepVisible = true
		}

		card := ui.Column(c).FillWidth().Padding(11, 12, 10, 12).Gap(8).Radius(14).
			Background(playerPopoverBg).Border(1, playerPopoverBorder).
			Shadow(0, 14, 34, 0, ui.RGBA(0, 0, 0, 0.50)).TextColor(playerText)
		card.Children(func() {
			tagText := "已关闭"
			tagBg := ui.RGBA(255, 255, 255, 0.08)
			tagFg := playerMutedText
			if hasActive {
				tagText = "已开启"
				tagBg = ui.RGBA(69, 209, 130, 0.14)
				tagFg = ui.RGB(142, 230, 178)
			} else if len(tracks) == 0 {
				tagText = "无字幕轨"
			}
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "字幕").FontSize(12.5).Bold()
				ui.Box(c).Padding(2, 7).Radius(99).Background(tagBg).Children(func() {
					ui.Text(c, tagText).FontSize(10.5).TextColor(tagFg).SingleLine()
				})
			})

			meta := "单击 CC 开关字幕，或打开工作台切轨与在线匹配。"
			if hasActive {
				for i, tr := range tracks {
					if tr.Selected {
						meta = formatSubtitleTrackLabel(tr, i)
						break
					}
				}
			} else if len(tracks) == 0 {
				meta = "当前视频无内嵌字幕，可加载本地或在线匹配字幕。"
			}
			ui.Text(c, meta).FontSize(11.5).TextColor(playerMutedText).MaxLines(2)

			openBtn := ui.ButtonBase(c.Key("sub-hover-open")).FillWidth().Height(30).Padding(0, 10).Gap(4).
				Radius(8.5).Center().Cursor(ui.CursorPointer).Label("打开字幕匹配与样式")
			bg := playerCoralSoft
			if openBtn.Hovered() {
				bg = ui.RGBA(255, 90, 64, 0.26)
			}
			openBtn.Background(openBtn.AnimateColor("sub-h-open-bg", bg, animColor)).Border(1, playerCoralBorder)
			applyPressPose(openBtn)
			openBtn.Children(func() {
				ui.Text(c, "打开字幕匹配与样式").FontSize(11.5).Bold().TextColor(ui.RGB(255, 176, 156)).SingleLine().PassThrough()
				ui.Icon(c, iconChevronRight).Size(12, 12).TextColor(ui.RGB(255, 176, 156)).PassThrough()
			})
			if openBtn.Clicked() {
				h.close()
				a.openSubtitleDialog()
			}

			ui.Row(c).FillWidth().Children(func() {
				ui.Text(c, "单击 CC 开关").FontSize(10.5).TextColor(ui.RGBA(248, 249, 255, 0.44)).Grow(1).SingleLine()
				ui.Text(c, "[ / ] 调偏移").FontSize(10.5).TextColor(ui.RGBA(248, 249, 255, 0.44)).SingleLine()
			})
		})
	})
}

// danmakuNudgePill floats quietly above the playback dock when danmaku is
// enabled but needs manual episode selection or retry, giving a 1-click entry
// straight into the wide workbench without blocking playback.
func (a *app) danmakuNudgePill(c *ui.Context, p mediaPlayer, showControls bool) {
	if !showControls || !a.canUseDanmaku() || !a.preferences.Danmaku.Enabled || a.mediaWorkbenchOpen() || a.playerExtra.miniMode || a.running(jobDanmaku) {
		return
	}
	var msg, action string
	switch {
	case a.danmaku.failed:
		msg, action = "获取弹幕失败，可重试或更换片源", "去处理"
	case len(a.danmaku.episodes) > 0 && a.danmaku.selected == nil:
		msg, action = "检测到多个弹幕版本，点选后即刻展示", "去选分集"
	default:
		return
	}
	bottom := float32(106)
	if a.hasDanmakuHighlightCurve(p) {
		bottom = 126
	}
	ui.Row(c.Key("dm-nudge")).Absolute().Left(18).Right(18).Bottom(bottom).Justify(ui.Center).
		PassThrough().Transition(transInlineReveal).Children(func() {
		pill := ui.Row(c).Padding(5, 8, 5, 11).Gap(8).Radius(99).AlignItems(ui.Center).
			Background(ui.RGBA(14, 19, 34, 0.90)).
			Border(1, ui.RGBA(245, 185, 91, 0.40)).
			Shadow(0, 10, 26, 0, ui.RGBA(0, 0, 0, 0.42))
		pill.Children(func() {
			ui.Box(c).Size(7, 7).Radius(3.5).Background(ui.RGB(245, 185, 91)).PassThrough()
			ui.Text(c, msg).FontSize(12).TextColor(playerText).SingleLine()
			btn := ui.ButtonBase(c.Key("dm-nudge-btn")).Padding(3, 10).Radius(99).Center().
				Cursor(ui.CursorPointer).Label(action).Background(playerCoral)
			applyPressPose(btn)
			btn.Children(func() {
				ui.Text(c, action).FontSize(11).Bold().TextColor(ui.RGB(255, 255, 255)).SingleLine().PassThrough()
			})
			if btn.Clicked() {
				a.openDanmakuDialog()
			}
		})
	})
}

// mediaWorkbench renders the unified bottom-aligned widescreen cinema
// workbench shared by Danmaku and Subtitle matching & styling. It sits flush
// above the bottom playback dock so the upper video & live danmaku stay open.
func (a *app) mediaWorkbench(c *ui.Context, p mediaPlayer) {
	open := a.mediaWorkbenchOpen()
	if !open {
		return
	}
	// Track-incapable players cannot keep subtitle workbench open.
	_, hasTracks := p.(trackCapablePlayer)
	if a.playerExtra.subOnline.open && !hasTracks {
		a.playerExtra.subOnline.open = false
		if !a.danmaku.open {
			return
		}
	}
	a.ensurePreferences()
	a.playerOverlay.keepVisible = true

	modeSubtitle := a.playerExtra.subOnline.open && !a.danmaku.open
	openFlag := true
	keyedDialog(c, "dlg-media-workbench", &openFlag, func(backdrop, panel ui.Element) {
		winW, winH := c.Size()
		compactWin := winW < 760 || winH < 520
		wbBottom := float32(106)
		if a.hasDanmakuHighlightCurve(p) {
			wbBottom = 124
		}
		if compactWin {
			wbBottom = 78
		}
		sidePad := float32(18)
		if winW < 720 {
			sidePad = 12
		}
		panelW := min(float32(1020), max(float32(300), winW-2*sidePad))
		maxAvailH := max(float32(240), winH-wbBottom-20)
		panelH := min(float32(456), maxAvailH)

		// Barely-tinted scrim leaves upper video & live scrolling danmaku crisp
		// while still dismissing cleanly on backdrop click.
		backdrop.Background(ui.RGBA(2, 6, 16, 0.10)).
			Justify(ui.End).AlignItems(ui.Center).
			Padding(16, sidePad, wbBottom, sidePad).
			Transition(transDialogScrim)

		panel.Width(panelW).MaxWidth(panelW).Height(panelH).
			Radius(22).Padding(0).Gap(0).Clip().
			Border(1, ui.RGBA(255, 255, 255, 0.13)).
			Shadow(0, 20, 52, 0, ui.RGBA(0, 0, 0, 0.56)).
			TextColor(playerText)
		if c.Preferences().ReduceTransparency {
			panel.Background(playerFloatingSolid)
		} else {
			panel.Material(glass.Glass{Style: glass.Clear, Tint: ui.RGBA(11, 15, 28, 0.84)})
		}
		applyDialogPanelPose(c, panel)

		a.mediaWorkbenchHeader(c, p, hasTracks, modeSubtitle)
		ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.08)).PassThrough()

		if modeSubtitle {
			a.subtitleWorkbenchBody(c, p, panelW, panelH-45)
		} else {
			a.danmakuWorkbenchBody(c, panelW, panelH-45)
		}
	})
	if !openFlag {
		a.closeMediaWorkbench()
	}
}

func (a *app) mediaWorkbenchHeader(c *ui.Context, p mediaPlayer, hasTracks, modeSubtitle bool) {
	ui.Row(c).FillWidth().Height(44).Padding(0, 14, 0, 14).Gap(10).AlignItems(ui.Center).Children(func() {
		// Left: unified mode switcher (弹幕 / 字幕)
		if a.canUseDanmaku() && hasTracks {
			ui.Row(c).Padding(2.5).Gap(2).Radius(9).Background(ui.RGBA(255, 255, 255, 0.055)).
				Border(1, ui.RGBA(255, 255, 255, 0.075)).Children(func() {
				for _, tab := range []struct {
					label string
					isSub bool
				}{
					{"弹幕", false},
					{"字幕", true},
				} {
					active := modeSubtitle == tab.isSub
					btn := ui.ButtonBase(c.Key("wb-mode-"+tab.label)).Height(24).Padding(0, 11).Radius(6.5).
						Center().Cursor(ui.CursorPointer).Label("切换到" + tab.label + "工作台")
					bg := ui.Transparent
					fg := playerMutedText
					if active {
						bg = ui.RGBA(255, 255, 255, 0.14)
						fg = playerText
					} else if btn.Hovered() {
						fg = playerText
					}
					btn.Background(btn.AnimateColor("wbm-bg", bg, animColor))
					animFg := btn.AnimateColor("wbm-fg", fg, animColor)
					applyPressPose(btn)
					btn.Children(func() {
						t := ui.Text(c, tab.label).FontSize(12).TextColor(animFg).SingleLine().PassThrough()
						if active {
							t.Bold()
						}
					})
					if btn.Clicked() && !active {
						if tab.isSub {
							a.openSubtitleDialog()
						} else {
							a.openDanmakuDialog()
						}
					}
				}
			})
		} else {
			title := "弹幕设置"
			if modeSubtitle {
				title = "字幕设置与在线匹配"
			}
			ui.Text(c, title).FontSize(13.5).Bold().SingleLine()
		}

		// Middle: status dot + platform icon (if matched) + concise status summary
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			if modeSubtitle {
				subActive := hasActiveSubtitleTrack(p)
				dotColor := ui.RGBA(168, 176, 198, 0.50)
				status := "字幕已关闭"
				if subActive {
					dotColor = ui.RGB(69, 209, 130)
					status = "字幕已开启"
					if tp, ok := p.(trackCapablePlayer); ok {
						for i, tr := range tp.SubtitleTracks() {
							if tr.Selected {
								status = formatSubtitleTrackLabel(tr, i)
								break
							}
						}
					}
				}
				if a.playerExtra.subOnline.message != "" {
					status = a.playerExtra.subOnline.message
					if a.playerExtra.subOnline.failed {
						dotColor = ui.RGB(255, 122, 102)
					}
				}
				ui.Box(c).Size(6.5, 6.5).Radius(3.5).Background(dotColor).Shrink(0).PassThrough()
				ui.Text(c, status).FontSize(12).TextColor(playerMutedText).SingleLine().Grow(1).ContentTransition(ctReplace)
			} else {
				s := &a.danmaku
				dotColor := ui.RGBA(168, 176, 198, 0.50)
				status := "弹幕已关闭"
				var platMark ui.ImageSource
				switch {
				case s.failed:
					dotColor = ui.RGB(255, 122, 102)
					status = s.message
					if status == "" {
						status = "获取弹幕失败"
					}
				case !a.preferences.Danmaku.Enabled:
					if s.message != "" && s.message != "弹幕已关闭" {
						dotColor = ui.RGB(245, 185, 91)
						status = s.message
					} else {
						status = "弹幕已关闭"
					}
				case a.running(jobDanmaku):
					dotColor = ui.RGB(245, 185, 91)
					status = "正在匹配弹幕…"
				case len(s.comments) > 0:
					dotColor = ui.RGB(69, 209, 130)
					if s.selected != nil {
						plat := danmakuEpisodePlatform(*s.selected)
						platMark = plat.mark
						status = fmt.Sprintf("%s 条弹幕 · %s", formatGroupedInt(len(s.comments)), danmakuCandidateTitle(*s.selected))
					} else {
						status = fmt.Sprintf("已加载 %s 条片源弹幕", formatGroupedInt(len(s.comments)))
					}
				case len(s.episodes) > 0:
					dotColor = ui.RGB(245, 185, 91)
					status = "请从左侧选择弹幕源（点击即刻加载）"
				case s.message != "":
					status = s.message
				default:
					status = "弹幕已开启"
				}
				ui.Box(c).Size(6.5, 6.5).Radius(3.5).Background(dotColor).Shrink(0).PassThrough()
				if platMark != nil {
					ui.Image(c, platMark).Size(16, 16).Radius(4).Shrink(0).PassThrough()
				}
				ui.Text(c, status).FontSize(12).FontFeatures("tnum").TextColor(playerMutedText).SingleLine().Grow(1).ContentTransition(ctReplace)
				if s.failed && !a.running(jobDanmaku) {
					retry := ui.ButtonBase(c.Key("wb-dm-retry")).Padding(3, 9).Radius(7).Center().
						Cursor(ui.CursorPointer).Label("重试获取弹幕").Background(ui.RGBA(255, 255, 255, 0.10))
					applyPressPose(retry)
					retry.Children(func() {
						ui.Text(c, "重试").FontSize(11).TextColor(playerText).SingleLine().PassThrough()
					})
					if retry.Clicked() {
						a.loadCurrentDanmaku()
					}
				}
			}
		})

		// Right: Master ON/OFF switch + close button
		ui.Row(c).Gap(10).AlignItems(ui.Center).Shrink(0).Children(func() {
			if modeSubtitle {
				if tp, ok := p.(trackCapablePlayer); ok {
					subOn := hasActiveSubtitleTrack(p)
					ui.Text(c, "显示字幕").FontSize(12).TextColor(playerText).SingleLine()
					if ui.Switch(c, &subOn).Label("字幕开关").Disabled(len(tp.SubtitleTracks()) == 0).Changed() {
						a.setSubtitleEnabled(p, subOn)
					}
				}
			} else {
				ui.Text(c, "显示弹幕").FontSize(12).TextColor(playerText).SingleLine()
				if ui.Switch(c, &a.preferences.Danmaku.Enabled).Label("弹幕开关").Changed() {
					a.applyDanmakuEnabled()
					a.savePreferences()
				}
			}
			closeBtn := ui.ButtonBase(c.Key("wb-close")).Size(28, 28).Radius(8).Center().
				Cursor(ui.CursorPointer).Label("完成").Tooltip("收起工作台 (Esc)")
			bg := ui.Transparent
			if closeBtn.Hovered() {
				bg = ui.RGBA(255, 255, 255, 0.12)
			}
			closeBtn.Background(closeBtn.AnimateColor("wbc-bg", bg, animColor))
			applyPressPose(closeBtn)
			closeBtn.Children(func() {
				ui.Icon(c, iconChevronDown).Size(15, 15).TextColor(playerMutedText).PassThrough()
			})
			if closeBtn.Clicked() {
				a.closeMediaWorkbench()
			}
		})
	})
}

// ── Danmaku Workbench Body (Left: Wide Platform-Icon Match | Right: 3 Clear Cards) ──

func (a *app) danmakuWorkbenchBody(c *ui.Context, panelW, bodyH float32) {
	if panelW < 720 {
		ui.Scroll(c).Label("弹幕设置内容").FillWidth().Height(bodyH).
			Padding(10, 14, 12, 12).Gap(10).
			ScrollbarStyle(danmakuScrollbar).ScrollbarInsets(4, 0, 4, 0).
			Children(func() {
				a.danmakuWorkbenchLeft(c, false)
				ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.08)).PassThrough()
				a.danmakuWorkbenchRight(c)
			})
		return
	}
	rightW := min(float32(416), max(float32(348), panelW*0.42))
	ui.Row(c).FillWidth().Height(bodyH).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Padding(11, 14, 11, 14).Gap(8).Children(func() {
			a.danmakuWorkbenchLeft(c, true)
		})
		ui.Box(c).Width(1).FillHeight().Background(ui.RGBA(255, 255, 255, 0.08)).PassThrough()
		ui.Scroll(c).Label("弹幕设置内容").Width(rightW).FillHeight().
			Padding(10, 14, 10, 12).Gap(8).
			ScrollbarStyle(danmakuScrollbar).ScrollbarInsets(4, 0, 4, 0).
			Children(func() {
				a.danmakuWorkbenchRight(c)
			})
	})
}

func (a *app) danmakuWorkbenchLeft(c *ui.Context, fillHeight bool) {
	s := &a.danmaku
	// 1. Search bar + custom service button
	ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Children(func() {
		titleInput := ui.TextInput(c, &s.query).Label("弹幕片名").Placeholder("输入片名或综艺名搜索弹幕").Grow(1)
		ui.Text(c, "集数").FontSize(12).TextColor(playerMutedText)
		epInput := ui.TextInput(c, &s.episodeQuery).Label("弹幕集数").Placeholder("全部").Width(62)
		if titleInput.Changed() || epInput.Changed() {
			a.cancelDanmakuJob()
			s.episodes, s.message, s.platformFilter = nil, "", ""
			s.failed, s.empty = false, false
			if titleInput.Changed() {
				s.preferredAnime = ""
			}
		}
		searchBtn := primaryButton(c, "搜索").Label("搜索弹幕").Padding(6, 12).Disabled(a.running(jobDanmaku))
		doSearch := searchBtn.Clicked()
		if !a.running(jobDanmaku) && (titleInput.Submitted() || epInput.Submitted()) {
			doSearch = true
		}
		if doSearch {
			a.searchDanmaku(false)
		}

		srvLabel := "内置源"
		if strings.TrimSpace(a.preferences.Danmaku.API) != "" {
			srvLabel = "自定义源"
		}
		srvBtn := ui.ButtonBase(c.Key("wb-dm-srv-toggle")).Height(32).Padding(0, 10).Gap(5).Radius(9).
			Center().Cursor(ui.CursorPointer).Label("服务设置（可选）").Tooltip("配置自定义弹弹play兼容服务")
		srvBg := ui.RGBA(255, 255, 255, 0.06)
		srvBd := ui.RGBA(255, 255, 255, 0.10)
		srvFg := playerMutedText
		if s.advanced || strings.TrimSpace(a.preferences.Danmaku.API) != "" {
			srvBg, srvBd, srvFg = playerCoralSoft, playerCoralBorder, ui.RGB(255, 176, 156)
		} else if srvBtn.Hovered() {
			srvBg, srvFg = ui.RGBA(255, 255, 255, 0.11), playerText
		}
		animFg := animateButtonChrome(srvBtn, "wb-srv", srvBg, srvBd, srvFg)
		applyPressPose(srvBtn)
		srvBtn.Children(func() {
			ui.Icon(c, iconServer).Size(13, 13).TextColor(animFg).PassThrough()
			ui.Text(c, srvLabel).FontSize(11.5).TextColor(animFg).SingleLine().PassThrough()
		})
		if srvBtn.Clicked() {
			s.advanced = !s.advanced
		}
	})

	// 2. Collapsible inline custom server bar
	if s.advanced {
		ui.Column(c.Key("danmaku-advanced-body")).FillWidth().Padding(8, 10).Gap(6).Radius(10).
			Background(ui.RGBA(0, 0, 0, 0.24)).Border(1, ui.RGBA(255, 255, 255, 0.09)).
			Transition(transInlineReveal).Children(func() {
			ui.Text(c, "留空使用内置国内直连弹幕，也可填写兼容弹弹play的服务地址。").FontSize(11).TextColor(playerMutedText)
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				urlIn := ui.TextInput(c, &s.address).Label("弹幕服务地址").Placeholder("留空使用内置直连，或填 https://danmaku.example.com").Grow(1)
				if glassButton(c, "恢复内置").Padding(5, 9).FontSize(11.5).Clicked() {
					s.address = ""
					a.saveDanmakuServiceAddress("")
				}
				save := primaryButton(c, "保存并匹配").Padding(5, 10).FontSize(11.5).Clicked()
				if urlIn.Submitted() {
					save = true
				}
				if save {
					a.saveDanmakuServiceAddress(strings.TrimSpace(s.address))
				}
			})
		})
	}

	// 3. Platform icon filter bar (when candidates exist)
	var filtered []danmaku.Episode
	if len(s.episodes) > 0 {
		var platOrder []danmakuPlatform
		seenPlat := make(map[string]bool)
		for _, ep := range s.episodes {
			pl := danmakuEpisodePlatform(ep)
			if !seenPlat[pl.key] {
				seenPlat[pl.key] = true
				platOrder = append(platOrder, pl)
			}
		}
		if s.platformFilter != "" && !seenPlat[s.platformFilter] {
			s.platformFilter = ""
		}
		for _, ep := range s.episodes {
			if s.platformFilter == "" || danmakuEpisodePlatform(ep).key == s.platformFilter {
				filtered = append(filtered, ep)
			}
		}
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Row(c).Grow(1).Wrap().Gap(5).AlignItems(ui.Center).Children(func() {
				allActive := s.platformFilter == ""
				if danmakuPlatformFilterPill(c, "all", fmt.Sprintf("全部 (%d)", len(s.episodes)), nil, allActive).Clicked() {
					s.platformFilter = ""
				}
				if len(platOrder) > 1 {
					for _, pl := range platOrder {
						if danmakuPlatformFilterPill(c, pl.key, pl.name, pl.mark, s.platformFilter == pl.key).Clicked() {
							s.platformFilter = pl.key
						}
					}
				}
			})
			ui.Text(c, fmt.Sprintf("%d 条结果 · 点击即刻生效", len(filtered))).FontSize(11).FontFeatures("tnum").
				TextColor(ui.RGBA(248, 249, 255, 0.46)).SingleLine()
		})
	}

	// 4. Candidate list: [Platform Icon] [Maximized Title + Count below] [Checkmark]
	renderCandidates := func() {
		if a.running(jobDanmaku) {
			ui.Row(c).FillWidth().Padding(22, 12).Gap(8).Center().Radius(11).
				Background(ui.RGBA(255, 255, 255, 0.035)).Children(func() {
				loadingIndicator(c, 15, playerCoral)
				ui.Text(c, "正在搜索匹配弹幕…").FontSize(12.5).TextColor(playerMutedText)
			})
			return
		}
		if len(filtered) == 0 {
			emptyMsg := "输入片名或集数点击「搜索」，即可列出各平台弹幕源"
			if s.message != "" && s.message != "弹幕已关闭" {
				emptyMsg = s.message
			}
			ui.Column(c).FillWidth().Padding(22, 14).Gap(8).Center().Radius(11).
				Background(ui.RGBA(255, 255, 255, 0.035)).Border(1, ui.RGBA(255, 255, 255, 0.08)).Children(func() {
				ui.Text(c, emptyMsg).FontSize(12).TextColor(playerMutedText).TextAlign(ui.Center)
				if s.failed {
					if primaryButton(c, "重新匹配").Padding(5, 12).FontSize(12).Clicked() {
						a.loadCurrentDanmaku()
					}
				}
			})
			return
		}
		for _, ep := range filtered {
			selected := s.selected != nil && s.selected.ID == ep.ID
			count, hasCount := s.episodeCounts[ep.ID]
			if selected && len(s.comments) > 0 {
				count, hasCount = len(s.comments), true
			} else if !hasCount {
				a.countDanmakuCandidate(ep.ID)
				count, hasCount = s.episodeCounts[ep.ID]
			}
			if a.danmakuCandidateRow(c, ep, selected, count, hasCount).Clicked() {
				a.loadDanmakuEpisode(ep)
			}
		}
	}

	if fillHeight {
		ui.Scroll(c).Label("弹幕候选列表").FillWidth().Grow(1).MinHeight(0).
			Padding(2, 10, 2, 0).Gap(6).
			ScrollbarStyle(danmakuScrollbar).ScrollbarInsets(2, 0, 2, 0).
			Children(renderCandidates)
	} else {
		ui.Column(c).FillWidth().Gap(6).Children(renderCandidates)
	}
}

func danmakuPlatformFilterPill(c *ui.Context, key, label string, mark ui.ImageSource, active bool) ui.Element {
	btn := ui.ButtonBase(c.Key("dm-pf-"+key)).Height(24).Padding(0, 9).Gap(5).Radius(99).
		Center().Cursor(ui.CursorPointer).Label("筛选 " + label)
	bg := ui.RGBA(255, 255, 255, 0.055)
	bd := ui.RGBA(255, 255, 255, 0.08)
	fg := playerMutedText
	if active {
		bg = ui.RGBA(255, 255, 255, 0.16)
		bd = ui.RGBA(255, 255, 255, 0.25)
		fg = playerText
	} else if btn.Hovered() {
		bg = ui.RGBA(255, 255, 255, 0.10)
		fg = playerText
	}
	animFg := animateButtonChrome(btn, "dm-pf", bg, bd, fg)
	applyPressPose(btn)
	btn.Children(func() {
		if mark != nil {
			ui.Image(c, mark).Size(15, 15).Radius(3.5).Shrink(0).PassThrough()
		}
		t := ui.Text(c, label).FontSize(11).TextColor(animFg).SingleLine().PassThrough()
		if active {
			t.Bold()
		}
	})
	return btn
}

func (a *app) danmakuCandidateRow(c *ui.Context, ep danmaku.Episode, selected bool, count int, hasCount bool) ui.Element {
	plat := danmakuEpisodePlatform(ep)
	title := danmakuCandidateTitle(ep)
	row := ui.ButtonBase(c.Key("dm-cand-"+ep.ID)).FillWidth().Padding(9, 11).Gap(10).Radius(11).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(title)
	bg := ui.RGBA(255, 255, 255, 0.048)
	bd := ui.RGBA(255, 255, 255, 0.075)
	if selected {
		bg = ui.RGBA(255, 90, 64, 0.14)
		bd = ui.RGBA(255, 90, 64, 0.46)
	} else if row.Hovered() {
		bg = ui.RGBA(255, 255, 255, 0.095)
		bd = ui.RGBA(255, 255, 255, 0.15)
	}
	row.Background(row.AnimateColor("dmc-bg", bg, animColor)).
		Border(1, row.AnimateColor("dmc-bd", bd, animColor))
	applyPressPose(row)
	row.Children(func() {
		// 1. Authentic platform App icon (28x28 rounded PNG from IconLibrary, matching Xiaomu Mobile)
		if plat.mark != nil {
			ui.Image(c, plat.mark).Size(28, 28).Radius(7).Shrink(0).PassThrough()
		}

		// 2. Maximized title + count subline below
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).PassThrough().Children(func() {
			t := ui.Text(c, title).FontSize(12.5).TextColor(playerText).MaxLines(2).PassThrough()
			if selected {
				t.Bold()
			}
			sub := plat.name
			subColor := playerMutedText
			if hasCount {
				switch count {
				case danmakuCountPending:
					sub = "正在统计…"
				case danmakuCountUnavailable:
					sub = "数量暂不可用"
				default:
					sub = fmt.Sprintf("弹幕 %s", formatGroupedInt(count))
					if selected {
						subColor = ui.RGB(255, 176, 156)
					}
				}
			}
			ui.Text(c, sub).FontSize(11).FontFeatures("tnum").TextColor(subColor).SingleLine().PassThrough()
		})

		// 3. Trailing selection indicator
		chkBg := ui.Transparent
		chkBd := ui.RGBA(255, 255, 255, 0.18)
		if selected {
			chkBg = playerCoral
			chkBd = playerCoral
		}
		ui.Box(c).Size(19, 19).Radius(9.5).Center().Shrink(0).
			Background(chkBg).Border(1.4, chkBd).PassThrough().Children(func() {
			if selected {
				ui.Icon(c, iconCheck).Size(11, 11).TextColor(ui.RGB(255, 255, 255)).PassThrough()
			}
		})
	})
	return row
}

func (a *app) saveDanmakuServiceAddress(address string) {
	s := &a.danmaku
	_, err := danmaku.NewClient(address)
	if address != "" && err != nil {
		s.failed, s.empty = true, false
		s.message = err.Error()
		return
	}
	a.cancelDanmakuJob()
	s.episodes, s.selected, s.comments, s.platformFilter = nil, nil, nil, ""
	s.resetEpisodeCounts()
	s.profile, s.profileDuration = nil, 0
	s.failed, s.empty = false, false
	s.screen.Reset(nil)
	s.clearLayouts()
	a.preferences.Danmaku.API = address
	a.preferences.Danmaku.Enabled = true
	s.preferredAnime = ""
	s.advanced = false
	a.savePreferences()
	a.loadCurrentDanmaku()
}

func workbenchCard(c *ui.Context, body func()) {
	ui.Column(c).FillWidth().Padding(9, 12).Gap(8).Radius(12).
		Background(ui.RGBA(255, 255, 255, 0.04)).
		Border(1, ui.RGBA(255, 255, 255, 0.075)).Children(body)
}

func (a *app) danmakuWorkbenchRight(c *ui.Context) {
	s := &a.danmaku
	dp := &a.preferences.Danmaku
	dimmed := !dp.Enabled

	wrap := ui.Column(c).FillWidth().Gap(9)
	if dimmed {
		wrap.Opacity(0.55)
	}
	wrap.Children(func() {
		// ── Card 1: 密度与外观 (Highest-frequency anti-clutter controls first!) ──
		workbenchCard(c, func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "密度与外观").FontSize(11).Bold().TextColor(ui.RGBA(248, 249, 255, 0.50)).Grow(1)
				resetBtn := ui.ButtonBase(c.Key("dm-reset-style")).Padding(2, 6).Radius(6).
					Cursor(ui.CursorPointer).Label("恢复默认样式")
				rBg := ui.Transparent
				if resetBtn.Hovered() {
					rBg = ui.RGBA(255, 255, 255, 0.09)
				}
				resetBtn.Background(resetBtn.AnimateColor("dm-rst-bg", rBg, animColor))
				applyPressPose(resetBtn)
				resetBtn.Children(func() {
					ui.Text(c, "恢复默认").FontSize(11).TextColor(playerMutedText).SingleLine().PassThrough()
				})
				if resetBtn.Clicked() {
					def := defaultDanmakuPreferences()
					dp.Density, dp.Opacity, dp.Area, dp.Size, dp.Speed = def.Density, def.Opacity, def.Area, def.Size, def.Speed
					s.offset = 0
					a.refreshDanmakuTrack()
					a.savePreferences()
				}
			})

			densityIndex := 1
			switch dp.Density {
			case "low":
				densityIndex = 0
			case "high":
				densityIndex = 2
			}
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "弹幕密度").FontSize(12).TextColor(playerMutedText).Width(54)
				ui.Box(c).Grow(1).Children(func() {
					if slidingSegmentedAccent(c, "danmaku-wb-density", &densityIndex, "稀疏", "适中", "密集").FillWidth().Label("弹幕密度").Changed() {
						switch densityIndex {
						case 0:
							dp.Density = "low"
						case 2:
							dp.Density = "high"
						default:
							dp.Density = ""
						}
						a.refreshDanmakuTrack()
						a.savePreferences()
					}
				})
			})

			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "不透明度").FontSize(12).TextColor(playerMutedText).Width(54)
				if ui.Slider(c, &dp.Opacity, 0.1, 1).Label("弹幕不透明度").Grow(1).Changed() {
					a.savePreferences()
				}
				ui.Text(c, fmt.Sprintf("%.0f%%", dp.Opacity*100)).FontSize(11.5).FontFeatures("tnum").Width(42).TextAlign(ui.End).TextColor(playerMutedText).ContentTransition(ctNumeric)
			})
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "显示区域").FontSize(12).TextColor(playerMutedText).Width(54)
				if ui.Slider(c, &dp.Area, 0.25, 1).Label("弹幕显示区域").Grow(1).Changed() {
					a.savePreferences()
				}
				ui.Text(c, fmt.Sprintf("%.0f%%", dp.Area*100)).FontSize(11.5).FontFeatures("tnum").Width(42).TextAlign(ui.End).TextColor(playerMutedText).ContentTransition(ctNumeric)
			})
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "字号").FontSize(12).TextColor(playerMutedText).Width(54)
				if ui.Slider(c, &dp.Size, 14, 36).Label("弹幕字号").Grow(1).Changed() {
					a.savePreferences()
				}
				ui.Text(c, strconv.Itoa(int(math.Round(dp.Size)))+" pt").FontSize(11.5).FontFeatures("tnum").Width(42).TextAlign(ui.End).TextColor(playerMutedText).ContentTransition(ctNumeric)
			})
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "滚动速度").FontSize(12).TextColor(playerMutedText).Width(54)
				if ui.Slider(c, &dp.Speed, 0.25, 1.5).Label("弹幕滚动速度").Grow(1).Changed() {
					a.savePreferences()
				}
				ui.Text(c, fmt.Sprintf("%.2f×", dp.Speed)).FontSize(11.5).FontFeatures("tnum").Width(42).TextAlign(ui.End).TextColor(playerMutedText).ContentTransition(ctNumeric)
			})
		})

		// ── Card 2: 显示开关 (All 5 positive switches with hover 1-line tooltips, default ON) ──
		workbenchCard(c, func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "显示开关").FontSize(11).Bold().TextColor(ui.RGBA(248, 249, 255, 0.50)).Grow(1)
				ui.Text(c, "悬停查看说明 · 默认全开").FontSize(10.5).TextColor(ui.RGBA(248, 249, 255, 0.42))
			})

			changed := false
			showTop := !dp.HideTop
			showBottom := !dp.HideBottom
			showColor := !dp.HideColor

			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				if danmakuPositiveSwitch(c, "dm-sw-top", "顶部弹幕", "显示固定在画面正上方的居中弹幕（关闭后隐藏）", &showTop) {
					dp.HideTop = !showTop
					changed = true
				}
				if danmakuPositiveSwitch(c, "dm-sw-bottom", "底部弹幕", "显示固定在画面正下方的居中弹幕（关闭后隐藏）", &showBottom) {
					dp.HideBottom = !showBottom
					changed = true
				}
				if danmakuPositiveSwitch(c, "dm-sw-color", "彩色弹幕", "显示非白色的彩色弹幕（关闭后仅保留白色弹幕）", &showColor) {
					dp.HideColor = !showColor
					changed = true
				}
			})

			ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.075)).PassThrough()

			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
				if danmakuPositiveSwitch(c, "dm-sw-protect", "防挡字幕", "画面底部预留约 14% 空白区，防止弹幕遮盖字幕", &dp.ProtectSubtitle) {
					changed = true
				}
				if danmakuPositiveSwitch(c, "dm-sw-merge", "合并刷屏", "3 秒内相同的刷屏弹幕自动合并为一条（×N）", &dp.MergeRepeat) {
					changed = true
				}
			})

			if changed {
				a.refreshDanmakuTrack()
				a.savePreferences()
			}
		})

		// ── Card 3: 时间偏移与屏蔽词 ──
		workbenchCard(c, func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "时间偏移").FontSize(12).TextColor(playerMutedText).Width(54)
				ui.Row(c).Grow(1).Gap(4).AlignItems(ui.Center).Children(func() {
					for _, step := range []struct {
						label string
						a11y  string
						tip   string
						delta time.Duration
					}{
						{"−5s", "弹幕提前 5s", "弹幕提前 5 秒", 5 * time.Second},
						{"−1s", "弹幕提前 1s", "弹幕提前 1 秒", time.Second},
					} {
						if playerPopoverSmallChip(c, step.label, step.a11y, step.tip).Clicked() {
							s.offset = clampDanmakuOffset(s.offset + step.delta)
						}
					}
					offColor := playerMutedText
					if s.offset != 0 {
						offColor = ui.RGB(255, 176, 156)
					}
					ui.Text(c, formatDanmakuOffset(s.offset)).FontSize(11.5).FontFeatures("tnum").
						TextColor(offColor).TextAlign(ui.Center).Grow(1).SingleLine().ContentTransition(ctNumeric)
					for _, step := range []struct {
						label string
						a11y  string
						tip   string
						delta time.Duration
					}{
						{"+1s", "弹幕推迟 1s", "弹幕推迟 1 秒", -time.Second},
						{"+5s", "弹幕推迟 5s", "弹幕推迟 5 秒", -5 * time.Second},
					} {
						if playerPopoverSmallChip(c, step.label, step.a11y, step.tip).Clicked() {
							s.offset = clampDanmakuOffset(s.offset + step.delta)
						}
					}
				})
				if s.offset != 0 {
					if playerPopoverSmallChip(c, "重置", "重置弹幕时间偏移", "重置弹幕时间偏移").Clicked() {
						s.offset = 0
					}
				}
			})

			// Interactive blocked keyword tags
			terms := danmaku.ParseBlockedTerms(dp.Blocked)
			ui.Column(c).FillWidth().Padding(6, 8).Gap(6).Radius(9).
				Background(ui.RGBA(0, 0, 0, 0.24)).Border(1, ui.RGBA(255, 255, 255, 0.08)).Children(func() {
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					in := ui.TextInput(c, &s.blockedInput).Label("弹幕屏蔽词").
						Placeholder("屏蔽词（回车添加，如 剧透、广告）").Grow(1)
					commit := in.Submitted()
					if strings.HasSuffix(s.blockedInput, ",") || strings.HasSuffix(s.blockedInput, "，") {
						commit = true
					}
					if strings.TrimSpace(s.blockedInput) != "" {
						addBtn := ui.ButtonBase(c.Key("dm-tag-add")).Padding(3, 8).Radius(6).Center().
							Cursor(ui.CursorPointer).Label("添加屏蔽词").Background(ui.RGBA(255, 255, 255, 0.12))
						applyPressPose(addBtn)
						addBtn.Children(func() {
							ui.Text(c, "添加").FontSize(11).TextColor(playerText).SingleLine().PassThrough()
						})
						if addBtn.Clicked() {
							commit = true
						}
					}
					if len(terms) > 0 {
						clr := ui.ButtonBase(c.Key("dm-tag-clear")).Padding(2, 6).Radius(6).Center().
							Cursor(ui.CursorPointer).Label("清空屏蔽词")
						if clr.Hovered() {
							clr.Background(ui.RGBA(255, 255, 255, 0.09))
						}
						clr.Children(func() {
							ui.Text(c, "清空").FontSize(11).TextColor(playerMutedText).SingleLine().PassThrough()
						})
						if clr.Clicked() {
							dp.Blocked = ""
							s.blockedInput = ""
							a.refreshDanmakuTrack()
							a.savePreferences()
							terms = nil
						}
					}
					if commit {
						added := danmaku.ParseBlockedTerms(s.blockedInput)
						if len(added) > 0 {
							for _, term := range added {
								if !slices.Contains(terms, term) {
									terms = append(terms, term)
								}
							}
							dp.Blocked = strings.Join(terms, ",")
							s.blockedInput = ""
							a.refreshDanmakuTrack()
							a.savePreferences()
						}
					}
				})
				if len(terms) > 0 {
					ui.Row(c).FillWidth().Wrap().Gap(5).AlignItems(ui.Center).Children(func() {
						for i, term := range terms {
							chip := ui.ButtonBase(c.Key("dm-btag-"+term)).Padding(2, 7).Gap(4).Radius(6).
								Center().Cursor(ui.CursorPointer).Label("移除屏蔽词 " + term).
								Background(ui.RGBA(255, 255, 255, 0.085)).Border(1, ui.RGBA(255, 255, 255, 0.10))
							applyPressPose(chip)
							chip.Children(func() {
								ui.Text(c, term).FontSize(11).TextColor(playerText).SingleLine().PassThrough()
								ui.Text(c, "×").FontSize(11).TextColor(playerMutedText).SingleLine().PassThrough()
							})
							if chip.Clicked() {
								next := append(slices.Clone(terms[:i]), terms[i+1:]...)
								dp.Blocked = strings.Join(next, ",")
								a.refreshDanmakuTrack()
								a.savePreferences()
								break
							}
						}
					})
				}
			})
		})
	})
}

func danmakuPositiveSwitch(c *ui.Context, key, label, tooltip string, val *bool) bool {
	btn := ui.ButtonBase(c.Key(key)).Grow(1).Padding(3, 4).Gap(6).Radius(7).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(label).Tooltip(tooltip)
	bg := ui.Transparent
	if btn.Hovered() {
		bg = ui.RGBA(255, 255, 255, 0.06)
	}
	btn.Background(btn.AnimateColor("dm-sw-bg", bg, animColor))
	btn.Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(playerText).Grow(1).SingleLine().PassThrough()
		v := *val
		ui.Switch(c, &v).PassThrough()
	})
	if btn.Clicked() {
		*val = !*val
		return true
	}
	return false
}

// ── Subtitle Workbench Body (Symmetric 2-Column Layout inside the SAME Sheet!) ──

func (a *app) subtitleWorkbenchBody(c *ui.Context, p mediaPlayer, panelW, bodyH float32) {
	tp, ok := p.(trackCapablePlayer)
	if !ok {
		return
	}
	if panelW < 720 {
		ui.Scroll(c).Label("字幕设置内容").FillWidth().Height(bodyH).
			Padding(10, 14, 12, 12).Gap(10).
			ScrollbarStyle(danmakuScrollbar).ScrollbarInsets(4, 0, 4, 0).
			Children(func() {
				a.subtitleWorkbenchLeft(c, tp, false)
				ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.08)).PassThrough()
				a.subtitleWorkbenchRight(c, p)
			})
		return
	}
	rightW := min(float32(396), max(float32(336), panelW*0.40))
	ui.Row(c).FillWidth().Height(bodyH).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Padding(11, 14, 11, 14).Gap(8).Children(func() {
			a.subtitleWorkbenchLeft(c, tp, true)
		})
		ui.Box(c).Width(1).FillHeight().Background(ui.RGBA(255, 255, 255, 0.08)).PassThrough()
		ui.Scroll(c).Label("字幕设置内容").Width(rightW).FillHeight().
			Padding(10, 14, 10, 12).Gap(8).
			ScrollbarStyle(danmakuScrollbar).ScrollbarInsets(4, 0, 4, 0).
			Children(func() {
				a.subtitleWorkbenchRight(c, p)
			})
	})
}

func (a *app) subtitleWorkbenchLeft(c *ui.Context, tp trackCapablePlayer, fillHeight bool) {
	so := &a.playerExtra.subOnline
	sp := &a.preferences.Subtitle
	hasToken := strings.TrimSpace(sp.ASSRTToken) != ""

	// 1. Top action bar: keyword search + Shooter hash auto-match (local) + local file + Token toggle
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
		qInput := ui.TextInput(c, &so.query).Label("在线字幕片名").Placeholder("输入片名关键词搜索在线字幕").Grow(1)
		searchLabel := "搜索"
		if a.running(jobSubtitle) {
			searchLabel = "搜索中…"
		}
		searchBtn := glassButton(c, searchLabel).Label("搜索字幕").Padding(6, 10).Disabled(a.running(jobSubtitle) || !hasToken)
		if !hasToken {
			searchBtn.Tooltip("请先在下方填写并保存个人 ASSRT Token")
		}
		doSearch := searchBtn.Clicked()
		if !a.running(jobSubtitle) && qInput.Submitted() {
			if hasToken {
				doSearch = true
			} else {
				so.tokenOpen = true
				so.failed = false
				so.message = "请先填写并保存个人 ASSRT Token 后再按片名搜索"
			}
		}
		if doSearch {
			a.searchOnlineSubtitlesByKeyword()
		}
		if a.playingFile {
			matchLabel := "自动匹配"
			if a.running(jobSubtitle) {
				matchLabel = "匹配中…"
			}
			if primaryButton(c, matchLabel).Label("射手哈希自动匹配").
				Tooltip("按视频文件指纹免登录匹配射手字幕").
				Padding(6, 10).Disabled(a.running(jobSubtitle)).Clicked() {
				a.searchOnlineSubtitlesByHash()
			}
		}
		if glassButton(c, "本地字幕…").Padding(6, 10).Clicked() {
			a.openSubtitleFileDialog()
		}
		tokBtn := ui.ButtonBase(c.Key("assrt-token-toggle")).Height(32).Padding(0, 9).Radius(9).
			Center().Cursor(ui.CursorPointer).Label("伪射手 Token 设置").Expanded(so.tokenOpen).
			Tooltip("配置个人 ASSRT Token 用于按片名搜索")
		tBg := ui.RGBA(255, 255, 255, 0.06)
		tBd := ui.RGBA(255, 255, 255, 0.10)
		tFg := playerMutedText
		if so.tokenOpen || hasToken {
			tBg, tBd, tFg = playerCoralSoft, playerCoralBorder, ui.RGB(255, 176, 156)
		} else if tokBtn.Hovered() {
			tBg, tFg = ui.RGBA(255, 255, 255, 0.11), playerText
		}
		animFg := animateButtonChrome(tokBtn, "sub-tok", tBg, tBd, tFg)
		applyPressPose(tokBtn)
		tokBtn.Children(func() {
			lbl := "Token"
			if hasToken {
				lbl = "已配 Token"
			}
			ui.Text(c, lbl).FontSize(11).TextColor(animFg).SingleLine().PassThrough()
		})
		if tokBtn.Clicked() {
			so.tokenOpen = !so.tokenOpen
		}
	})

	// 2. Inline ASSRT Token disclosure
	if so.tokenOpen {
		ui.Column(c.Key("assrt-token-body")).FillWidth().Padding(8, 10).Gap(6).Radius(10).
			Background(ui.RGBA(0, 0, 0, 0.24)).Border(1, ui.RGBA(255, 255, 255, 0.09)).
			Transition(transInlineReveal).Children(func() {
			tokTitle := "按片名搜索设置（需填写 ASSRT Token）"
			if hasToken {
				tokTitle = "按片名搜索设置（已配置 ASSRT Token）"
			}
			ui.Text(c, tokTitle).FontSize(11.5).TextColor(playerMutedText)
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				tokInput := ui.TextInput(c, &so.tokenInput).Label("ASSRT Token").Placeholder("粘贴个人 ASSRT API Token（仅保存在本机）").Grow(1)
				save := primaryButton(c, "保存 Token").Padding(5, 10).FontSize(11.5).Clicked()
				if tokInput.Submitted() {
					save = true
				}
				if save {
					sp.ASSRTToken = strings.TrimSpace(so.tokenInput)
					a.savePreferences()
					so.failed = false
					if sp.ASSRTToken == "" {
						so.message = "已清空 ASSRT Token"
					} else {
						so.tokenOpen = false
						so.message = "已保存 ASSRT Token，现在可以按片名搜索字幕"
					}
				}
			})
		})
	}

	// 3. Embedded/Loaded Tracks + Online Results
	renderSubList := func() {
		tracks := tp.SubtitleTracks()
		visible := tp.SubtitleVisible()
		if len(tracks) == 0 && len(so.results) == 0 {
			ui.Column(c).FillWidth().Padding(22, 14).Gap(6).Center().Radius(11).
				Background(ui.RGBA(255, 255, 255, 0.035)).Border(1, ui.RGBA(255, 255, 255, 0.08)).Children(func() {
				ui.Text(c, "当前视频无内嵌或已加载字幕").FontSize(12).TextColor(playerMutedText)
			})
			return
		}
		if len(tracks) > 0 {
			ui.Text(c, fmt.Sprintf("当前字幕轨 (%d)", len(tracks))).FontSize(11).Bold().TextColor(ui.RGBA(248, 249, 255, 0.50))
			for i, tr := range tracks {
				selected := tr.Selected && visible
				label := formatSubtitleTrackLabel(tr, i)
				if subtitleWorkbenchRow(c, fmt.Sprintf("sub-tr-%d", tr.ID), label, "字幕轨", selected, false).Clicked() {
					if err := tp.SelectSubtitleTrack(tr.ID); err != nil {
						so.failed = true
						so.message = "切换字幕失败：" + err.Error()
					} else {
						a.playerExtra.lastSubID = tr.ID
						a.showPlayerOSD("字幕：" + label)
					}
				}
			}
		}
		if len(so.results) > 0 {
			ui.Text(c, fmt.Sprintf("在线匹配结果 (%d)", len(so.results))).FontSize(11).Bold().TextColor(ui.RGBA(248, 249, 255, 0.50))
			for i, cand := range so.results {
				srcLabel := "射手"
				if cand.Source == "assrt" {
					srcLabel = "ASSRT"
				}
				parts := []string{cand.Title}
				if cand.Lang != "" {
					parts = append(parts, cand.Lang)
				}
				if cand.Format != "" {
					parts = append(parts, strings.ToUpper(cand.Format))
				}
				parts = append(parts, srcLabel)
				fullLabel := strings.Join(parts, " · ")
				subMeta := srcLabel
				if cand.Lang != "" || cand.Format != "" {
					metaParts := []string{srcLabel}
					if cand.Lang != "" {
						metaParts = append(metaParts, cand.Lang)
					}
					if cand.Format != "" {
						metaParts = append(metaParts, strings.ToUpper(cand.Format))
					}
					subMeta = strings.Join(metaParts, " · ")
				}
				if subtitleWorkbenchRow(c, fmt.Sprintf("sub-cand-%d", i), cand.Title, subMeta, false, a.running(jobSubtitle)).Label(fullLabel).Clicked() {
					a.loadOnlineSubtitle(cand)
				}
			}
		}
	}

	if fillHeight {
		ui.Scroll(c).Label("字幕轨与在线结果").FillWidth().Grow(1).MinHeight(0).
			Padding(2, 10, 2, 0).Gap(6).
			ScrollbarStyle(danmakuScrollbar).ScrollbarInsets(2, 0, 2, 0).
			Children(renderSubList)
	} else {
		ui.Column(c).FillWidth().Gap(6).Children(renderSubList)
	}
}

func subtitleWorkbenchRow(c *ui.Context, key, title, meta string, selected, disabled bool) ui.Element {
	row := ui.ButtonBase(c.Key(key)).FillWidth().Padding(9, 11).Gap(10).Radius(11).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(title).Disabled(disabled)
	bg := ui.RGBA(255, 255, 255, 0.048)
	bd := ui.RGBA(255, 255, 255, 0.075)
	if selected {
		bg = ui.RGBA(255, 90, 64, 0.14)
		bd = ui.RGBA(255, 90, 64, 0.46)
	} else if row.Hovered() {
		bg = ui.RGBA(255, 255, 255, 0.095)
		bd = ui.RGBA(255, 255, 255, 0.15)
	}
	row.Background(row.AnimateColor("subc-bg", bg, animColor)).
		Border(1, row.AnimateColor("subc-bd", bd, animColor))
	applyPressPose(row)
	row.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).PassThrough().Children(func() {
			t := ui.Text(c, title).FontSize(12.5).TextColor(playerText).MaxLines(2).PassThrough()
			if selected {
				t.Bold()
			}
			ui.Text(c, meta).FontSize(11).TextColor(playerMutedText).SingleLine().PassThrough()
		})
		chkBg := ui.Transparent
		chkBd := ui.RGBA(255, 255, 255, 0.18)
		if selected {
			chkBg = playerCoral
			chkBd = playerCoral
		}
		ui.Box(c).Size(19, 19).Radius(9.5).Center().Shrink(0).
			Background(chkBg).Border(1.4, chkBd).PassThrough().Children(func() {
			if selected {
				ui.Icon(c, iconCheck).Size(11, 11).TextColor(ui.RGB(255, 255, 255)).PassThrough()
			}
		})
	})
	return row
}

func (a *app) subtitleWorkbenchRight(c *ui.Context, p mediaPlayer) {
	sp := &a.preferences.Subtitle
	subActive := hasActiveSubtitleTrack(p)

	workbenchCard(c, func() {
		ui.Text(c, "字幕外观").FontSize(11).Bold().TextColor(ui.RGBA(248, 249, 255, 0.50))
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "字号缩放").FontSize(12).TextColor(playerMutedText).Width(56)
			if ui.Slider(c, &sp.Scale, 0.5, 2.0).Label("字幕字号缩放").Grow(1).Changed() {
				a.applySubtitlePreferences(p)
				a.savePreferences()
			}
			ui.Text(c, fmt.Sprintf("%.0f%%", sp.Scale*100)).FontSize(11.5).FontFeatures("tnum").Width(42).TextAlign(ui.End).
				TextColor(playerMutedText).ContentTransition(ctNumeric)
		})
		posFloat := float64(sp.Pos)
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "垂直位置").FontSize(12).TextColor(playerMutedText).Width(56)
			if ui.Slider(c, &posFloat, 50, 100).Label("字幕垂直位置").Grow(1).Changed() {
				sp.Pos = int(math.Round(posFloat))
				a.applySubtitlePreferences(p)
				a.savePreferences()
			}
			ui.Text(c, fmt.Sprintf("%d%%", sp.Pos)).FontSize(11.5).FontFeatures("tnum").Width(42).TextAlign(ui.End).
				TextColor(playerMutedText).ContentTransition(ctNumeric)
		})
		ui.Box(c).FillWidth().Height(1).Background(ui.RGBA(255, 255, 255, 0.075)).PassThrough()
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "优先自动选择中文字幕").FontSize(12).TextColor(playerText).Grow(1)
			if ui.Switch(c, &sp.PreferChinese).Label("优先中文字幕").Changed() {
				a.applySubtitlePreferences(p)
				a.savePreferences()
			}
		})
	})

	workbenchCard(c, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, "时间偏移").FontSize(11).Bold().TextColor(ui.RGBA(248, 249, 255, 0.50)).Grow(1)
			ui.Text(c, "[ / ] 微调").FontSize(10.5).TextColor(ui.RGBA(248, 249, 255, 0.42))
		})
		ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
			for _, step := range []struct {
				label string
				a11y  string
				delta time.Duration
			}{
				{"−2s", "字幕偏移 提前 2s", -2 * time.Second},
				{"−0.5s", "字幕偏移 提前 0.5s", -500 * time.Millisecond},
			} {
				if playerPopoverSmallChip(c, step.label, step.a11y, step.a11y).Disabled(!subActive).Clicked() {
					a.adjustSubtitleDelay(p, step.delta)
				}
			}
			offColor := playerMutedText
			if a.playerExtra.subDelay != 0 {
				offColor = ui.RGB(255, 176, 156)
			}
			ui.Text(c, formatSubtitleDelay(a.playerExtra.subDelay)).FontSize(11.5).FontFeatures("tnum").
				TextColor(offColor).TextAlign(ui.Center).Grow(1).SingleLine().ContentTransition(ctNumeric)
			for _, step := range []struct {
				label string
				a11y  string
				delta time.Duration
			}{
				{"+0.5s", "字幕偏移 推迟 0.5s", 500 * time.Millisecond},
				{"+2s", "字幕偏移 推迟 2s", 2 * time.Second},
			} {
				if playerPopoverSmallChip(c, step.label, step.a11y, step.a11y).Disabled(!subActive).Clicked() {
					a.adjustSubtitleDelay(p, step.delta)
				}
			}
			if playerPopoverSmallChip(c, "重置", "重置字幕偏移", "重置字幕偏移").
				Disabled(!subActive || a.playerExtra.subDelay == 0).Clicked() {
				a.resetSubtitleDelay(p)
			}
		})
	})
}
