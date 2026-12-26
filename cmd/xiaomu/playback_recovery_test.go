package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

func TestPlaybackWaitOnlyTimesOutContinuousWaiting(t *testing.T) {
	now := time.Now()
	for _, ready := range []bool{false, true} {
		var w playbackWait
		if w.check(now, ready, true, true, 0) != nil || w.check(now.Add(29*time.Second), ready, true, true, 0) != nil {
			t.Fatal("timed out before 30 seconds")
		}
		if w.check(now.Add(30*time.Second), ready, true, true, 0) == nil {
			t.Fatal("an indefinitely waiting player had no recovery")
		}
		// Progress, a pause, and successful playback each break the wait.
		if w.check(now.Add(31*time.Second), ready, true, true, time.Second) != nil {
			t.Fatal("progress did not reset the buffer timer")
		}
		if w.check(now.Add(time.Minute), ready, true, false, time.Second) != nil {
			t.Fatal("a deliberate pause was treated as a failure")
		}
		if w.check(now.Add(2*time.Minute), true, false, true, time.Second) != nil {
			t.Fatal("playing video was treated as a failure")
		}
	}
}

type stalledMediaPlayer struct {
	mediaPlayer
	ready     bool
	buffering bool
	position  time.Duration
}

func (p *stalledMediaPlayer) Ready() bool             { return p.ready }
func (p *stalledMediaPlayer) Buffering() bool         { return p.buffering }
func (*stalledMediaPlayer) Playing() bool             { return true }
func (p *stalledMediaPlayer) Position() time.Duration { return p.position }

func TestPlaybackWaitRoutesOnlyAutomaticStartupToBackup(t *testing.T) {
	for _, tc := range []struct {
		name            string
		automatic       bool
		started         bool
		disableFailover bool
		wantBackup      bool
	}{
		{name: "automatic startup", automatic: true, wantBackup: true},
		{name: "explicit line"},
		{name: "after playback started with failover disabled", automatic: true, started: true, disableFailover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newPlayerTestApp(t)
			a.preferences = defaultPlayerPreferences()
			a.preferences.DisableAutoFailover = tc.disableFailover
			a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
				Name: "备用", Episodes: []catalog.Episode{{Name: "02", ID: "backup"}},
			})
			var requests []string
			a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
				requests = append(requests, line+"/"+e.Name)
				return catalog.Playback{URL: "https://example.com/video.mp4"}, nil
			}}
			a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
			const at = 20 * time.Second
			episode := a.title.detail.Sources[0].Episodes[1]
			if tc.automatic {
				a.playEpisodeWalking("线路", episode, at)
			} else {
				a.playEpisodeAt("线路", episode, at)
			}
			if len(requests) != 1 || requests[0] != "线路/第2集" || a.player == nil || a.playFailure != nil {
				t.Fatalf("primary failed to open: requests=%v player=%v failure=%v", requests, a.player, a.playFailure)
			}
			player := &stalledMediaPlayer{mediaPlayer: a.player, ready: tc.started}
			a.player = player
			tt := ui.NewTester(func(c *ui.Context) { a.checkPlayback(c, a.player) }, 720, 480)
			if tc.started {
				if !a.playbackStarted {
					t.Fatal("initial playing frame was not observed")
				}
				player.buffering = true
				tt.Frame()
			}
			tt.Advance(playbackWaitLimit)
			if tc.wantBackup {
				if len(requests) != 2 || requests[1] != "备用/02" || a.player == player || a.playingSource != "备用" || a.playingEpisode != "02" || a.playbackPosition() != at || a.playFailure != nil {
					t.Fatalf("startup did not resume on backup: requests=%v line=%q episode=%q position=%s failure=%v",
						requests, a.playingSource, a.playingEpisode, a.playbackPosition(), a.playFailure)
				}
			} else if len(requests) != 1 || a.player != player || a.playFailure == nil || a.playFailure.at != at {
				t.Fatalf("wait changed an explicit or already playing line: requests=%v line=%q failure=%+v",
					requests, a.playingSource, a.playFailure)
			}
		})
	}
}

