package main

import (
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestLiveWebTarget(t *testing.T) {
	const page = "https://example.com/channel?id=1"
	if got := liveWebTarget("webview://" + page); got != page {
		t.Fatalf("unexpected page %q", got)
	}
	for _, raw := range []string{
		"", "file:///tmp/page", "javascript:void(0)", "https://:443/path",
		"https://user@example.com/channel", "https://example.com/live.m3u8",
		"https://example.com/list.m3u", "https://example.com/movie.mp4",
	} {
		if liveWebTarget(raw) != "" {
			t.Errorf("unexpected web fallback for %q", raw)
		}
	}
}

func TestLiveWebNativePointer(t *testing.T) {
	skipRenderOnlyUnderRace(t)
	t.Parallel()
	p := &liveWebPlayer{view: &mygo.WebView{}}
	p.ready.Store(true)
	a := &app{playingLive: true, player: p}
	a.live.videoCheck.failed = true
	a.live.channels = []iptv.Channel{{Name: "频道"}}
	tt := ui.NewTester(a.playerScreen, 1060, 680)
	for _, fullscreen := range []bool{false, true} {
		a.fullScreen = fullscreen
		tt.Frame()
		if tt.WebViewAt(530, 340) != nil {
			t.Fatalf("page took input, fullscreen=%t", fullscreen)
		}
		tt.ClickAt(530, 340)
		if a.playerPointer.clickAt.IsZero() {
			t.Fatal("picture did not receive native click")
		}
		a.playerPointer.clickAt = time.Time{}
	}
}
