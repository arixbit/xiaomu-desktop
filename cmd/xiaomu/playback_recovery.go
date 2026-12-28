package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/egoist/mygo/ui"
)

const (
	playbackWaitLimit      = 30 * time.Second
	midFailoverCountdown   = 5 * time.Second
	midFailoverMaxWalkHops = 2
	midFailoverWalkLimit   = 45 * time.Second
	midFailoverMaxPerEp    = 2
)

// midPlaybackRecovery tracks per-episode recovery after playback has already
// begun: one silent in-place refresh, followed by a cancellable countdown to
// bounded alternate route switching.
type midPlaybackRecovery struct {
	episodeKey        string
	refreshedRouteKey string
	refreshing        bool
	refreshOrigin     failoverOrigin
	refreshCause      error
	autoSwitchCount   int
	suppressed        bool
	countdownActive   bool
	countdownUntil    time.Time
	targetLabel       string
	failedLine        string
	failedEpisode     catalog.Episode
	failedAt          time.Duration
	countdownPos      time.Duration
	cause             error
}

func normalizedEpisodeKey(name string) string {
	if n := episodeMatchNumber(name); n > 0 {
		return fmt.Sprintf("ep#%d", n)
	}
	return titleKey(name)
}

func (a *app) midRecoveryEpisodeKey(episode catalog.Episode) string {
	if a.title == nil {
		return ""
	}
	return titleKey(a.title.name) + "\x00" + normalizedEpisodeKey(episode.Name)
}

func (a *app) syncMidRecoveryEpisode(episode catalog.Episode) {
	key := a.midRecoveryEpisodeKey(episode)
	if key == "" {
		return
	}
	if a.midRecovery.episodeKey != key {
		a.midRecovery = midPlaybackRecovery{episodeKey: key}
	}
}

func (a *app) cancelMidPlaybackPending() {
	a.midRecovery.countdownActive = false
	a.midRecovery.countdownUntil = time.Time{}
	a.midRecovery.countdownPos = 0
	a.midRecovery.targetLabel = ""
	a.midRecovery.refreshing = false
	a.midRecovery.refreshCause = nil
}

func (a *app) canMidPlaybackRecover(cause error) bool {
	if !a.hasEpisodes() || !a.autoFailoverEnabled() || a.midRecovery.suppressed ||
		a.midRecovery.autoSwitchCount >= midFailoverMaxPerEp || cause == nil ||
		errors.Is(cause, context.Canceled) {
		return false
	}
	_, needAuth := pan.AuthRequiredProvider(cause)
	return !needAuth
}

func (a *app) startMidPlaybackCountdown(line string, episode catalog.Episode, at time.Duration, cause error, now time.Time) bool {
	if !a.canMidPlaybackRecover(cause) {
		return false
	}
	targetLabel, ok := a.peekNextWalkTarget(line, episode)
	if !ok {
		return false
	}
	a.clearFailoverUndo()
	m := &a.midRecovery
	m.countdownActive = true
	if now.IsZero() {
		m.countdownUntil = time.Time{}
	} else {
		m.countdownUntil = now.Add(midFailoverCountdown)
	}
	m.targetLabel = targetLabel
	m.failedLine = line
	m.failedEpisode = episode
	m.failedAt = at
	m.countdownPos = at
	if a.player != nil {
		m.countdownPos = a.player.Position()
	}
	m.cause = cause
	m.refreshing = false
	a.clearStatus()
	return true
}

func (a *app) executeMidPlaybackFailover(now time.Time) {
	m := &a.midRecovery
	if !m.countdownActive || a.title == nil {
		return
	}
	line, episode, at, cause := m.failedLine, m.failedEpisode, m.failedAt, m.cause
	origin := m.refreshOrigin
	if origin.title != a.title || origin.line == "" {
		origin = failoverOrigin{title: a.title, item: a.title.item, line: line, episode: episode, at: at}
	}
	m.countdownActive = false
	m.countdownUntil = time.Time{}
	m.countdownPos = 0
	m.targetLabel = ""
	m.refreshing = false
	m.autoSwitchCount++
	a.clearFailoverUndo()
	if a.player != nil {
		a.player.Pause()
	}
	a.beginMidPlaybackRouteWalk(origin, now)
	a.hopOrFail(line, episode, at, cause, cause, false)
}

