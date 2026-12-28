package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/proxy"
	"github.com/egoist/mygo/ui"
)

// asyncAdFakePlayer is a controllable mediaPlayer for testing async Ready,
// async Seek, error rollback, rate/mute/play preservation, and close counts.
type asyncAdFakePlayer struct {
	mu               sync.Mutex
	ready            bool
	playing          bool
	buffering        bool
	pos              time.Duration
	dur              time.Duration
	rate             float64
	vol              float64
	muted            bool
	err              error
	closed           bool
	seeks            []time.Duration
	autoSeek         bool
	viewCalls        atomic.Int32
	requireViewReady bool
	readyAfterViews  int32
}

func newAsyncAdFakePlayer(dur time.Duration, ready, playing, autoSeek bool) *asyncAdFakePlayer {
	return &asyncAdFakePlayer{
		ready:    ready,
		playing:  playing,
		dur:      dur,
		rate:     1,
		vol:      1,
		autoSeek: autoSeek,
	}
}

func (p *asyncAdFakePlayer) Play()  { p.mu.Lock(); p.playing = true; p.mu.Unlock() }
func (p *asyncAdFakePlayer) Pause() { p.mu.Lock(); p.playing = false; p.mu.Unlock() }
func (p *asyncAdFakePlayer) Playing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.playing && !p.closed && p.err == nil
}
func (p *asyncAdFakePlayer) Ended() bool { return false }
func (p *asyncAdFakePlayer) Ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready
}
func (p *asyncAdFakePlayer) Buffering() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buffering
}
func (p *asyncAdFakePlayer) Size() (int, int) { return 1280, 720 }
func (p *asyncAdFakePlayer) Duration() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dur
}
func (p *asyncAdFakePlayer) Position() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pos
}
func (p *asyncAdFakePlayer) Seek(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seeks = append(p.seeks, d)
	if p.autoSeek {
		p.pos = d
	}
}
func (p *asyncAdFakePlayer) Rate() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rate
}
func (p *asyncAdFakePlayer) SetRate(r float64) {
	p.mu.Lock()
	p.rate = r
	p.mu.Unlock()
}
func (p *asyncAdFakePlayer) Volume() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.vol
}
func (p *asyncAdFakePlayer) SetVolume(v float64) {
	p.mu.Lock()
	p.vol = v
	p.mu.Unlock()
}
func (p *asyncAdFakePlayer) SetMuted(m bool) {
	p.mu.Lock()
	p.muted = m
	p.mu.Unlock()
}
func (p *asyncAdFakePlayer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}
func (p *asyncAdFakePlayer) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}
func (p *asyncAdFakePlayer) View(c *ui.Context) ui.Element {
	n := p.viewCalls.Add(1)
	if p.requireViewReady && p.readyAfterViews > 0 && n >= p.readyAfterViews {
		p.mu.Lock()
		p.ready = true
		p.mu.Unlock()
	}
	return ui.Box(c).Fill()
}

func (p *asyncAdFakePlayer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *asyncAdFakePlayer) setReady(ready bool) {
	p.mu.Lock()
	p.ready = ready
	p.mu.Unlock()
}

func (p *asyncAdFakePlayer) setPos(d time.Duration) {
	p.mu.Lock()
	p.pos = d
	p.mu.Unlock()
}

func (p *asyncAdFakePlayer) setErr(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
}

func (p *asyncAdFakePlayer) seekCalls() []time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seeks)
}

