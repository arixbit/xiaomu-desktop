//go:build darwin

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/egoist/mygo/ui"
)

// BenchmarkNativePlaybackFirstFrame measures opening a new player and rendering
// its first frame. The UI tester drives the real renderer without a visible
// window. Media generation and player teardown are outside the timed region.
func BenchmarkNativePlaybackFirstFrame(b *testing.B) {
	if os.Getenv("XIAOMU_NATIVE_MPV_TEST") == "" {
		b.Skip("set XIAOMU_NATIVE_MPV_TEST=1 to benchmark native playback")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Fatal("native playback benchmark requires ffmpeg")
	}
	path := filepath.Join(b.TempDir(), "first-frame.mp4")
	ctx, cancel := context.WithTimeout(b.Context(), 20*time.Second)
	out, err := exec.CommandContext(ctx, ffmpeg,
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24:duration=3",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=3",
		"-c:v", "libx264", "-threads:v", "2", "-pix_fmt", "yuv420p", "-g", "24",
		"-c:a", "aac", "-movflags", "+faststart", path,
	).CombinedOutput()
	cancel()
	if err != nil {
		b.Fatalf("generate playback fixture: %v\n%s", err, out)
	}

	b.Run("LocalMP4", func(b *testing.B) {
		benchmarkNativeFirstFrame(b, func(a *app) bool { return a.openLocalFile(path) })
	})
	b.Run("ProxiedMP4", func(b *testing.B) {
		const fixtureCookie = "fixture=first-frame"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Cookie") != fixtureCookie {
				http.Error(w, "missing fixture header", http.StatusForbidden)
				return
			}
			http.ServeFile(w, r, path)
		}))
		defer server.Close()
		stream := catalog.Stream{
			URL:      server.URL + "/first-frame.mp4",
			Filename: "first-frame.mp4",
			Headers:  map[string]string{"Cookie": fixtureCookie},
		}
		benchmarkNativeFirstFrame(b, func(a *app) bool { return a.openPlaybackStream(stream, false) })
	})
}

func benchmarkNativeFirstFrame(b *testing.B, open func(*app) bool) {
	var openTime time.Duration
	b.StopTimer()
	b.ResetTimer()
	for range b.N {
		openTime += measureNativeFirstFrame(b, open)
	}
	b.ReportMetric(float64(openTime)/float64(b.N), "open-ns/op")
}

func measureNativeFirstFrame(b *testing.B, open func(*app) bool) time.Duration {
	b.Helper()
	a := &app{preferences: playerPreferences{Rate: 1, Volume: 0}, muted: true}
	defer a.close()
	ctx, cancel := context.WithTimeout(b.Context(), 10*time.Second)
	defer cancel()
	b.StartTimer()
	started := time.Now()
	if !open(a) {
		b.Fatalf("open fixture: %s", a.status)
	}
	openTime := time.Since(started)
	p, ok := a.player.(*mpvMediaPlayer)
	if !ok {
		b.Fatalf("expected native mpv player, got %T", a.player)
	}
	view := ui.NewTester(func(c *ui.Context) { p.View(c).Size(320, 180) }, 320, 180)
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		view.Frame()
		if err := p.Err(); err != nil {
			b.Fatalf("play fixture: %v", err)
		}
		if p.p.FramesRendered() > 0 {
			b.StopTimer()
			return openTime
		}
		select {
		case <-ctx.Done():
			b.Fatalf("waiting for first rendered video frame: %v", ctx.Err())
		case <-tick.C:
		}
	}
}