func (a *app) cancelMidPlaybackCountdownToFailure(p mediaPlayer) {
	m := &a.midRecovery
	if !m.countdownActive {
		return
	}
	line, episode, at, cause := m.failedLine, m.failedEpisode, m.failedAt, m.cause
	m.countdownActive = false
	m.countdownUntil = time.Time{}
	m.countdownPos = 0
	m.targetLabel = ""
	m.suppressed = true
	if cause == nil {
		cause = errors.New("当前线路播不了")
	}
	a.playFailure = &episodeFailure{line: line, episode: episode, at: at, err: cause}
	if p != nil {
		p.Pause()
	}
	a.playerOverlay = playerOverlayState{}
}

func (a *app) toggleAutoFailover(p mediaPlayer) {
	a.ensurePreferences()
	a.preferences.DisableAutoFailover = !a.preferences.DisableAutoFailover
	a.savePreferences()
	if a.autoFailoverEnabled() {
		a.showPlayerOSD("卡顿自动换源已开")
		return
	}
	if a.midRecovery.countdownActive {
		a.cancelMidPlaybackCountdownToFailure(p)
	}
	a.showPlayerOSD("卡顿自动换源已关")
}

// playbackWait measures a continuous wait, not time spent paused or playing.
type playbackWait struct {
	since    time.Time
	position time.Duration
}

func (w *playbackWait) check(now time.Time, ready, buffering, playing bool, position time.Duration) error {
	if !playing || ready && !buffering {
		*w = playbackWait{}
		return nil
	}
	if w.since.IsZero() || position != w.position {
		w.since, w.position = now, position
	}
	if now.Sub(w.since) < playbackWaitLimit {
		return nil
	}
	if !ready {
		return errors.New("等待画面超过 30 秒，可重试或换一条线路")
	}
	return errors.New("缓冲超过 30 秒且播放进度没有推进，可重试或换一条线路")
}

// A failure keeps the requested episode even when resolving it never opened
// a player, or a previous episode is still on screen. It holds no media URL.
type episodeFailure struct {
	line         string
	episode      catalog.Episode
	at           time.Duration
	err          error
	authProvider pan.Provider
	retried      bool
}

func (a *app) playbackPosition() time.Duration {
	if a.adFilter.hasPendingOrig {
		return a.adFilter.pendingOrigResume
	}
	if a.resumeAt > 0 {
		if a.adFilter.hasResumeOrig {
			return a.adFilter.resumeTargetOrig
		}
		return a.playbackToOrigForPlayer(a.player, a.resumeAt)
	}
	return a.lastPosition
}

