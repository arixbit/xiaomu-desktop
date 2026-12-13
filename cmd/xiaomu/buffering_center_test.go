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
	t.Run("buffering shows dots and speed at center, no pill text", func(t *testing.T) {
		a := newPlayerTestApp(t)
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: true, buffering: true}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); !ok {
			t.Fatalf("buffering center overlay missing: %v", tt.Texts())
		}
		if !tt.HasText("↓ —") {
			t.Fatalf("buffering speed line missing: %v", tt.Texts())
		}
		if tt.HasText("正在缓冲") || tt.HasText("正在加载视频") {
			t.Fatalf("buffering pill text should be gone: %v", tt.Texts())
		}
	})

	t.Run("first load shows center overlay", func(t *testing.T) {
		a := newPlayerTestApp(t)
		a.player = &bufferingStubPlayer{mediaPlayer: a.player, ready: false}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if _, ok := tt.Find("缓冲加载指示"); !ok {
			t.Fatalf("first-load center overlay missing: %v", tt.Texts())
		}
		if tt.HasText("正在加载视频") {
			t.Fatalf("first-load pill text should be gone: %v", tt.Texts())
		}
	})

	t.Run("local file buffering shows dots without speed line", func(t *testing.T) {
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
		if !tt.HasText("↓ 2.0 MB/s") {
			t.Fatalf("initial buffering speed missing: %v", tt.Texts())
		}

		// Steady playback stops sampling; traffic still flows across a gap
		// longer than speedSampleMaxGap.
		stub.buffering = false
		tt.Frame()
		fetchChunk(4)
		tt.Advance(speedSampleMaxGap + 2*time.Second)

		// Entering buffering again must re-anchor to "↓ —" instead of
		// averaging old traffic across the gap.
		stub.buffering = true
		tt.Frame()
		if !tt.HasText("↓ —") {
			t.Fatalf("stale traffic leaked into re-buffering speed: %v", tt.Texts())
		}

		// Fresh traffic in the next second renders normally.
		fetchChunk(1)
		tt.Advance(time.Second)
		tt.Frame()
		if !tt.HasText("↓ 1.0 MB/s") {
			t.Fatalf("fresh buffering speed did not recover: %v", tt.Texts())
		}
	})

	t.Run("stats overlay samples speed during normal playback", func(t *testing.T) {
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
