package main

import (
	"fmt"
	"math"
	"path/filepath"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
)

const (
	noticeDuration     = 3500 * time.Millisecond
	undoNoticeDuration = 5000 * time.Millisecond
	armedConfirmTTL    = 4000 * time.Millisecond
	playerOSDDuration    = 1100 * time.Millisecond
	skipUndoDuration     = 4500 * time.Millisecond
	failoverUndoDuration = 6 * time.Second
	upNextWindow         = 8 * time.Second
)

type toastFeedback struct {
	seq          uint64
	msg          string
	ttl          time.Duration
	expiresAt    time.Time
	undoLabel    string
	undoFn       func()
	queuedNotice string
	queuedError  string
}

type armedConfirmState struct {
	key   string
	until time.Time
}

type playerOSDState struct {
	text  string
	ttl   time.Duration
	until time.Time
}

type skipUndoState struct {
	active  bool
	seconds int
	until   time.Time
}

type failoverUndoState struct {
	active bool
	label  string
	origin failoverOrigin
	until  time.Time
}

func (a *app) hasActiveUndo() bool {
	return a.toast.undoFn != nil && a.toast.msg != "" && a.status == a.toast.msg
}

// setNotice shows a brief non-error status toast that auto-dismisses.
// While an unexpired Undo toast is active, informational notices queue behind
// it instead of erasing the user's only undo action.
func (a *app) setNotice(msg string) {
	if a.hasActiveUndo() {
		a.toast.queuedNotice = msg
		return
	}
	a.status = msg
	a.toast = toastFeedback{
		seq: a.toast.seq + 1,
		msg: msg,
		ttl: noticeDuration,
	}
}

// setBackgroundError reports an async background failure without overwriting
// an active Undo toast; once the Undo window ends, the error surfaces
// persistently so it is never lost.
func (a *app) setBackgroundError(msg string) {
	if a.hasActiveUndo() {
		a.toast.queuedError = msg
		return
	}
	a.status = msg
}

// setUndoNotice shows an action-completed toast with a one-click Undo button.
func (a *app) setUndoNotice(msg, undoLabel string, undoFn func()) {
	a.status = msg
	a.toast = toastFeedback{
		seq:       a.toast.seq + 1,
		msg:       msg,
		ttl:       undoNoticeDuration,
		undoLabel: undoLabel,
		undoFn:    undoFn,
	}
}

// clearStatus clears the status line and any pending toast/undo action.
func (a *app) clearStatus() {
	a.status = ""
	a.toast = toastFeedback{seq: a.toast.seq + 1}
}

// syncToastState keeps a.toast aligned with direct a.status writes so errors
// never inherit a previous notice's TTL or Undo button, and expires active
// notices cleanly on c.Now().
func (a *app) syncToastState(c *ui.Context, busy bool) {
	if a.toast.msg != a.status {
		a.toast.msg = ""
		a.toast.ttl = 0
		a.toast.expiresAt = time.Time{}
		a.toast.undoLabel = ""
		a.toast.undoFn = nil
		return
	}
	if !busy && a.status != "" && a.toast.ttl > 0 {
		now := c.Now()
		if a.toast.expiresAt.IsZero() {
			a.toast.expiresAt = now.Add(a.toast.ttl)
		}
		if !now.Before(a.toast.expiresAt) {
			queuedErr := a.toast.queuedError
			queuedNotice := a.toast.queuedNotice
			a.clearStatus()
			if queuedErr != "" {
				a.status = queuedErr
			} else if queuedNotice != "" {
				a.setNotice(queuedNotice)
				a.toast.expiresAt = now.Add(a.toast.ttl)
				c.After(a.toast.ttl)
			}
		} else {
			c.After(a.toast.expiresAt.Sub(now))
		}
	}
}

// clearArmed resets any pending two-step destructive confirmation.
func (a *app) clearArmed() {
	a.armed = armedConfirmState{}
}