func (a *app) checkPlayback(c *ui.Context, p mediaPlayer) {
	if !a.hasEpisodes() || a.playFailure != nil || a.running(jobPlay) {
		return
	}
	now := c.Now()
	if a.midRecovery.countdownActive {
		if a.midRecovery.countdownUntil.IsZero() {
			a.midRecovery.countdownUntil = now.Add(midFailoverCountdown)
		}
		ready := p.Ready()
		if mpv, ok := p.(*mpvMediaPlayer); ok && !a.playbackStarted {
			ready = ready && mpv.firstFrameReady()
		}
		if p.Err() == nil && ready && !p.Buffering() && p.Playing() && p.Position() != a.midRecovery.countdownPos {
			a.cancelMidPlaybackPending()
			a.playbackStarted = true
			a.playbackWait = playbackWait{}
			a.showPlayerOSD("播放已恢复")
			return
		}
		if !now.Before(a.midRecovery.countdownUntil) {
			a.executeMidPlaybackFailover(now)
			return
		}
		c.After(min(time.Second, a.midRecovery.countdownUntil.Sub(now)))
		return
	}
	err := p.Err()
	if err == nil {
		ready, buffering, playing := p.Ready(), p.Buffering(), p.Playing()
		position := p.Position()
		if a.routeWalk.on {
			if mpv, ok := p.(*mpvMediaPlayer); ok {
				ready = ready && mpv.firstFrameReady()
			}
			if !ready {
				position = 0 // An advancing media clock does not prove that a frame is visible.
			}
		}
		if !a.playbackStarted && ready && !buffering && playing {
			a.playbackStarted = true
			a.midRecovery.refreshing = false
			a.flushWalkPendingHealth()
			a.stopRouteWalk()
		}
		err = a.playbackWait.check(now, ready, buffering, playing, position)
		if playing && a.routeWalk.expired(now) {
			err = errRouteWalkTimeout
		}
	}
	a.observeSourcePlayback(now, p, err)
	if err != nil && a.routeWalk.on && !a.playbackStarted {
		if line, episode, ok := a.currentEpisode(); ok {
			source := a.title.detail.Sources[line]
			pos := a.playbackPosition()
			if pos <= 0 {
				pos = a.playbackToOrigForPlayer(p, p.Position())
			}
			p.Pause()
			a.recordWalkFailureHealth(a.title.item, err)
			a.hopOrFail(source.Name, source.Episodes[episode], pos, err, err, false)
			a.playerOverlay = playerOverlayState{}
			return
		}
	}
	if err != nil && a.midRecovery.refreshing && !a.playbackStarted {
		if line, episode, ok := a.currentEpisode(); ok {
			source := a.title.detail.Sources[line]
			pos := a.playbackPosition()
			if pos <= 0 {
				pos = a.playbackToOrigForPlayer(p, p.Position())
			}
			a.notePlaybackFailureHealth(a.title.item, err)
			a.midRecovery.refreshing = false
			if a.startMidPlaybackCountdown(source.Name, source.Episodes[episode], pos, err, now) {
				a.playerOverlay = playerOverlayState{}
				return
			}
			a.playFailure = &episodeFailure{line: source.Name, episode: source.Episodes[episode], at: pos, err: err}
			p.Pause()
			a.playerOverlay = playerOverlayState{}
			return
		}
	}
	if err != nil {
		if line, episode, ok := a.currentEpisode(); ok {
			source := a.title.detail.Sources[line]
			pos := a.playbackPosition()
			if pos <= 0 {
				pos = a.playbackToOrigForPlayer(p, p.Position())
			}
			a.notePlaybackFailureHealth(a.title.item, err)
			if a.playbackStarted && a.canMidPlaybackRecover(err) {
				ep := source.Episodes[episode]
				a.syncMidRecoveryEpisode(ep)
				routeKey := routeTryKey(a.title.item, source.Name)
				if a.midRecovery.refreshedRouteKey != routeKey && a.title.session != nil {
					a.midRecovery.refreshedRouteKey = routeKey
					a.midRecovery.refreshing = true
					a.midRecovery.refreshOrigin = failoverOrigin{title: a.title, item: a.title.item, line: source.Name, episode: ep, at: pos}
					a.midRecovery.refreshCause = err
					a.clearFailoverUndo()
					a.showPlayerOSD("正在刷新当前线路…")
					a.loadEpisode(source.Name, ep, pos, true)
					a.playerOverlay = playerOverlayState{}
					return
				}
				if a.startMidPlaybackCountdown(source.Name, ep, pos, err, now) {
					a.playerOverlay = playerOverlayState{}
					return
				}
			}
			a.clearFailoverUndo()
			a.playFailure = &episodeFailure{line: source.Name, episode: source.Episodes[episode], at: pos, err: err}
			p.Pause()
			a.playerOverlay = playerOverlayState{}
		}
	} else if !a.playbackWait.since.IsZero() {
		delay := time.Second
		if a.routeWalk.on {
			delay = min(delay, a.routeWalk.deadline.Sub(now))
		}
		c.After(delay)
	}
}

// recoveryEpisode chooses the failed request, or the currently playing one.
func (a *app) recoveryEpisode() (line, index int, episode catalog.Episode, at time.Duration, ok bool) {
	if a.title == nil || a.title.detail == nil {
		return
	}
	if f := a.playFailure; f != nil {
		for i, source := range a.title.detail.Sources {
			if source.Name == f.line {
				for j, e := range source.Episodes {
					if e == f.episode {
						return i, j, e, f.at, true
					}
				}
			}
		}
		return
	}
	line, index, ok = a.currentEpisode()
	if ok {
		episode = a.title.detail.Sources[line].Episodes[index]
		at = a.playbackPosition()
	}
	return
}