func specExamplePlaylist() string {
	// Original 300s:
	// [0, 15): intro ad (/ads/intro.ts, 15s) -> strong_path + intro_short = 100
	// [15, 135): 20 * 6s = 120s main
	// [135, 150): CUE ad 15s
	// [150, 300): 25 * 6s = 150s main
	// Playback: 270s
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:15\n")
	b.WriteString("#EXTINF:15.0,\n/ads/intro.ts\n#EXT-X-DISCONTINUITY\n")
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&b, "#EXTINF:6.0,\nep_%02d.ts\n", i)
	}
	b.WriteString("#EXT-X-CUE-OUT:15.0\n#EXTINF:15.0,\nmid_ad.ts\n#EXT-X-CUE-IN\n")
	for i := 21; i <= 45; i++ {
		fmt.Fprintf(&b, "#EXTINF:6.0,\nep_%02d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func newAdTestApp(t *testing.T, adEnabled bool) (*app, library.Entry) {
	t.Helper()
	prefsPath := filepath.Join(t.TempDir(), "preferences.json")
	cfg := &config.Config{URL: "https://config-a.example.com/depot.json"}
	entry := library.Entry{
		Site:   config.Site{Key: "siteA", Name: "示例站", Kind: config.KindJSON, API: "https://config-a.example.com/api"},
		Config: cfg,
		Line:   "线路一",
	}
	a := &app{
		preferences:     defaultPlayerPreferences(),
		preferencesPath: prefsPath,
		autoNext:        true,
	}
	a.preferences.AdFilter.Enabled = adEnabled
	a.title = &titlePage{
		name: "示例剧集",
		item: library.Item{Entry: entry, Video: catalog.Video{ID: "vid1", Name: "示例剧集"}},
		detail: &catalog.Detail{
			Name: "示例剧集",
			Sources: []catalog.Source{
				{Name: "主线", Episodes: []catalog.Episode{{Name: "第1集", ID: "ep1"}, {Name: "第2集", ID: "ep2"}}},
			},
		},
		failed: map[string]string{},
	}
	t.Cleanup(a.close)
	return a, entry
}

func TestAdFilterPreferencesDefaultsNormalizationAndSiteID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	// Legacy config without ad_filter migrates to default ON.
	if err := os.WriteFile(path, []byte(`{"volume":0.8,"rate":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readPlayerPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AdFilter.Enabled || len(got.AdFilter.DisabledSites) != 0 {
		t.Fatalf("legacy config without ad_filter did not default to enabled: %+v", got.AdFilter)
	}

	// Missing enabled field with disabled_sites stays enabled globally while honoring site disable.
	if err := os.WriteFile(path, []byte(`{"ad_filter":{"disabled_sites":["site:a"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = readPlayerPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AdFilter.Enabled || !slices.Equal(got.AdFilter.DisabledSites, []string{"site:a"}) {
		t.Fatalf("missing enabled field unexpected result: %+v", got.AdFilter)
	}

	// Explicit enabled:false survives load and save without omitempty swallowing it.
	if err := os.WriteFile(path, []byte(`{"ad_filter":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = readPlayerPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.AdFilter.Enabled {
		t.Fatalf("explicit enabled:false was overridden: %+v", got.AdFilter)
	}
	if err := writeJSONFile(path, got); err != nil {
		t.Fatal(err)
	}
	rawSaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawSaved), `"enabled": false`) && !strings.Contains(string(rawSaved), `"enabled":false`) {
		t.Fatalf("saved preferences lost explicit enabled:false: %s", rawSaved)
	}

	// Normalization deduplicates, trims, and sorts DisabledSites.
	raw := `{"ad_filter":{"enabled":true,"disabled_sites":[" site:b ","","site:a","site:b"]}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = readPlayerPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AdFilter.Enabled || !slices.Equal(got.AdFilter.DisabledSites, []string{"site:a", "site:b"}) {
		t.Fatalf("unexpected normalized ad filter prefs: %+v", got.AdFilter)
	}
	if en, reason := got.AdFilter.effectiveEnabled("site:a"); en || reason != proxy.BypassSiteDisabled {
		t.Fatalf("site disable should override global enable: en=%v reason=%s", en, reason)
	}
	if en, reason := got.AdFilter.effectiveEnabled(""); en || reason != proxy.BypassUnknownSite {
		t.Fatalf("empty site id should bypass: en=%v reason=%s", en, reason)
	}
	if en, reason := got.AdFilter.effectiveEnabled("site:c"); !en || reason != "" {
		t.Fatalf("other site should stay enabled: en=%v reason=%s", en, reason)
	}

	// Same site key across two distinct configs must yield distinct anonymous IDs,
	// and never contain plaintext config URLs.
	e1 := library.Entry{Site: config.Site{Key: "shared"}, Config: &config.Config{URL: "https://one.example.com/cfg.json"}, Line: "A"}
	e2 := library.Entry{Site: config.Site{Key: "shared"}, Config: &config.Config{URL: "https://two.example.com/cfg.json"}, Line: "A"}
	e3 := library.Entry{Site: config.Site{Key: "shared"}, Config: &config.Config{URL: "https://one.example.com/cfg.json"}, Line: "B"}
	id1, id2, id3 := adFilterSiteID(e1), adFilterSiteID(e2), adFilterSiteID(e3)
	if id1 == "" || id1 == id2 || id1 != id3 {
		t.Fatalf("site ID mismatch: id1=%q id2=%q id3=%q", id1, id2, id3)
	}
	if strings.Contains(id1, "example.com") {
		t.Fatalf("anonymous site ID leaked plaintext config URL: %q", id1)
	}
	// Unknown site returns empty string.
	if got := adFilterSiteID(library.Entry{Site: config.Site{Key: "shared"}}); got != "" {
		t.Fatalf("expected empty site ID without config URL, got %q", got)
	}
}

func setAdTestOpenHook(a *app, fn func(string) (mediaPlayer, error)) {
	a.open = nil
	a.openMPV = func(target string, _ mpvplayer.OpenOptions) (mediaPlayer, error) {
		return fn(target)
	}
}

func TestAdFilterTimelineHistorySkipAndAsyncResume(t *testing.T) {
	a, _ := newAdTestApp(t, true)
	fake := newAsyncAdFakePlayer(270*time.Second, false, true, false) // async seek!
	p, err := proxy.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	a.proxy = p
	sessID := "pb-spec"
	a.proxySession = sessID
	a.adoptPlayer(fake)
	opts := a.episodeAdOptions()
	a.initAdPlaybackState(sessID, opts)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	a.stageEpisodeResume(140 * time.Second) // inside second ad [135,150)

	// Opening skip rule of 90s must NOT override pending resume (120s playback).
	_ = a.seriesSkips.set(a.title.name, seriesSkipRule{Enabled: true, Opening: 90, Ending: 10})

	if !a.adFilter.hasPendingOrig || a.resumeAt != 0 {
		t.Fatalf("expected deferred pendingOrigResume=140s, got pending=(%v,%s) resumeAt=%s",
			a.adFilter.hasPendingOrig, a.adFilter.pendingOrigResume, a.resumeAt)
	}
	if a.playbackPosition() != 140*time.Second {
		t.Fatalf("playbackPosition() before plan ready = %s, want 140s", a.playbackPosition())
	}

	// Ready before plan arrives: must NOT write 0 to history or trigger opening skip.
	fake.setReady(true)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if len(a.history.entries) != 0 || len(fake.seekCalls()) != 0 {
		t.Fatalf("acted before AdPlan ready: history=%+v seeks=%v", a.history.entries, fake.seekCalls())
	}

	// Publish spec plan: 300s original, removed [0,15) and [135,150), playback 270s.
	tm := proxy.NewTimelineMap(300*time.Second, []proxy.RemovedRange{
		{Start: 0, End: 15 * time.Second, Score: 100, Reasons: []string{proxy.AdReasonStrongPath, proxy.AdReasonIntroShort}},
		{Start: 135 * time.Second, End: 150 * time.Second, Score: 100, Reasons: []string{proxy.AdReasonExplicitCue}},
	})
	plan := proxy.AdPlan{
		PlaybackID:       sessID,
		Status:           proxy.AdStatusFiltered,
		PolicyVersion:    opts.adPolicy.Version,
		OrigDuration:     300 * time.Second,
		PlaybackDuration: 270 * time.Second,
		Removed:          tm.Removed(),
		Timeline:         tm,
		SegmentCountOrig: 47,
		SegmentCountKept: 45,
		SeamCount:        1,
	}
	a.applyAdPlanIfCurrent(plan)

	// Next frame converts 140s -> 120s once and seeks player to 120s.
	tt.Frame()
	if seeks := fake.seekCalls(); len(seeks) != 1 || seeks[0] != 120*time.Second {
		t.Fatalf("seek calls = %v, want [2m0s]", seeks)
	}
	if a.adFilter.hasPendingOrig || a.adFilter.filteredOSDShown {
		t.Fatalf("expected pending cleared and filtered OSD waiting for seek settle")
	}
	// While seek hasn't cleared (first frame after seek issued), history must not record 0.
	if len(a.history.entries) != 0 {
		t.Fatalf("history recorded prematurely before seek settled: %+v", a.history.entries)
	}

	// Next frame settles seek after player reaches 120s, writes Original position
	// (150s) and Original duration (300s), and fires the filtered OSD exactly once.
	fake.setPos(120 * time.Second)
	tt.Frame()
	if !a.adFilter.filteredOSDShown || a.playerOSD.text != "已过滤 2 段广告（共 30 秒）" {
		t.Fatalf("filtered OSD = (%v, %q), want once '已过滤 2 段广告（共 30 秒）'", a.adFilter.filteredOSDShown, a.playerOSD.text)
	}
	if len(a.history.entries) != 1 {
		t.Fatalf("expected 1 history entry, got %d", len(a.history.entries))
	}
	he := a.history.entries[0]
	if he.Position != 150 || he.Duration != 300 {
		t.Fatalf("history coordinates = (pos=%.1f dur=%.1f), want Original (150, 300)", he.Position, he.Duration)
	}

	// Subsequent frame must not re-fire OSD.
	a.playerOSD = playerOSDState{}
	tt.Frame()
	if a.playerOSD.text != "" {
		t.Fatalf("filtered OSD fired more than once: %q", a.playerOSD.text)
	}

	// Tail completion check: resume at 296s on 300s orig resolves to 0 (no pseudo jump to last second).
	if got := a.resolveResumeTarget(296 * time.Second); got != 0 {
		t.Fatalf("resolveResumeTarget(296s) = %s, want 0", got)
	}
	// Zero start creates no pseudo resume.
	a.stageEpisodeResume(0)
	if a.resumeAt != 0 || a.adFilter.hasPendingOrig {
		t.Fatalf("zero start created pseudo resume: resumeAt=%s pending=%v", a.resumeAt, a.adFilter.hasPendingOrig)
	}

	// Opening skip and ending skip operate in Content coordinates (270s).
	fake.setPos(261 * time.Second) // 9s before 270s content end (within 10s ending skip)
	if !a.skipEndingReady(fake) {
		t.Fatal("skipEndingReady should trigger at 261s of 270s content duration")
	}
	a.recordEpisodeCompletion(fake)
	if a.history.entries[0].Position != 300 || a.history.entries[0].Duration != 300 {
		t.Fatalf("completion history = (%.1f/%.1f), want Original (300/300)", a.history.entries[0].Position, a.history.entries[0].Duration)
	}
}

func TestAdFilterToggleLifecycleOSDAndStatsOverlay(t *testing.T) {
	a, entry := newAdTestApp(t, false)
	var playlistHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ep1.m3u8" {
			playlistHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, specExamplePlaylist())
			return
		}
		_, _ = io.WriteString(w, "OK")
	}))
	defer srv.Close()

	var opened []string
	a.open = nil
	a.openMPV = nil
	p, err := proxy.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	a.proxy = p

	// 1. Turning global ON while playing does not alter current playlist and reports timing.
	cur := newAsyncAdFakePlayer(300*time.Second, true, true, true)
	a.adoptPlayer(cur)
	optsOff := a.episodeAdOptionsForEntry(entry)
	sessID, localURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          srv.URL + "/ep1.m3u8",
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     optsOff.adPolicy,
	})
	if !strings.Contains(localURL, "/u?sid=") {
		t.Fatalf("expected isolated /u?sid= session, got %q", localURL)
	}
	a.proxySession = sessID
	a.initAdPlaybackState(sessID, optsOff)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	opened = append(opened, localURL)

	a.toggleAdFilterGlobal(cur)
	if !a.preferences.AdFilter.Enabled {
		t.Fatal("global ad filter toggle did not persist enabled=true")
	}
	if a.playerOSD.text != "智能去广已开，下次打开生效" {
		t.Fatalf("unexpected OSD on enable: %q", a.playerOSD.text)
	}
	if a.adFilter.restore.active {
		t.Fatal("enabling global ad filter must not trigger reload")
	}

	// Turning global OFF when NOT filtered does NOT trigger reload.
	a.toggleAdFilterGlobal(cur)
	if a.preferences.AdFilter.Enabled || a.adFilter.restore.active || a.playerOSD.text != "智能去广已关" {
		t.Fatalf("disabling unfiltered play unexpected state: enabled=%v restoring=%v osd=%q",
			a.preferences.AdFilter.Enabled, a.adFilter.restore.active, a.playerOSD.text)
	}

	// 2. Open with global ON -> filters playlist, exposes stats overlay without URLs.
	a.preferences.AdFilter.Enabled = true
	optsOn := a.episodeAdOptionsForEntry(entry)
	fID, fURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          srv.URL + "/ep1.m3u8",
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     optsOn.adPolicy,
	})
	resp, err := http.Get(fURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	filteredPlayer := newAsyncAdFakePlayer(270*time.Second, true, true, true)
	a.adoptPlayer(filteredPlayer)
	a.proxySession = fID
	a.initAdPlaybackState(fID, optsOn)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	if !a.adFilter.plan.Filtered() {
		t.Fatalf("expected filtered plan, got %+v", a.adFilter.plan)
	}

	// Open stats overlay via I key and verify details without any URLs.
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Key(0, ui.KeyI)
	texts := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"智能去广", "已过滤 2 段", "00:00–00:15", "02:15–02:30", "强广告路径", "显式 CUE", "从此段回看", "恢复本集原版"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("stats overlay missing %q; got texts:\n%s", want, texts)
		}
	}
	if strings.Contains(texts, "http://") || strings.Contains(texts, "https://") || strings.Contains(texts, "ep1.m3u8") {
		t.Fatalf("stats overlay leaked URL: %s", texts)
	}

	// Re-enabling a previously disabled site only takes effect on next open.
	siteID := adFilterSiteID(entry)
	a.preferences.AdFilter.DisabledSites = []string{siteID}
	a.toggleAdFilterSiteDisabled(filteredPlayer)
	if a.preferences.AdFilter.isSiteDisabled(siteID) || a.playerOSD.text != "已解除本站禁用，下次打开生效" {
		t.Fatalf("site re-enable failed: disabled=%v osd=%q", a.preferences.AdFilter.DisabledSites, a.playerOSD.text)
	}
	// Verify preferences JSON never contains plaintext config URL.
	prefsBytes, err := os.ReadFile(a.preferencesPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(prefsBytes), "config-a.example.com") {
		t.Fatalf("preferences JSON leaked plaintext config URL: %s", prefsBytes)
	}
	var decoded playerPreferences
	if err := json.Unmarshal(prefsBytes, &decoded); err != nil {
		t.Fatal(err)
	}
	_ = opened
}

