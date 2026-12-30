package main

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/egoist/mygo/ui"
)

type cinema16x9Video struct {
	w, h  int
	dur   time.Duration
	frame *image.RGBA
	sent  bool
}

var (
	demoCinemaOnce  sync.Once
	demoCinemaImage *image.RGBA
)

func newCinema16x9Video(w, h int, dur time.Duration) *cinema16x9Video {
	// Keep a tiny 16:9 frame (64x36) so aspect-ratio math matches 16:9 video
	// without spending CPU blending 921k pixels per headless frame.
	demoCinemaOnce.Do(func() {
		fw, fh := 64, 36
		img := image.NewRGBA(image.Rect(0, 0, fw, fh))
		for y := range fh {
			ny := float64(y) / float64(max(fh-1, 1))
			for x := range fw {
				nx := float64(x) / float64(max(fw-1, 1))
				dx1, dy1 := nx-0.55, ny-0.42
				key := math.Exp(-(dx1*dx1*4.5 + dy1*dy1*5.0))
				dx2, dy2 := nx-0.22, ny-0.45
				windowGlow := math.Exp(-(dx2*dx2*14.0 + dy2*dy2*8.0))
				vig := 1.0 - 0.35*(math.Pow(nx-0.5, 2)+math.Pow(ny-0.5, 2))*2.6
				r := (36 + 150*key + 95*windowGlow - 18*ny) * vig
				g := (44 + 108*key + 86*windowGlow - 14*ny) * vig
				b := (56 + 74*key + 80*windowGlow + 20*(1-nx)) * vig
				clamp8 := func(v float64) uint8 {
					if v < 0 {
						return 0
					}
					if v > 255 {
						return 255
					}
					return uint8(v)
				}
				img.SetRGBA(x, y, color.RGBA{R: clamp8(r), G: clamp8(g), B: clamp8(b), A: 255})
			}
		}
		demoCinemaImage = img
	})
	return &cinema16x9Video{w: demoCinemaImage.Bounds().Dx(), h: demoCinemaImage.Bounds().Dy(), dur: dur, frame: demoCinemaImage}
}

func (v *cinema16x9Video) Next() (ui.VideoFrame, error) {
	if v.sent {
		return ui.VideoFrame{}, io.EOF
	}
	v.sent = true
	return ui.VideoFrame{Image: v.frame, Duration: v.dur}, nil
}

func (v *cinema16x9Video) Rewind() error           { v.sent = false; return nil }
func (v *cinema16x9Video) Duration() time.Duration { return v.dur }

func makeFixtureEpisodes(count int) []catalog.Episode {
	eps := make([]catalog.Episode, count)
	for i := range count {
		eps[i] = catalog.Episode{
			Name: fmt.Sprintf("第%d集", i+1),
			ID:   fmt.Sprintf("https://example.com/ep-%02d.mp4", i+1),
		}
	}
	return eps
}