// armedDangerButton renders a two-step confirmation button for destructive
// bulk actions (clear history, remove source, logout). First tap arms the
// button in danger red for 4 seconds; second tap confirms and returns true.
func (a *app) armedDangerButton(c *ui.Context, key, label, confirmLabel string) bool {
	return a.armedDangerButtonStyled(c, key, label, confirmLabel, "", 7, 13, 13)
}

func (a *app) armedDangerButtonCompact(c *ui.Context, key, label, confirmLabel string) bool {
	return a.armedDangerButtonStyled(c, key, label, confirmLabel, "", 4, 10, 12)
}

func (a *app) armedDangerButtonWithTooltip(c *ui.Context, key, label, confirmLabel, tooltip string) bool {
	return a.armedDangerButtonStyled(c, key, label, confirmLabel, tooltip, 7, 13, 13)
}

func (a *app) armedDangerButtonStyled(c *ui.Context, key, label, confirmLabel, tooltip string, padY, padX, fontSize float32) bool {
	p := paletteFor(c)
	now := c.Now()
	armed := a.armed.key == key && now.Before(a.armed.until)
	if a.armed.key == key && !armed {
		a.armed = armedConfirmState{}
	}
	if armed {
		c.After(a.armed.until.Sub(now))
	}

	shownLabel := label
	if armed {
		shownLabel = confirmLabel
	}

	btn := ui.Button(c.Key("armed-"+key), "").Label(shownLabel).Radius(9).Padding(padY, padX)
	if tooltip != "" {
		btn.Tooltip(tooltip)
	}
	targetBg := p.surfaceSubtle
	targetBorder := p.border
	targetText := p.textMuted
	if armed {
		targetBg = p.danger
		targetBorder = p.danger
		targetText = p.dangerText
	} else if btn.Hovered() {
		targetBg = p.surfaceHover
		targetBorder = p.borderControl
		targetText = p.text
	}
	fg := animateButtonChrome(btn, "armed", targetBg, targetBorder, targetText)
	btn.TextColor(fg)
	applyPressPose(btn)
	btn.Children(func() {
		t := ui.Text(c, shownLabel).FontSize(fontSize).SingleLine().ContentTransition(ctReplace)
		if armed {
			t.Bold()
		}
	})
	if btn.Clicked() {
		if armed {
			a.armed = armedConfirmState{}
			return true
		}
		a.armed = armedConfirmState{
			key:   key,
			until: now.Add(armedConfirmTTL),
		}
		c.After(armedConfirmTTL)
	}
	return false
}

// showPlayerOSD displays a brief centered capsule over the video for immediate
// tactile confirmation of keyboard/remote/control actions.
func (a *app) showPlayerOSD(text string) {
	if text == "" {
		return
	}
	a.playerOSD = playerOSDState{
		text: text,
		ttl:  playerOSDDuration,
	}
}

func (a *app) playerOSDPill(c *ui.Context) {
	if a.playerOSD.text == "" {
		return
	}
	now := c.Now()
	if a.playerOSD.until.IsZero() && a.playerOSD.ttl > 0 {
		a.playerOSD.until = now.Add(a.playerOSD.ttl)
	}
	if !a.playerOSD.until.IsZero() && !now.Before(a.playerOSD.until) {
		a.playerOSD = playerOSDState{}
		return
	}
	if !a.playerOSD.until.IsZero() {
		c.After(a.playerOSD.until.Sub(now))
	}
	ui.Row(c.Key("player-osd")).Absolute().Top(0).Bottom(0).Left(0).Right(0).Center().PassThrough().
		Transition(transOSD).Children(func() {
		ui.Row(c).Padding(10, 18).Radius(14).
			Material(glass.Glass{Style: glass.Regular, Tint: ui.RGBA(12, 16, 28, 0.78)}).
			TextColor(playerText).PassThrough().Children(func() {
			ui.Text(c, a.playerOSD.text).FontSize(17).Bold().SingleLine().ContentTransition(ctReplace)
		})
	})
}

