package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/arixbit/xiaomu-desktop/internal/resolve"
	"github.com/egoist/mygo/ui"
)

func TestJustPlayWalksDeadLinesButExplicitClicksDoNot(t *testing.T) {
	backup := catalog.Source{Name: "备用", Episodes: []catalog.Episode{
		{Name: "01", ID: "https://example.com/one.mp4"},
		{Name: "02", ID: "https://example.com/two.mp4"},
	}}
	newApp := func(t *testing.T) (*app, *[]string) {
		t.Helper()
		a := newPlayerTestApp(t)
		a.player.Close()
		a.player = nil
		a.playingEpisode, a.playingSource = "", ""
		a.nav = []routeKind{routeHome, routeDetail}
		a.title.detail.Sources = append(a.title.detail.Sources, backup)
		var requests []string
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			requests = append(requests, line+"/"+e.Name)
			if line == "线路" {
				return catalog.Playback{}, errors.New("测试解析失败")
			}
			return catalog.Playback{URL: e.ID}, nil
		}}
		a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
		return a, &requests
	}

	t.Run("main button walks to the matching episode", func(t *testing.T) {
		a, requests := newApp(t)
		a.playEpisodeWalking("线路", a.title.detail.Sources[0].Episodes[1], 20*time.Second)
		if a.playFailure != nil || a.player == nil || a.playingSource != "备用" || a.playingEpisode != "02" {
			t.Fatalf("walk did not open the backup line: failure=%v source=%s episode=%s", a.playFailure, a.playingSource, a.playingEpisode)
		}
		if a.playbackPosition() < 20*time.Second {
			t.Fatalf("walk lost the resume position: %s", a.playbackPosition())
		}
		if strings.Join(*requests, ",") != "线路/第2集,备用/02" {
			t.Fatalf("walk requests = %v", *requests)
		}
	})

	t.Run("clicking one line stays on the failure card", func(t *testing.T) {
		a, requests := newApp(t)
		a.playEpisodeAt("线路", a.title.detail.Sources[0].Episodes[1], 20*time.Second)
		tt := ui.NewTester(a.view, 1120, 760)
		if a.playFailure == nil || a.player != nil || !tt.HasText("解析分集失败：测试解析失败") {
			t.Fatalf("explicit line hid its failure: failure=%v player=%v texts=%v", a.playFailure, a.player != nil, tt.Texts())
		}
		if strings.Join(*requests, ",") != "线路/第2集" {
			t.Fatalf("explicit click tried other lines: %v", *requests)
		}
	})

	t.Run("login stops the walk", func(t *testing.T) {
		a, requests := newApp(t)
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			*requests = append(*requests, line+"/"+e.Name)
			return catalog.Playback{}, &pan.AuthRequiredError{Provider: pan.ProviderQuark, Reason: "需要登录夸克"}
		}}
		a.playEpisodeWalking("线路", a.title.detail.Sources[0].Episodes[1], 0)
		if len(*requests) != 1 || a.playFailure == nil || a.playFailure.authProvider != pan.ProviderQuark {
			t.Fatalf("auth walk: requests=%v failure=%+v", *requests, a.playFailure)
		}
	})

	t.Run("gives up after the alternate lines fail", func(t *testing.T) {
		a, requests := newApp(t)
		a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
			*requests = append(*requests, line+"/"+e.Name)
			return catalog.Playback{}, errors.New("都播不了")
		}}
		a.playEpisodeWalking("线路", a.title.detail.Sources[0].Episodes[1], 5*time.Second)
		if a.player != nil || a.playFailure == nil || a.playFailure.at != 5*time.Second {
			t.Fatalf("exhausted walk: player=%v failure=%+v", a.player != nil, a.playFailure)
		}
		if !strings.Contains(a.playFailure.err.Error(), "已自动换过 1 条线路") || !strings.Contains(a.playFailure.err.Error(), "都播不了") {
			t.Fatalf("exhaustion message = %v", a.playFailure.err)
		}
		if len(*requests) != 2 {
			t.Fatalf("exhausted requests = %v", *requests)
		}
	})
}