func (a *app) retryEpisode() {
	if a.isRetryingFailure() {
		return
	}
	a.cancelMidPlaybackPending()
	a.clearFailoverUndo()
	if choice := a.panelChoice; choice != nil && choice.failed {
		a.failureUI.retrying = true
		a.failureUI.retryJobGen = 0
		a.failureUI.copySeq++
		a.failureUI.copied = false
		a.failureUI.copyFailed = false
		if choice.detail != nil && len(choice.detail.Sources) > 0 && a.panelSource >= 0 && a.panelSource < len(choice.detail.Sources) && (choice.episode.Name != "" || choice.episode.ID != "") {
			_, _, _, at, _ := a.recoveryEpisode()
			a.playPanelEpisodeInternal(a.panelSource, choice.episode, at, true)
		} else {
			a.switchSourceInternal(choice.item, true)
		}
		if a.failureUI.retrying {
			if a.running(jobPlay) {
				a.failureUI.retryJobGen = a.jobGen(jobPlay)
			} else {
				a.failureUI.retrying = false
				a.failureUI.retryJobGen = 0
			}
		}
		return
	}
	if line, _, episode, at, ok := a.recoveryEpisode(); ok {
		// Some sites only return a fresh media URL in the title detail.
		a.loadEpisode(a.title.detail.Sources[line].Name, episode, at, true)
	}
}

// switchToNextCandidate switches the detail page to the next available
// candidate source in priority order, skipping the current source and any
// source already marked as failed.
func (a *app) switchToNextCandidate() bool {
	t := a.title
	if t == nil {
		return false
	}
	candidates := a.candidates()
	if len(candidates) <= 1 {
		a.setNotice("没有其他可用来源")
		return false
	}
	curIdx := -1
	for i, item := range candidates {
		if t.isCurrent(item) {
			curIdx = i
			break
		}
	}
	// First pass: prefer a non-current candidate that has not failed.
	for step := 1; step <= len(candidates); step++ {
		idx := (curIdx + step) % len(candidates)
		if curIdx < 0 {
			idx = step - 1
		}
		item := candidates[idx]
		if t.isCurrent(item) || t.failed[itemKey(item)] != "" {
			continue
		}
		t.auto = false
		a.openCandidate(item)
		return true
	}
	// Fallback: all other candidates have previously failed; still cycle to the
	// next non-current source when the user explicitly requests switching.
	for step := 1; step <= len(candidates); step++ {
		idx := (curIdx + step) % len(candidates)
		if curIdx < 0 {
			idx = step - 1
		}
		item := candidates[idx]
		if t.isCurrent(item) {
			continue
		}
		t.auto = false
		a.openCandidate(item)
		return true
	}
	a.setNotice("没有其他可用来源")
	return false
}

func (a *app) recoveryActions(c *ui.Context) {
	ui.Row(c).Wrap().Gap(8).Children(func() {
		if f := a.playFailure; f != nil && f.authProvider != "" {
			provider := f.authProvider
			line, ep, at := f.line, f.episode, f.at
			if primaryButton(c, "登录"+provider.Label()).Clicked() {
				originTitle := a.title
				originPlayGen := a.jobGen(jobPlay)
				originPlayer := a.player
				a.beginPanWebLogin(provider, func() {
					if a.title != originTitle || a.jobGen(jobPlay) != originPlayGen || a.player != originPlayer {
						return
					}
					a.resumeAfterPanLogin(line, ep, at)
				})
			}
		}
		if len(a.title.detail.Sources) > 1 && primaryButton(c, "换下一条线路").Clicked() {
			a.playNextLine()
		}
		if len(a.candidates()) > 1 && glassButton(c, "换来源").Clicked() {
			if a.player != nil {
				a.openSourcesFromFailure()
			} else {
				a.switchToNextCandidate()
			}
		}
		if a.title != nil && !a.inStack(routeSearch) && len(a.candidates()) <= 1 && a.library.root != nil {
			search := a.titleSearch()
			searchingThis := search.running && titleKey(search.query) == titleKey(a.title.name)
			if searchingThis {
				glassButton(c, "查找来源中…").Disabled(true)
			} else if titleKey(search.query) != titleKey(a.title.name) {
				if glassButton(c, "查找其他来源").Clicked() {
					a.startScan(search, a.title.name, false)
					if a.player != nil {
						a.openEpisodePanel()
						a.playerOverlay = playerOverlayState{}
					}
				}
			}
		}
		if glassButton(c, "重试").Clicked() {
			a.retryEpisode()
		}
	})
}