func newFloatingPanelFixture(t *testing.T, epCount, sourceCount, activeEp int) (*app, *[]string) {
	t.Helper()
	const dur = 46*time.Minute + 17*time.Second
	vp, err := ui.NewVideoPlayer(newCinema16x9Video(64, 36, dur))
	if err != nil {
		t.Fatal(err)
	}
	p := wrapSystemPlayer(vp)
	p.Pause()
	p.Seek(26*time.Minute + 49*time.Second)

	doc := &config.Config{URL: "https://example.com/config.json"}
	seeds := make([]library.Item, sourceCount)
	for i := range sourceCount {
		name := fmt.Sprintf("示例来源 %c", 'A'+i)
		site := config.Site{Key: fmt.Sprintf("src-%d", i), Name: name, Type: 1, Kind: config.KindJSON, API: "https://example.com/api"}
		doc.Sites = append(doc.Sites, site)
		seeds[i] = library.Item{
			Entry: library.Entry{Config: doc, Site: site},
			Video: catalog.Video{ID: catalog.ID(fmt.Sprintf("v-%d", i)), Name: "示例古装剧"},
		}
	}

	eps := makeFixtureEpisodes(epCount)
	if activeEp < 1 || activeEp > epCount {
		activeEp = 1
	}
	var played []string
	a := &app{
		player:         p,
		autoNext:       true,
		playingSource:  "hnm3u8",
		playingEpisode: fmt.Sprintf("第%d集", activeEp),
		preferences:    defaultPlayerPreferences(),
		seriesSkips:    seriesSkipStore{path: filepath.Join(t.TempDir(), "series-skips.json")},
		panelSource:    1,
		panelSkipOpen:  true,
	}
	a.open = func(string) (*ui.VideoPlayer, error) {
		nv, err := ui.NewVideoPlayer(newCinema16x9Video(64, 36, dur))
		if err != nil {
			return nil, err
		}
		nv.Pause()
		return nv, nil
	}
	a.title = &titlePage{
		name:   "示例古装剧",
		item:   seeds[0],
		seeds:  seeds,
		failed: map[string]string{},
		session: &recoverySession{play: func(_ context.Context, line string, ep catalog.Episode) (catalog.Playback, error) {
			played = append(played, line+"/"+ep.Name)
			return catalog.Playback{URL: ep.ID}, nil
		}},
		detail: &catalog.Detail{
			Name: "示例古装剧",
			Sources: []catalog.Source{
				{Name: "hnyun", Episodes: eps},
				{Name: "hnm3u8", Episodes: eps},
			},
		},
	}
	t.Cleanup(a.close)
	return a, &played
}

func absf(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func TestFloatingEpisodePanelGeometryAndFullscreenPreserveVideo(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	for _, tc := range []struct {
		name      string
		w, h      int
		full      bool
		wantAside float32
	}{
		{"windowed-1280x720", 1280, 720, false, 256},
		{"windowed-640x420", 640, 420, false, 224},
		{"fullscreen-1280x720", 1280, 720, true, 256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newFloatingPanelFixture(t, 60, 10, 14)
			if tc.full {
				a.setFullScreen(true)
			}
			tt := ui.NewTester(a.view, tc.w, tc.h)
			if !tc.full {
				tt.SetTitleBar(dragBar)
			}
			tt.Frame()
			videoBefore, ok := tt.Find("视频画面")
			if !ok || videoBefore.W != float32(tc.w) || videoBefore.H != float32(tc.h) {
				t.Fatalf("%s video did not fill window: %+v", tc.name, videoBefore)
			}
			if err := tt.Click("选集"); err != nil {
				t.Fatalf("open panel via 选集: %v", err)
			}
			tt.Advance(350 * time.Millisecond)

			video, ok := tt.Find("视频画面")
			if !ok || video != videoBefore {
				t.Fatalf("%s opening floating panel resized video: before=%+v after=%+v", tc.name, videoBefore, video)
			}
			panel, ok := tt.Find("悬浮选集面板")
			if !ok {
				t.Fatalf("missing 悬浮选集面板 at %s", tc.name)
			}
			if absf(panel.W-tc.wantAside) > 1.0 {
				t.Fatalf("%s panel width = %.2f, want %.2f", tc.name, panel.W, tc.wantAside)
			}
			if panel.X+panel.W > float32(tc.w)+0.5 {
				t.Fatalf("%s panel overflows window right: panel=%+v winW=%d", tc.name, panel, tc.w)
			}
			back, okB := tt.Find("返回")
			dock, okD := tt.Find("播放控制条")
			if !okB || !okD || panel.Y < back.Y+back.H || panel.Y+panel.H > dock.Y {
				t.Fatalf("%s panel overlapped header/dock: panel=%+v header=%+v dock=%+v", tc.name, panel, back, dock)
			}
		})
	}
}