func TestSavedPlaybackStartupUsesRemainingAutomaticBudget(t *testing.T) {
	a := newPlayerTestApp(t)
	title := a.title
	title.detail.Sources = append(title.detail.Sources, catalog.Source{
		Name: "备用", Episodes: []catalog.Episode{{Name: "02", ID: "backup"}},
	})
	title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		t.Errorf("target %s/%s was resolved after the aggregate deadline", line, e.Name)
		return catalog.Playback{}, errors.New("测试线路故障")
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	const at = 20 * time.Second
	const remaining = 11 * time.Second
	deadline := time.Now().Add(remaining)
	episode := title.detail.Sources[0].Episodes[1]
	a.savedEpisodeResult(title, catalog.Playback{URL: "https://example.com/video.mp4"}, episode, at, deadline).apply()
	if a.player == nil || a.playFailure != nil {
		t.Fatalf("saved episode did not open: player=%v failure=%v", a.player, a.playFailure)
	}
	a.player = &stalledMediaPlayer{mediaPlayer: a.player}
	tt := ui.NewTester(func(c *ui.Context) { a.checkPlayback(c, a.player) }, 720, 480)
	tt.Advance(remaining - time.Second)
	if a.playFailure != nil {
		t.Fatalf("saved episode timed out early: %v", a.playFailure.err)
	}
	tt.Advance(2 * time.Second)
	failure := a.playFailure
	if failure == nil || !errors.Is(failure.err, errRouteWalkTimeout) || failure.episode != episode || failure.at != at || a.routeWalk.on {
		t.Fatalf("remaining budget did not end saved playback with the original target: failure=%+v automatic=%v", failure, a.routeWalk.on)
	}
}

type recoverySession struct {
	source.Session
	play func(context.Context, string, catalog.Episode) (catalog.Playback, error)
}

func (s *recoverySession) Play(ctx context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
	return s.play(ctx, line, e)
}
func (*recoverySession) Close() {}

func TestFailedEpisodeCanRetryOrSwitchLineBeforePlayerOpens(t *testing.T) {
	a := newPlayerTestApp(t)
	a.player.Close()
	a.player = nil
	a.playingEpisode, a.playingSource = "", ""
	a.nav = []routeKind{routeHome, routeDetail}
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{Name: "备用", Episodes: []catalog.Episode{
		{Name: "01", ID: "https://example.com/one.mp4"},
		{Name: "02", ID: "https://example.com/two.mp4"},
	}})
	var requests []string
	a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		requests = append(requests, line+"/"+e.Name)
		if line == "线路" {
			return catalog.Playback{}, errors.New("测试解析失败")
		}
		return catalog.Playback{URL: e.ID}, nil
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	a.playEpisodeAt("线路", a.title.detail.Sources[0].Episodes[1], 20*time.Second)
	tt := ui.NewTester(a.view, 1120, 760)
	if a.playFailure == nil || !tt.HasText("解析分集失败：测试解析失败") {
		t.Fatalf("failed request missing from detail: %v", tt.Texts())
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[1] != "线路/第2集" {
		t.Fatalf("retried wrong episode: %v", requests)
	}
	if err := tt.Click("换下一条线路"); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 3 || requests[2] != "备用/02" || a.playFailure != nil || a.player == nil {
		t.Fatalf("did not switch to matching episode: %v failure=%v", requests, a.playFailure)
	}
	if a.playbackPosition() < 20*time.Second {
		t.Fatalf("lost resume position: %s", a.playbackPosition())
	}
}

