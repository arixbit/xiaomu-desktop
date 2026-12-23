package main

import (
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/egoist/mygo/ui"
)

func TestLiveStartupCover(t *testing.T) {
	a := &app{playingLive: true}
	p := &mpvMediaPlayer{}
	a.live.started = time.Now()
	if a.probingLiveVideo(p) {
		t.Fatal("direct stream delayed")
	}
	a.live.pageURL = "https://example.com/page"
	v := &a.live.videoCheck
	v.observe(false, false, false)
	v.observe(true, true, false)
	if !a.probingLiveVideo(p) {
		t.Fatal("unverified frame exposed")
	}
	v.observe(false, true, false)
	if a.probingLiveVideo(p) {
		t.Fatal("healthy frame hidden")
	}
	*v = liveVideoCheck{}
	a.live.started = time.Now().Add(-16 * time.Second)
	if a.probingLiveVideo(p) {
		t.Fatal("missing screenshots stalled playback")
	}
}

func TestLiveVideoEvidence(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 320, 180))
	if concealedFrame(img) {
		t.Fatal("black frame")
	}
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			img.SetRGBA(x, y, color.RGBA{130, 130, 130, 255})
		}
	}
	if !concealedFrame(img) {
		t.Fatal("neutral fill not recognized")
	}
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			v := uint8(x)
			img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	if concealedFrame(img) {
		t.Fatal("monochrome picture")
	}
	var v liveVideoCheck
	for range 3 {
		if v.observe(true, true, true) || v.observe(false, true, false) {
			t.Fatal("intermittent damaged frame")
		}
	}
	for i := 1; i <= 3; i++ {
		if v.observe(true, true, true) != (i == 3) {
			t.Fatalf("gray + errors sample %d", i)
		}
	}
	if videoDecodeError("ffmpeg/audio", "error while decoding") || !videoDecodeError("ffmpeg/video", "error while decoding MB 1 0") {
		t.Fatal("decode log filter")
	}
}

func TestLiveVideoFailoverAndWarning(t *testing.T) {
	for _, backup := range []bool{true, false} {
		a := &app{}
		t.Cleanup(a.close)
		page := "webview://https://example.com/page"
		streams := []iptv.Stream{{URL: page}}
		if backup {
			streams = append(streams, iptv.Stream{URL: "https://example.com/backup.m3u8"})
		}
		a.live.channels = []iptv.Channel{{Name: "频道", Streams: streams}}
		a.live.pageURL = page
		a.live.attempts = 1
		a.playingLive = true
		opens := 0
		a.open = func(string) (*ui.VideoPlayer, error) { opens++; return ui.NewVideoPlayer(&stillVideo{}) }
		a.failLiveVideo()
		if backup {
			if opens != 1 || a.live.playingStream != 1 || a.live.attempts != 2 || a.live.videoCheck.failed {
				t.Fatal("did not adopt backup")
			}
			continue
		}
		tt := ui.NewTester(func(c *ui.Context) { a.liveVideoWarning(c, nil) }, 640, 420)
		tt.Frame()
		if !tt.HasText("打开原网页") {
			t.Fatal(tt.Texts())
		}
		if err := tt.Click("继续收听"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !a.live.videoCheck.dismissed || tt.HasText("打开原网页") {
			t.Fatal("cannot dismiss warning")
		}
	}
}
