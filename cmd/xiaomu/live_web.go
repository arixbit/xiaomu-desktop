package main

import (
	"context"
	_ "embed"
	"fmt"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/resolve"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

//go:embed live_web.js
var liveWebScript string

// liveWebPlayer owns an isolated original page only after native failover.
// The normal player lifecycle destroys it on a switch, exit or app shutdown.
type liveWebPlayer struct {
	view     *mygo.WebView
	cancel   context.CancelFunc
	updates  chan webControls
	controls webControls
	ready    atomic.Bool
}

type webControls struct {
	paused, muted bool
	volume        float64
}

func liveWebTarget(raw string) string {
	page, needs, ok := liveHTTPTarget(raw)
	u, err := url.Parse(page)
	if !ok || !needs || err != nil || u.User != nil || u.Hostname() == "" {
		return ""
	}
	return page
}

func (a *app) tryLiveWeb() {
	l := &a.live
	if a.window == nil || a.player == nil || !a.playingLive || l.state.disableWeb || !l.videoCheck.failed || l.catchupProgram != nil || a.running(jobPlay) || !a.liveResolveCurrent(l.playingChannel, l.playingStream, l.pageURL) {
		return
	}
	if _, ok := a.player.(*liveWebPlayer); ok {
		return
	}
	page := liveWebTarget(l.pageURL)
	if page == "" {
		return
	}
	playing := a.player.Playing()
	a.player.Pause()
	v, err := a.window.NewWebView(mygo.WebViewOptions{URL: page, BackgroundColor: "#000000", Page: mygo.PageOptions{
		Untrusted: true, Session: mygo.NewEphemeralSession(), UserAgent: resolve.UserAgent, Autoplay: mygo.AutoplayAllow, BackgroundThrottling: mygo.ThrottlingOff,
		PreloadScript: liveWebScript,
	}})
	if err != nil {
		if playing {
			a.player.Play()
		}
		return
	}
	v.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })
	v.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		u, err := url.Parse(e.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || e.UserInitiated {
			e.PreventDefault()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	p := &liveWebPlayer{view: v, cancel: cancel, updates: make(chan webControls, 1), controls: webControls{volume: a.player.Volume(), muted: a.muted, paused: !playing}}
	v.Page().SetAudioMuted(a.muted || !playing)
	// Only the rendering backend changes. Keep the live panel, volume,
	// overlay visibility and window mode exactly as the user left them.
	a.closeCurrentPlayer()
	a.player = p
	a.playerPointer = playerPointerState{}
	l.videoCheck.probeMuted = false
	l.started = time.Now()
	a.status = ""
	a.syncNowPlaying()
	go p.controlLoop(ctx)
	p.send()
}

// Serialize page evaluations away from the UI thread. Only local booleans
// and a bounded volume cross into the untrusted page.
func (p *liveWebPlayer) controlLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var state webControls
	for {
		select {
		case <-ctx.Done():
			return
		case state = <-p.updates:
		case <-ticker.C:
		}
		code := fmt.Sprintf("window.__xiaomuLive?.(%t,%t,%f)", state.paused, state.muted, state.volume)
		call, stop := context.WithTimeout(ctx, time.Second)
		result, err := p.view.Page().EvalContext(call, code)
		stop()
		if err == nil {
			p.ready.Store(result == true)
		}
	}
}
func (p *liveWebPlayer) send() {
	select {
	case <-p.updates:
	default:
	}
	p.updates <- p.controls
}
func (p *liveWebPlayer) Play() {
	p.controls.paused = false
	p.view.Page().SetAudioMuted(p.controls.muted)
	p.send()
}
func (p *liveWebPlayer) Pause() {
	p.controls.paused = true
	p.view.Page().SetAudioMuted(true)
	p.send()
}
func (p *liveWebPlayer) Playing() bool           { return !p.controls.paused }
func (p *liveWebPlayer) Ended() bool             { return false }
func (p *liveWebPlayer) Ready() bool             { return p.ready.Load() }
func (p *liveWebPlayer) Buffering() bool         { return !p.Ready() }
func (p *liveWebPlayer) Size() (int, int)        { return 0, 0 }
func (p *liveWebPlayer) Duration() time.Duration { return 0 }
func (p *liveWebPlayer) Position() time.Duration { return 0 }
func (p *liveWebPlayer) Seek(time.Duration)      {}
func (p *liveWebPlayer) Rate() float64           { return 1 }
func (p *liveWebPlayer) SetRate(float64)         {}
func (p *liveWebPlayer) Volume() float64         { return p.controls.volume }
func (p *liveWebPlayer) SetVolume(v float64)     { p.controls.volume = max(0, min(1, v)); p.send() }
func (p *liveWebPlayer) SetMuted(m bool) {
	p.controls.muted = m
	p.view.Page().SetAudioMuted(m || p.controls.paused)
	p.send()
}
func (p *liveWebPlayer) Err() error { return nil }
func (p *liveWebPlayer) Close()     { p.cancel(); p.view.Destroy() }

// Keep the page behind the native pointer surface, including in fullscreen.
func (p *liveWebPlayer) View(c *ui.Context) ui.Element {
	ui.WebView(c, p.view).Absolute().Top(0).Bottom(0).Left(0).Right(0)
	return ui.Box(c).Absolute().Top(0).Bottom(0).Left(0).Right(0)
}
