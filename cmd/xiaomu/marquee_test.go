package main

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/egoist/mygo/ui"
)

func TestMarqueeOffsetPingPong(t *testing.T) {
	t.Parallel()
	if off, anim, wait := marqueeOffset(time.Second, 0.4); off != 0 || anim || wait != 0 {
		t.Fatalf("small overflow should stay static: off=%.2f anim=%v wait=%v", off, anim, wait)
	}

	const overflow = float32(92)
	travel := overflow + marqueeTailMargin
	leg := time.Duration(float64(travel) / float64(marqueeSpeedPxSec) * float64(time.Second))

	off, anim, wait := marqueeOffset(0, overflow)
	if off != 0 || anim || wait != marqueeLeadPause {
		t.Fatalf("lead pause at 0: got off=%.2f anim=%v wait=%v", off, anim, wait)
	}

	offMid, animMid, _ := marqueeOffset(marqueeLeadPause+leg/2, overflow)
	if !animMid || offMid <= travel*0.4 || offMid >= travel*0.6 {
		t.Fatalf("mid forward leg: got off=%.2f anim=%v travel=%.2f", offMid, animMid, travel)
	}

	offEnd, animEnd, waitEnd := marqueeOffset(marqueeLeadPause+leg+100*time.Millisecond, overflow)
	if animEnd || offEnd != travel || waitEnd <= 0 {
		t.Fatalf("end pause: got off=%.2f anim=%v wait=%v travel=%.2f", offEnd, animEnd, waitEnd, travel)
	}

	offBack, animBack, _ := marqueeOffset(marqueeLeadPause+leg+marqueeEndPause+leg/2, overflow)
	if !animBack || offBack <= travel*0.4 || offBack >= travel*0.6 {
		t.Fatalf("mid return leg: got off=%.2f anim=%v travel=%.2f", offBack, animBack, travel)
	}
	offBackLate, animBackLate, _ := marqueeOffset(marqueeLeadPause+leg+marqueeEndPause+leg*3/4, overflow)
	if !animBackLate || offBackLate >= offBack {
		t.Fatalf("return leg must move right back toward 0: mid=%.2f late=%.2f", offBack, offBackLate)
	}

	offStartPause, animStartPause, waitStartPause := marqueeOffset(marqueeLeadPause+2*leg+marqueeEndPause+100*time.Millisecond, overflow)
	if animStartPause || offStartPause != 0 || waitStartPause <= 0 {
		t.Fatalf("start pause: got off=%.2f anim=%v wait=%v", offStartPause, animStartPause, waitStartPause)
	}
}