func TestOpenFailureKeepsRecoveryTargetAndUnappliedResumePosition(t *testing.T) {
	a := newPlayerTestApp(t)
	a.resumeAt, a.lastPosition = 35*time.Second, 0
	a.title.session = &recoverySession{play: func(_ context.Context, _ string, e catalog.Episode) (catalog.Playback, error) {
		return catalog.Playback{URL: "https://example.com/video.mp4"}, nil
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return nil, errors.New("测试解码失败") }
	a.retryEpisode()
	if a.playFailure == nil || a.playFailure.at != 35*time.Second || a.playFailure.episode.Name != "第1集" {
		t.Fatalf("lost failed target: %+v", a.playFailure)
	}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	a.retryEpisode()
	if a.playFailure != nil || a.resumeAt != 35*time.Second || a.player == nil {
		t.Fatal("a successful retry did not restore the pending seek")
	}
}

func TestEpisodeRetryRefreshesExpiredCMSURL(t *testing.T) {
	var detailReads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			if r.URL.Query().Get("ids") != "7" {
				t.Errorf("requested wrong title: %s", r.URL.RawQuery)
			}
			if detailReads.Add(1) == 1 {
				fmt.Fprint(w, `{"list":[{"vod_name":"示例片","vod_play_from":"线路","vod_play_url":"第15集$/expired.m3u8"}]}`)
				return
			}
			fmt.Fprint(w, `{"list":[{"vod_name":"示例片","vod_play_from":"备用$$$线路","vod_play_url":"第15集$/other.m3u8$$$第16集$/wrong.m3u8#15$/fresh.m3u8"}]}`)
		case "/fresh.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:4,\nsegment.ts\n#EXT-X-ENDLIST\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	item := library.Item{
		Entry: library.Entry{Site: config.Site{Kind: config.KindJSON, API: upstream.URL + "/api"}},
		Video: catalog.Video{ID: "7", Name: "示例片"},
	}
	session, detail, err := openItem(t.Context(), item, "")
	if err != nil {
		t.Fatal(err)
	}
	a := &app{nav: []routeKind{routeHome, routeDetail}, title: &titlePage{name: "示例片", item: item, session: session, detail: &detail}}
	defer a.close()
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		resp, err := http.Get(raw)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, errors.New(resp.Status)
		}
		return ui.NewVideoPlayer(&timedVideo{})
	}
	at := 25 * time.Second
	a.playEpisodeAt("线路", detail.Sources[0].Episodes[0], at)
	tt := ui.NewTester(a.view, 1120, 760)
	if a.playFailure == nil || !tt.HasText("无法打开：404 Not Found") {
		t.Fatalf("expected an expired playback address: %v", tt.Texts())
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if detailReads.Load() != 2 || a.playFailure != nil || a.player == nil {
		t.Fatalf("retry did not open a refreshed address: detail reads=%d failure=%+v", detailReads.Load(), a.playFailure)
	}
	line, episode, ok := a.currentEpisode()
	if !ok || line != 1 || a.title.detail.Sources[line].Episodes[episode].Name != "15" || a.playbackPosition() < at {
		t.Fatalf("retry lost the current episode or progress: line=%d episode=%d position=%s", line, episode, a.playbackPosition())
	}
}

func TestCanceledEpisodeCannotRestoreFailureAfterLeaving(t *testing.T) {
	a := newPlayerTestApp(t)
	finished := make(chan func(), 1)
	a.dispatch = func(f func()) { finished <- f }
	a.title.session = &recoverySession{play: func(ctx context.Context, _ string, _ catalog.Episode) (catalog.Playback, error) {
		<-ctx.Done()
		return catalog.Playback{}, ctx.Err()
	}}
	a.playEpisode("线路", a.title.detail.Sources[0].Episodes[0])
	a.leavePlayer()
	select {
	case finish := <-finished:
		finish()
	case <-time.After(time.Second):
		t.Fatal("canceled playback did not finish")
	}
	if a.player != nil || a.playFailure != nil || a.title != nil {
		t.Fatal("a canceled request returned to the player")
	}
}