func (a *app) showSkipUndo(skipped time.Duration) {
	secs := max(0, int(math.Round(skipped.Seconds())))
	a.skipUndo = skipUndoState{active: true, seconds: secs}
}

func skipUndoLabel(seconds int) string {
	if seconds > 0 {
		return fmt.Sprintf("已跳过片头 %d 秒", seconds)
	}
	return "已跳过片头"
}

func (a *app) skipUndoPill(c *ui.Context, p mediaPlayer, showControls bool) {
	pal := paletteFor(c)
	if !a.skipUndo.active {
		return
	}
	now := c.Now()
	if a.skipUndo.until.IsZero() {
		a.skipUndo.until = now.Add(skipUndoDuration)
	}
	if !now.Before(a.skipUndo.until) {
		a.skipUndo = skipUndoState{}
		return
	}
	c.After(a.skipUndo.until.Sub(now))
	bottom := float32(28)
	if showControls {
		bottom = 124
		if a.hasDanmakuHighlightCurve(p) {
			bottom = 136
		}
	}
	ui.Row(c.Key("skip-undo")).Absolute().Left(0).Right(0).Bottom(bottom).Justify(ui.Center).PassThrough().
		Transition(transFloatingPill).Children(func() {
		ui.Row(c).Padding(8, 14).Gap(10).Radius(14).
			Material(glass.Glass{Style: glass.Regular, Tint: ui.RGBA(12, 16, 28, 0.80)}).
			Border(1, pal.lineStrong).
			TextColor(playerText).AlignItems(ui.Center).Children(func() {
			ui.Text(c, skipUndoLabel(a.skipUndo.seconds)).FontSize(12.5).SingleLine()
			btn := ui.Button(c, "回看片头").Radius(14).Padding(4, 10).
				Material(glass.Glass{Style: glass.Clear, Interactive: true}).TextColor(playerText)
			applyPressPose(btn)
			if btn.Clicked() {
				a.skipUndo = skipUndoState{}
				a.resumeAt, a.resumeIssued = 0, false
				a.adFilter.hasResumeOrig = false
				a.adFilter.resumeTargetOrig = 0
				p.Seek(0)
				a.noteAdPlayerSeek(0, a.adNow(c.Now()))
				a.syncNowPlayingState()
				a.showPlayerOSD("已回到片头")
			}
		})
	})
}

func (a *app) showFailoverUndo(label string, origin failoverOrigin) {
	if label == "" {
		return
	}
	a.failoverUndo = failoverUndoState{
		active: true,
		label:  label,
		origin: origin,
	}
}

func (a *app) clearFailoverUndo() {
	a.failoverUndo = failoverUndoState{}
}

func (a *app) failoverCountdownPill(c *ui.Context, p mediaPlayer, top float32) {
	pal := paletteFor(c)
	m := &a.midRecovery
	if !m.countdownActive {
		return
	}
	now := c.Now()
	if m.countdownUntil.IsZero() {
		m.countdownUntil = now.Add(midFailoverCountdown)
	}
	rem := m.countdownUntil.Sub(now)
	if rem <= 0 {
		a.executeMidPlaybackFailover(now)
		return
	}
	c.After(min(time.Second, rem))
	if a.playerExtra.miniMode {
		return
	}
	secs := max(1, int(math.Ceil(rem.Seconds())))
	msg := fmt.Sprintf("当前线路异常，%d 秒后切换备用源", secs)
	if m.targetLabel != "" {
		msg = fmt.Sprintf("当前线路异常，%d 秒后切换「%s」", secs, m.targetLabel)
	}
	ui.Row(c.Key("failover-countdown")).Absolute().Left(24).Right(24).Top(top).Justify(ui.Center).
		Transition(transFloatingPill).Children(func() {
		ui.Row(c).Padding(8, 12, 8, 14).Gap(10).Radius(14).MaxWidth(640).
			Material(glass.Glass{Style: glass.Regular, Tint: ui.RGBA(12, 16, 28, 0.84)}).
			Border(1, pal.lineStrong).
			TextColor(playerText).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg).FontSize(12.5).FontFeatures("tnum").SingleLine().ContentTransition(ctCountdown)
			nowBtn := ui.Button(c, "立即切换").Label("立即切换备用源").Radius(9).Padding(5, 11).Bold().TextColor(ui.RGB(255, 255, 255))
			nowBg := pal.accent
			if nowBtn.Hovered() {
				nowBg = ui.RGB(255, 108, 82)
			}
			nowBtn.Background(nowBtn.AnimateColor("fcdn-bg", nowBg, animColor))
			applyPressPose(nowBtn)
			if nowBtn.Clicked() {
				a.executeMidPlaybackFailover(now)
			}
			cancelBtn := ui.Button(c, "取消").Label("取消自动换源").Radius(14).Padding(5, 10).
				Material(glass.Glass{Style: glass.Clear, Interactive: true}).TextColor(playerText)
			applyPressPose(cancelBtn)
			if cancelBtn.Clicked() {
				a.cancelMidPlaybackCountdownToFailure(p)
			}
		})
	})
}