func TestWalkSwitchesToAnotherSource(t *testing.T) {
	testWalkSwitchesSource(t, false, false)
}

func TestWalkTriesBackupOnSecondSource(t *testing.T) {
	testWalkSwitchesSource(t, true, false)
}

func TestWalkSwitchesSourceWithAnExistingPlayer(t *testing.T) {
	testWalkSwitchesSource(t, false, true)
}

func testWalkSwitchesSource(t *testing.T, withFailedLine, withOldPlayer bool) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("ids") != "":
			lines, episodes := "备用线", "第2集$"+srv.URL+"/two.mp4"
			if withFailedLine {
				lines = "失效线$$$" + lines
				episodes = "第2集$" + srv.URL + "/unavailable.mp4$$$" + episodes
			}
			fmt.Fprintf(w, `{"list":[{"vod_name":"示例片","vod_play_from":%q,"vod_play_url":%q}]}`, lines, episodes)
		case r.URL.Path == "/two.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, "ok")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	doc := &config.Config{URL: "https://example.com/config.json", Sites: []config.Site{{
		Key: "b", Name: "来源乙", Type: 1, Kind: config.KindJSON, API: srv.URL + "/api",
	}}}
	a := newPlayerTestApp(t)
	if !withOldPlayer {
		a.player.Close()
		a.player = nil
		a.playingSource, a.playingEpisode = "", ""
	}
	a.nav = []routeKind{routeHome, routeDetail}
	a.library.root = doc
	a.title.failed = map[string]string{}
	a.title.session = &recoverySession{play: func(context.Context, string, catalog.Episode) (catalog.Playback, error) {
		return catalog.Playback{}, errors.New("主源失效")
	}}
	a.title.seeds = []library.Item{{
		Entry: library.Entry{Site: doc.Sites[0], Config: doc},
		Video: catalog.Video{ID: "9", Name: "示例片"},
	}}
	var played string
	var attempts []int
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		resp, err := http.Get(raw)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		attempts = append(attempts, resp.StatusCode)
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		played = string(body)
		return ui.NewVideoPlayer(&timedVideo{})
	}
	a.playEpisodeWalking("线路", a.title.detail.Sources[0].Episodes[1], 12*time.Second)
	if a.playFailure != nil || a.player == nil || a.title.item.Entry.Site.Key != "b" || a.playingEpisode != "第2集" || played != "ok" {
		t.Fatalf("source walk: failure=%v player=%v site=%s episode=%s played=%q status=%s",
			a.playFailure, a.player != nil, a.title.item.Entry.Site.Key, a.playingEpisode, played, a.status)
	}
	if a.playingSource != "备用线" {
		t.Fatalf("playing source = %q, want 备用线", a.playingSource)
	}
	wantAttempts := []int{http.StatusOK}
	if withFailedLine {
		wantAttempts = []int{http.StatusNotFound, http.StatusOK}
	}
	if !slices.Equal(attempts, wantAttempts) {
		t.Fatalf("media attempts = %v, want %v", attempts, wantAttempts)
	}
	if a.playbackPosition() != 12*time.Second {
		t.Fatalf("source walk lost position: %s", a.playbackPosition())
	}
}

func TestAutomaticPlaybackSharesResolveDeadline(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		wantCalls int
	}{
		{name: "both lines share the same deadline", remaining: 5 * time.Second, wantCalls: 2},
		{name: "no network work after deadline", remaining: -time.Second, wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newPlayerTestApp(t)
			a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
				Name: "备用", Episodes: []catalog.Episode{{Name: "02", ID: "backup"}},
			})
			a.beginRouteWalk()
			deadline := time.Now().Add(tc.remaining)
			a.routeWalk.deadline = deadline
			var calls int
			a.title.session = &recoverySession{play: func(ctx context.Context, line string, _ catalog.Episode) (catalog.Playback, error) {
				calls++
				actual, ok := ctx.Deadline()
				if !ok || !actual.Equal(deadline) {
					t.Errorf("%s resolve deadline = %v, want %v", line, actual, deadline)
				}
				return catalog.Playback{}, errors.New("测试线路故障")
			}}
			a.loadEpisode("线路", a.title.detail.Sources[0].Episodes[1], 0, false)
			if calls != tc.wantCalls || a.routeWalk.on || a.playFailure == nil {
				t.Fatalf("resolve calls=%d, automatic=%v, failure=%v, want %d calls and terminal failure", calls, a.routeWalk.on, a.playFailure, tc.wantCalls)
			}
			if tc.wantCalls == 0 && !errors.Is(a.playFailure.err, errRouteWalkTimeout) {
				t.Fatalf("expired deadline produced %v, want %v", a.playFailure.err, errRouteWalkTimeout)
			}
		})
	}
}

