package main

import (
	"testing"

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
}