func (a *app) failoverUndoPill(c *ui.Context, p mediaPlayer, top float32) {
	pal := paletteFor(c)
	u := &a.failoverUndo
	if !u.active {
		return
	}
	now := c.Now()
	if u.until.IsZero() {
		u.until = now.Add(failoverUndoDuration)
	}
	if !now.Before(u.until) {
		a.clearFailoverUndo()
		return
	}
	c.After(u.until.Sub(now))
	if a.playerExtra.miniMode {
		return
	}
	canRevert := u.origin.title == a.title && u.origin.line != "" && (u.origin.episode.Name != "" || u.origin.episode.ID != "")
	ui.Row(c.Key("failover-undo")).Absolute().Left(24).Right(24).Top(top).Justify(ui.Center).
		Transition(transFloatingPill).Children(func() {
		ui.Row(c).Padding(8, 10, 8, 14).Gap(10).Radius(14).MaxWidth(640).
			Material(glass.Glass{Style: glass.Regular, Tint: ui.RGBA(12, 16, 28, 0.82)}).
			Border(1, pal.lineStrong).
			TextColor(playerText).AlignItems(ui.Center).Children(func() {
			ui.Text(c, u.label).FontSize(12.5).SingleLine()
			if canRevert {
				revertBtn := ui.Button(c, "撤回原源").Label("撤回原源").Radius(14).Padding(4, 10).
					Material(glass.Glass{Style: glass.Clear, Interactive: true}).TextColor(playerText)
				applyPressPose(revertBtn)
				if revertBtn.Clicked() {
					origin := u.origin
					pos := origin.at
					if p != nil && p.Position() > 0 {
						pos = a.playbackToOrigForPlayer(p, p.Position())
					}
					a.clearFailoverUndo()
					a.revertToFailoverOrigin(origin, pos)
				}
			}
			closeBtn := ui.Button(c, "关闭").Label("关闭换源提示").Radius(14).Padding(4, 9).
				Material(glass.Glass{Style: glass.Clear, Interactive: true}).TextColor(playerMutedText)
			applyPressPose(closeBtn)
			if closeBtn.Clicked() {
				a.clearFailoverUndo()
			}
		})
	})
}