func TestResolvePlayableLineSkipsDeadLine(t *testing.T) {
	detail := catalog.Detail{Sources: []catalog.Source{
		{Name: "主线", Episodes: []catalog.Episode{{Name: "第2集", ID: "bad"}}},
		{Name: "备用", Episodes: []catalog.Episode{{Name: "02", ID: "https://example.com/ok.mp4"}}},
		{Name: "原画", Episodes: []catalog.Episode{{Name: "电影.2160p", ID: "https://example.com/film.mp4"}}},
	}}
	session := &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		if line == "主线" {
			return catalog.Playback{}, errors.New("主线失效")
		}
		return catalog.Playback{URL: e.ID}, nil
	}}
	play, line, episode, exhausted, err := resolvePlayableLine(t.Context(), session, resolve.Resolver{}, detail, 0, detail.Sources[0].Episodes[0])
	if err != nil || line != 1 || episode.Name != "02" || play.URL != "https://example.com/ok.mp4" || len(exhausted) != 1 || exhausted[0] != "主线" {
		t.Fatalf("playable line = %d %s %s exhausted=%v err=%v", line, episode.Name, play.URL, exhausted, err)
	}

	movie := catalog.Detail{Sources: []catalog.Source{
		{Name: "4K", Episodes: []catalog.Episode{{Name: "电影.2160p", ID: "bad"}}},
		{Name: "1080P", Episodes: []catalog.Episode{{Name: "正片", ID: "https://example.com/hd.mp4"}}},
	}}
	play, line, episode, _, err = resolvePlayableLine(t.Context(), session, resolve.Resolver{}, movie, 0, movie.Sources[0].Episodes[0])
	if err != nil || line != 1 || episode.Name != "正片" || play.URL != "https://example.com/hd.mp4" {
		t.Fatalf("single movie walk = %d %s %s err=%v", line, episode.Name, play.URL, err)
	}
}

func TestSavedEpisodeWalkSharesHopBudgetAcrossResolutionAndOpen(t *testing.T) {
	a := newPlayerTestApp(t)
	ep := catalog.Episode{Name: "第1集", ID: "https://example.com/video.mp4"}
	var lines []catalog.Source
	for i := 0; i < routeWalkMax+2; i++ {
		lines = append(lines, catalog.Source{Name: fmt.Sprintf("测试线路 %d", i), Episodes: []catalog.Episode{ep}})
	}
	a.title.detail.Sources = lines
	var resolved []string
	a.title.session = &recoverySession{play: func(_ context.Context, line string, _ catalog.Episode) (catalog.Playback, error) {
		resolved = append(resolved, line)
		if len(resolved) <= routeWalkMax {
			return catalog.Playback{}, errors.New("解析失败")
		}
		return catalog.Playback{URL: ep.ID}, nil
	}}
	var opened int
	a.open = func(string) (*ui.VideoPlayer, error) {
		opened++
		return nil, errors.New("打开失败")
	}

	play, line, episode, exhausted, err := resolvePlayableLine(t.Context(), a.title.session, resolve.Resolver{}, *a.title.detail, 0, ep)
	if err != nil || len(exhausted) != routeWalkMax {
		t.Fatalf("initial resolution exhausted=%v err=%v", exhausted, err)
	}
	a.armRouteWalk(a.title.item, lines[line].Name, episode, 0, exhausted, time.Now().Add(routeWalkLimit), failoverOrigin{})
	a.startEpisode(play, lines[line].Name, episode, 0)
	if len(resolved) != routeWalkMax+1 || opened != 1 || a.playFailure == nil {
		t.Fatalf("saved episode resolved routes=%v, media opens=%d, failure=%v", resolved, opened, a.playFailure)
	}
}