func TestAdRestoreSuccessReplayAndFailureRollback(t *testing.T) {
	a, entry := newAdTestApp(t, true)
	now := time.Unix(1_700_000_000, 0)
	a.adFilter.nowFn = func() time.Time { return now }

	var resolverCalls atomic.Int32
	a.title.session = &recoverySession{play: func(context.Context, string, catalog.Episode) (catalog.Playback, error) {
		resolverCalls.Add(1)
		return catalog.Playback{}, errors.New("resolver must not be called on restore")
	}}

	var plHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/entry.m3u8":
			http.Redirect(w, r, "/dir/real.m3u8", http.StatusFound)
		case "/dir/real.m3u8":
			plHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, specExamplePlaylist())
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer srv.Close()

	// Seed an initial filtered session.
	p, err := proxy.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	a.proxy = p
	opts := a.episodeAdOptionsForEntry(entry)
	oldID, oldURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          srv.URL + "/entry.m3u8",
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     opts.adPolicy,
	})
	resp, err := http.Get(oldURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	oldPlayer := newAsyncAdFakePlayer(270*time.Second, true, false, true) // paused!
	oldPlayer.setPos(120 * time.Second)                                   // maps to Original 150s
	a.adoptPlayer(oldPlayer)
	oldPlayer.SetRate(1.5)
	a.proxySession = oldID
	a.initAdPlaybackState(oldID, opts)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	a.lastPosition = 150 * time.Second
	_ = a.seriesSkips.set(a.title.name, seriesSkipRule{Enabled: true, Opening: 90})

	// 1. Failure mode A: missing snapshot, open error, ready error, timeout, then replay success.
	t.Run("missing_snapshot_then_open_error_ready_error_timeout_and_replay", func(t *testing.T) {
		tt := ui.NewTester(a.view, 1120, 760)
		// 0. Missing snapshot keeps old state and shows failure message.
		savedID := a.adFilter.playbackID
		a.adFilter.playbackID = "missing-snap"
		if a.beginAdRestore(150*time.Second, false, -1) {
			t.Fatal("expected failure when snapshot missing")
		}
		if a.player != oldPlayer || !a.adFilter.restoreFailed || a.adFilter.restoreErrMsg != "恢复失败，当前仍为过滤版" {
			t.Fatalf("missing snapshot did not preserve old player: err=%q", a.adFilter.restoreErrMsg)
		}
		a.adFilter.playbackID = savedID

		failOpen := true
		var newFake *asyncAdFakePlayer
		var lastOpenURL string
		setAdTestOpenHook(a, func(target string) (mediaPlayer, error) {
			lastOpenURL = target
			if failOpen {
				return nil, errors.New("player open failed")
			}
			return newFake, nil
		})

		// A. open error
		if a.beginAdRestore(150*time.Second, false, -1) {
			t.Fatal("expected beginAdRestore failure when openMediaURL errors")
		}
		if a.player != oldPlayer || !a.adFilter.plan.Filtered() || !a.adFilter.restoreFailed || a.adFilter.restoreErrMsg != "恢复失败，当前仍为过滤版" {
			t.Fatalf("open error did not keep old state: playerSame=%v filtered=%v err=%q",
				a.player == oldPlayer, a.adFilter.plan.Filtered(), a.adFilter.restoreErrMsg)
		}

		// B. Ready error (e.g. upstream 403/signature expired) rolls back and keeps old player.
		failOpen = false
		newFake = newAsyncAdFakePlayer(300*time.Second, false, true, false)
		if !a.retryAdRestore() {
			t.Fatal("retryAdRestore failed to start")
		}
		if a.player != oldPlayer || oldPlayer.isClosed() {
			t.Fatal("old player was destroyed before new player became ready")
		}
		newFake.setErr(errors.New("403 forbidden"))
		tt.Frame()
		if a.player != oldPlayer || !newFake.isClosed() || a.adFilter.restore.active || a.adFilter.restoreErrMsg != "恢复失败，当前仍为过滤版" {
			t.Fatalf("error rollback failed: playerSame=%v newClosed=%v active=%v err=%q",
				a.player == oldPlayer, newFake.isClosed(), a.adFilter.restore.active, a.adFilter.restoreErrMsg)
		}

		// C. Seek timeout rolls back and keeps old player.
		newFake = newAsyncAdFakePlayer(300*time.Second, true, true, false) // never moves to targetOrig
		if !a.retryAdRestore() {
			t.Fatal("retryAdRestore failed to start for seek timeout test")
		}
		tt.Frame() // issues Seek(150s)
		now = now.Add(adRestoreTimeout + time.Second)
		tt.Frame()
		if a.player != oldPlayer || !newFake.isClosed() || !a.adFilter.restoreFailed || a.adFilter.restoreErrMsg != "恢复失败，当前仍为过滤版" {
			t.Fatalf("timeout rollback failed: playerSame=%v newClosed=%v failed=%v err=%q",
				a.player == oldPlayer, newFake.isClosed(), a.adFilter.restoreFailed, a.adFilter.restoreErrMsg)
		}

		// D. Successful replay from second ad range [135,150): keeps paused + rate=1.5,
		// uses new sid, seeks to 135s, suppresses opening skip, and removes old session.
		plHitsBefore := plHits.Load()
		newFake = newAsyncAdFakePlayer(300*time.Second, false, true, true)
		if !a.beginAdRestore(135*time.Second, true, 1) {
			t.Fatal("replay beginAdRestore failed to start")
		}
		if strings.Contains(lastOpenURL, "sid="+oldID) || !strings.Contains(lastOpenURL, "sid=") {
			t.Fatalf("restore reused old sid: %q", lastOpenURL)
		}
		newFake.setReady(true)
		tt.Frame() // seeks to 135s, lands, commits!
		if a.player != newFake || !oldPlayer.isClosed() {
			t.Fatalf("restore did not adopt new player and close old player")
		}
		if a.adFilter.plan.Status != proxy.AdStatusRestored || !a.adFilter.plan.Timeline.IsIdentity() {
			t.Fatalf("restored plan invalid: %+v", a.adFilter.plan)
		}
		if newFake.Playing() {
			t.Fatal("restore did not preserve paused state")
		}
		if newFake.Rate() != 1.5 {
			t.Fatalf("restore rate = %v, want 1.5", newFake.Rate())
		}
		if seeks := newFake.seekCalls(); len(seeks) != 1 || seeks[0] != 135*time.Second {
			t.Fatalf("replay seek calls = %v, want [2m15s]", seeks)
		}
		if !a.adFilter.suppressOpeningSkip || !a.skipPlayback.openingHandled {
			t.Fatal("replay did not suppress automatic opening skip")
		}
		if _, oldStillExists := p.AdPlan(oldID); oldStillExists {
			t.Fatal("old proxy session was not removed after commit")
		}
		if resolverCalls.Load() != 0 {
			t.Fatalf("restore must not call site resolver, got %d calls", resolverCalls.Load())
		}
		if plHits.Load() != plHitsBefore {
			t.Fatalf("restore refetched upstream playlist: before=%d after=%d", plHitsBefore, plHits.Load())
		}
		// Verify restored playlist endpoint serves original segments with new sid.
		rBody, err := http.Get(lastOpenURL)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rBody.Body)
		rBody.Body.Close()
		if !strings.Contains(string(data), "%2Fads%2Fintro.ts") || strings.Contains(string(data), "sid="+oldID) {
			t.Fatalf("restored playlist did not serve original segments with new sid: %s", data)
		}
		// Ensure disabling site persists and disables next episode open even while global stays on.
		a.toggleAdFilterSiteDisabled(newFake)
		nextOpts := a.episodeAdOptionsForEntry(entry)
		if nextOpts.adPolicy.Enabled {
			t.Fatal("site disable did not override global enable on next open")
		}
	})
}

