package main

import (
	"image"
	"io"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/danmaku"
	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/egoist/mygo/ui"
)

type sizedTimedVideo struct {
	w, h int
	sent bool
}

func (v *sizedTimedVideo) Next() (ui.VideoFrame, error) {
	if v.sent {
		return ui.VideoFrame{}, io.EOF
	}
	v.sent = true
	return ui.VideoFrame{Image: image.NewRGBA(image.Rect(0, 0, v.w, v.h)), Duration: time.Minute}, nil
}

func (v *sizedTimedVideo) Rewind() error         { v.sent = false; return nil }
func (*sizedTimedVideo) Duration() time.Duration { return time.Minute }

func TestFormatResolutionBadge(t *testing.T) {
	cases := []struct {
		name     string
		w, h     int
		wantText string
		wantTier resolutionTier
	}{
		{"8K", 7680, 4320, "8K", resTier8K},
		{"4K standard", 3840, 2160, "4K", resTier4K},
		{"4K ultrawide scope", 3840, 1600, "4K", resTier4K},
		{"2K QHD", 2560, 1440, "2K", resTier2K},
		{"2K ultrawide", 2560, 1080, "2K", resTier2K},
		{"1080P standard", 1920, 1080, "1080P", resTier1080P},
		{"1080P ultrawide scope", 1920, 800, "1080P", resTier1080P},
		{"1080P vertical portrait", 1080, 1920, "1080P", resTier1080P},
		{"720P standard", 1280, 720, "720P", resTier720P},
		{"720P scope", 1280, 536, "720P", resTier720P},
		{"480P wide", 854, 480, "480P", resTier480P},
		{"480P PAL", 720, 576, "480P", resTier480P},
		{"360P", 640, 360, "360P", resTier360P},
		{"SD low", 320, 240, "SD", resTierSD},
		{"SD tiny", 2, 2, "SD", resTierSD},
		{"zero", 0, 0, "", resTierNone},
		{"zero width", 0, 1080, "", resTierNone},
		{"negative", -1920, 1080, "", resTierNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotText, gotTier := formatResolutionBadge(tc.w, tc.h)
			if gotText != tc.wantText || gotTier != tc.wantTier {
				t.Fatalf("formatResolutionBadge(%d, %d) = (%q, %v), want (%q, %v)",
					tc.w, tc.h, gotText, gotTier, tc.wantText, tc.wantTier)
			}
		})
	}
}

