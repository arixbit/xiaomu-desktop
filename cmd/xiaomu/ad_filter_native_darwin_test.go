//go:build darwin

package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/proxy"
	"github.com/egoist/mygo/ui"
)

// TestNativeMPVAdFilterSeamAndRestore builds a local VOD, checks repeat,
// different-content, encrypted and clean playlists against v5, then plays
// the filtered playlist with libmpv, seeks across the removed insert, and
// restores the original at the same programme time.
func TestNativeMPVAdFilterSeamAndRestore(t *testing.T) {
	if os.Getenv("XIAOMU_NATIVE_MPV_TEST") == "" {
		t.Skip("set XIAOMU_NATIVE_MPV_TEST=1 to play a synthetic HLS ad splice with libmpv")
	}
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	dir := t.TempDir()
	segs := synthHLSSegments(t, ffmpegPath, dir)
	cueBody, repeatBody, cleanBody, encBody := synthAdPlaylists(t, dir, segs)
	base := "https://example.com/cue.m3u8"
	policy := proxy.AdPolicy{Enabled: true, Version: 1}
	cueOut, cuePlan := proxy.FilterVODPlaylist([]byte(cueBody), base, "cue", policy)
	if cuePlan.Status != proxy.AdStatusFiltered || len(cuePlan.Removed) != 1 || strings.Contains(cueOut, "insert/ad_1.ts") {
		t.Fatalf("synthetic cue was not filtered: status=%s reason=%s removed=%d orig=%s play=%s",
			cuePlan.Status, cuePlan.BypassReason, len(cuePlan.Removed), cuePlan.OrigDuration, cuePlan.PlaybackDuration)
	}
	repOut, repPlan := proxy.FilterVODPlaylist([]byte(repeatBody), base, "repeat", policy)
	if repPlan.Status != proxy.AdStatusFiltered || len(repPlan.Removed) != 3 || strings.Contains(repOut, "insert/ad_1.ts") {
		t.Fatalf("synthetic repeat was not filtered: status=%s reason=%s removed=%d",
			repPlan.Status, repPlan.BypassReason, len(repPlan.Removed))
	}
	cleanOut, cleanPlan := proxy.FilterVODPlaylist([]byte(cleanBody), base, "clean", policy)
	if cleanPlan.Status != proxy.AdStatusNoAds || cleanOut != cleanBody {
		t.Fatalf("clean programme changed: status=%s reason=%s", cleanPlan.Status, cleanPlan.BypassReason)
	}
	encOut, encPlan := proxy.FilterVODPlaylist([]byte(encBody), base, "enc", policy)
	if encPlan.Status != proxy.AdStatusFiltered || !strings.Contains(encOut, "IV=0x") || strings.Contains(encOut, "insert/ad_1.ts") {
		t.Fatalf("encrypted cue was not rewritten safely: status=%s reason=%s", encPlan.Status, encPlan.BypassReason)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cue.m3u8" {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, cueBody)
			return
		}
		http.FileServer(http.Dir(dir)).ServeHTTP(w, r)
	}))
	defer srv.Close()

	a, entry := newAdTestApp(t, true)
	a.preferences.Volume = 0
	opts := a.episodeAdOptionsForEntry(entry)
	if !a.openPlaybackURLWithOptions(srv.URL+"/cue.m3u8", nil, false, opts) || a.player == nil {
		t.Fatalf("open filtered HLS failed: %s", a.status)
	}
	a.playingSource, a.playingEpisode = "主线", "第1集"
	a.player.SetMuted(true)
	tt := ui.NewTester(a.view, 1120, 760)

	wait := func(desc string, done func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if a.player == nil || a.player.Err() != nil {
				errText := ""
				if a.player != nil && a.player.Err() != nil {
					errText = a.player.Err().Error()
				}
				t.Fatalf("%s: player failed: %s status=%s", desc, errText, a.status)
			}
			if done() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		p := a.player
		t.Fatalf("%s: timed out ready=%v dur=%s pos=%s plan=%s/%s",
			desc, p.Ready(), p.Duration(), p.Position(), a.adFilter.plan.Status, a.adFilter.plan.BypassReason)
	}

	wait("filtered playback", func() bool {
		p := a.player
		return a.adFilter.plan.Filtered() && p.Ready() && p.Duration() > 0 && p.Position() >= time.Second
	})
	if d := a.player.Duration(); !nearDuration(d, cuePlan.PlaybackDuration, 4*time.Second) {
		t.Fatalf("filtered player duration %s, playlist playback %s", d, cuePlan.PlaybackDuration)
	}
	a.player.Seek(20 * time.Second)
	wait("seek across seam", func() bool {
		return a.adFilter.plan.Filtered() && a.player.Position() >= 15*time.Second
	})
	if a.adFilter.plan.Status != proxy.AdStatusFiltered {
		t.Fatalf("cross-seam seek left filtered playback: %s", a.adFilter.plan.Status)
	}

	target := a.currentOriginalPosition(a.player)
	if !a.beginAdRestore(target, false, -1) {
		t.Fatal("beginAdRestore failed")
	}
	wait("restore original", func() bool {
		p := a.player
		return a.adFilter.plan.Status == proxy.AdStatusRestored && !a.adFilter.restore.active &&
			p.Ready() && nearDuration(p.Duration(), cuePlan.OrigDuration, 4*time.Second) &&
			nearDuration(p.Position(), target, 3*time.Second)
	})
	t.Logf("filtered %s then restored %s at %s", cuePlan.PlaybackDuration, cuePlan.OrigDuration, target)
}

