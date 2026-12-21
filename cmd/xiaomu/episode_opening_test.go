package main

import (
	"context"
	"errors"
	"testing"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/egoist/mygo/ui"
)

func TestPlayerShowsLatestEpisodeWhileResolving(t *testing.T) {
	a := newPlayerTestApp(t)
	a.panelOpen = true
	a.title.detail.Sources[0].Episodes = append(a.title.detail.Sources[0].Episodes, catalog.Episode{Name: "第3集", ID: "three"})
	old := a.player
	dispatch := make(chan func(), 4)
	a.dispatch = func(fn func()) { dispatch <- fn }
	requests := make(chan string, 2)
	finishLatest := make(chan struct{})
	a.title.session = &recoverySession{play: func(ctx context.Context, _ string, ep catalog.Episode) (catalog.Playback, error) {
		requests <- ep.Name
		if ep.Name == "第2集" {
			<-ctx.Done()
			return catalog.Playback{}, ctx.Err()
		}
		select {
		case <-finishLatest:
			return catalog.Playback{}, errors.New("片源暂不可用")
		case <-ctx.Done():
			return catalog.Playback{}, ctx.Err()
		}
	}}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(button, episode string) {
		t.Helper()
		if err := tt.Click(button); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-requests:
			if got != episode {
				t.Fatalf("opened %q, want %q", got, episode)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("click %s did not open %s", button, episode)
		}
		tt.Frame()
		if a.player != old || !tt.HasText("示例片 · 第1集") || !tt.HasText("正在打开：线路 · "+episode) {
			t.Fatalf("opening %s lost the playing episode or its pending target: %v", episode, tt.Texts())
		}
	}
	finish := func() {
		t.Helper()
		select {
		case fn := <-dispatch:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatal("playback callback did not arrive")
		}
		tt.Frame()
	}
	click("2", "第2集")
	click("3", "第3集")
	finish()
	if !tt.HasText("正在打开：线路 · 第3集") || tt.HasText("正在打开：线路 · 第2集") {
		t.Fatalf("superseded episode replaced the current waiting state: %v", tt.Texts())
	}
	close(finishLatest)
	finish()
	if tt.HasText("正在打开：线路 · 第3集") || a.playFailure == nil || a.playFailure.episode.Name != "第3集" {
		t.Fatalf("episode failure did not replace the waiting state: %v, failure=%+v", tt.Texts(), a.playFailure)
	}
}

type openingFeedbackPlayer struct {
	unknownSizeMediaPlayer
	ready bool
}

func (p *openingFeedbackPlayer) Ready() bool        { return p.ready }
func (p *openingFeedbackPlayer) Seek(time.Duration) {}

func TestPlayerConfirmsLineSwitchAfterResume(t *testing.T) {
	a := newPlayerTestApp(t)
	a.title.detail.Sources = append(a.title.detail.Sources, catalog.Source{
		Name:     "备用线路",
		Episodes: []catalog.Episode{{Name: "第1集", ID: "backup"}},
	})
	a.title.session = &recoverySession{play: func(context.Context, string, catalog.Episode) (catalog.Playback, error) {
		return catalog.Playback{URL: "https://example.com/backup.mp4"}, nil
	}}
	const resumeAt = 20 * time.Second
	a.lastPosition = resumeAt
	newPlayer := &openingFeedbackPlayer{unknownSizeMediaPlayer: unknownSizeMediaPlayer{playing: true, dur: time.Minute}}
	a.openMPV = func(string, mpvplayer.OpenOptions) (mediaPlayer, error) { return newPlayer, nil }
	a.selectPanelLine(a.title.detail, 1)
	tt := ui.NewTester(a.view, 1120, 760)
	tt.Frame()
	if _, ok := tt.Find("缓冲加载指示"); a.player != newPlayer || a.playerOSD.text != "" || !ok || tt.HasText("正在打开：备用线路 · 第1集") || tt.HasText("示例片 · 第1集") {
		t.Fatalf("accepted Open should show center buffering overlay without opening pill: OSD=%q, UI=%v", a.playerOSD.text, tt.Texts())
	}
	newPlayer.ready = true
	tt.Frame()
	if _, ok := tt.Find("缓冲加载指示"); a.playerOSD.text != "" || !ok || tt.HasText("正在打开：备用线路 · 第1集") {
		t.Fatalf("before the resume seek completes, switch should keep center buffering overlay: OSD=%q, UI=%v", a.playerOSD.text, tt.Texts())
	}
	newPlayer.pos = resumeAt
	newPlayer.Pause()
	tt.Frame()
	if _, ok := tt.Find("缓冲加载指示"); a.playerOSD.text != "已切换：备用线路" || ok || tt.HasText("正在打开：备用线路 · 第1集") {
		t.Fatalf("ready at the resume position should confirm switch while paused: OSD=%q, UI=%v", a.playerOSD.text, tt.Texts())
	}
}