func TestLinePanelRecoversRequestedEpisodeInsteadOfPreviousVideo(t *testing.T) {
	a := newPlayerTestApp(t)
	a.panelOpen = true
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{Name: "备用", Episodes: []catalog.Episode{
		{Name: "01", ID: "https://example.com/one.mp4"},
		{Name: "02", ID: "https://example.com/two.mp4"},
	}})
	a.playFailure = &episodeFailure{line: "线路", episode: a.title.detail.Sources[0].Episodes[1], at: 25 * time.Second, err: errors.New("测试失败")}
	requested := ""
	a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		requested = line + "/" + e.Name
		return catalog.Playback{URL: e.ID}, nil
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("备用"); err != nil {
		t.Fatal(err)
	}
	if requested != "备用/02" || a.playbackPosition() < 25*time.Second || a.playFailure != nil {
		t.Fatalf("panel played %q at %s, failure=%v", requested, a.playbackPosition(), a.playFailure)
	}
}

func TestMidPlaybackStallRefreshesThenCountsDownAndSwitches(t *testing.T) {
	a := newPlayerTestApp(t)
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
	})
	var requests []string
	var refreshShouldFail bool
	a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		requests = append(requests, line+"/"+e.Name)
		if line == "线路" && refreshShouldFail {
			return catalog.Playback{}, errors.New("刷新仍失效")
		}
		return catalog.Playback{URL: "https://example.com/video.mp4"}, nil
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	a.playbackStarted = true
	a.lastPosition = 42 * time.Second
	stalled := &stalledMediaPlayer{mediaPlayer: a.player, ready: true, buffering: true, position: 42 * time.Second}
	a.player = stalled
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()

	// Step 1: 30s stall triggers silent in-place refresh first (stays on same line).
	tt.Advance(playbackWaitLimit)
	tt.Frame()
	if len(requests) != 1 || requests[0] != "线路/第1集" || a.playingSource != "线路" || a.midRecovery.countdownActive {
		t.Fatalf("first stall did not silently refresh: requests=%v source=%s countdown=%v", requests, a.playingSource, a.midRecovery.countdownActive)
	}
	if a.playbackPosition() != 42*time.Second {
		t.Fatalf("refresh lost position: %s", a.playbackPosition())
	}

	// Step 2: if refresh fails and stalls again, switch after 5s countdown on a fresh episode.
	b := newPlayerTestApp(t)
	b.title.detail.Sources = append(b.title.detail.Sources, catalog.Source{
		Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
	})
	requests = nil
	refreshShouldFail = true
	b.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		requests = append(requests, line+"/"+e.Name)
		if line == "线路" && refreshShouldFail {
			return catalog.Playback{}, errors.New("刷新仍失效")
		}
		return catalog.Playback{URL: e.ID}, nil
	}}
	b.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	b.playbackStarted = true
	b.lastPosition = 55 * time.Second
	b.player = &stalledMediaPlayer{mediaPlayer: b.player, ready: true, buffering: true, position: 55 * time.Second}
	btt := ui.NewTester(b.view, 1120, 760)
	btt.Frame()
	btt.Advance(playbackWaitLimit)
	btt.Frame()
	if !b.midRecovery.countdownActive || !btt.HasText("立即切换") || !btt.HasText("取消") {
		t.Fatalf("failed refresh did not show countdown pill: countdown=%v texts=%v", b.midRecovery.countdownActive, btt.Texts())
	}
	btt.Advance(midFailoverCountdown)
	btt.Frame()
	if b.playingSource != "备用线" || b.playingEpisode != "01" || b.playbackPosition() != 55*time.Second || b.playFailure != nil {
		t.Fatalf("countdown did not switch to backup with position: source=%s ep=%s pos=%s failure=%v", b.playingSource, b.playingEpisode, b.playbackPosition(), b.playFailure)
	}
	btt.Frame()
	if !btt.HasText("撤回原源") {
		t.Fatalf("post-switch undo pill missing: %v", btt.Texts())
	}
}