func TestAdFilterStalePlanIgnoredAndCleanupOnLeave(t *testing.T) {
	a, entry := newAdTestApp(t, true)
	p, err := proxy.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	a.proxy = p
	cur := newAsyncAdFakePlayer(270*time.Second, true, true, true)
	a.adoptPlayer(cur)
	opts := a.episodeAdOptionsForEntry(entry)
	a.initAdPlaybackState("sess-new", opts)

	// Late plan from an old session must be ignored.
	a.applyAdPlanIfCurrent(proxy.AdPlan{
		PlaybackID: "sess-old",
		Status:     proxy.AdStatusFiltered,
		Removed:    []proxy.RemovedRange{{Start: 0, End: 10 * time.Second}},
	})
	if a.adFilter.planReady {
		t.Fatal("stale OnAdPlan from old session overwrote active playback state")
	}

	// Stage a restore player and ensure leavePlayer closes it and clears state.
	staged := newAsyncAdFakePlayer(300*time.Second, false, true, false)
	a.adFilter.restore = adRestoreState{active: true, player: staged, newSessionID: "tmp-restore"}
	a.leavePlayer()
	if !staged.isClosed() || a.adFilter.active || a.adFilter.restore.active {
		t.Fatal("leavePlayer did not clean up pending ad restore state")
	}
}

