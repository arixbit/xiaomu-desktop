package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/proxy"
	"github.com/egoist/mygo/ui"
)

// bufferingStubPlayer overrides the load state of a real player so tests
// can drive buffering/first-load rendering deterministically.
type bufferingStubPlayer struct {
	mediaPlayer
	ready     bool
	buffering bool
}

func (s *bufferingStubPlayer) Ready() bool     { return s.ready }
func (s *bufferingStubPlayer) Buffering() bool { return s.buffering }
func (s *bufferingStubPlayer) Err() error      { return nil }

// Issue #116: the download speed left the control bar (where its
// appearing/disappearing resized the seek bar) for a center overlay
// shown only while buffering or first loading.
func TestBufferingCenterOverlay(t *testing.T) {
	t.Parallel()
	t.Run("buffering shows dots at center, hides idle speed, no pill text", func(t *testing.T) {
		skipRenderOnlyUnderRace(t)
		a := newPlayerTestApp(t)
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: true, buffering: true}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); !ok {
			t.Fatalf("buffering center overlay missing: %v", tt.Texts())
		}
		if tt.HasText("↓") || tt.HasText("—") {
			t.Fatalf("idle buffering speed placeholder should be hidden: %v", tt.Texts())
		}
		if tt.HasText("正在缓冲") || tt.HasText("正在加载视频") {
			t.Fatalf("buffering pill text should be gone: %v", tt.Texts())
		}
	})

	t.Run("first load shows center overlay", func(t *testing.T) {
		skipRenderOnlyUnderRace(t)
		a := newPlayerTestApp(t)
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: false}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); !ok {
			t.Fatalf("first-load center overlay missing: %v", tt.Texts())
		}
		if tt.HasText("正在加载视频") || tt.HasText("加载中…") {
			t.Fatalf("redundant loading text should be gone: %v", tt.Texts())
		}
	})

	t.Run("adopted episode opening shows center overlay without opening pill or bottom loading", func(t *testing.T) {
		skipRenderOnlyUnderRace(t)
		a := newPlayerTestApp(t)
		stub := &bufferingStubPlayer{mediaPlayer: a.player, ready: false}
		a.player = stub
		opening := a.beginEpisodeOpening("", "夸克网盘", "第一期-4K")
		opening.player = stub
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); !ok {
			t.Fatalf("adopted episode opening did not show center overlay: %v", tt.Texts())
		}
		if tt.HasText("↓") || tt.HasText("—") {
			t.Fatalf("idle speed placeholder should stay hidden before flow: %v", tt.Texts())
		}
		if tt.HasText("正在打开：夸克网盘 · 第一期-4K") || tt.HasText("加载中…") {
			t.Fatalf("adopted episode opening kept redundant opening/bottom loading text: %v", tt.Texts())
		}
	})

	t.Run("local file buffering shows dots without speed line", func(t *testing.T) {
		skipRenderOnlyUnderRace(t)
		a := newPlayerTestApp(t)
		a.playingFile = true
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: true, buffering: true}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); !ok {
			t.Fatalf("local buffering center overlay missing: %v", tt.Texts())
		}
		if tt.HasText("↓") {
			t.Fatalf("local file should not show a speed line: %v", tt.Texts())
		}
	})

	t.Run("playing shows no overlay and no speed in controls", func(t *testing.T) {
		skipRenderOnlyUnderRace(t)
		a := newPlayerTestApp(t)
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: true}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); ok {
			t.Fatalf("overlay should not show while playing: %v", tt.Texts())
		}
		if tt.HasText("↓") {
			t.Fatalf("control bar should not render download speed: %v", tt.Texts())
		}
	})

	t.Run("re-buffering after steady playback resets stale speed baseline", func(t *testing.T) {
		t.Parallel()
		a := newPlayerTestApp(t)
		stub := &bufferingStubPlayer{mediaPlayer: a.player, ready: true, buffering: true}
		a.player = stub

		chunk := make([]byte, 1<<20)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write(chunk)
		}))
		defer up.Close()
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		a.proxy = p

		fetchChunk := func(n int) {
			t.Helper()
			for range n {
				resp, err := http.Get(p.Wrap(up.URL + "/seg.mp4"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			}
		}

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame() // anchor initial baseline while buffering
		fetchChunk(2)
		tt.Advance(time.Second)
		tt.Frame()
		if !tt.HasText("2.0 MB/s") || tt.HasText("↓") {
			t.Fatalf("initial buffering speed should be plain numeric rate: %v", tt.Texts())
		}

		// Simulate controls hidden (e.g. fullscreen playback) so no UI polls
		// playbackSpeed while traffic flows across a gap > speedSampleMaxGap.
		a.fullScreen = true
		stub.buffering = false
		tt.Advance(playerOverlayIdle + time.Second)
		tt.Frame()
		fetchChunk(4)
		tt.Advance(speedSampleMaxGap + 2*time.Second)

		// Entering buffering again must re-anchor and hide the speed text
		// instead of averaging old traffic across the gap.
		stub.buffering = true
		tt.Frame()
		if tt.HasText("MB/s") || tt.HasText("KB/s") || tt.HasText("B/s") || tt.HasText("↓") || tt.HasText("—") {
			t.Fatalf("stale traffic leaked into re-buffering speed: %v", tt.Texts())
		}

		// Fresh traffic in the next second renders normally.
		fetchChunk(1)
		tt.Advance(time.Second)
		tt.Frame()
		if !tt.HasText("1.0 MB/s") || tt.HasText("↓") {
			t.Fatalf("fresh buffering speed did not recover: %v", tt.Texts())
		}
	})

	t.Run("header shows real-time speed without resizing seek bar and holds across brief gaps", func(t *testing.T) {
		t.Parallel()
		a := newPlayerTestApp(t)
		// Timed player so the seek bar renders and its width can be asserted.
		vp, err := ui.NewVideoPlayer(&timedVideo{})
		if err != nil {
			t.Fatal(err)
		}
		a.player.Close()
		a.player = &bufferingStubPlayer{mediaPlayer: wrapSystemPlayer(vp), ready: true, buffering: false}

		body := make([]byte, 2<<20)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write(body)
		}))
		defer up.Close()
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		a.proxy = p

		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame() // anchor baseline while playing with visible header
		seekBefore, ok := tt.Find("播放进度")
		if !ok || seekBefore.W <= 0 {
			t.Fatalf("seek bar missing before speed appeared: ok=%v rect=%+v", ok, seekBefore)
		}
		if tt.HasText("MB/s") || tt.HasText("↓") || tt.HasText("—") {
			t.Fatalf("idle header should not show speed: %v", tt.Texts())
		}

		resp, err := http.Get(p.Wrap(up.URL + "/hdr.mp4"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		tt.Advance(time.Second)
		tt.Frame()
		if !tt.HasText("2.0 MB/s") || tt.HasText("↓") {
			t.Fatalf("header did not show plain real-time speed: %v", tt.Texts())
		}
		seekAfter, ok := tt.Find("播放进度")
		if !ok || seekAfter.W != seekBefore.W {
			t.Fatalf("seek bar width changed when header speed appeared: before=%v after=%v", seekBefore.W, seekAfter.W)
		}

		// Brief zero-traffic gap stays held in the header without flickering.
		back, ok := tt.Find("返回")
		if !ok {
			t.Fatal("playback header disappeared before speed hold check")
		}
		tt.Move(back.X+back.W/2, back.Y+back.H/2)
		tt.Advance(2 * time.Second)
		tt.Frame()
		if !tt.HasText("2.0 MB/s") {
			t.Fatalf("header speed flickered away during brief segment gap: %v", tt.Texts())
		}

		// Once idle exceeds headerSpeedHold, header hides speed cleanly.
		tt.Advance(headerSpeedHold)
		tt.Frame()
		if tt.HasText("2.0 MB/s") || tt.HasText("—") {
			t.Fatalf("header speed did not hide after idle hold expired: %v", tt.Texts())
		}
	})

	t.Run("stats overlay samples speed during normal playback", func(t *testing.T) {
		t.Parallel()
		a := newPlayerTestApp(t)
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: true, buffering: false}

		body := make([]byte, 2<<20)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write(body)
		}))
		defer up.Close()
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		a.proxy = p

		tt := ui.NewTester(a.view, 1120, 760)
		a.toggleStatsOverlay()
		tt.Frame() // anchor baseline while stats overlay is open
		resp, err := http.Get(p.Wrap(up.URL + "/stats.mp4"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		tt.Advance(time.Second)
		tt.Frame()
		if !tt.HasText("网速：2.0 MB/s") {
			t.Fatalf("stats overlay did not sample network speed: %v", tt.Texts())
		}
	})
}