func nearDuration(got, want, tol time.Duration) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= tol
}

type synthSeg struct {
	src  string
	dur  time.Duration
	text string
}

func synthHLSSegments(t *testing.T, ffmpegPath, dir string) []synthSeg {
	t.Helper()
	rawDir := filepath.Join(dir, "raw")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ffmpegPath,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "110",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "50",
		"-c:a", "aac", "-b:a", "64k",
		"-f", "hls", "-hls_time", "2", "-hls_playlist_type", "vod", "-hls_list_size", "0",
		"-hls_segment_filename", "seg_%03d.ts",
		"raw.m3u8",
	)
	cmd.Dir = rawDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg synthetic HLS failed: %v\n%s", err, out)
	}
	body, err := os.ReadFile(filepath.Join(rawDir, "raw.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	var segs []synthSeg
	var pending string
	var pendingDur time.Duration
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		if dur, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			dur, _, _ = strings.Cut(dur, ",")
			d, err := time.ParseDuration(dur + "s")
			if err != nil || d <= 0 {
				t.Fatalf("bad synthetic EXTINF %q", line)
			}
			pending, pendingDur = dur, d
			continue
		}
		if pending != "" && line != "" && !strings.HasPrefix(line, "#") {
			segs = append(segs, synthSeg{
				src:  filepath.Join(rawDir, line),
				dur:  pendingDur,
				text: pending,
			})
			pending = ""
		}
	}
	if len(segs) < 40 {
		t.Fatalf("synthetic HLS produced %d segments, want at least 40", len(segs))
	}
	return segs
}

func synthAdPlaylists(t *testing.T, dir string, segs []synthSeg) (cue, repeat, clean, encrypted string) {
	t.Helper()
	adSrc := segs[:3]
	leadSrc := segs[3:6]
	tailSrc := segs[6:]
	if err := os.MkdirAll(filepath.Join(dir, "show"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "insert"), 0o755); err != nil {
		t.Fatal(err)
	}
	copySeg := func(src, rel string) {
		t.Helper()
		in, err := os.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		out, err := os.Create(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var programme []synthSeg
	for i, seg := range append(append([]synthSeg{}, leadSrc...), tailSrc...) {
		rel := fmt.Sprintf("show/ep_%02d.ts", i+1)
		copySeg(seg.src, rel)
		programme = append(programme, synthSeg{src: rel, dur: seg.dur, text: seg.text})
	}
	var ads []synthSeg
	for i, seg := range adSrc {
		rel := fmt.Sprintf("insert/ad_%d.ts", i+1)
		copySeg(seg.src, rel)
		ads = append(ads, synthSeg{src: rel, dur: seg.dur, text: seg.text})
	}
	header := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n"
	line := func(seg synthSeg) string {
		return "#EXTINF:" + seg.text + ",\n" + seg.src + "\n"
	}
	var adDur time.Duration
	var adLines strings.Builder
	for _, seg := range ads {
		adDur += seg.dur
		adLines.WriteString(line(seg))
	}
	cueTag := "#EXT-X-CUE-OUT:" + hlsSeconds(adDur) + "\n" + adLines.String() + "#EXT-X-CUE-IN\n"

	var b strings.Builder
	b.WriteString(header)
	for _, seg := range programme[:3] {
		b.WriteString(line(seg))
	}
	b.WriteString(cueTag)
	for _, seg := range programme[3:] {
		b.WriteString(line(seg))
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	cue = b.String()

	b.Reset()
	b.WriteString(header)
	for _, seg := range programme {
		b.WriteString(line(seg))
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	clean = b.String()

	// Three identical inserts split across the programme. Each copy is the
	// same three addresses, long enough for the repeat rule and short of the caps.
	b.Reset()
	b.WriteString(header)
	chunks := [][]synthSeg{programme[:len(programme)/3], programme[len(programme)/3 : 2*len(programme)/3], programme[2*len(programme)/3:]}
	for _, chunk := range chunks {
		for _, seg := range chunk {
			b.WriteString(line(seg))
		}
		b.WriteString("#EXT-X-DISCONTINUITY\n")
		b.WriteString(adLines.String())
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	repeat = b.String()

	b.Reset()
	b.WriteString(header)
	b.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"enc.key\"\n")
	for _, seg := range programme[:3] {
		b.WriteString(line(seg))
	}
	b.WriteString(cueTag)
	for _, seg := range programme[3:] {
		b.WriteString(line(seg))
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	encrypted = b.String()
	if err := os.WriteFile(filepath.Join(dir, "enc.key"), []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	return cue, repeat, clean, encrypted
}

func hlsSeconds(d time.Duration) string {
	if d%time.Second == 0 {
		return fmt.Sprintf("%d", d/time.Second)
	}
	s := fmt.Sprintf("%d.%09d", d/time.Second, int64(d%time.Second))
	return strings.TrimRight(strings.TrimRight(s, "0"), ".")
}