func TestAdFilterNoAdsNoOSDRepeatedToggleAndFailoverIsolation(t *testing.T) {
	a, entry := newAdTestApp(t, true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/clean.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\na.ts\n#EXTINF:6.0,\nb.ts\n#EXT-X-ENDLIST\n")
		case "/ads.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, specExamplePlaylist())
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer srv.Close()

	p, err := proxy.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	a.proxy = p

	// (a) Enabled with no ads (AdStatusNoAds) never pops the filtered OSD.
	cleanPlayer := newAsyncAdFakePlayer(12*time.Second, true, true, true)
	a.adoptPlayer(cleanPlayer)
	cleanOpts := a.episodeAdOptionsForEntry(entry)
	cleanID, cleanURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          srv.URL + "/clean.m3u8",
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     cleanOpts.adPolicy,
	})
	resp, err := http.Get(cleanURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	a.proxySession = cleanID
	a.initAdPlaybackState(cleanID, cleanOpts)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	a.maybeShowAdFilteredOSD(cleanPlayer)
	if a.adFilter.plan.Status != proxy.AdStatusNoAds || a.adFilter.filteredOSDShown || a.playerOSD.text != "" {
		t.Fatalf("no-ads playlist unexpectedly popped OSD: status=%s shown=%v osd=%q",
			a.adFilter.plan.Status, a.adFilter.filteredOSDShown, a.playerOSD.text)
	}

	// (b) Filtered playback -> failover to backup line fails -> keeps Original position
	// and does not leak old AdPlan onto the new source.
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name: "备用线", Episodes: []catalog.Episode{{Name: "第1集", ID: "ep1-bak"}},
	})
	a.title.session = &recoverySession{play: func(_ context.Context, line string, _ catalog.Episode) (catalog.Playback, error) {
		if line == "备用线" {
			return catalog.Playback{}, errors.New("backup failed")
		}
		return catalog.Playback{URL: srv.URL + "/ads.m3u8"}, nil
	}}
	setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
		return newAsyncAdFakePlayer(270*time.Second, true, true, true), nil
	})
	opts := a.episodeAdOptionsForEntry(entry)
	fID, fURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          srv.URL + "/ads.m3u8",
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     opts.adPolicy,
	})
	r2, err := http.Get(fURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(r2.Body)
	r2.Body.Close()
	filteredPlayer := newAsyncAdFakePlayer(270*time.Second, true, true, true)
	filteredPlayer.setPos(120 * time.Second) // maps to Original 150s
	a.adoptPlayer(filteredPlayer)
	a.proxySession = fID
	a.initAdPlaybackState(fID, opts)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	a.lastPosition = 150 * time.Second
	if !a.adFilter.plan.Filtered() {
		t.Fatalf("expected filtered plan, got %+v", a.adFilter.plan)
	}
	// Trigger failover failure using current live player position (120s pb -> 150s orig).
	a.beginRouteWalk()
	a.hopOrFail("主线", a.title.detail.Sources[0].Episodes[0], a.currentOriginalPosition(filteredPlayer), errors.New("stream died"), errors.New("stream died"), false)
	if a.playFailure == nil || a.playFailure.at != 150*time.Second {
		t.Fatalf("failover failure lost Original position: failure=%+v", a.playFailure)
	}

	// Opening a new source via openEpisodeMediaForEntry creates a fresh playbackID
	// and never reuses the old filtered AdPlan.
	otherEntry := library.Entry{
		Site:   config.Site{Key: "siteB", Name: "另一站", Kind: config.KindJSON, API: "https://config-b.example.com/api"},
		Config: &config.Config{URL: "https://config-b.example.com/depot.json"},
	}
	oldPlanID := a.adFilter.playbackID
	if !a.openEpisodeMediaForEntry(catalog.Playback{URL: srv.URL + "/clean.m3u8"}, otherEntry) {
		t.Fatalf("openEpisodeMediaForEntry failed: %s", a.status)
	}
	if a.adFilter.playbackID == oldPlanID || a.adFilter.plan.Filtered() {
		t.Fatalf("new source reused old AdPlan: oldID=%s newID=%s plan=%+v", oldPlanID, a.adFilter.playbackID, a.adFilter.plan)
	}

	// (c) Repeated toggles: ON -> filtered -> OFF triggers restore -> ON -> next open re-filters.
	a.playFailure = nil
	a.preferences.AdFilter.Enabled = true
	optsC := a.episodeAdOptionsForEntry(entry)
	cID, cURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          srv.URL + "/ads.m3u8",
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     optsC.adPolicy,
	})
	rc, err := http.Get(cURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(rc.Body)
	rc.Body.Close()
	cPlayer := newAsyncAdFakePlayer(270*time.Second, true, true, true)
	cPlayer.setPos(120 * time.Second) // live position -> Original 150s
	a.adoptPlayer(cPlayer)
	a.proxySession = cID
	a.initAdPlaybackState(cID, optsC)
	a.playingSource, a.playingEpisode = "主线", "第1集"
	// Set lastPosition stale (10s) to confirm toggleAdFilterGlobal reads live player position (150s).
	a.lastPosition = 10 * time.Second

	setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
		return newAsyncAdFakePlayer(300*time.Second, true, true, true), nil
	})
	tt := ui.NewTester(a.view, 1120, 760)
	a.toggleAdFilterGlobal(cPlayer)
	if a.preferences.AdFilter.Enabled || !a.adFilter.restore.active || a.adFilter.restore.targetOrig != 150*time.Second {
		t.Fatalf("disable during filtered playback did not restore at live orig 150s: enabled=%v active=%v target=%s",
			a.preferences.AdFilter.Enabled, a.adFilter.restore.active, a.adFilter.restore.targetOrig)
	}
	tt.Frame() // commits restore
	if a.adFilter.plan.Status != proxy.AdStatusRestored {
		t.Fatalf("expected restored status, got %s", a.adFilter.plan.Status)
	}

	// Re-enable while restored: stays restored (no background change), next open filters again.
	a.toggleAdFilterGlobal(a.player)
	if !a.preferences.AdFilter.Enabled || a.adFilter.plan.Status != proxy.AdStatusRestored || a.adFilter.restore.active {
		t.Fatalf("re-enable changed active playback unexpectedly: enabled=%v status=%s restoring=%v",
			a.preferences.AdFilter.Enabled, a.adFilter.plan.Status, a.adFilter.restore.active)
	}
	if !a.openEpisodeMediaForEntry(catalog.Playback{URL: srv.URL + "/ads.m3u8"}, entry) {
		t.Fatalf("next open failed: %s", a.status)
	}
	nextID := a.adFilter.playbackID
	rn, err := http.Get(p.Base() + "/u?sid=" + nextID + "&url=" + strings.ReplaceAll(strings.ReplaceAll(srv.URL+"/ads.m3u8", ":", "%3A"), "/", "%2F"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(rn.Body)
	rn.Body.Close()
	a.syncAdPlanFromProxy()
	if !a.adFilter.plan.Filtered() {
		t.Fatalf("next open after re-enable did not re-filter: %+v", a.adFilter.plan)
	}
}

func build42sCuePlaylist() string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&b, "#EXTINF:2.000000,\nindex%d.ts\n", i)
	}
	b.WriteString("#EXT-X-CUE-OUT:6\n")
	for i := 6; i < 9; i++ {
		fmt.Fprintf(&b, "#EXTINF:2.000000,\nindex%d.ts\n", i)
	}
	b.WriteString("#EXT-X-CUE-IN\n")
	for i := 9; i < 21; i++ {
		fmt.Fprintf(&b, "#EXTINF:2.000000,\nindex%d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func seedFiltered42sSession(t *testing.T, a *app, entry library.Entry, playlistURL string, p *proxy.Proxy) (string, openPlaybackOptions) {
	t.Helper()
	opts := a.episodeAdOptionsForEntry(entry)
	id, localURL := p.RegisterWrapSessionWithConfig(proxy.SessionConfig{
		URL:          playlistURL,
		PlaybackKind: proxy.PlaybackKindEpisode,
		AdPolicy:     opts.adPolicy,
		OnAdPlan:     a.makeAdPlanCallback(),
	})
	resp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	return id, opts
}

func TestAdFilterNonHLSMP4ResumeAndPrefetchBypass(t *testing.T) {
	mp4Bytes := make([]byte, 2<<20)
	copy(mp4Bytes, []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/movie.mp4" {
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "movie.mp4", time.Time{}, bytes.NewReader(mp4Bytes))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	runCase := func(name string, usePrefetch bool) {
		t.Run(name, func(t *testing.T) {
			a, entry := newAdTestApp(t, true)
			var openedURL string
			fake := newAsyncAdFakePlayer(120*time.Second, true, true, false)
			setAdTestOpenHook(a, func(target string) (mediaPlayer, error) {
				openedURL = target
				return fake, nil
			})
			opts := a.episodeAdOptionsForEntry(entry)
			var ok bool
			if usePrefetch {
				ok = a.openPlaybackStreamWithOptions(catalog.Stream{
					URL:      srv.URL + "/movie.mp4",
					Filename: "movie.mp4",
					IsHLS:    false,
				}, false, opts)
			} else {
				ok = a.openPlaybackURLWithOptions(srv.URL+"/movie.mp4", nil, false, opts)
			}
			if !ok {
				t.Fatalf("open failed: %s", a.status)
			}
			a.playingSource, a.playingEpisode = "主线", "第1集"
			a.stageEpisodeResume(15 * time.Second)
			if !a.adFilter.hasPendingOrig || a.adFilter.planReady {
				t.Fatalf("expected deferred resume before media fetch: pending=%v ready=%v",
					a.adFilter.hasPendingOrig, a.adFilter.planReady)
			}

			// Simulate player fetching the MP4 via loopback proxy (Range probe for URL mode,
			// full GET for chunked prefetch mode).
			req, _ := http.NewRequest(http.MethodGet, openedURL, nil)
			if !usePrefetch {
				req.Header.Set("Range", "bytes=0-1")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()

			tt := ui.NewTester(a.view, 1120, 760)
			tt.Frame()
			if !a.adFilter.planReady || a.adFilter.plan.Status != proxy.AdStatusBypassed || a.adFilter.plan.BypassReason != proxy.BypassNotMediaPlaylist {
				t.Fatalf("expected non-HLS bypass plan ready, got ready=%v plan=%+v", a.adFilter.planReady, a.adFilter.plan)
			}
			if a.adFilter.hasPendingOrig {
				t.Fatal("hasPendingOrig remained true after non-HLS bypass")
			}
			if seeks := fake.seekCalls(); len(seeks) != 1 || seeks[0] != 15*time.Second {
				t.Fatalf("resume seek calls = %v, want [15s]", seeks)
			}
			fake.setPos(15 * time.Second)
			a.history.noted = time.Time{}
			tt.Frame()
			if len(a.history.entries) != 1 || a.history.entries[0].Position != 15 {
				t.Fatalf("expected history recorded at 15s, got %+v", a.history.entries)
			}
		})
	}
	runCase("wrap_range", false)
	runCase("stream_prefetch", true)
}

func TestAdFilterClockHealthThreeTimestampClasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pl.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, build42sCuePlaylist())
		case "/clean.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\na.ts\n#EXT-X-ENDLIST\n")
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer srv.Close()

	t.Run("fixture_duration_hole_and_seam_jump", func(t *testing.T) {
		// (a) Duration hole 42.005s vs 36s plan -> auto-restores targeting 19.982s (not 25.982s).
		a, entry := newAdTestApp(t, true)
		now := time.Unix(1_700_000_000, 0)
		a.adFilter.nowFn = func() time.Time { return now }
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		a.proxy = p
		id, opts := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		holePlayer := newAsyncAdFakePlayer(42005*time.Millisecond, true, true, true)
		holePlayer.setPos(19982 * time.Millisecond)
		a.adoptPlayer(holePlayer)
		a.proxySession = id
		a.initAdPlaybackState(id, opts)
		a.playingSource, a.playingEpisode = "主线", "第1集"

		var openCalls atomic.Int32
		restoredFake := newAsyncAdFakePlayer(42005*time.Millisecond, false, true, true)
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
			openCalls.Add(1)
			return restoredFake, nil
		})
		tt := ui.NewTester(a.view, 1120, 760)
		if !a.adFilter.restore.active || a.adFilter.restore.targetOrig != 19982*time.Millisecond {
			t.Fatalf("expected auto-restore at 19.982s, got active=%v target=%s", a.adFilter.restore.active, a.adFilter.restore.targetOrig)
		}
		if !a.preferences.AdFilter.Enabled || a.preferences.AdFilter.isSiteDisabled(adFilterSiteID(entry)) {
			t.Fatal("auto-fallback must not mutate global or site preferences")
		}
		restoredFake.setReady(true)
		tt.Frame()
		if a.adFilter.plan.Status != proxy.AdStatusRestored || a.player != restoredFake {
			t.Fatalf("auto-restore did not commit cleanly: status=%s", a.adFilter.plan.Status)
		}
		tt.Frame()
		if openCalls.Load() != 1 {
			t.Fatalf("unexpected reload loop after auto-restore: openCalls=%d", openCalls.Load())
		}

		// (b) Auto-restore fails (open error): no reload loop, coords stay 19.982s (never 25.982s),
		// and switching source clears clockHole.
		id2, opts2 := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		failPlayer := newAsyncAdFakePlayer(42005*time.Millisecond, true, true, true)
		failPlayer.setPos(19982 * time.Millisecond)
		a.adoptPlayer(failPlayer)
		a.proxySession = id2
		a.initAdPlaybackState(id2, opts2)
		a.playingSource, a.playingEpisode = "主线", "第1集"
		var failOpenCalls atomic.Int32
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
			failOpenCalls.Add(1)
			return nil, errors.New("open boom")
		})
		a.history.entries = nil
		a.history.noted = time.Time{}
		tt.Frame()
		if failOpenCalls.Load() != 1 || !a.adFilter.clockFallbackAttempted || !a.adFilter.clockHole {
			t.Fatalf("expected single failed auto-fallback with clockHole set: calls=%d attempted=%v hole=%v",
				failOpenCalls.Load(), a.adFilter.clockFallbackAttempted, a.adFilter.clockHole)
		}
		for range 3 {
			a.history.noted = time.Time{}
			tt.Frame()
		}
		if failOpenCalls.Load() != 1 {
			t.Fatalf("auto-fallback looped after failure: calls=%d", failOpenCalls.Load())
		}
		if got := a.currentOriginalPosition(failPlayer); got != 19982*time.Millisecond {
			t.Fatalf("currentOriginalPosition = %s, want 19.982s", got)
		}
		if got := a.playbackPosition(); got != 19982*time.Millisecond {
			t.Fatalf("playbackPosition = %s, want 19.982s", got)
		}
		a.history.noted = time.Time{}
		a.recordHistory(failPlayer, now)
		if len(a.history.entries) == 0 || a.history.entries[0].Position != 19.982 {
			t.Fatalf("history double-added deleted duration: %+v", a.history.entries)
		}
		otherEntry := library.Entry{
			Site:   config.Site{Key: "siteB", Name: "另一站", Kind: config.KindJSON, API: "https://config-b.example.com/api"},
			Config: &config.Config{URL: "https://config-b.example.com/depot.json"},
		}
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
			return newAsyncAdFakePlayer(2*time.Second, true, true, true), nil
		})
		if !a.openEpisodeMediaForEntry(catalog.Playback{URL: srv.URL + "/clean.m3u8"}, otherEntry) {
			t.Fatalf("source switch failed: %s", a.status)
		}
		if a.adFilter.clockHole || a.adFilter.clockFallbackAttempted {
			t.Fatalf("source switch leaked clockHole=%v attempted=%v", a.adFilter.clockHole, a.adFilter.clockFallbackAttempted)
		}

		// (c) Player reports 36s initially but jumps 11.815s -> 18.023s across seam.
		id3, opts3 := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		jumpPlayer := newAsyncAdFakePlayer(36*time.Second, true, true, true)
		jumpPlayer.setPos(10 * time.Second)
		a.adoptPlayer(jumpPlayer)
		a.proxySession = id3
		a.initAdPlaybackState(id3, opts3)
		a.playingSource, a.playingEpisode = "主线", "第1集"
		restoredJump := newAsyncAdFakePlayer(42*time.Second, false, true, true)
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
			return restoredJump, nil
		})
		tt.Frame()
		now = now.Add(1815 * time.Millisecond)
		jumpPlayer.setPos(11815 * time.Millisecond)
		tt.Frame()
		now = now.Add(200 * time.Millisecond)
		jumpPlayer.setPos(18023 * time.Millisecond)
		tt.Frame()
		if !a.adFilter.restore.active || a.adFilter.restore.targetOrig != 18023*time.Millisecond {
			t.Fatalf("seam forward jump targetOrig = %s (active=%v), want 18.023s",
				a.adFilter.restore.targetOrig, a.adFilter.restore.active)
		}
		restoredJump.setReady(true)
		tt.Frame()
		if a.adFilter.plan.Status != proxy.AdStatusRestored || a.lastPosition != 18023*time.Millisecond {
			t.Fatalf("seam forward jump commit invalid: status=%s lastPos=%s", a.adFilter.plan.Status, a.lastPosition)
		}
	})

	t.Run("inserted_continuous_keeps_filtered", func(t *testing.T) {
		a, entry := newAdTestApp(t, true)
		now := time.Unix(1_700_000_000, 0)
		a.adFilter.nowFn = func() time.Time { return now }
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		a.proxy = p
		id, opts := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		insPlayer := newAsyncAdFakePlayer(36014*time.Millisecond, true, true, true)
		insPlayer.setPos(10 * time.Second)
		a.adoptPlayer(insPlayer)
		a.proxySession = id
		a.initAdPlaybackState(id, opts)
		a.playingSource, a.playingEpisode = "主线", "第1集"
		var lastStaged *asyncAdFakePlayer
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
			lastStaged = newAsyncAdFakePlayer(42*time.Second, false, true, true)
			return lastStaged, nil
		})
		tt := ui.NewTester(a.view, 1120, 760)
		samples := []struct {
			dt  time.Duration
			pos time.Duration
		}{
			{0, 10 * time.Second},
			{1900 * time.Millisecond, 11900 * time.Millisecond},
			{180 * time.Millisecond, 12080 * time.Millisecond},
			{1902 * time.Millisecond, 13982 * time.Millisecond},
		}
		for _, s := range samples {
			now = now.Add(s.dt)
			insPlayer.setPos(s.pos)
			tt.Frame()
			if a.adFilter.restore.active || a.adFilter.clockHole || !a.adFilter.plan.Filtered() {
				t.Fatalf("inserted continuous stream falsely fell back at %s: restoring=%v hole=%v status=%s",
					s.pos, a.adFilter.restore.active, a.adFilter.clockHole, a.adFilter.plan.Status)
			}
		}
		a.history.noted = time.Time{}
		a.recordHistory(insPlayer, now)
		if len(a.history.entries) == 0 || a.history.entries[0].Position != 19.982 || a.history.entries[0].Duration != 42 {
			t.Fatalf("inserted history = %+v, want (19.982 / 42)", a.history.entries)
		}
		// Cross-seam seek to 20s stays filtered and maps to 26s Original.
		a.commitSeekTarget(insPlayer, 20*time.Second, 36014*time.Millisecond)
		now = now.Add(500 * time.Millisecond)
		tt.Frame()
		if a.adFilter.restore.active || a.adFilter.clockHole {
			t.Fatalf("inserted cross-seam seek falsely triggered fallback")
		}
		a.history.noted = time.Time{}
		a.recordHistory(insPlayer, now)
		if a.history.entries[0].Position != 26 || a.history.entries[0].Duration != 42 {
			t.Fatalf("inserted seek history = %+v, want (26 / 42)", a.history.entries[0])
		}
		if !a.beginAdRestore(a.currentOriginalPosition(insPlayer), false, -1) || a.adFilter.restore.targetOrig != 26*time.Second {
			t.Fatalf("manual restore target = %s, want 26s", a.adFilter.restore.targetOrig)
		}
	})

	t.Run("reset_stall_backward_jump_and_cross_seam_seek", func(t *testing.T) {
		a, entry := newAdTestApp(t, true)
		now := time.Unix(1_700_000_000, 0)
		a.adFilter.nowFn = func() time.Time { return now }
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		a.proxy = p
		tt := ui.NewTester(a.view, 1120, 760)
		var lastStaged *asyncAdFakePlayer
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) {
			lastStaged = newAsyncAdFakePlayer(42*time.Second, false, true, true)
			return lastStaged, nil
		})

		// (a) Buffering or paused at 11.982s for 5s must NOT trigger fallback.
		idA, optsA := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		rpA := newAsyncAdFakePlayer(36*time.Second, true, true, true)
		rpA.setPos(11982 * time.Millisecond)
		rpA.buffering = true
		a.adoptPlayer(rpA)
		a.proxySession = idA
		a.initAdPlaybackState(idA, optsA)
		a.playingSource, a.playingEpisode = "主线", "第1集"
		tt.Frame()
		now = now.Add(5 * time.Second)
		tt.Frame()
		if a.adFilter.restore.active {
			t.Fatal("buffering near seam falsely triggered stall fallback")
		}
		rpA.buffering = false
		rpA.Pause()
		tt.Frame()
		now = now.Add(5 * time.Second)
		tt.Frame()
		if a.adFilter.restore.active {
			t.Fatal("paused near seam falsely triggered stall fallback")
		}

		// (b) Playing & not buffering stalled at 11.982s >= 2.5s triggers auto-restore at 11.982s.
		rpA.Play()
		tt.Frame()
		now = now.Add(1 * time.Second)
		tt.Frame()
		if a.adFilter.restore.active {
			t.Fatal("stall fallback fired too early at 1s")
		}
		now = now.Add(1600 * time.Millisecond)
		tt.Frame()
		if !a.adFilter.restore.active || a.adFilter.restore.targetOrig != 11982*time.Millisecond {
			t.Fatalf("stall fallback = (active=%v target=%s), want (true, 11.982s)",
				a.adFilter.restore.active, a.adFilter.restore.targetOrig)
		}
		lastStaged.setReady(true)
		tt.Frame()
		if a.adFilter.plan.Status != proxy.AdStatusRestored || !a.preferences.AdFilter.Enabled {
			t.Fatalf("stall restore commit invalid: status=%s enabled=%v", a.adFilter.plan.Status, a.preferences.AdFilter.Enabled)
		}

		// (c) Backward PTS jump 11.982s -> 0.05s triggers auto-restore at 11.982s (not 0.05s).
		idC, optsC := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		rpC := newAsyncAdFakePlayer(36*time.Second, true, true, true)
		rpC.setPos(11982 * time.Millisecond)
		a.adoptPlayer(rpC)
		a.proxySession = idC
		a.initAdPlaybackState(idC, optsC)
		a.playingSource, a.playingEpisode = "主线", "第1集"
		tt.Frame()
		now = now.Add(200 * time.Millisecond)
		rpC.setPos(50 * time.Millisecond)
		tt.Frame()
		if !a.adFilter.restore.active || a.adFilter.restore.targetOrig != 11982*time.Millisecond {
			t.Fatalf("backward reset fallback = (active=%v target=%s), want (true, 11.982s)",
				a.adFilter.restore.active, a.adFilter.restore.targetOrig)
		}

		// (d) Cross-seam seek to 15s landing on reset clock 2.0s -> 2.8s restores targeting 21s Original.
		idD, optsD := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		rpD := newAsyncAdFakePlayer(36*time.Second, true, true, false)
		rpD.setPos(10 * time.Second)
		a.adoptPlayer(rpD)
		a.proxySession = idD
		a.initAdPlaybackState(idD, optsD)
		a.playingSource, a.playingEpisode = "主线", "第1集"
		tt.Frame()
		a.commitSeekTarget(rpD, 15*time.Second, 36*time.Second)
		rpD.setPos(2 * time.Second)
		tt.Frame()
		now = now.Add(1600 * time.Millisecond)
		rpD.setPos(2800 * time.Millisecond)
		tt.Frame()
		if !a.adFilter.restore.active || a.adFilter.restore.targetOrig != 21*time.Second {
			t.Fatalf("cross-seam reset seek fallback = (active=%v target=%s), want (true, 21s)",
				a.adFilter.restore.active, a.adFilter.restore.targetOrig)
		}
	})
}