// saveTestPNG is shared by live_epg_test.go, live_ui_test.go, and skeleton_test.go.
func saveTestPNG(t *testing.T, path string, img *image.RGBA) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFloatingPanelHoverMarqueeScrollsLongEpisodeWithoutClicking(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a, _ := newFloatingPanelFixture(t, 14, 3, 10)
	longSourceNames := []string{
		"示例线路 · 影视 | 超清直连线路超长名称展示测试",
		"示例来源 B · 备用超清无广高速直连测试线路",
		"示例来源 C · 极速直连线路",
	}
	doc := &config.Config{URL: "https://example.com/config.json"}
	episodes := []catalog.Episode{
		{Name: "20261027陪录1期完整", ID: "https://example.com/v1.mp4"},
		{Name: "20261105候场花絮未播", ID: "https://example.com/v2.mp4"},
		{Name: "20261105陪录1期加更", ID: "https://example.com/v3.mp4"},
		{Name: "20261105候场区采访集", ID: "https://example.com/v4.mp4"},
		{Name: "20261118陪录1期连麦", ID: "https://example.com/v5.mp4"},
		{Name: "20261118候场区游戏篇", ID: "https://example.com/v6.mp4"},
		{Name: "20261118候场区1", ID: "https://example.com/v7.mp4"},
		{Name: "先导片", ID: "https://example.com/v8.mp4"},
		{Name: "20261120初见特别企划", ID: "https://example.com/v9.mp4"},
		{Name: "20261120第1期上完整", ID: "https://example.com/v10.mp4"},
		{Name: "20261120第1期下加更", ID: "https://example.com/v11.mp4"},
		{Name: "20261121加更幕后专访", ID: "https://example.com/v12.mp4"},
		{Name: "20261122特别企划实录", ID: "https://example.com/v13.mp4"},
		{Name: "20261126超前营业看点", ID: "https://example.com/v14.mp4"},
	}
	if got := episodeGridColumns(episodes); got != 2 {
		t.Fatalf("episodeGridColumns = %d, want 2", got)
	}
	seeds := make([]library.Item, len(longSourceNames))
	for i, name := range longSourceNames {
		site := config.Site{Key: fmt.Sprintf("long-src-%d", i), Name: name, Type: 1, Kind: config.KindJSON, API: "https://example.com/api"}
		doc.Sites = append(doc.Sites, site)
		seeds[i] = library.Item{
			Entry: library.Entry{Config: doc, Site: site},
			Video: catalog.Video{ID: catalog.ID(fmt.Sprintf("show-%d", i)), Name: "示例综艺节目"},
		}
	}
	var played string
	a.title = &titlePage{
		name:   "示例综艺节目",
		item:   seeds[0],
		seeds:  seeds,
		failed: map[string]string{},
		session: &recoverySession{play: func(_ context.Context, line string, ep catalog.Episode) (catalog.Playback, error) {
			played = line + "/" + ep.Name
			return catalog.Playback{URL: ep.ID}, nil
		}},
		detail: &catalog.Detail{
			Name:    "示例综艺节目",
			Sources: []catalog.Source{{Name: "直连线路", Episodes: episodes}},
		},
	}
	a.playingSource = "直连线路"
	a.playingEpisode = episodes[9].Name
	a.panelOpen = true
	a.panelSource = 0

	tt := ui.NewTester(a.view, 1120, 760)
	tt.SetTitleBar(dragBar)
	tt.Frame()

	// Short label ("先导片") fits and must not scroll on hover.
	shortRect, ok := tt.Find("先导片")
	if !ok || shortRect.W <= 0 {
		t.Fatalf("expected visible short episode button, got %+v ok=%v", shortRect, ok)
	}
	tt.Move(shortRect.X+shortRect.W/2, shortRect.Y+shortRect.H/2)
	tt.Advance(marqueeLeadPause + 200*time.Millisecond)
	if a.marquee.lastOffset != 0 || played != "" {
		t.Fatalf("short episode scrolled or clicked on hover: offset=%.2f played=%q", a.marquee.lastOffset, played)
	}

	// Long overflowing label scrolls on hover without clicking, and resets on leave.
	longLabel := episodes[0].Name
	longRect, ok := tt.Find(longLabel)
	if !ok || longRect.W <= 0 {
		t.Fatalf("expected visible long episode button %q, got %+v ok=%v", longLabel, longRect, ok)
	}
	tt.Move(longRect.X+longRect.W/2, longRect.Y+longRect.H/2)
	if a.marquee.lastOffset != 0 {
		t.Fatalf("expected initial lead-in pause at offset 0, got %.2f", a.marquee.lastOffset)
	}
	tt.Advance(marqueeLeadPause + 350*time.Millisecond)
	if a.marquee.lastOver <= 5 || a.marquee.lastOffset <= 5 {
		t.Fatalf("expected %q to scroll on hover: over=%.2f offset=%.2f", longLabel, a.marquee.lastOver, a.marquee.lastOffset)
	}
	if afterRect, ok := tt.Find(longLabel); !ok || afterRect != longRect {
		t.Fatalf("button geometry shifted while scrolling: before=%+v after=%+v", longRect, afterRect)
	}
	if played != "" {
		t.Fatalf("hover scrolling must not trigger playback click, got %q", played)
	}

	tt.Move(4, 4)
	if a.marquee.key != "" || a.marquee.lastOffset != 0 {
		t.Fatalf("expected marquee reset after pointer leaves, got key=%q offset=%.2f", a.marquee.key, a.marquee.lastOffset)
	}

	tt.ClickAt(longRect.X+longRect.W/2, longRect.Y+longRect.H/2)
	if played != "直连线路/"+longLabel {
		t.Fatalf("expected clicking %q to play it, got %q", longLabel, played)
	}
}

