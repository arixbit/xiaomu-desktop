package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/danmaku"
	"github.com/egoist/mygo/ui"
)

type overlayTestPlayer struct{ unknownSizeMediaPlayer }

func (*overlayTestPlayer) Ready() bool      { return true }
func (*overlayTestPlayer) Size() (int, int) { return 1920, 800 }

// Advance at 60 Hz while the video reports its position at 24 Hz.
func BenchmarkDanmakuOverlay(b *testing.B) {
	p := &overlayTestPlayer{}
	p.playing, p.rate, p.pos = true, 1, 30*time.Second
	a := &app{player: p, playingFile: true}
	a.preferences.Danmaku = defaultDanmakuPreferences()
	a.preferences.Danmaku.Enabled = true
	a.preferences.Danmaku.Density = "high"
	for i := range 50000 {
		a.danmaku.comments = append(a.danmaku.comments, danmaku.Comment{Time: time.Duration(i) * 25 * time.Millisecond, Text: fmt.Sprintf("测试弹幕第%d条", i), Mode: 1, Color: 0xffffff, Likes: i % 2000})
	}
	a.refreshDanmakuTrack()
	tt := ui.NewTester(func(c *ui.Context) { a.danmakuOverlay(c, p) }, 1480, 1064)
	tt.Frame()
	if len(a.danmaku.layouts) == 0 {
		b.Fatal("empty overlay")
	}
	start := a.danmaku.layoutFrame
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		p.pos = 30*time.Second + time.Duration(i*24/60)*time.Second/24
		tt.Advance(time.Second / 60)
	}
	b.ReportMetric(float64(a.danmaku.layoutFrame-start)/float64(b.N), "frames/op")
}

func TestDanmakuClockBetweenVideoFrames(t *testing.T) {
	for _, hz := range []int{60, 120} {
		var c danmakuClock
		start := time.Unix(100, 0)
		var last time.Duration
		for i := 0; i <= hz*2; i++ {
			now := time.Duration(i) * time.Second / time.Duration(hz)
			video := time.Duration(i*24/hz) * time.Second / 24
			got := c.sample(start.Add(now), video, true, 1)
			if i > 0 && (got <= last || got-last > time.Second/time.Duration(hz)+time.Millisecond) {
				t.Fatalf("%d Hz, tick %d: %v -> %v", hz, i, last, got)
			}
			last = got
		}
	}
}

func TestDanmakuClockPlaybackChanges(t *testing.T) {
	var c danmakuClock
	now := time.Unix(100, 0)
	check := func(ms int, video, want time.Duration, playing bool, rate float64) {
		t.Helper()
		if got := c.sample(now.Add(time.Duration(ms)*time.Millisecond), video, playing, rate); got != want {
			t.Fatalf("at %dms got %v want %v", ms, got, want)
		}
	}
	check(0, 0, 0, true, 1)
	check(50, 50*time.Millisecond, 50*time.Millisecond, true, 2)
	check(75, 50*time.Millisecond, 100*time.Millisecond, true, 2)
	check(100, 10*time.Second, 10*time.Second, true, 2)
	check(120, time.Second, time.Second, true, 1)
	check(500, time.Second, 1250*time.Millisecond, true, 1)
	check(900, time.Second, 1250*time.Millisecond, true, 1)
	check(920, time.Second, time.Second, false, 1)
	check(1100, time.Second, time.Second, false, 1)
	check(1200, time.Second, time.Second, true, 1)
}

func TestDanmakuBitmapReuse(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	p := &overlayTestPlayer{}
	a := &app{player: p, playingFile: true}
	a.preferences.Danmaku = defaultDanmakuPreferences()
	a.preferences.Danmaku.Enabled = true
	a.danmaku.comments = []danmaku.Comment{{Text: "缓存", Mode: 5, Color: 0xff0000}}
	a.refreshDanmakuTrack()
	tt := ui.NewTester(func(c *ui.Context) { a.danmakuOverlay(c, p) }, 800, 600)
	tt.Frame()
	entry := a.danmaku.layouts["缓存"]
	if entry == nil || entry.bitmap == nil {
		t.Fatal("missing rendered comment")
	}
	first := entry.bitmap
	tt.Frame()
	if first != entry.bitmap {
		t.Fatal("redrew unchanged text")
	}
	tt.SetScale(2)
	tt.Frame()
	if entry.scale != 2 || entry.bitmap == first {
		t.Fatal("did not redraw on scale change")
	}
	second := entry.bitmap
	a.preferences.Danmaku.Opacity = 0.4
	tt.Frame()
	if second == entry.bitmap || entry.color.A != ui.RGBA(255, 0, 0, 0.4).A {
		t.Fatal("stale opacity")
	}
	a.preferences.Danmaku.Enabled = false
	a.applyDanmakuEnabled()
	if a.danmaku.cachedPixels != 0 || len(a.danmaku.layouts) != 0 {
		t.Fatal("disabled overlay retained bitmaps")
	}
}