func TestResumeWalksPastUnplayableLine(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("ids") == "7":
			fmt.Fprintf(w, `{"list":[{"vod_name":"示例","vod_play_from":"主线$$$备用","vod_play_url":%q}]}`,
				"第2集$"+srv.URL+"/missing$$$第2集$"+srv.URL+"/two.mp4")
		case r.URL.Path == "/missing":
			http.NotFound(w, r)
		case r.URL.Path == "/two.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, "episode two")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	doc := &config.Config{URL: "https://example.com/config.json", Sites: []config.Site{{
		Key: "a", Name: "来源甲", Type: 1, Kind: config.KindJSON, API: srv.URL + "/api",
	}}}
	a := &app{library: libraryBrowser{root: doc, cached: map[string]*config.Config{doc.URL: doc}}}
	defer a.close()
	entry := library.Entry{Site: doc.Sites[0], Config: doc}
	var played []string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		resp, err := http.Get(raw)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		played = append(played, string(body))
		return ui.NewVideoPlayer(&stillVideo{})
	}
	a.resume(historyEntry{
		Name: "示例", ConfigURL: doc.URL, EntryKey: entry.Key(), SiteKey: "a", Origin: "来源甲",
		VideoID: "7", Line: "主线", Episode: "第2集", Position: 30, Duration: 600, Updated: time.Now(),
	})
	if a.player == nil || a.playingSource != "备用" || a.playingEpisode != "第2集" || len(played) != 1 || played[0] != "episode two" {
		t.Fatalf("resume walk: player=%v source=%s episode=%s played=%v status=%s failure=%v",
			a.player != nil, a.playingSource, a.playingEpisode, played, a.status, a.playFailure)
	}
	if a.resumeAt != 30*time.Second {
		t.Fatalf("resume position = %s", a.resumeAt)
	}
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if !tt.HasText("已自动换到 来源甲 · 备用") || !tt.HasText("撤回原源") {
		t.Fatalf("missing switch undo pill: %v", tt.Texts())
	}
}

func TestPrevNextEpisodeButtonsWalkOnStartupFailure(t *testing.T) {
	a := newPlayerTestApp(t)
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name: "备用",
		Episodes: []catalog.Episode{
			{Name: "01", ID: "https://example.com/1.mp4"},
			{Name: "02", ID: "https://example.com/2.mp4"},
		},
	})
	var requests []string
	a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		requests = append(requests, line+"/"+e.Name)
		if line == "线路" {
			return catalog.Playback{}, errors.New("主线失效")
		}
		return catalog.Playback{URL: e.ID}, nil
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if err := tt.Click("下一集"); err != nil {
		t.Fatal(err)
	}
	if a.playingSource != "备用" || a.playingEpisode != "02" || a.playFailure != nil {
		t.Fatalf("next button did not walk: source=%s ep=%s failure=%v requests=%v", a.playingSource, a.playingEpisode, a.playFailure, requests)
	}
	if err := tt.Click("上一集"); err != nil {
		t.Fatal(err)
	}
	if a.playingSource != "备用" || a.playingEpisode != "01" || a.playFailure != nil {
		t.Fatalf("prev button failed: source=%s ep=%s failure=%v requests=%v", a.playingSource, a.playingEpisode, a.playFailure, requests)
	}
}