func TestPlanBPopoversMutualExclusionSwitchesAndDialogs(t *testing.T) {
	fp := newFakeTrackPlayer(t)
	a := &app{
		player:         fp,
		autoNext:       true,
		playingSource:  "线路",
		playingEpisode: "第1集",
		preferences:    defaultPlayerPreferences(),
	}
	a.title = &titlePage{
		name:   "示例剧",
		failed: map[string]string{},
		detail: &catalog.Detail{
			Name: "示例剧",
			Sources: []catalog.Source{{
				Name: "线路",
				Episodes: []catalog.Episode{
					{Name: "第1集", ID: "1"},
					{Name: "第2集", ID: "2"},
				},
			}},
		},
	}
	a.danmaku.episodes = []danmaku.Episode{
		{ID: "imgo:1", Anime: "示例综艺 第八季 (2026) 【综艺】 from imgo", Name: "【芒果】 20260412期（上）"},
		{ID: "qq:1", Anime: "示例综艺 第八季 (2026) 【综艺】 from qq", Name: "【腾讯】 第3期完整版"},
	}
	a.danmaku.comments = []danmaku.Comment{
		{Time: time.Second, Mode: 1, Color: 0xffffff, Text: "示例弹幕"},
	}
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 1120, 760)

	// 1. Direct 1-click on Danmaku icon toggles ON/OFF immediately without opening workbench.
	if err := tt.Click("弹幕"); err != nil {
		t.Fatalf("direct click danmaku icon: %v", err)
	}
	if !a.preferences.Danmaku.Enabled || a.danmaku.open {
		t.Fatalf("left-click danmaku should enable directly without opening workbench: enabled=%v open=%v",
			a.preferences.Danmaku.Enabled, a.danmaku.open)
	}

	// 2. Hovering Danmaku icon for >200ms opens lightweight quick-entry hover tray;
	// clicking the primary entry opens the unified widescreen bottom workbench.
	dmRect, ok := tt.Find("弹幕")
	if !ok {
		t.Fatal("danmaku button missing")
	}
	tt.Move(dmRect.X+dmRect.W/2, dmRect.Y+dmRect.H/2)
	tt.Advance(240 * time.Millisecond)
	if !a.danmaku.hover.open || !tt.HasText("打开弹幕匹配与调节") {
		t.Fatalf("hovering danmaku icon did not show quick-entry tray: hover=%+v texts=%v", a.danmaku.hover, tt.Texts())
	}
	if err := tt.Click("打开弹幕匹配与调节"); err != nil {
		t.Fatalf("open workbench from hover tray: %v", err)
	}
	if a.danmaku.hover.open || !a.danmaku.open || !tt.HasText("密度与外观") || !tt.HasText("显示开关") {
		t.Fatalf("workbench did not open cleanly from hover tray: hover=%v open=%v texts=%v",
			a.danmaku.hover.open, a.danmaku.open, tt.Texts())
	}

	// Platform icon filter pills filter multi-platform candidates cleanly.
	if err := tt.Click("筛选 腾讯视频"); err != nil {
		t.Fatalf("click platform filter pill: %v (texts=%v)", err, tt.Texts())
	}
	if !tt.HasText("示例综艺 第八季 (2026) · 第3期完整版") || tt.HasText("示例综艺 第八季 (2026) · 20260412期（上）") {
		t.Fatalf("platform filter did not isolate qq candidate: texts=%v", tt.Texts())
	}

	// Time offset inside workbench aligns with Subtitle workbench: left − advances, right + delays.
	if err := tt.Click("弹幕提前 1s"); err != nil {
		t.Fatalf("click danmaku advance -1s: %v", err)
	}
	if a.danmaku.offset != time.Second || !tt.HasText("提前 1s") {
		t.Fatalf("danmaku -1s did not advance by 1s: offset=%v texts=%v", a.danmaku.offset, tt.Texts())
	}
	if err := tt.Click("弹幕推迟 1s"); err != nil {
		t.Fatalf("click danmaku delay +1s: %v", err)
	}
	if a.danmaku.offset != 0 {
		t.Fatalf("danmaku +1s did not cancel advance: offset=%v", a.danmaku.offset)
	}

	// 3. Seamless in-place switch inside the SAME bottom workbench: Danmaku <-> Subtitle.
	if err := tt.Click("切换到字幕工作台"); err != nil {
		t.Fatalf("switch workbench to subtitle mode: %v", err)
	}
	if a.danmaku.open || !a.playerExtra.subOnline.open || !tt.HasText("字幕外观") {
		t.Fatalf("subtitle workbench switch failed: dm=%v sub=%v texts=%v", a.danmaku.open, a.playerExtra.subOnline.open, tt.Texts())
	}
	// Toggle 显示字幕 switch OFF then ON inside workbench restores track 1.
	if err := tt.Click("字幕开关"); err != nil {
		t.Fatalf("toggle subtitle switch off: %v", err)
	}
	if fp.subVisible || fp.activeSub != 0 {
		t.Fatalf("subtitle switch off failed: visible=%v activeSub=%d", fp.subVisible, fp.activeSub)
	}
	if err := tt.Click("字幕开关"); err != nil {
		t.Fatalf("toggle subtitle switch on: %v", err)
	}
	if !fp.subVisible || fp.activeSub != 1 {
		t.Fatalf("subtitle switch on did not restore track 1: visible=%v activeSub=%d", fp.subVisible, fp.activeSub)
	}
	a.closeMediaWorkbench()
	tt.Frame()

	// 4. Direct 1-click on CC icon toggles subtitle off immediately.
	if err := tt.Click("切换字幕"); err != nil {
		t.Fatalf("direct click CC icon: %v", err)
	}
	if fp.subVisible || a.playerExtra.subOnline.open {
		t.Fatalf("left-click CC should disable subtitle without opening workbench: visible=%v open=%v",
			fp.subVisible, a.playerExtra.subOnline.open)
	}

	// 5. Speed popover opens and selects cleanly.
	if err := tt.Click("播放速度"); err != nil {
		t.Fatalf("click speed button: %v", err)
	}
	if !a.playerPopovers.speed || !tt.HasText("长按 → 键可临时 2× 加速") {
		t.Fatalf("speed popover did not open: %+v", a.playerPopovers)
	}
	if err := tt.Click("1.5×"); err != nil {
		t.Fatalf("choose 1.5x speed: %v", err)
	}
	if a.playerPopovers.speed || fp.Rate() != 1.5 {
		t.Fatalf("selecting speed did not apply & close popover: open=%v rate=%v", a.playerPopovers.speed, fp.Rate())
	}
}