func TestAdRestoreStagedViewRenderLifecycle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pl.m3u8" {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, build42sCuePlaylist())
			return
		}
		_, _ = io.WriteString(w, "OK")
	}))
	defer srv.Close()

	runMode := func(name string, fullScreen bool, muted bool) {
		t.Run(name, func(t *testing.T) {
			a, entry := newAdTestApp(t, true)
			now := time.Unix(1_700_000_000, 0)
			a.adFilter.nowFn = func() time.Time { return now }
			a.fullScreen = fullScreen
			a.muted = muted
			p, err := proxy.Start(nil)
			if err != nil {
				t.Fatal(err)
			}
			a.proxy = p
			id, opts := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
			oldPlayer := newAsyncAdFakePlayer(36*time.Second, true, false, true)
			oldPlayer.setPos(14 * time.Second) // maps to 20s Original
			a.adoptPlayer(oldPlayer)
			oldPlayer.SetRate(1.5)
			oldPlayer.SetVolume(0.7)
			a.proxySession = id
			a.initAdPlaybackState(id, opts)
			a.playingSource, a.playingEpisode = "主线", "第1集"

			staged := newAsyncAdFakePlayer(42*time.Second, false, true, true)
			staged.requireViewReady = true
			staged.readyAfterViews = 2
			setAdTestOpenHook(a, func(string) (mediaPlayer, error) { return staged, nil })

			if !a.beginAdRestore(20*time.Second, false, -1) {
				t.Fatal("beginAdRestore failed")
			}
			if !staged.muted {
				t.Fatal("staged player must stay muted while restoring")
			}
			if a.player != oldPlayer || oldPlayer.isClosed() {
				t.Fatal("old player must remain active until staged player is ready")
			}
			var appViewCalls atomic.Int32
			tt := ui.NewTester(func(c *ui.Context) {
				appViewCalls.Add(1)
				a.view(c)
			}, 1120, 760) // NewTester runs settle(): viewCalls=1 (still not ready)
			if !a.adFilter.restore.active || staged.viewCalls.Load() != 1 {
				t.Fatalf("after NewTester expected restore active and viewCalls=1, got active=%v calls=%d",
					a.adFilter.restore.active, staged.viewCalls.Load())
			}
			tt.Frame() // viewCalls=2 -> becomes ready inside renderStagedAdRestoreView
			tt.Frame() // stepAdRestore sees ready, seeks to 20s, commits!
			if a.adFilter.restore.active || a.player != staged || !oldPlayer.isClosed() {
				t.Fatalf("staged restore did not commit cleanly: active=%v same=%v oldClosed=%v",
					a.adFilter.restore.active, a.player == staged, oldPlayer.isClosed())
			}
			if staged.Playing() || staged.Rate() != 1.5 || staged.Volume() != 0.7 || staged.muted != muted {
				t.Fatalf("restored controls mismatch: playing=%v rate=%v vol=%v muted=%v (want false,1.5,0.7,%v)",
					staged.Playing(), staged.Rate(), staged.Volume(), staged.muted, muted)
			}
			if seeks := staged.seekCalls(); len(seeks) != 1 || seeks[0] != 20*time.Second {
				t.Fatalf("staged seeks = %v, want [20s]", seeks)
			}
			beforeApp := appViewCalls.Load()
			beforePlayer := staged.viewCalls.Load()
			tt.Frame()
			appDelta := appViewCalls.Load() - beforeApp
			playerDelta := staged.viewCalls.Load() - beforePlayer
			if appDelta <= 0 || playerDelta != appDelta {
				t.Fatalf("committed player rendered %d times across %d view frames, want exact 1:1", playerDelta, appDelta)
			}
		})
	}
	runMode("windowed_unmuted", false, false)
	runMode("fullscreen_muted", true, true)

	t.Run("timeout_rollback_and_leave_cancel_unmount_staged_view", func(t *testing.T) {
		a, entry := newAdTestApp(t, true)
		now := time.Unix(1_700_000_000, 0)
		a.adFilter.nowFn = func() time.Time { return now }
		p, err := proxy.Start(nil)
		if err != nil {
			t.Fatal(err)
		}
		a.proxy = p
		id, opts := seedFiltered42sSession(t, a, entry, srv.URL+"/pl.m3u8", p)
		oldPlayer := newAsyncAdFakePlayer(36*time.Second, true, true, true)
		oldPlayer.setPos(14 * time.Second)
		a.adoptPlayer(oldPlayer)
		a.proxySession = id
		a.initAdPlaybackState(id, opts)
		a.playingSource, a.playingEpisode = "主线", "第1集"

		neverReady := newAsyncAdFakePlayer(42*time.Second, false, true, false)
		neverReady.requireViewReady = true
		neverReady.readyAfterViews = 999
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) { return neverReady, nil })
		if !a.beginAdRestore(20*time.Second, false, -1) {
			t.Fatal("beginAdRestore failed")
		}
		tmpID := a.adFilter.restore.newSessionID
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		now = now.Add(adRestoreTimeout + time.Second)
		tt.Frame()
		if a.adFilter.restore.active || !neverReady.isClosed() || a.player != oldPlayer {
			t.Fatal("timeout rollback failed to close staged player and keep old player")
		}
		if _, exists := p.AdPlan(tmpID); exists {
			t.Fatal("timeout rollback did not remove staged proxy session")
		}
		callsAfterRollback := neverReady.viewCalls.Load()
		tt.Frame()
		if neverReady.viewCalls.Load() != callsAfterRollback {
			t.Fatal("rolled back staged player View kept being called")
		}

		// Cancel via leavePlayer unmounts staged view, closes player, removes session.
		staged2 := newAsyncAdFakePlayer(42*time.Second, false, true, false)
		staged2.requireViewReady = true
		staged2.readyAfterViews = 999
		setAdTestOpenHook(a, func(string) (mediaPlayer, error) { return staged2, nil })
		if !a.beginAdRestore(20*time.Second, false, -1) {
			t.Fatal("second beginAdRestore failed")
		}
		tmpID2 := a.adFilter.restore.newSessionID
		tt.Frame()
		if staged2.viewCalls.Load() < 1 {
			t.Fatalf("expected staged2 view called at least once, got %d", staged2.viewCalls.Load())
		}
		a.leavePlayer()
		if !staged2.isClosed() || a.adFilter.restore.active {
			t.Fatal("leavePlayer did not close staged player")
		}
		if _, exists := p.AdPlan(tmpID2); exists {
			t.Fatal("leavePlayer did not remove staged proxy session")
		}
		callsAfterLeave := staged2.viewCalls.Load()
		tt.Frame()
		if staged2.viewCalls.Load() != callsAfterLeave {
			t.Fatal("canceled staged player View kept being called after leavePlayer")
		}
	})
}

