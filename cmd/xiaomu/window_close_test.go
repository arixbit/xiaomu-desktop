package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// macOS close-to-hide (#101): the decision functions are pure so the
// platform and quit-state matrix is testable without a real window.

func TestShouldHideOnClose(t *testing.T) {
	tests := []struct {
		goos     string
		quitting bool
		want     bool
	}{
		{"darwin", false, true},
		{"darwin", true, false},
		{"windows", false, false},
		{"windows", true, false},
		{"linux", false, false},
		{"linux", true, false},
	}
	for _, tt := range tests {
		if got := shouldHideOnClose(tt.goos, tt.quitting); got != tt.want {
			t.Errorf("shouldHideOnClose(%q, %v) = %v, want %v", tt.goos, tt.quitting, got, tt.want)
		}
	}
}

func TestShouldShowOnActivate(t *testing.T) {
	tests := []struct {
		goos              string
		hasVisibleWindows bool
		want              bool
	}{
		{"darwin", false, true},
		{"darwin", true, false},
		{"windows", false, false},
		{"linux", false, false},
	}
	for _, tt := range tests {
		if got := shouldShowOnActivate(tt.goos, tt.hasVisibleWindows); got != tt.want {
			t.Errorf("shouldShowOnActivate(%q, %v) = %v, want %v", tt.goos, tt.hasVisibleWindows, got, tt.want)
		}
	}
}

// hideFakePlayer is a mediaPlayer that reports a fixed position and
// records Pause/Close so pauseForWindowHide can be checked headlessly.
type hideFakePlayer struct {
	playing  bool
	loading  bool
	position time.Duration
	duration time.Duration
	pauses   int
	closed   bool
}

func (p *hideFakePlayer) Play()                       { p.playing = true }
func (p *hideFakePlayer) Pause()                      { p.playing = false; p.pauses++ }
func (p *hideFakePlayer) Playing() bool               { return p.playing }
func (p *hideFakePlayer) Ended() bool                 { return false }
func (p *hideFakePlayer) Ready() bool                 { return !p.loading }
func (p *hideFakePlayer) Buffering() bool             { return false }
func (p *hideFakePlayer) Size() (int, int)            { return 0, 0 }
func (p *hideFakePlayer) Duration() time.Duration     { return p.duration }
func (p *hideFakePlayer) Position() time.Duration     { return p.position }
func (p *hideFakePlayer) Seek(time.Duration)          {}
func (p *hideFakePlayer) Rate() float64               { return 1 }
func (p *hideFakePlayer) SetRate(float64)             {}
func (p *hideFakePlayer) Volume() float64             { return 1 }
func (p *hideFakePlayer) SetVolume(float64)           {}
func (p *hideFakePlayer) SetMuted(bool)               {}
func (p *hideFakePlayer) Err() error                  { return nil }
func (p *hideFakePlayer) Close()                      { p.closed = true }
func (p *hideFakePlayer) View(*ui.Context) ui.Element { return ui.Element{} }

// Hiding the window during playback pauses the sound and saves the
// progress, but keeps the player (and page state) for the return.
func TestPauseForWindowHide(t *testing.T) {
	dir := t.TempDir()
	a := &app{playingFile: true, playingFilePath: "/tmp/movie.mp4", playingName: "movie.mp4"}
	a.history.path = filepath.Join(dir, "history.json")
	p := &hideFakePlayer{playing: true, position: 42 * time.Second, duration: 100 * time.Second}
	a.player = p

	a.pauseForWindowHide()

	if p.pauses != 1 || p.Playing() {
		t.Fatalf("player not paused: pauses=%d playing=%v", p.pauses, p.Playing())
	}
	if p.closed || a.player == nil {
		t.Fatal("player must stay alive across a window hide")
	}
	e, ok := a.history.findLocalByPath("/tmp/movie.mp4")
	if !ok {
		t.Fatal("no history entry recorded for the local file")
	}
	if e.Position != 42 {
		t.Fatalf("history position = %v, want 42", e.Position)
	}
	if _, err := os.Stat(a.history.path); err != nil {
		t.Fatalf("history not flushed to disk: %v", err)
	}
}

func TestPauseForWindowHideNoPlayer(t *testing.T) {
	a := &app{}
	a.pauseForWindowHide() // must not panic with nothing playing
}

func TestPauseForWindowHidePreservesUnappliedResumePosition(t *testing.T) {
	for _, tt := range []struct {
		name     string
		loading  bool
		resumeAt time.Duration
	}{
		{name: "opening", loading: true},
		{name: "seeking", resumeAt: 42 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.mp4")
			a := &app{
				playingFile: true, playingFilePath: path, playingName: "movie.mp4",
				resumeAt: tt.resumeAt, resumeIssued: tt.resumeAt > 0,
				player: &hideFakePlayer{playing: true, loading: tt.loading, duration: 100 * time.Second},
			}
			a.history.path = filepath.Join(filepath.Dir(path), "history.json")
			a.history.note(historyEntry{
				Name: "movie.mp4", Kind: historyKindLocal, VideoID: path, Position: 42, Duration: 100,
			})
			a.flushHistory()

			a.pauseForWindowHide()

			saved, err := readHistory(a.history.path)
			if err != nil || len(saved) != 1 || saved[0].Position != 42 {
				t.Fatalf("saved resume point: %+v, %v", saved, err)
			}
		})
	}
}

// Headless tests assign a zero mygo.Window: no native window and no
// running event loop. MyGo's Restore/Show wait on that loop, so
// showMainWindow must skip a window that WhenReady never created —
// calling them blocked the macOS CI test run until its timeout.
// deferUntilReady must still run its work for such a window.
func TestShowMainWindowZeroWindowDoesNotBlock(t *testing.T) {
	a := &app{window: &mygo.Window{}}
	t.Cleanup(a.close)
	ran := make(chan bool, 1)
	go func() {
		a.showMainWindow()
		called := false
		a.deferUntilReady(func() { called = true })
		ran <- called
	}()
	select {
	case called := <-ran:
		if !called {
			t.Fatal("deferred work did not run for a zero window")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("showMainWindow/deferUntilReady blocked on a zero window")
	}
}