func TestMidPlaybackCountdownCancelImmediateAndSelfRecovery(t *testing.T) {
	newMidApp := func(t *testing.T) (*app, *stalledMediaPlayer, *[]string) {
		t.Helper()
		a := newPlayerTestApp(t)
		a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
			Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
		})
		var requests []string
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			requests = append(requests, line+"/"+e.Name)
			if line == "线路" {
				return catalog.Playback{}, errors.New("刷新失败")
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
		a.playbackStarted = true
		a.lastPosition = 30 * time.Second
		sp := &stalledMediaPlayer{mediaPlayer: a.player, ready: true, buffering: true}
		a.player = sp
		return a, sp, &requests
	}

	t.Run("cancel suppresses further auto failover", func(t *testing.T) {
		a, _, _ := newMidApp(t)
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive {
			t.Fatal("countdown did not start")
		}
		if err := tt.Click("取消自动换源"); err != nil {
			t.Fatal(err)
		}
		if a.midRecovery.countdownActive || !a.midRecovery.suppressed || a.playFailure == nil {
			t.Fatalf("cancel mismatch: countdown=%v suppressed=%v failure=%v", a.midRecovery.countdownActive, a.midRecovery.suppressed, a.playFailure)
		}
	})

	t.Run("immediate switch runs before countdown ends", func(t *testing.T) {
		a, _, requests := newMidApp(t)
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if err := tt.Click("立即切换备用源"); err != nil {
			t.Fatal(err)
		}
		if a.playingSource != "备用线" || len(*requests) != 2 {
			t.Fatalf("immediate switch mismatch: source=%s requests=%v", a.playingSource, *requests)
		}
	})

	t.Run("self recovery cancels countdown", func(t *testing.T) {
		a := newPlayerTestApp(t)
		a.player.Close()
		primary := &pausableStreamPlayer{
			unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, pos: 30 * time.Second, dur: 10 * time.Minute},
			ready:                  true,
		}
		a.player = primary
		a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
			Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
		})
		var backupOpens int
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			if line == "线路" {
				return catalog.Playback{}, errors.New("刷新失败")
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) {
			backupOpens++
			return &pausableStreamPlayer{
				unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
				ready:                  true,
			}, nil
		}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		primary.buffering = true
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive || !primary.Playing() {
			t.Fatalf("countdown did not start with active player: active=%v playing=%v", a.midRecovery.countdownActive, primary.Playing())
		}
		tt.Advance(2 * time.Second)
		primary.restoreStream(time.Second)
		tt.Frame()
		if a.midRecovery.countdownActive || a.playerOSD.text != "播放已恢复" || backupOpens != 0 {
			t.Fatalf("self recovery did not cancel countdown: active=%v osd=%q backupOpens=%d", a.midRecovery.countdownActive, a.playerOSD.text, backupOpens)
		}
	})
}

type pausableStreamPlayer struct {
	unknownSizeMediaPlayer
	ready      bool
	buffering  bool
	seekCalls  []time.Duration
	pauseCalls int
	closed     bool
}

func (p *pausableStreamPlayer) Ready() bool     { return p.ready }
func (p *pausableStreamPlayer) Buffering() bool { return p.buffering }
func (p *pausableStreamPlayer) Pause() {
	p.pauseCalls++
	p.unknownSizeMediaPlayer.Pause()
}
func (p *pausableStreamPlayer) Seek(d time.Duration) {
	p.seekCalls = append(p.seekCalls, d)
	p.unknownSizeMediaPlayer.Seek(d)
}
func (p *pausableStreamPlayer) Close() { p.closed = true }

// restoreStream mimics an upstream stream resuming delivery: position advances
// only if the player was not paused, stays ready, and has no error.
func (p *pausableStreamPlayer) restoreStream(advance time.Duration) {
	p.buffering = false
	if p.playing && p.ready && p.err == nil {
		p.pos += advance
	}
}