func TestLocalPlaylistUsesUnifiedFloatingStageAndHoverMarquee(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	dir := t.TempDir()
	files := make([]string, 16)
	for i := range files {
		name := fmt.Sprintf("[DEMO][Example.Show.Season1][E%03d(1080P)][KO_CN_SUB].mp4", i+1)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		files[i] = p
	}

	const dur = 82*time.Minute + 11*time.Second
	a := &app{
		autoNext:    true,
		preferences: defaultPlayerPreferences(),
		openLocal: func(string) (*ui.VideoPlayer, error) {
			vp, err := ui.NewVideoPlayer(newCinema16x9Video(64, 36, dur))
			if err != nil {
				return nil, err
			}
			vp.Pause()
			vp.Seek(3*time.Minute + 48*time.Second)
			return vp, nil
		},
	}
	t.Cleanup(a.close)

	if !a.openLocalFile(files[11]) || a.localPlaylistIdx != 11 {
		t.Fatalf("open local ep 12 failed: idx=%d status=%s", a.localPlaylistIdx, a.status)
	}

	tt := ui.NewTester(a.view, 1120, 760)
	tt.SetTitleBar(dragBar)
	tt.Frame()
	if a.panelOpen {
		t.Fatal("local playlist panel should start collapsed by default")
	}
	if err := tt.Click("列表"); err != nil {
		t.Fatalf("open local playlist via 列表: %v", err)
	}
	tt.Advance(350 * time.Millisecond)
	if _, ok := tt.Find("视频画面"); !ok {
		t.Fatal("missing 视频画面")
	}
	if _, ok := tt.Find("悬浮列表面板"); !ok {
		t.Fatal("missing 悬浮列表面板")
	}

	targetIdx := 10
	targetLabel := "播放 " + filepath.Base(files[targetIdx])
	rowRect, ok := tt.Find(targetLabel)
	if !ok || rowRect.H <= 0 {
		t.Fatalf("missing visible local row %q: %+v", targetLabel, rowRect)
	}
	tt.Move(rowRect.X+rowRect.W/2, rowRect.Y+rowRect.H/2)
	tt.Advance(marqueeLeadPause + 350*time.Millisecond)
	if a.marquee.lastOver <= 10 || a.marquee.lastOffset <= 5 {
		t.Fatalf("expected long local filename to hover-scroll: over=%.2f offset=%.2f", a.marquee.lastOver, a.marquee.lastOffset)
	}
	if a.localPlaylistIdx != 11 {
		t.Fatalf("hover must not switch local file, idx=%d", a.localPlaylistIdx)
	}

	tt.Move(4, 4)
	if a.marquee.key != "" || a.marquee.lastOffset != 0 {
		t.Fatalf("expected marquee reset when leaving local row: key=%q offset=%.2f", a.marquee.key, a.marquee.lastOffset)
	}
	tt.ClickAt(rowRect.X+rowRect.W/2, rowRect.Y+rowRect.H/2)
	if a.localPlaylistIdx != targetIdx {
		t.Fatalf("clicking local row did not switch to index %d, got %d", targetIdx, a.localPlaylistIdx)
	}
}

func TestLiveChannelsUsesUnifiedFloatingStageAndHoverMarquee(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a := &app{
		nav:         []routeKind{routeLive},
		preferences: defaultPlayerPreferences(),
	}
	a.live.channels = []iptv.Channel{
		{Name: "示例超清体育赛事频道 4K HDR 超长测试名称一", Streams: []iptv.Stream{{URL: "https://example.com/c1.m3u8"}}},
		{Name: "示例综合频道二", Streams: []iptv.Stream{{URL: "https://example.com/c2.m3u8"}}},
	}
	a.open = func(string) (*ui.VideoPlayer, error) {
		vp, err := ui.NewVideoPlayer(newCinema16x9Video(64, 36, 0))
		if err != nil {
			return nil, err
		}
		vp.Pause()
		return vp, nil
	}
	t.Cleanup(a.close)

	a.playLiveChannel(0, 0)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.SetTitleBar(dragBar)
	tt.Frame()
	if a.panelOpen {
		t.Fatal("live channels panel should start collapsed by default")
	}
	if err := tt.Click("频道"); err != nil {
		t.Fatalf("open live channels via 频道: %v", err)
	}
	video, okV := tt.Find("视频画面")
	panel, okP := tt.Find("悬浮频道面板")
	back, _ := tt.Find("返回")
	dock, _ := tt.Find("播放控制条")
	if !okV || !okP || video.W != 1120 || video.H != 760 {
		t.Fatalf("missing/resized live floating stage elements: video=%+v(%v) panel=%v", video, okV, okP)
	}
	if panel.Y < back.Y+back.H || panel.Y+panel.H > dock.Y {
		t.Fatalf("live channel floating panel overlapped header/dock: panel=%+v header=%+v dock=%+v", panel, back, dock)
	}

	chRect, ok := tt.Find("切换到 " + a.live.channels[0].Name)
	if !ok || chRect.H <= 0 {
		t.Fatalf("missing live channel row: %+v", chRect)
	}
	tt.Move(chRect.X+chRect.W/2, chRect.Y+chRect.H/2)
	tt.Advance(marqueeLeadPause + 350*time.Millisecond)
	if a.marquee.lastOver <= 10 || a.marquee.lastOffset <= 5 {
		t.Fatalf("expected long live channel name to hover-scroll: over=%.2f offset=%.2f", a.marquee.lastOver, a.marquee.lastOffset)
	}
}