func TestFloatingPanel14And60EpisodesGridAndClick60(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a14, _ := newFloatingPanelFixture(t, 14, 10, 14)
	tt14 := ui.NewTester(a14.view, 1280, 720)
	tt14.SetTitleBar(dragBar)
	tt14.Frame()
	if err := tt14.Click("选集"); err != nil {
		t.Fatal(err)
	}
	p14, ok := tt14.Find("悬浮选集面板")
	if !ok {
		t.Fatal("14-ep panel missing")
	}

	a60, played := newFloatingPanelFixture(t, 60, 10, 14)
	tt60 := ui.NewTester(a60.view, 1280, 720)
	tt60.SetTitleBar(dragBar)
	tt60.Frame()
	if err := tt60.Click("选集"); err != nil {
		t.Fatal(err)
	}
	p60, ok := tt60.Find("悬浮选集面板")
	if !ok {
		t.Fatal("60-ep panel missing")
	}
	if absf(p14.H-p60.H) > 1.0 {
		t.Fatalf("14-ep and 60-ep panel heights differ: h14=%.2f h60=%.2f", p14.H, p60.H)
	}

	// Verify active episode 14 is visible in viewport upon open.
	epList, ok := tt60.Find("选集列表")
	if !ok {
		t.Fatal("episode list viewport missing")
	}
	r14, ok := tt60.Find("14")
	if !ok || r14.Y < epList.Y-1 || r14.Y+r14.H > epList.Y+epList.H+1 {
		t.Fatalf("active episode 14 not visible in viewport: ep=%+v viewport=%+v", r14, epList)
	}

	// Scroll down inside the 60-episode list and click episode 60.
	tt60.Scroll(epList.X+epList.W/2, epList.Y+epList.H/2, 0, -600)
	r60, ok := tt60.Find("60")
	if !ok || r60.H <= 0 || r60.Y < epList.Y-1 || r60.Y+r60.H > epList.Y+epList.H+1 {
		tt60.Scroll(epList.X+epList.W/2, epList.Y+epList.H/2, 0, 1200)
		r60, ok = tt60.Find("60")
	}
	if !ok || r60.H <= 0 || r60.Y < epList.Y-1 || r60.Y+r60.H > epList.Y+epList.H+1 {
		t.Fatalf("episode 60 did not scroll into view: r60=%+v viewport=%+v", r60, epList)
	}
	tt60.ClickAt(r60.X+r60.W/2, r60.Y+r60.H/2)
	if a60.playingEpisode != "第60集" || len(*played) == 0 || (*played)[len(*played)-1] != "hnm3u8/第60集" {
		t.Fatalf("clicking episode 60 did not play it: playing=%q played=%v", a60.playingEpisode, *played)
	}
}

func TestFloatingPanel10SourcesMenuCappedScrollableZeroShiftAndIndependentLines(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a, played := newFloatingPanelFixture(t, 60, 10, 14)
	tt := ui.NewTester(a.view, 1280, 720)
	tt.SetTitleBar(dragBar)
	tt.Frame()
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}

	// Switch line independently without changing source.
	if err := tt.Click("hnyun"); err != nil {
		t.Fatalf("click line hnyun: %v", err)
	}
	if a.playingSource != "hnyun" || a.title.item.Entry.Label() != "示例来源 A" {
		t.Fatalf("line click mutated source or failed: source=%q line=%q played=%v",
			a.title.item.Entry.Label(), a.playingSource, *played)
	}

	picBefore, _ := tt.Find("视频画面")
	panelBefore, _ := tt.Find("悬浮选集面板")
	dockBefore, _ := tt.Find("播放控制条")

	if err := tt.Click("选择来源"); err != nil {
		t.Fatalf("open source menu: %v", err)
	}
	if menuItems := tt.Menu(); len(menuItems) != 10 || menuItems[9] != "示例来源 J" {
		t.Fatalf("expected 10 sources ending in 示例来源 J, got %v", menuItems)
	}
	picOpen, _ := tt.Find("视频画面")
	panelOpen, _ := tt.Find("悬浮选集面板")
	dockOpen, _ := tt.Find("播放控制条")
	if picOpen != picBefore || panelOpen != panelBefore || dockOpen != dockBefore {
		t.Fatalf("source menu shifted layout")
	}

	// Escape closes ONLY the source menu while keeping the episode panel open.
	tt.Key(0, ui.KeyEscape)
	if len(tt.Menu()) != 0 || !a.panelOpen {
		t.Fatalf("Escape did not close only source menu: menu=%v panelOpen=%v", tt.Menu(), a.panelOpen)
	}

	// Re-open source menu, scroll inside it to item 10, and click item 10 directly.
	if err := tt.Click("选择来源"); err != nil {
		t.Fatal(err)
	}
	itemA, okA := tt.Find("示例来源 A")
	if !okA {
		t.Fatal("reopened source menu missing item A")
	}
	tt.Scroll(itemA.X+itemA.W/2, itemA.Y+40, 0, 500)
	itemJ, okJ := tt.Find("示例来源 J")
	if !okJ || itemJ.H <= 0 {
		tt.Scroll(itemA.X+itemA.W/2, itemA.Y+40, 0, -1000)
		itemJ, okJ = tt.Find("示例来源 J")
	}
	if !okJ || itemJ.H <= 0 {
		t.Fatalf("10th source did not scroll into clickable view: itemJ=%+v", itemJ)
	}
	tt.ClickAt(itemJ.X+itemJ.W/2, itemJ.Y+itemJ.H/2)
	if a.panelChoice == nil && a.title.item.Entry.Label() != "示例来源 J" {
		t.Fatalf("clicking 10th source did not trigger switchSource: choice=%+v item=%q", a.panelChoice, a.title.item.Entry.Label())
	}
	if a.panelChoice != nil && a.panelChoice.item.Entry.Label() != "示例来源 J" {
		t.Fatalf("panelChoice targeted wrong source: %q", a.panelChoice.item.Entry.Label())
	}
}