func TestMidPlaybackFullFlowWithPausablePlayer(t *testing.T) {
	newFlowApp := func(t *testing.T, startPos time.Duration, sources ...catalog.Source) (*app, *pausableStreamPlayer) {
		t.Helper()
		a := newPlayerTestApp(t)
		a.player.Close()
		primary := &pausableStreamPlayer{
			unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, pos: startPos, dur: 10 * time.Minute},
			ready:                  true,
		}
		a.player = primary
		a.title.detail.Sources = append(a.title.detail.Sources, sources...)
		return a, primary
	}

	t.Run("refresh fails and stream recovers at second 2", func(t *testing.T) {
		a, primary := newFlowApp(t, 42*time.Second, catalog.Source{
			Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
		})
		var requests []string
		var backupOpens int
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			requests = append(requests, line+"/"+e.Name)
			if line == "线路" {
				return catalog.Playback{}, errors.New("刷新失败")
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) {
			backupOpens++
			return &pausableStreamPlayer{
				unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
				ready:                  true,
			}, nil
		}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		if !a.playbackStarted {
			t.Fatal("primary playback did not start")
		}

		primary.buffering = true
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive || !tt.HasText("立即切换") || !primary.Playing() || backupOpens != 0 {
			t.Fatalf("expected active countdown without pausing primary: active=%v hasBtn=%v playing=%v backupOpens=%d pauseCalls=%d",
				a.midRecovery.countdownActive, tt.HasText("立即切换"), primary.Playing(), backupOpens, primary.pauseCalls)
		}

		tt.Advance(2 * time.Second)
		if !a.midRecovery.countdownActive || backupOpens != 0 {
			t.Fatalf("countdown ended too early: active=%v backupOpens=%d", a.midRecovery.countdownActive, backupOpens)
		}

		primary.restoreStream(time.Second)
		tt.Frame()
		if a.midRecovery.countdownActive || tt.HasText("立即切换") || a.playerOSD.text != "播放已恢复" || a.status != "" || a.player != primary {
			t.Fatalf("recovery at 2s did not clear countdown cleanly: active=%v hasBtn=%v osd=%q status=%q samePlayer=%v",
				a.midRecovery.countdownActive, tt.HasText("立即切换"), a.playerOSD.text, a.status, a.player == primary)
		}

		tt.Advance(midFailoverCountdown)
		tt.Frame()
		if a.player != primary || a.playingSource != "线路" || len(requests) != 1 || backupOpens != 0 || a.playFailure != nil {
			t.Fatalf("recovered stream still switched later: samePlayer=%v source=%q requests=%v backupOpens=%d failure=%v",
				a.player == primary, a.playingSource, requests, backupOpens, a.playFailure)
		}
	})

	t.Run("refresh succeeds then stalls recover at second 2 twice", func(t *testing.T) {
		a, primary := newFlowApp(t, 42*time.Second, catalog.Source{
			Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
		})
		var requests []string
		var refreshed *pausableStreamPlayer
		var backupOpens int
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			requests = append(requests, line+"/"+e.Name)
			if line == "线路" {
				return catalog.Playback{URL: "https://example.com/refreshed.mp4"}, nil
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) {
			if refreshed == nil {
				refreshed = &pausableStreamPlayer{
					unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
					ready:                  true,
					buffering:              true,
				}
				return refreshed, nil
			}
			backupOpens++
			return &pausableStreamPlayer{
				unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
				ready:                  true,
			}, nil
		}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		primary.buffering = true
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if refreshed == nil || a.player != refreshed || len(requests) != 1 || backupOpens != 0 {
			t.Fatalf("first stall did not open refreshed player: refreshed=%v requests=%v backupOpens=%d", refreshed != nil, requests, backupOpens)
		}

		// Refreshed player stalls before playbackStarted -> enters countdown without pausing.
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive || !refreshed.Playing() || backupOpens != 0 {
			t.Fatalf("refreshed stall did not keep player running during countdown: active=%v playing=%v backupOpens=%d pauseCalls=%d",
				a.midRecovery.countdownActive, refreshed.Playing(), backupOpens, refreshed.pauseCalls)
		}

		tt.Advance(2 * time.Second)
		refreshed.restoreStream(time.Second)
		tt.Frame()
		if a.midRecovery.countdownActive || a.playerOSD.text != "播放已恢复" || a.status != "" {
			t.Fatalf("refreshed player recovery failed: active=%v osd=%q status=%q", a.midRecovery.countdownActive, a.playerOSD.text, a.status)
		}
		tt.Advance(midFailoverCountdown)
		tt.Frame()
		if backupOpens != 0 || a.player != refreshed || a.playFailure != nil {
			t.Fatalf("backup opened after refreshed recovery: backupOpens=%d samePlayer=%v failure=%v", backupOpens, a.player == refreshed, a.playFailure)
		}

		// Second stall on already-refreshed route -> enters direct countdown with no second refresh.
		refreshed.pos = 60 * time.Second
		tt.Frame()
		refreshed.buffering = true
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive || len(requests) != 1 || !refreshed.Playing() || backupOpens != 0 {
			t.Fatalf("second stall did not enter direct countdown: active=%v requests=%v playing=%v backupOpens=%d",
				a.midRecovery.countdownActive, requests, refreshed.Playing(), backupOpens)
		}
		tt.Advance(2 * time.Second)
		refreshed.restoreStream(time.Second)
		tt.Frame()
		if a.midRecovery.countdownActive || a.playerOSD.text != "播放已恢复" {
			t.Fatalf("direct countdown recovery failed: active=%v osd=%q", a.midRecovery.countdownActive, a.playerOSD.text)
		}
		tt.Advance(midFailoverCountdown)
		tt.Frame()
		if backupOpens != 0 || a.player != refreshed || len(requests) != 1 || a.playFailure != nil {
			t.Fatalf("backup opened after direct countdown recovery: backupOpens=%d requests=%v failure=%v", backupOpens, requests, a.playFailure)
		}
	})

	t.Run("permanent stall switches once and resumes original progress", func(t *testing.T) {
		a, primary := newFlowApp(t, 55*time.Second,
			catalog.Source{Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup1.mp4"}}},
			catalog.Source{Name: "备用线2", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup2.mp4"}}},
		)
		var requests []string
		var backup *pausableStreamPlayer
		var backupOpens int
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			requests = append(requests, line+"/"+e.Name)
			if line == "线路" {
				return catalog.Playback{}, errors.New("刷新失败")
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) {
			backupOpens++
			backup = &pausableStreamPlayer{
				unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
				ready:                  true,
			}
			return backup, nil
		}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		primary.buffering = true
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive || !primary.Playing() {
			t.Fatalf("countdown did not start: active=%v playing=%v", a.midRecovery.countdownActive, primary.Playing())
		}

		tt.Advance(2 * time.Second)
		if !a.midRecovery.countdownActive || backupOpens != 0 {
			t.Fatalf("switched before countdown finished: active=%v backupOpens=%d", a.midRecovery.countdownActive, backupOpens)
		}

		tt.Advance(midFailoverCountdown - 2*time.Second)
		tt.Frame()
		if a.playingSource != "备用线" || a.playingEpisode != "01" || a.playFailure != nil ||
			!primary.closed || a.player != backup || backupOpens != 1 || a.midRecovery.autoSwitchCount != 1 {
			t.Fatalf("failover mismatch: source=%q ep=%q failure=%v primaryClosed=%v backupOpens=%d autoSwitch=%d requests=%v",
				a.playingSource, a.playingEpisode, a.playFailure, primary.closed, backupOpens, a.midRecovery.autoSwitchCount, requests)
		}
		if !slices.Equal(requests, []string{"线路/第1集", "备用线/01"}) {
			t.Fatalf("requests = %v, want [线路/第1集 备用线/01]", requests)
		}
		if !slices.Contains(backup.seekCalls, 55*time.Second) || backup.Position() != 55*time.Second || a.playbackPosition() != 55*time.Second {
			t.Fatalf("backup did not resume from 55s: seekCalls=%v pos=%s appPos=%s", backup.seekCalls, backup.Position(), a.playbackPosition())
		}

		tt.Advance(10 * time.Second)
		tt.Frame()
		if a.playingSource != "备用线" || backupOpens != 1 || a.midRecovery.autoSwitchCount != 1 || slices.Contains(requests, "备用线2/01") {
			t.Fatalf("switched more than once: source=%q backupOpens=%d autoSwitch=%d requests=%v",
				a.playingSource, backupOpens, a.midRecovery.autoSwitchCount, requests)
		}
	})

	t.Run("refresh then stall after 65s keeps backup walk budget on ui clock", func(t *testing.T) {
		a, primary := newFlowApp(t, 55*time.Second, catalog.Source{
			Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
		})
		var requests []string
		var refreshed *pausableStreamPlayer
		var backup *pausableStreamPlayer
		var backupOpens int
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			requests = append(requests, line+"/"+e.Name)
			if line == "线路" {
				return catalog.Playback{URL: "https://example.com/refreshed.mp4"}, nil
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) {
			if refreshed == nil {
				refreshed = &pausableStreamPlayer{
					unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
					ready:                  true,
					buffering:              true,
				}
				return refreshed, nil
			}
			backupOpens++
			backup = &pausableStreamPlayer{
				unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: 10 * time.Minute},
				ready:                  false,
			}
			return backup, nil
		}
		tt := ui.NewTester(a.view, 1120, 760)
		tt.Frame()
		primary.buffering = true
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if refreshed == nil || a.player != refreshed {
			t.Fatalf("refresh did not open player: refreshed=%v", refreshed != nil)
		}
		tt.Frame()
		tt.Advance(playbackWaitLimit)
		tt.Frame()
		if !a.midRecovery.countdownActive {
			t.Fatal("countdown did not start after refreshed stall")
		}
		tt.Advance(midFailoverCountdown)
		tt.Frame()
		if a.playFailure != nil || a.player != backup || backupOpens != 1 || !refreshed.closed {
			t.Fatalf("backup walk timed out prematurely on ui clock: failure=%v sameBackup=%v backupOpens=%d refreshedClosed=%v",
				a.playFailure, a.player == backup, backupOpens, refreshed.closed)
		}
		backup.ready = true
		tt.Frame()
		if a.playFailure != nil || !a.playbackStarted || a.routeWalk.on || a.playingSource != "备用线" ||
			a.midRecovery.autoSwitchCount != 1 || !slices.Contains(backup.seekCalls, 55*time.Second) ||
			backup.Position() != 55*time.Second || a.playbackPosition() != 55*time.Second {
			t.Fatalf("backup did not finish starting at 55s: failure=%v started=%v walk=%v source=%q autoSwitch=%d seekCalls=%v pos=%s appPos=%s",
				a.playFailure, a.playbackStarted, a.routeWalk.on, a.playingSource, a.midRecovery.autoSwitchCount, backup.seekCalls, backup.Position(), a.playbackPosition())
		}
		if !slices.Equal(requests, []string{"线路/第1集", "备用线/01"}) {
			t.Fatalf("requests = %v, want [线路/第1集 备用线/01]", requests)
		}
	})
}