func TestPlanBFullscreenKeepVisibleWhilePopoverOpen(t *testing.T) {
	a := newKeyboardTestApp(t)
	a.preferences = defaultPlayerPreferences()
	a.setFullScreen(true)
	tt := ui.NewTester(a.view, 1120, 760)

	// Open Danmaku workbench via right-click in fullscreen and wait well past playerOverlayIdle (3s).
	rightClickLabel(t, tt, "弹幕")
	tt.Move(500, 120)
	tt.Advance(8 * time.Second)
	if !a.danmaku.open || !tt.HasText("显示弹幕") {
		t.Fatalf("fullscreen controls faded out while workbench was open: open=%v texts=%v", a.danmaku.open, tt.Texts())
	}
	if _, ok := tt.Find("返回"); !ok {
		t.Fatal("fullscreen top HUD hid while workbench was open")
	}

	// Escape closes the workbench FIRST without leaving fullscreen.
	tt.Key(0, ui.KeyEscape)
	if a.mediaWorkbenchOpen() || !a.fullScreen {
		t.Fatalf("Escape did not close workbench while staying in fullscreen: open=%v full=%v", a.mediaWorkbenchOpen(), a.fullScreen)
	}

	// Once closed, idle fullscreen auto-hides controls after 3s as usual.
	tt.Advance(4 * time.Second)
	if _, ok := tt.Find("返回"); ok {
		t.Fatal("fullscreen controls failed to hide after workbench closed")
	}
}

func TestDanmakuWorkbenchPlatformIconsHoverCloseAndNudgePill(t *testing.T) {
	// Verify platform detection and clean display titles across all 5 built-in platforms + custom fallback.
	for _, tc := range []struct {
		ep        danmaku.Episode
		wantKey   string
		wantTitle string
	}{
		{danmaku.Episode{ID: "imgo:1", Anime: "示例综艺 第八季 (2026) 【综艺】 from imgo", Name: "【芒果】 20260412期（上）"}, "imgo", "示例综艺 第八季 (2026) · 20260412期（上）"},
		{danmaku.Episode{ID: "qq:2", Anime: "示例剧 (2026) 【电视剧】 from qq", Name: "【腾讯】 第1集"}, "qq", "示例剧 (2026) · 第1集"},
		{danmaku.Episode{ID: "3", Anime: "示例剧 (2026) 【国产剧】 from iqiyi", Name: "【qiyi】 示例剧第3集 标题"}, "qiyi", "示例剧第3集 标题"},
		{danmaku.Episode{ID: "youku:4", Anime: "示例剧 【电视剧】 from youku", Name: "【优酷】 导演剪辑版"}, "youku", "示例剧 · 导演剪辑版"},
		{danmaku.Episode{ID: "bilibili1:5", Anime: "示例番 【动漫】 from bilibili1", Name: "【B站】 第1话"}, "bilibili", "示例番 · 第1话"},
		{danmaku.Episode{ID: "999", Anime: "自建源剧集", Name: "第1集"}, "other", "自建源剧集 · 第1集"},
	} {
		pl := danmakuEpisodePlatform(tc.ep)
		if pl.key != tc.wantKey || pl.mark == nil {
			t.Fatalf("danmakuEpisodePlatform(%+v) = %+v, want key %q with non-nil platform mark", tc.ep, pl, tc.wantKey)
		}
		if got := danmakuCandidateTitle(tc.ep); got != tc.wantTitle {
			t.Fatalf("danmakuCandidateTitle(%+v) = %q, want %q", tc.ep, got, tc.wantTitle)
		}
	}
	for _, key := range []string{"imgo", "qq", "qiyi", "youku", "bilibili"} {
		if danmakuPlatformMarks[key] == nil {
			t.Fatalf("embedded PNG platform mark missing for %q", key)
		}
	}

	// Verify pending candidates show non-blocking nudge pill above dock, and hover tray auto-closes on leave.
	a := newPlayerTestApp(t)
	a.preferences = defaultPlayerPreferences()
	a.preferences.Danmaku.Enabled = true
	a.danmaku.episodes = []danmaku.Episode{
		{ID: "imgo:1", Anime: "示例综艺 (2026) 【综艺】 from imgo", Name: "【芒果】 第1期上"},
		{ID: "imgo:2", Anime: "示例综艺 (2026) 【综艺】 from imgo", Name: "【芒果】 第1期下"},
	}
	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("检测到多个弹幕版本，点选后即刻展示") {
		t.Fatalf("pending nudge pill missing: texts=%v", tt.Texts())
	}

	// Hover Danmaku button -> opens hover tray after 200ms -> move away -> closes after 180ms.
	dmRect, ok := tt.Find("弹幕")
	if !ok {
		t.Fatal("danmaku button missing")
	}
	tt.Move(dmRect.X+dmRect.W/2, dmRect.Y+dmRect.H/2)
	tt.Advance(220 * time.Millisecond)
	if !a.danmaku.hover.open {
		t.Fatal("hover tray did not open after 200ms intent delay")
	}
	tt.Move(100, 100)
	tt.Advance(220 * time.Millisecond)
	if a.danmaku.hover.open {
		t.Fatal("hover tray did not close after pointer left")
	}

	// Clicking nudge pill opens workbench directly and hides nudge pill.
	if err := tt.Click("去选分集"); err != nil {
		t.Fatalf("click nudge pill: %v", err)
	}
	if !a.danmaku.open || tt.HasText("检测到多个弹幕版本，点选后即刻展示") {
		t.Fatalf("nudge pill did not open workbench cleanly: open=%v texts=%v", a.danmaku.open, tt.Texts())
	}
}