func TestStartupAutoFailoverShowsUndoPillAndRevertsWithoutLoop(t *testing.T) {
	a := newPlayerTestApp(t)
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name: "备用",
		Episodes: []catalog.Episode{
			{Name: "01", ID: "https://example.com/one.mp4"},
			{Name: "02", ID: "https://example.com/two.mp4"},
		},
	})
	var requests []string
	a.title.session = &recoverySession{play: func(_ context.Context, line string, e catalog.Episode) (catalog.Playback, error) {
		requests = append(requests, line+"/"+e.Name)
		if line == "线路" && len(requests) == 1 {
			return catalog.Playback{}, errors.New("首跳失败")
		}
		target := e.ID
		if !strings.HasPrefix(target, "https://") {
			target = "https://example.com/" + target + ".mp4"
		}
		return catalog.Playback{URL: target}, nil
	}}
	a.open = func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&stillVideo{}) }
	a.playEpisodeWalking("线路", a.title.detail.Sources[0].Episodes[1], 15*time.Second)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if !tt.HasText("撤回原源") || !tt.HasText("已自动换到 备用") {
		t.Fatalf("undo pill missing: %v", tt.Texts())
	}
	if err := tt.Click("撤回原源"); err != nil {
		t.Fatal(err)
	}
	if a.playingSource != "线路" || a.playingEpisode != "第2集" || !a.midRecovery.suppressed {
		t.Fatalf("revert mismatch: source=%s ep=%s suppressed=%v", a.playingSource, a.playingEpisode, a.midRecovery.suppressed)
	}
	// Triggering a later playback error on the reverted episode must stay on the failure card instead of looping.
	a.playbackStarted = true
	a.title.session = &recoverySession{play: func(_ context.Context, _ string, _ catalog.Episode) (catalog.Playback, error) {
		return catalog.Playback{}, errors.New("再次失败")
	}}
	player := &stalledMediaPlayer{mediaPlayer: a.player, ready: true, buffering: true}
	a.player = player
	tt.Frame()
	tt.Advance(playbackWaitLimit)
	tt.Frame()
	if a.midRecovery.countdownActive || a.playFailure == nil {
		t.Fatalf("reverted episode looped back into auto failover: countdown=%v failure=%v", a.midRecovery.countdownActive, a.playFailure)
	}
}

func TestOfflineStormAbortsWalkWithoutPenalizingSiteHealth(t *testing.T) {
	doc := &config.Config{URL: "https://example.com/config.json", Sites: []config.Site{
		{Key: "a", Name: "来源甲", Type: 1, Kind: config.KindJSON, API: "https://example.com/a"},
		{Key: "b", Name: "来源乙", Type: 1, Kind: config.KindJSON, API: "https://example.com/b"},
		{Key: "c", Name: "来源丙", Type: 1, Kind: config.KindJSON, API: "https://example.com/c"},
	}}
	a := newPlayerTestApp(t)
	a.title.item = library.Item{Entry: library.Entry{Site: doc.Sites[0], Config: doc}, Video: catalog.Video{ID: "1", Name: "示例片"}}
	a.title.seeds = []library.Item{
		a.title.item,
		{Entry: library.Entry{Site: doc.Sites[1], Config: doc}, Video: catalog.Video{ID: "2", Name: "示例片"}},
		{Entry: library.Entry{Site: doc.Sites[2], Config: doc}, Video: catalog.Video{ID: "3", Name: "示例片"}},
	}
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name: "备用线",
		Episodes: []catalog.Episode{{Name: "第2集", ID: "https://example.com/ep2.mp4"}},
	})
	var calls int
	a.title.session = &recoverySession{play: func(context.Context, string, catalog.Episode) (catalog.Playback, error) {
		calls++
		return catalog.Playback{}, errors.New("dial tcp: lookup example.com: no such host")
	}}
	a.playEpisodeWalking("线路", a.title.detail.Sources[0].Episodes[1], 0)
	if calls != offlineErrorStreakLimit {
		t.Fatalf("offline storm made %d calls, want %d", calls, offlineErrorStreakLimit)
	}
	if a.playFailure == nil || !strings.Contains(a.playFailure.err.Error(), "网络可能异常") {
		t.Fatalf("missing offline storm message: %v", a.playFailure)
	}
	if len(a.siteHealth.failed) != 0 {
		t.Fatalf("offline storm penalized healthy sites: %+v", a.siteHealth.failed)
	}
}