func TestMidPlaybackAutoFailoverToggleDisablesRecovery(t *testing.T) {
	a := newPlayerTestApp(t)
	a.preferencesPath = filepath.Join(t.TempDir(), "preferences.json")
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name: "备用线", Episodes: []catalog.Episode{{Name: "01", ID: "https://example.com/backup.mp4"}},
	})
	tt := ui.NewTester(a.view, 1120, 760)
	if err := tt.Click("更多播放控制"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("卡顿自动换源"); err != nil {
		t.Fatalf("choose auto failover toggle failed: %v (menu=%v)", err, tt.Menu())
	}
	prefs, err := readPlayerPreferences(a.preferencesPath)
	if err != nil || !prefs.DisableAutoFailover {
		t.Fatalf("toggle did not persist disable_auto_failover: %+v err=%v", prefs, err)
	}
	a.playbackStarted = true
	a.player = &stalledMediaPlayer{mediaPlayer: a.player, ready: true, buffering: true}
	tt.Frame()
	tt.Advance(playbackWaitLimit)
	tt.Frame()
	if a.midRecovery.countdownActive || a.midRecovery.refreshing || a.playFailure == nil {
		t.Fatalf("disabled failover still triggered recovery: mid=%+v failure=%v", a.midRecovery, a.playFailure)
	}
}