func TestFloatingPanelSourceMenuStaysInsidePanelAt640x420(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a, _ := newFloatingPanelFixture(t, 60, 10, 14)
	tt := ui.NewTester(a.view, 640, 420)
	tt.SetTitleBar(dragBar)
	tt.Frame()
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}

	epList, ok := tt.Find("选集列表")
	if !ok {
		t.Fatal("missing 选集列表 at 640x420")
	}
	tt.Scroll(epList.X+epList.W/2, epList.Y+epList.H/2, 0, -600)
	srcRect, ok := tt.Find("选择来源")
	if !ok || srcRect.H <= 0 {
		tt.Scroll(epList.X+epList.W/2, epList.Y+epList.H/2, 0, 1200)
		srcRect, ok = tt.Find("选择来源")
	}
	if !ok || srcRect.H <= 0 {
		t.Fatalf("source trigger not reachable at 640x420: %+v", srcRect)
	}
	tt.ClickAt(srcRect.X+srcRect.W/2, srcRect.Y+srcRect.H/2)
	tt.Frame()

	if menu := tt.Menu(); len(menu) != 10 || menu[9] != "示例来源 J" {
		t.Fatalf("expected 10 sources at 640x420, got %v", menu)
	}
	panelRect, okP := tt.Find("悬浮选集面板")
	menuRect, okM := tt.Find("来源菜单")
	if !okP || !okM || menuRect.H <= 0 {
		t.Fatalf("missing bounds at 640x420: panel=%+v(%v) menu=%+v(%v)", panelRect, okP, menuRect, okM)
	}
	if menuRect.Y+menuRect.H > panelRect.Y+panelRect.H+0.5 {
		t.Fatalf("640x420 source menu bottom %.2f exceeded floating panel bottom %.2f",
			menuRect.Y+menuRect.H, panelRect.Y+panelRect.H)
	}
}

