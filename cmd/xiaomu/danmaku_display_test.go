package main

import (
	"image"
	"path/filepath"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/danmaku"
	"github.com/egoist/mygo/ui"
)

func TestDanmakuSpeedAndAreaControlsPersist(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	a := newPlayerTestApp(t)
	a.preferences = defaultPlayerPreferences()
	a.preferencesPath = filepath.Join(t.TempDir(), "preferences.json")
	tt := ui.NewTester(a.view, 1120, 760)
	rightClickLabel(t, tt, "弹幕")
	if a.preferences.Danmaku.Speed != 0.5 || a.preferences.Danmaku.Area != 0.5 {
		t.Fatalf("defaults did not slow comments and limit their area: %+v", a.preferences.Danmaku)
	}
	r, ok := tt.Find("弹幕滚动速度")
	if !ok {
		t.Fatal("scroll speed control is missing")
	}
	tt.ClickAt(r.X, r.Y+r.H/2)
	r, ok = tt.Find("弹幕显示区域")
	if !ok {
		t.Fatal("display area control is missing")
	}
	tt.ClickAt(r.X+r.W-1, r.Y+r.H/2)
	prefs, err := readPlayerPreferences(a.preferencesPath)
	if err != nil || prefs.Danmaku.Speed != 0.25 || prefs.Danmaku.Area != 1 {
		t.Fatalf("saved display settings = %+v, err=%v", prefs.Danmaku, err)
	}
	if _, ok := tt.Find("弹幕字号"); !ok {
		t.Fatal("font size setting was lost")
	}
}

func TestDanmakuAreaUsesUpperLetterbox(t *testing.T) {
	t.Parallel()
	bounds := ui.Rect{X: 20, Y: 10, W: 800, H: 600}
	picture := ui.Rect{X: 20, Y: 110, W: 800, H: 400}
	for _, tc := range []struct {
		fraction float32
		bottom   float32
	}{
		{0.25, 156},
		{0.5, 270},
		{0.75, 384},
		{1, 498},
	} {
		got := danmakuArea(picture, bounds, tc.fraction, 32, false)
		if got.X != picture.X || got.W != picture.W || got.Y != 42 || got.Y+got.H != tc.bottom {
			t.Fatalf("area=%v: got %+v, want bottom=%v", tc.fraction, got, tc.bottom)
		}
	}

	// Both windowed and fullscreen comments start
	// above the actual picture. Subtitle protection stays picture-relative.
	for _, inset := range []float32{0, 32} {
		got := danmakuArea(picture, bounds, 1, inset, true)
		if got.Y != bounds.Y+max(float32(12), inset) || got.Y+got.H != 454 {
			t.Fatalf("letterbox with inset %v: %+v", inset, got)
		}
	}
	// Minimum window with full-height video must still fit max font size at 25% area.
	small := ui.Rect{X: 0, Y: 0, W: 640, H: 420}
	gotSmall := danmakuArea(small, small, 0.25, 32, false)
	if gotSmall.Y != 32 || gotSmall.H < 36*1.4 {
		t.Fatalf("small window 25%% area too short for max font size: %+v", gotSmall)
	}

	// Fullscreen has no native title bar.
	full := ui.Rect{X: 0, Y: 0, W: 1440, H: 900}
	gotHidden := danmakuArea(full, full, 1, 0, false)
	if gotHidden.Y != 12 || gotHidden.Y+gotHidden.H != 888 {
		t.Fatalf("hidden controls still deducted control height: %+v", gotHidden)
	}

	// Subtitle protection reserves the bottom 14% of the picture even in fullscreen.
	gotProtected := danmakuArea(full, full, 1, 0, true)
	if gotProtected.Y != 12 || gotProtected.Y+gotProtected.H != 900-900*0.14 {
		t.Fatalf("subtitle protection did not reserve bottom band: %+v", gotProtected)
	}
}

func TestDanmakuRowsStayPutWhenControlsToggle(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	for _, full := range []bool{false, true} {
		a := newPlayerTestApp(t)
		a.player.Close()
		a.player = &overlayTestPlayer{unknownSizeMediaPlayer{pos: 3 * time.Second, dur: time.Minute, rate: 1}}
		a.setFullScreen(full)
		a.ensurePreferences()
		a.preferences.Danmaku.Enabled = true
		// The fourth scrolling row and bottom comment are outside both HUD bars.
		// Use ASCII markers so the pixel check needs no system CJK fonts.
		a.applyDanmaku(danmaku.Episode{}, []danmaku.Comment{
			{Mode: 1, Text: "1"}, {Mode: 1, Text: "2"}, {Mode: 1, Text: "3"},
			{Mode: 1, Text: "Scroll 4", Color: 0x00ff00, Likes: 23},
			{Mode: 4, Text: "Bottom 5", Color: 0x00ff00},
		})
		tt := ui.NewTester(a.view, 1120, 760)
		markers := func() image.Rectangle {
			img := tt.Image()
			var box image.Rectangle
			for y := range img.Bounds().Dy() {
				for x := range img.Bounds().Dx() {
					c := img.RGBAAt(x, y)
					if c.G > 170 && c.R < 50 && c.B < 50 {
						box = box.Union(image.Rect(x, y, x+1, y+1))
					}
				}
			}
			if box.Dy() < 100 {
				t.Fatalf("missing test rows: %v", box)
			}
			return box
		}
		tt.Advance(time.Second)
		before := markers()
		tt.Advance(4 * time.Second)
		if _, ok := tt.Find("返回"); ok {
			t.Fatal("controls still visible")
		}
		hidden := markers()
		tt.Move(500, 300)
		tt.Advance(time.Second)
		if _, ok := tt.Find("返回"); !ok {
			t.Fatal("controls not restored")
		}
		if shown := markers(); shown != before || hidden != before {
			t.Errorf("fullscreen=%v: rows moved %v -> %v -> %v", full, before, hidden, shown)
		}
	}
}