// upNextTarget returns the next episode (or local sibling file) and remaining
// seconds until auto-next when the viewer is actively playing into the final
// seconds of a video.
func (a *app) upNextTarget(p mediaPlayer) (nextName string, playNext func(), remaining time.Duration, ok bool) {
	if !a.autoNext || a.autoNextPending || a.autoNextCanceled ||
		a.playerExtra.loop || a.playerExtra.sleepMode == sleepAfterEpisode ||
		a.running(jobPlay) || a.playFailure != nil || a.resumeAt != 0 ||
		p == nil || !p.Ready() || !p.Playing() || p.Buffering() || p.Err() != nil {
		return "", nil, 0, false
	}
	dur := a.playbackContentDuration(p.Duration())
	if dur <= 15*time.Second {
		return "", nil, 0, false
	}
	endTarget := dur
	if key, _ := a.activeSkipKey(); key != "" {
		if rule := a.seriesSkips.get(key); rule.fits(dur) && rule.Ending > 0 {
			endTarget = dur - time.Duration(rule.Ending)*time.Second
		}
	}
	rem := endTarget - a.playbackToContent(p.Position())
	if rem <= 0 || rem > upNextWindow {
		return "", nil, 0, false
	}
	if a.playingFile {
		nextPath, hasNext := a.nextLocalFile()
		if !hasNext {
			return "", nil, 0, false
		}
		nextIdx := a.localPlaylistIdx + 1
		return filepath.Base(nextPath), func() {
			a.recordLocalCompletion(p)
			a.autoNextPending = true
			a.playLocalPlaylistIndex(nextIdx)
		}, rem, true
	}
	if a.hasMediaSeries() {
		next, ok := a.adjacentMediaEpisodeIndex(1)
		if !ok {
			return "", nil, 0, false
		}
		_, label := mediaHistoryTitle(a.mediaPlayback.episodes[next])
		return label, func() { a.playMediaEpisode(next, true) }, rem, true
	}
	if a.hasSMBSeries() {
		next, ok := a.adjacentSMBEpisodeIndex(1)
		if !ok {
			return "", nil, 0, false
		}
		label := a.smbPlayback.work.Episodes[next].Label
		return label, func() { a.playSMBEpisode(next, true) }, rem, true
	}
	lineName, nextEp, ok := a.nextEpisode()
	if !ok || (a.panelChoice != nil && a.panelOpen) {
		return "", nil, 0, false
	}
	return nextEp.Name, func() {
		a.recordEpisodeCompletion(p)
		a.autoNextPending = true
		a.playEpisodeWalking(lineName, nextEp, 0)
	}, rem, true
}

func (a *app) upNextPill(c *ui.Context, p mediaPlayer, showControls bool, panelRightReserve float32) {
	pal := paletteFor(c)
	nextName, playNext, rem, ok := a.upNextTarget(p)
	if !ok {
		return
	}
	secs := max(1, int(math.Ceil(rem.Seconds())))
	c.After(500 * time.Millisecond)
	right, bottom := max(float32(24), panelRightReserve), float32(28)
	if showControls {
		bottom = 124
		if a.hasDanmakuHighlightCurve(p) {
			bottom = 136
		}
	}
	ui.Row(c.Key("up-next-pill")).Absolute().Right(right).Bottom(bottom).Padding(10, 14).Gap(10).Radius(14).
		Material(glass.Glass{Style: glass.Regular, Tint: ui.RGBA(12, 16, 28, 0.84)}).
		TextColor(playerText).AlignItems(ui.Center).Transition(transFloatingPill).Children(func() {
		ui.Text(c, fmt.Sprintf("%d 秒后播放 %s", secs, nextName)).FontSize(12.5).FontFeatures("tnum").
			SingleLine().ContentTransition(ctCountdown)
		playBtn := ui.Button(c, "立即播放").Radius(9).Padding(5, 12).Bold().TextColor(ui.RGB(255, 255, 255))
		playBg := pal.accent
		if playBtn.Hovered() {
			playBg = ui.RGB(255, 108, 82)
		}
		playBtn.Background(playBtn.AnimateColor("upnext-bg", playBg, animColor))
		applyPressPose(playBtn)
		if playBtn.Clicked() {
			playNext()
		}
		cancelBtn := ui.Button(c, "暂不连播").Label("取消自动连播").Radius(14).Padding(5, 10).
			Material(glass.Glass{Style: glass.Clear, Interactive: true}).TextColor(playerText)
		applyPressPose(cancelBtn)
		if cancelBtn.Clicked() {
			a.autoNextCanceled = true
			a.showPlayerOSD("本集不连播")
		}
	})
}