func TestResolutionBadgeDisplaysTierAndTogglesStatsOverlay(t *testing.T) {
	vp, err := ui.NewVideoPlayer(&sizedTimedVideo{w: 1920, h: 800})
	if err != nil {
		t.Fatal(err)
	}
	a := &app{player: wrapSystemPlayer(vp)}
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("1080P") {
		t.Fatalf("1920x800 scope video did not show 1080P badge: %v", tt.Texts())
	}
	if a.playerExtra.statsOpen {
		t.Fatal("stats overlay should start closed")
	}
	if err := tt.Click("视频分辨率"); err != nil {
		t.Fatalf("click resolution badge: %v", err)
	}
	if !a.playerExtra.statsOpen || !tt.HasText("播放信息") {
		t.Fatalf("clicking resolution badge did not open stats overlay: open=%v texts=%v", a.playerExtra.statsOpen, tt.Texts())
	}
	if err := tt.Click("视频分辨率"); err != nil {
		t.Fatalf("second click resolution badge: %v", err)
	}
	if a.playerExtra.statsOpen {
		t.Fatal("second click on resolution badge did not close stats overlay")
	}
}

func TestDiscoveryHeaderNoDanglingRefreshWhenTimestampZero(t *testing.T) {
	a := &app{}
	a.library.root = &config.Config{URL: "https://example.com/config"}
	a.library.cached = map[string]*config.Config{}
	a.discovery.hot.feed = douban.Feed{
		Kind:     douban.Hot,
		Subjects: []douban.Subject{{ID: "1", Title: "热门演示", Rating: "8.8"}},
	}
	defer a.close()

	for _, width := range []int{1120, 1240} {
		tt := ui.NewTester(a.view, width, 700)
		tabsEl, ok := tt.Find("榜单")
		if !ok {
			t.Fatalf("width=%d missing tabs", width)
		}
		lastTab, ok := tt.Find("最近更新")
		if !ok {
			t.Fatalf("width=%d missing last tab", width)
		}
		btn, ok := tt.Find("刷新榜单")
		if !ok {
			t.Fatalf("width=%d missing refresh icon button", width)
		}
		if btn.W < 30 || btn.H < 30 {
			t.Fatalf("width=%d refresh button collapsed/clipped: tabs=%+v btn=%+v", width, tabsEl, btn)
		}
		sameBand := btn.Y < tabsEl.Y+tabsEl.H && tabsEl.Y < btn.Y+btn.H
		if !sameBand {
			t.Fatalf("width=%d refresh button dangled onto a separate empty row when Updated is zero: tabs=%+v btn=%+v",
				width, tabsEl, btn)
		}
		if btn.X+btn.W > float32(width)+1 {
			t.Fatalf("width=%d inline refresh button overflowed window: tabs=%+v btn=%+v", width, tabsEl, btn)
		}
		sameRowAsLast := btn.Y < lastTab.Y+lastTab.H && lastTab.Y < btn.Y+btn.H
		if sameRowAsLast && btn.X < lastTab.X+lastTab.W-0.5 {
			t.Fatalf("width=%d inline refresh button overlapped last tab: lastTab=%+v btn=%+v", width, lastTab, btn)
		}
	}
}

func TestAlwaysDarkModeIgnoresLightHostTheme(t *testing.T) {
	a := &app{}
	defer a.close()

	var resolvedDark bool
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Themed(c, ui.LightTheme()).Fill().Children(func() {
			resolvedDark = appDarkTheme(c).Dark
			a.view(c)
		})
	}, 240, 160)
	tt.Frame()
	if !resolvedDark {
		t.Fatal("appDarkTheme(c).Dark = false under ui.LightTheme(); want true")
	}
	img := tt.Image()
	bounds := img.Bounds()
	var sumLuma, samples uint64
	for y := bounds.Min.Y; y < bounds.Max.Y; y += 8 {
		for x := bounds.Min.X; x < bounds.Max.X; x += 8 {
			r, g, b, _ := img.At(x, y).RGBA()
			sumLuma += uint64(r>>8)*299 + uint64(g>>8)*587 + uint64(b>>8)*114
			samples++
		}
	}
	if avgLuma := sumLuma / (samples * 1000); avgLuma > 90 {
		t.Fatalf("shell rendered light pixels under LightTheme host: avgLuma=%d (want <= 90)", avgLuma)
	}
}