func buildTypicalStrongRepeatVOD() string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	b.WriteString("#EXTINF:5.68,\nhttps://vod.example.com/main/lead.ts\n")
	writeAd := func() {
		b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
		for i := range 6 {
			fmt.Fprintf(&b, "#EXTINF:2.94,\nhttps://vod.example.com/slot/chunk_%d.ts?t=abc&k=1\n", i)
		}
	}
	writeAd()
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	for i := range 539 {
		dur := "3.00"
		if i == 538 {
			dur = "3.04"
		}
		fmt.Fprintf(&b, "#EXTINF:%s,\nhttps://vod.example.com/main/seg_%04d.ts\n", dur, i)
	}
	writeAd()
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	for i := range 362 {
		dur := "3.00"
		if i == 361 {
			dur = "0.52"
		}
		fmt.Fprintf(&b, "#EXTINF:%s,\nhttps://vod.example.com/main/seg_%04d.ts\n", dur, 539+i)
	}
	writeAd()
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func TestAdFilterSingleVariantStrongRepeatEndToEndAndRestore(t *testing.T) {
	childPL := buildTypicalStrongRepeatVOD()
	var childHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-STREAM-INF:BANDWIDTH=1200000,CLOSED-CAPTIONS=NONE\nsub/child.m3u8\n")
		case "/sub/child.m3u8":
			childHits.Add(1)
			_, _ = io.WriteString(w, childPL)
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer srv.Close()

	// Use default preferences (AdFilter.Enabled defaults to true).
	prefsPath := filepath.Join(t.TempDir(), "preferences.json")
	cfg := &config.Config{URL: "https://config-sv.example.com/depot.json"}
	entry := library.Entry{
		Site:   config.Site{Key: "siteSV", Name: "单变体站", Kind: config.KindJSON, API: "https://config-sv.example.com/api"},
		Config: cfg,
		Line:   "线路一",
	}
	a := &app{
		preferences:     defaultPlayerPreferences(),
		preferencesPath: prefsPath,
		autoNext:        true,
	}
	a.title = &titlePage{
		name: "测试剧集",
		item: library.Item{Entry: entry, Video: catalog.Video{ID: "vidSV", Name: "测试剧集"}},
		detail: &catalog.Detail{
			Name:    "测试剧集",
			Sources: []catalog.Source{{Name: "主线", Episodes: []catalog.Episode{{Name: "第1集", ID: "ep1"}}}},
		},
		failed: map[string]string{},
	}
	defer a.close()
	if !a.preferences.AdFilter.Enabled {
		t.Fatal("defaultPlayerPreferences did not enable ad filter by default")
	}

	fake := newAsyncAdFakePlayer(2706240*time.Millisecond, true, true, false)
	var openedURL string
	setAdTestOpenHook(a, func(target string) (mediaPlayer, error) {
		openedURL = target
		return fake, nil
	})
	_ = a.seriesSkips.set(a.title.name, seriesSkipRule{Enabled: true, Opening: 90})

	opts := a.episodeAdOptionsForEntry(entry)
	if !a.openPlaybackURLWithOptions(srv.URL+"/master.m3u8", nil, false, opts) {
		t.Fatalf("openPlaybackURLWithOptions failed: %s", a.status)
	}
	a.playingSource, a.playingEpisode = "主线", "第1集"
	a.stageEpisodeResume(1650 * time.Second) // inside second ad [1640.36, 1658.00) -> 1622.72s playback

	// Master GET must NOT publish a bypass plan or flush pending resume.
	mr, err := http.Get(openedURL)
	if err != nil {
		t.Fatal(err)
	}
	mb, _ := io.ReadAll(mr.Body)
	mr.Body.Close()
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if a.adFilter.planReady || !a.adFilter.hasPendingOrig || len(fake.seekCalls()) != 0 {
		t.Fatalf("master GET prematurely resolved plan/resume: ready=%v pending=%v seeks=%v",
			a.adFilter.planReady, a.adFilter.hasPendingOrig, fake.seekCalls())
	}

	// Child GET filters all 3 strong-repeat ranges and delivers exact timeline.
	var childURL string
	for _, line := range strings.Split(string(mb), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			childURL = line
			break
		}
	}
	cr, err := http.Get(childURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(cr.Body)
	cr.Body.Close()

	tt.Frame()
	if seeks := fake.seekCalls(); len(seeks) != 1 || seeks[0] != 1622720*time.Millisecond {
		t.Fatalf("resume seek = %v, want [1622.72s]", seeks)
	}
	fake.setPos(1622720 * time.Millisecond)
	tt.Frame()
	if len(a.history.entries) != 1 || a.history.entries[0].Duration != 2759.16 {
		t.Fatalf("history = %+v, want Original duration 2759.16", a.history.entries)
	}

	// Stats overlay displays visible reason and all 3 ranges with 0 leaked URLs.
	tt.Key(0, ui.KeyI)
	texts := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"智能去广", "已过滤 3 段", "同集强重复插播", "00:05–00:23", "27:20–27:38", "45:41–45:59"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("stats overlay missing %q:\n%s", want, texts)
		}
	}
	if strings.Contains(texts, "http://") || strings.Contains(texts, "https://") || strings.Contains(texts, "child.m3u8") {
		t.Fatalf("stats overlay leaked URL:\n%s", texts)
	}

	// Toggle global OFF: persists {"enabled":false} and restores child original (920 segs, 0 extra hits).
	childHitsBefore := childHits.Load()
	restoredFake := newAsyncAdFakePlayer(2759160*time.Millisecond, true, true, true)
	var restoredURL string
	setAdTestOpenHook(a, func(target string) (mediaPlayer, error) {
		restoredURL = target
		return restoredFake, nil
	})
	a.toggleAdFilterGlobal(fake)
	tt.Frame()
	if a.preferences.AdFilter.Enabled || a.adFilter.plan.Status != proxy.AdStatusRestored {
		t.Fatalf("toggle off did not restore: enabled=%v status=%s", a.preferences.AdFilter.Enabled, a.adFilter.plan.Status)
	}
	if childHits.Load() != childHitsBefore {
		t.Fatalf("restore refetched child playlist: %d -> %d", childHitsBefore, childHits.Load())
	}
	saved, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"enabled": false`) && !strings.Contains(string(saved), `"enabled":false`) {
		t.Fatalf("global disable did not persist explicit false: %s", saved)
	}
	rr, err := http.Get(restoredURL)
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := io.ReadAll(rr.Body)
	rr.Body.Close()
	segCount := 0
	for _, line := range strings.Split(string(rb), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			segCount++
		}
	}
	if segCount != 920 {
		t.Fatalf("restored child segment count = %d, want 920", segCount)
	}

	// Re-enable global ON, then disable site -> site disable overrides default ON.
	a.preferences.AdFilter.Enabled = true
	a.toggleAdFilterSiteDisabled(restoredFake)
	nextOpts := a.episodeAdOptionsForEntry(entry)
	if nextOpts.adPolicy.Enabled {
		t.Fatal("site disable did not override default ON on next episode open")
	}

	// Replay from a removed range on a fresh filtered session suppresses opening skip.
	a.preferences.AdFilter.DisabledSites = nil
	replayOpts := a.episodeAdOptionsForEntry(entry)
	setAdTestOpenHook(a, func(target string) (mediaPlayer, error) {
		openedURL = target
		return newAsyncAdFakePlayer(2706240*time.Millisecond, true, true, true), nil
	})
	if !a.openPlaybackURLWithOptions(srv.URL+"/master.m3u8", nil, false, replayOpts) {
		t.Fatalf("reopen failed: %s", a.status)
	}
	mr2, _ := http.Get(openedURL)
	mb2, _ := io.ReadAll(mr2.Body)
	mr2.Body.Close()
	var childURL2 string
	for _, line := range strings.Split(string(mb2), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			childURL2 = line
			break
		}
	}
	cr2, _ := http.Get(childURL2)
	_, _ = io.ReadAll(cr2.Body)
	cr2.Body.Close()
	a.syncAdPlanFromProxy()
	setAdTestOpenHook(a, func(target string) (mediaPlayer, error) {
		return newAsyncAdFakePlayer(2759160*time.Millisecond, true, true, true), nil
	})
	if !a.beginAdRestore(5680*time.Millisecond, true, 0) {
		t.Fatal("replay beginAdRestore failed")
	}
	tt.Frame()
	if !a.adFilter.suppressOpeningSkip || !a.skipPlayback.openingHandled {
		t.Fatal("replay from removed range did not suppress opening skip")
	}
}