func TestFloatingPanelSkipInlineCollapseReopenStampsPauseAndSmallWindow(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()

	a, _ := newFloatingPanelFixture(t, 60, 10, 14)
	tt := ui.NewTester(a.view, 1280, 720)
	tt.SetTitleBar(dragBar)
	tt.Frame()

	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}
	if !a.panelSkipOpen {
		t.Fatal("skip editor was not expanded on first open")
	}
	if err := tt.Click("片头片尾"); err != nil {
		t.Fatalf("collapse skip editor: %v", err)
	}
	if a.panelSkipOpen || !tt.HasText("已关闭") {
		t.Fatalf("collapsing skip editor failed: open=%v texts=%v", a.panelSkipOpen, tt.Texts())
	}
	if err := tt.Click("收起选集"); err != nil {
		t.Fatalf("close episode panel: %v", err)
	}
	if err := tt.Click("选集"); err != nil {
		t.Fatalf("reopen episode panel: %v", err)
	}
	if !a.panelSkipOpen {
		t.Fatal("skip editor did not re-expand when reopening episode panel")
	}

	// Stamp opening and ending, pause, re-enable by typing, verify persistence and inheritance.
	a.player.Seek(95 * time.Second)
	tt.Frame()
	if err := tt.Click("片头到这"); err != nil {
		t.Fatalf("click 片头到这: %v", err)
	}
	a.player.Seek(a.player.Duration() - 120*time.Second)
	tt.Frame()
	if err := tt.Click("片尾从这"); err != nil {
		t.Fatalf("click 片尾从这: %v", err)
	}
	if got := a.seriesSkips.get(a.title.name); !got.Enabled || got.Opening != 95 || got.Ending != 120 {
		t.Fatalf("stamps did not save & enable: %+v", got)
	}

	if err := tt.Click("启用本剧跳过"); err != nil {
		t.Fatalf("pause skip switch: %v", err)
	}
	if got := a.seriesSkips.get(a.title.name); got.Enabled || got.Opening != 95 || got.Ending != 120 {
		t.Fatalf("manual pause lost durations or stayed enabled: %+v", got)
	}

	outR, ok := tt.Find("跳过片尾秒数")
	if !ok {
		t.Fatal("ending input missing")
	}
	tt.ClickAt(outR.X+outR.W/2, outR.Y+outR.H/2)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("135")
	saved, err := readSeriesSkips(a.seriesSkips.path)
	if err != nil || saved[titleKey(a.title.name)] != (seriesSkipRule{Enabled: true, Opening: 95, Ending: 135}) {
		t.Fatalf("persisted skip rule mismatch: %+v err=%v", saved, err)
	}

	if err := tt.Click("15"); err != nil {
		t.Fatalf("switch to episode 15: %v", err)
	}
	tt.Frame()
	if a.playingEpisode != "第15集" || a.player.Position() != 95*time.Second {
		t.Fatalf("episode 15 did not inherit 95s opening skip: ep=%q pos=%s", a.playingEpisode, a.player.Position())
	}
	a.player.Play()
	a.player.Seek(a.player.Duration() - 130*time.Second)
	if !a.skipEndingReady(a.player) {
		t.Fatal("episode 15 did not honor inherited 135s ending skip rule")
	}

	// Small window 640x420 keeps panel skip controls directly operable.
	sa, _ := newFloatingPanelFixture(t, 60, 10, 14)
	stt := ui.NewTester(sa.view, 640, 420)
	stt.SetTitleBar(dragBar)
	stt.Frame()
	if err := stt.Click("选集"); err != nil {
		t.Fatalf("open panel at 640x420: %v", err)
	}
	panel, ok := stt.Find("悬浮选集面板")
	if !ok {
		t.Fatal("panel missing at 640x420")
	}
	for _, label := range []string{"跳过片头秒数", "跳过片尾秒数", "片头到这", "片尾从这", "自动下一集"} {
		r, ok := stt.Find(label)
		if !ok || r.W <= 0 || r.H <= 0 || r.Y < panel.Y || r.Y+r.H > panel.Y+panel.H+1 {
			t.Fatalf("control %q out of bounds at 640x420: r=%+v panel=%+v", label, r, panel)
		}
	}
	inR, _ := stt.Find("跳过片头秒数")
	stt.ClickAt(inR.X+inR.W/2, inR.Y+inR.H/2)
	stt.Key(ui.Cmd, ui.KeyA)
	stt.Type("88")
	if got := sa.seriesSkips.get(sa.title.name); !got.Enabled || got.Opening != 88 {
		t.Fatalf("direct edit in 640x420 failed: %+v", got)
	}
}
