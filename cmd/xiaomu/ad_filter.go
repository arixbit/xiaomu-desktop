package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/proxy"
	"github.com/egoist/mygo/ui"
)

const (
	adRestoreTimeout        = 15 * time.Second
	adClockDurMinTol        = 1500 * time.Millisecond
	adClockDurMaxTol        = 2500 * time.Millisecond
	adClockSeamProximity    = 2500 * time.Millisecond
	adClockJumpSlack        = 2500 * time.Millisecond
	adClockMinJump          = 2 * time.Second
	adClockBackwardJumpTol  = 2 * time.Second
	adClockStallMoveEpsilon = 100 * time.Millisecond
	adClockSeamStallLimit   = 2500 * time.Millisecond
	adClockSeekWatchGrace   = 1500 * time.Millisecond
	adClockSeekAdvanceMin   = 300 * time.Millisecond
	adClockSeekLandTol      = 3 * time.Second
)

type adSeam struct {
	pb         time.Duration
	removedDur time.Duration
	origStart  time.Duration
	origEnd    time.Duration
}

type adSeekWatch struct {
	active         bool
	targetPB       time.Duration
	targetOrig     time.Duration
	removedBefore  time.Duration
	lastSeamPB     time.Duration
	startedAt      time.Time
	progressActive bool
	firstPos       time.Duration
}

type openPlaybackOptions struct {
	kind      proxy.PlaybackKind
	siteID    string
	siteLabel string
	adPolicy  proxy.AdPolicy
	hasPolicy bool
}

type adRestoreState struct {
	active         bool
	player         mediaPlayer
	oldSessionID   string
	newSessionID   string
	newLocalURL    string
	targetOrig     time.Duration
	isReplay       bool
	isAutoFallback bool
	wasPlaying     bool
	rate           float64
	volume         float64
	muted          bool
	aspect         videoAspectMode
	rotation       int
	loop           bool
	subDelay       time.Duration
	panelOpen      bool
	panelTouched   bool
	panelSkipOpen  bool
	panelWasShown  bool
	seekIssued     bool
	startedAt      time.Time
	// Saved episode context restored onto the app after adoptPlayer resets it.
	playingSource     string
	playingEpisode    string
	playingSourceIdx  int
	playingEpisodeIdx int
	playingStreams    []streamCopy
	playingStreamIdx  int
	danmakuSourceURL  string
	siteID            string
	siteLabel         string
	origDuration      time.Duration
	origSegCount      int
	policyVersion     uint64
}

type streamCopy struct {
	URL      string
	Label    string
	Filename string
	IsHLS    bool
	Headers  map[string]string
}

type adPlaybackState struct {
	active                 bool
	playbackID             string
	siteID                 string
	siteLabel              string
	policy                 proxy.AdPolicy
	plan                   proxy.AdPlan
	planReady              bool
	filteredOSDShown       bool
	hasPendingOrig         bool
	pendingOrigResume      time.Duration
	suppressOpeningSkip    bool
	restoreErrMsg          string
	restoreFailed          bool
	restoreTargetOrig      time.Duration
	restoreIsReplay        bool
	restoreRangeIdx        int
	restore                adRestoreState
	clockHole              bool
	clockHoleShift         time.Duration
	clockFallbackAttempted bool
	clockSampleValid       bool
	clockLastPos           time.Duration
	clockLastAt            time.Time
	stallActive            bool
	stallAnchorPos         time.Duration
	stallSince             time.Time
	seekWatch              adSeekWatch
	hasResumeOrig          bool
	resumeTargetOrig       time.Duration
	nowFn                  func() time.Time
}

// adFilterSiteID computes a stable anonymous identifier for one site inside one
// config without depending on media domains or line names, and never persists a
// plaintext config URL.
func adFilterSiteID(entry library.Entry) string {
	cfg := strings.TrimSpace(configURL(entry))
	siteKey := strings.TrimSpace(entry.Site.Key)
	if cfg == "" || siteKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(cfg + "\x00" + siteKey))
	return "site:" + hex.EncodeToString(sum[:16])
}

func (a *app) nextAdPolicyVersion() uint64 {
	a.adPolicyVersion++
	return a.adPolicyVersion
}

func (a *app) episodeAdOptionsForEntry(entry library.Entry) openPlaybackOptions {
	a.ensurePreferences()
	siteID := adFilterSiteID(entry)
	enabled, _ := a.preferences.AdFilter.effectiveEnabled(siteID)
	ver := a.nextAdPolicyVersion()
	return openPlaybackOptions{
		kind:      proxy.PlaybackKindEpisode,
		siteID:    siteID,
		siteLabel: strings.TrimSpace(entry.Site.Name),
		adPolicy: proxy.AdPolicy{
			Enabled: enabled,
			SiteID:  siteID,
			Version: ver,
		},
		hasPolicy: true,
	}
}

func (a *app) episodeAdOptions() openPlaybackOptions {
	var entry library.Entry
	if a.title != nil {
		entry = a.title.item.Entry
	}
	return a.episodeAdOptionsForEntry(entry)
}

func (a *app) currentEpisodeAdSiteID() string {
	if a.adFilter.active && a.adFilter.siteID != "" {
		return a.adFilter.siteID
	}
	if a.title != nil {
		return adFilterSiteID(a.title.item.Entry)
	}
	return ""
}

func (a *app) initAdPlaybackState(sessID string, opts openPlaybackOptions) {
	if opts.kind != proxy.PlaybackKindEpisode {
		a.adFilter = adPlaybackState{}
		return
	}
	policy := opts.adPolicy
	if !opts.hasPolicy {
		a.ensurePreferences()
		enabled, _ := a.preferences.AdFilter.effectiveEnabled(opts.siteID)
		policy = proxy.AdPolicy{
			Enabled: enabled,
			SiteID:  opts.siteID,
			Version: a.nextAdPolicyVersion(),
		}
	}
	st := adPlaybackState{
		active:     true,
		playbackID: sessID,
		siteID:     opts.siteID,
		siteLabel:  opts.siteLabel,
		policy:     policy,
		nowFn:      a.adFilter.nowFn,
	}
	if !policy.Enabled {
		_, reason := a.preferences.AdFilter.effectiveEnabled(opts.siteID)
		if reason == "" {
			reason = proxy.BypassDisabled
		}
		st.plan = proxy.AdPlan{
			PlaybackID:    sessID,
			Status:        proxy.AdStatusDisabled,
			BypassReason:  reason,
			PolicyVersion: policy.Version,
		}
		st.planReady = true
	}
	a.adFilter = st
	a.syncAdPlanFromProxy()
}

func (a *app) makeAdPlanCallback() func(proxy.AdPlan) {
	dispatch := a.dispatch
	return func(plan proxy.AdPlan) {
		apply := func() {
			a.applyAdPlanIfCurrent(plan)
		}
		if dispatch == nil {
			apply()
		} else {
			dispatch(apply)
		}
	}
}

func (a *app) applyAdPlanIfCurrent(plan proxy.AdPlan) {
	if a.closed || !a.adFilter.active || a.adFilter.playbackID != plan.PlaybackID {
		return
	}
	if a.adFilter.planReady && a.adFilter.plan.Status == proxy.AdStatusRestored {
		return
	}
	if a.adFilter.planReady && a.adFilter.plan.Filtered() {
		return
	}
	a.adFilter.plan = plan.Clone()
	a.adFilter.planReady = true
	a.adFilter.policy.Version = plan.PolicyVersion
}

func (a *app) syncAdPlanFromProxy() {
	if !a.adFilter.active || a.adFilter.planReady || a.proxy == nil || a.adFilter.playbackID == "" {
		return
	}
	if plan, ok := a.proxy.AdPlan(a.adFilter.playbackID); ok {
		a.applyAdPlanIfCurrent(plan)
	}
}

func (a *app) adNow(fallback time.Time) time.Time {
	if a.adFilter.nowFn != nil {
		return a.adFilter.nowFn()
	}
	if !fallback.IsZero() {
		return fallback
	}
	return time.Now()
}

func detectDurationHole(plan proxy.AdPlan, playerDur time.Duration) (bool, time.Duration) {
	if !plan.Filtered() || playerDur <= 0 || plan.PlaybackDuration <= 0 || plan.OrigDuration <= plan.PlaybackDuration {
		return false, 0
	}
	minRemoved := plan.Removed[0].Duration()
	for _, r := range plan.Removed[1:] {
		if d := r.Duration(); d < minRemoved {
			minRemoved = d
		}
	}
	tol := minRemoved / 2
	if minRemoved >= 2*adClockDurMinTol {
		tol = min(max(tol, adClockDurMinTol), adClockDurMaxTol)
	} else {
		tol = max(500*time.Millisecond, tol)
	}
	if playerDur-plan.PlaybackDuration < tol {
		return false, 0
	}
	introDur := planIntroShift(plan)
	shift := min(max(plan.OrigDuration-playerDur, 0), introDur)
	return true, shift
}

func planIntroShift(plan proxy.AdPlan) time.Duration {
	if len(plan.Removed) > 0 && plan.Removed[0].Start == 0 {
		return plan.Removed[0].Duration()
	}
	return 0
}

func adPlanSeams(plan proxy.AdPlan) []adSeam {
	if !plan.Filtered() || len(plan.Removed) == 0 {
		return nil
	}
	var seams []adSeam
	var skipped time.Duration
	for _, r := range plan.Removed {
		if r.Start > 0 && r.End < plan.OrigDuration {
			seams = append(seams, adSeam{
				pb:         r.Start - skipped,
				removedDur: r.Duration(),
				origStart:  r.Start,
				origEnd:    r.End,
			})
		}
		skipped += r.Duration()
	}
	return seams
}

func clampOrigPos(d, limit time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if limit > 0 && d > limit {
		return limit
	}
	return d
}

func absTimeDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func (a *app) clockHoleStateFor(p mediaPlayer) (bool, time.Duration) {
	if !a.adFilter.active || !a.adFilter.planReady || !a.adFilter.plan.Filtered() {
		return false, 0
	}
	if a.adFilter.clockHole {
		return true, a.adFilter.clockHoleShift
	}
	if p != nil {
		return detectDurationHole(a.adFilter.plan, p.Duration())
	}
	return false, 0
}

func (a *app) playbackToOrigForPlayer(p mediaPlayer, pb time.Duration) time.Duration {
	if hole, shift := a.clockHoleStateFor(p); hole {
		return clampOrigPos(pb+shift, a.adFilter.plan.OrigDuration)
	}
	return a.playbackToOrig(pb)
}

// Coordinate conversion helpers. Original is upstream, Playback is the player
// clock, and Content is main program time (equal to Playback in V1 plan A).
func (a *app) origToPlayback(orig time.Duration) time.Duration {
	if !a.adFilter.active || !a.adFilter.planReady || a.adFilter.plan.Timeline.IsIdentity() {
		if orig < 0 {
			return 0
		}
		return orig
	}
	if a.adFilter.clockHole {
		return clampOrigPos(orig-a.adFilter.clockHoleShift, a.adFilter.plan.OrigDuration)
	}
	return a.adFilter.plan.Timeline.OrigToPlayback(orig)
}

func (a *app) playbackToOrig(pb time.Duration) time.Duration {
	if !a.adFilter.active || !a.adFilter.planReady || a.adFilter.plan.Timeline.IsIdentity() {
		if pb < 0 {
			return 0
		}
		return pb
	}
	if a.adFilter.clockHole {
		return clampOrigPos(pb+a.adFilter.clockHoleShift, a.adFilter.plan.OrigDuration)
	}
	return a.adFilter.plan.Timeline.PlaybackToOrig(pb)
}

func (a *app) playbackToContent(pb time.Duration) time.Duration {
	if !a.adFilter.active || !a.adFilter.planReady || a.adFilter.plan.Timeline.IsIdentity() || a.adFilter.clockHole {
		if pb < 0 {
			return 0
		}
		return pb
	}
	return a.adFilter.plan.Timeline.PlaybackToContent(pb)
}

func (a *app) contentToPlayback(ct time.Duration) time.Duration {
	if !a.adFilter.active || !a.adFilter.planReady || a.adFilter.plan.Timeline.IsIdentity() || a.adFilter.clockHole {
		if ct < 0 {
			return 0
		}
		return ct
	}
	return a.adFilter.plan.Timeline.ContentToPlayback(ct)
}

func (a *app) playbackOrigDuration(playerDur time.Duration) time.Duration {
	if a.adFilter.active && a.adFilter.planReady && a.adFilter.plan.OrigDuration > 0 {
		return a.adFilter.plan.OrigDuration
	}
	return playerDur
}

func (a *app) playbackContentDuration(playerDur time.Duration) time.Duration {
	if a.adFilter.active && a.adFilter.planReady && !a.adFilter.clockHole && a.adFilter.plan.PlaybackDuration > 0 {
		return a.adFilter.plan.PlaybackDuration
	}
	return playerDur
}

func (a *app) noteAdPlayerSeek(targetPB time.Duration, now time.Time) {
	a.adFilter.clockSampleValid = false
	a.adFilter.stallActive = false
	a.adFilter.seekWatch = adSeekWatch{}
	if !a.adFilter.active || !a.adFilter.planReady || !a.adFilter.plan.Filtered() || a.adFilter.clockHole {
		return
	}
	var removedBefore, lastSeamPB time.Duration
	for _, seam := range adPlanSeams(a.adFilter.plan) {
		if seam.pb <= targetPB+time.Second {
			removedBefore += seam.removedDur
			lastSeamPB = seam.pb
		}
	}
	if removedBefore > 0 {
		a.adFilter.seekWatch = adSeekWatch{
			active:        true,
			targetPB:      targetPB,
			targetOrig:    a.adFilter.plan.Timeline.PlaybackToOrig(targetPB),
			removedBefore: removedBefore,
			lastSeamPB:    lastSeamPB,
			startedAt:     a.adNow(now),
		}
	}
}

func (a *app) triggerAdClockFallback(targetOrig time.Duration, startOSD string) bool {
	if a.adFilter.clockFallbackAttempted || a.adFilter.restore.active {
		return false
	}
	a.adFilter.clockFallbackAttempted = true
	return a.beginAdRestoreWithOSD(targetOrig, false, -1, true, startOSD)
}

func (a *app) checkAdClockHealth(c *ui.Context, p mediaPlayer) bool {
	if !a.adFilter.active || !a.adFilter.planReady || !a.adFilter.plan.Filtered() || a.adFilter.restore.active {
		return false
	}
	if p == nil || !p.Ready() || p.Err() != nil {
		return false
	}
	var fallbackNow time.Time
	if c != nil {
		fallbackNow = c.Now()
	}
	now := a.adNow(fallbackNow)

	// Check 1: duration mismatch (e.g. continuous-PTS hole leaving player duration near OrigDuration).
	if hole, shift := detectDurationHole(a.adFilter.plan, p.Duration()); hole {
		var targetOrig time.Duration
		switch {
		case a.adFilter.hasPendingOrig:
			targetOrig = a.adFilter.pendingOrigResume
		case a.resumeAt > 0:
			if a.adFilter.hasResumeOrig {
				targetOrig = a.adFilter.resumeTargetOrig
			} else {
				targetOrig = a.adFilter.plan.Timeline.PlaybackToOrig(a.resumeAt)
			}
		default:
			targetOrig = clampOrigPos(p.Position()+shift, a.adFilter.plan.OrigDuration)
		}
		a.adFilter.clockHole = true
		a.adFilter.clockHoleShift = shift
		a.lastPosition = targetOrig
		return a.triggerAdClockFallback(targetOrig, "检测到时间轴偏差，正在恢复原版…")
	}

	// Check 2: cross-seam seekWatch (catches seeks landing on reset or hole PTS).
	if sw := &a.adFilter.seekWatch; sw.active {
		if !p.Playing() || p.Buffering() {
			sw.progressActive = false
		} else {
			curPos := p.Position()
			if absTimeDuration(curPos-sw.targetPB) <= adClockSeekLandTol {
				*sw = adSeekWatch{}
			} else {
				if !sw.progressActive {
					sw.progressActive = true
					sw.firstPos = curPos
				}
				if curPos-sw.firstPos >= adClockSeekAdvanceMin && now.Sub(sw.startedAt) >= adClockSeekWatchGrace {
					isReset := sw.lastSeamPB >= 4*time.Second && curPos <= sw.targetPB-sw.lastSeamPB+adClockJumpSlack
					isHole := sw.removedBefore >= 2*time.Second && curPos >= sw.targetPB+sw.removedBefore-adClockJumpSlack
					if isReset || isHole {
						targetOrig := sw.targetOrig
						*sw = adSeekWatch{}
						if isHole {
							a.adFilter.clockHole = true
							a.adFilter.clockHoleShift = planIntroShift(a.adFilter.plan)
						}
						return a.triggerAdClockFallback(targetOrig, "检测到跳转时间轴偏差，正在恢复原版…")
					}
				}
				if now.Sub(sw.startedAt) >= 8*time.Second {
					*sw = adSeekWatch{}
				} else if c != nil {
					c.After(250 * time.Millisecond)
				}
			}
		}
	}

	if a.adFilter.hasPendingOrig || a.resumeAt > 0 {
		return false
	}
	if !p.Playing() || p.Buffering() {
		a.adFilter.clockSampleValid = false
		a.adFilter.stallActive = false
		return false
	}

	curPos := p.Position()
	seams := adPlanSeams(a.adFilter.plan)
	if len(seams) == 0 {
		a.adFilter.clockSampleValid = true
		a.adFilter.clockLastPos = curPos
		a.adFilter.clockLastAt = now
		return false
	}

	// Check 3: spontaneous forward hole jump or backward reset jump near a seam.
	if a.adFilter.clockSampleValid && !a.adFilter.clockHole {
		dt := now.Sub(a.adFilter.clockLastAt)
		if dt >= 0 && dt <= 5*time.Second {
			prevPos := a.adFilter.clockLastPos
			rate := p.Rate()
			if rate <= 0 {
				rate = 1
			}
			expected := prevPos + time.Duration(float64(dt)*rate)
			for _, seam := range seams {
				if prevPos < seam.pb-adClockSeamProximity || prevPos > seam.pb+time.Second {
					continue
				}
				jump := curPos - expected
				minJ := max(500*time.Millisecond, min(adClockMinJump, seam.removedDur/2))
				if jump >= minJ && absTimeDuration(jump-seam.removedDur) <= adClockJumpSlack && curPos >= seam.pb+seam.removedDur-adClockJumpSlack {
					shift := planIntroShift(a.adFilter.plan)
					a.adFilter.clockHole = true
					a.adFilter.clockHoleShift = shift
					targetOrig := clampOrigPos(curPos+shift, a.adFilter.plan.OrigDuration)
					a.lastPosition = targetOrig
					return a.triggerAdClockFallback(targetOrig, "检测到时间轴跳变，正在恢复原版…")
				}
				if curPos < prevPos-adClockBackwardJumpTol {
					targetOrig := a.adFilter.plan.Timeline.PlaybackToOrig(prevPos)
					a.lastPosition = targetOrig
					return a.triggerAdClockFallback(targetOrig, "检测到时间轴重置，正在恢复原版…")
				}
			}
		}
	}

	a.adFilter.clockSampleValid = true
	a.adFilter.clockLastPos = curPos
	a.adFilter.clockLastAt = now

	// Check 4: seam stall while playing and not buffering (e.g. reset PTS freeze).
	nearSeam := false
	for _, seam := range seams {
		if absTimeDuration(curPos-seam.pb) <= adClockSeamProximity {
			nearSeam = true
			break
		}
	}
	if !nearSeam {
		a.adFilter.stallActive = false
	} else if !a.adFilter.stallActive || absTimeDuration(curPos-a.adFilter.stallAnchorPos) >= adClockStallMoveEpsilon {
		a.adFilter.stallActive = true
		a.adFilter.stallAnchorPos = curPos
		a.adFilter.stallSince = now
		if c != nil {
			c.After(250 * time.Millisecond)
		}
	} else if now.Sub(a.adFilter.stallSince) >= adClockSeamStallLimit {
		a.adFilter.stallActive = false
		targetOrig := a.playbackToOrigForPlayer(p, curPos)
		return a.triggerAdClockFallback(targetOrig, "接缝播放停顿，正在恢复原版…")
	} else if c != nil {
		c.After(250 * time.Millisecond)
	}
	return false
}

// resolveResumeTarget converts an Original resume position into a Playback seek
// target once the AdPlan is ready, suppressing pseudo-resumes at 0 and inside
// a removed ending tail.
func (a *app) resolveResumeTarget(atOrig time.Duration) time.Duration {
	if atOrig <= 0 {
		return 0
	}
	if !a.adFilter.active || !a.adFilter.planReady || a.adFilter.plan.Timeline.IsIdentity() {
		return atOrig
	}
	tm := a.adFilter.plan.Timeline
	if origDur := tm.OrigDuration(); origDur > 0 && atOrig >= origDur-historyEndSlack*time.Second {
		return 0
	}
	pb := tm.OrigToPlayback(atOrig)
	if pbDur := tm.PlaybackDuration(); pbDur > 0 && pb >= pbDur {
		return 0
	}
	return pb
}

// stageEpisodeResume records the requested Original resume timestamp. When ad
// filtering is enabled and the plan is not yet published, it defers conversion
// and opening skip until the current playback ID's plan or bypass arrives.
func (a *app) stageEpisodeResume(atOrig time.Duration) {
	a.adFilter.hasPendingOrig = false
	a.adFilter.pendingOrigResume = 0
	a.adFilter.hasResumeOrig = false
	a.adFilter.resumeTargetOrig = 0
	a.adFilter.suppressOpeningSkip = false
	a.adFilter.seekWatch = adSeekWatch{}
	a.adFilter.clockSampleValid = false
	a.adFilter.stallActive = false
	a.resumeIssued = false
	if atOrig <= 0 {
		a.resumeAt = 0
		return
	}
	if a.adFilter.active && a.adFilter.policy.Enabled && !a.adFilter.planReady {
		a.adFilter.hasPendingOrig = true
		a.adFilter.pendingOrigResume = atOrig
		a.resumeAt = 0
		return
	}
	a.resumeAt = a.resolveResumeTarget(atOrig)
}

func (a *app) maybeShowAdFilteredOSD(p mediaPlayer) {
	if !a.adFilter.active || !a.adFilter.planReady || a.adFilter.filteredOSDShown || !a.adFilter.plan.Filtered() {
		return
	}
	if p == nil || !p.Ready() || p.Err() != nil || a.playFailure != nil || a.adFilter.hasPendingOrig || a.resumeAt > 0 {
		return
	}
	if a.adFilter.restore.active || a.adFilter.clockHole {
		return
	}
	secs := max(1, int(math.Round(a.adFilter.plan.RemovedDuration().Seconds())))
	a.adFilter.filteredOSDShown = true
	a.showPlayerOSD(fmt.Sprintf("已过滤 %d 段广告（共 %d 秒）", len(a.adFilter.plan.Removed), secs))
}

func (a *app) cancelPendingAdRestore() {
	st := a.adFilter.restore
	if !st.active {
		return
	}
	a.adFilter.restore = adRestoreState{}
	if st.player != nil {
		st.player.Close()
	}
	if a.proxy != nil && st.newSessionID != "" {
		a.proxy.RemoveSession(st.newSessionID)
	}
}

func (a *app) currentOriginalPosition(p mediaPlayer) time.Duration {
	if a.adFilter.hasPendingOrig {
		return a.adFilter.pendingOrigResume
	}
	if a.resumeAt > 0 {
		if a.adFilter.hasResumeOrig {
			return a.adFilter.resumeTargetOrig
		}
		return a.playbackToOrigForPlayer(p, a.resumeAt)
	}
	if p != nil && p.Ready() && p.Err() == nil {
		return a.playbackToOrigForPlayer(p, p.Position())
	}
	return a.lastPosition
}

func (a *app) toggleAdFilterGlobal(p mediaPlayer) {
	a.ensurePreferences()
	next := !a.preferences.AdFilter.Enabled
	a.preferences.AdFilter.Enabled = next
	if err := a.savePreferences(); err != nil {
		a.preferences.AdFilter.Enabled = !next
		return
	}
	if next {
		// Enabling never modifies the active playlist in the background.
		a.showPlayerOSD("智能去广已开，下次打开生效")
		return
	}
	if a.adFilter.active && a.adFilter.plan.Filtered() {
		a.beginAdRestore(a.currentOriginalPosition(p), false, -1)
		return
	}
	a.showPlayerOSD("智能去广已关")
}

func (a *app) toggleAdFilterSiteDisabled(p mediaPlayer) {
	siteID := a.currentEpisodeAdSiteID()
	if siteID == "" {
		return
	}
	a.ensurePreferences()
	disabled := a.preferences.AdFilter.isSiteDisabled(siteID)
	prev := slices.Clone(a.preferences.AdFilter.DisabledSites)
	if disabled {
		a.preferences.AdFilter.DisabledSites = slices.DeleteFunc(slices.Clone(prev), func(s string) bool { return s == siteID })
	} else {
		a.preferences.AdFilter.DisabledSites = append(slices.Clone(prev), siteID)
	}
	if err := a.savePreferences(); err != nil {
		a.preferences.AdFilter.DisabledSites = prev
		return
	}
	if disabled {
		// Re-enabling a site only affects subsequent opens.
		a.showPlayerOSD("已解除本站禁用，下次打开生效")
		return
	}
	if a.adFilter.active && a.adFilter.plan.Filtered() {
		a.beginAdRestore(a.currentOriginalPosition(p), false, -1)
		return
	}
	a.showPlayerOSD("已禁用本站去广")
}

// beginAdRestore starts a two-phase restore transaction that keeps the old
// player and old TimelineMap alive until the unfiltered player is ready and
// positioned at targetOrig.
func (a *app) beginAdRestore(targetOrig time.Duration, isReplay bool, rangeIdx int) bool {
	return a.beginAdRestoreWithOSD(targetOrig, isReplay, rangeIdx, false, "正在恢复原版…")
}

func (a *app) beginAdRestoreWithOSD(targetOrig time.Duration, isReplay bool, rangeIdx int, isAutoFallback bool, startOSD string) bool {
	if a.adFilter.restore.active {
		return false
	}
	if !a.adFilter.active || !a.adFilter.plan.Filtered() || a.player == nil {
		return false
	}
	if targetOrig < 0 {
		targetOrig = 0
	}
	if a.adFilter.plan.OrigDuration > 0 && targetOrig > a.adFilter.plan.OrigDuration {
		targetOrig = a.adFilter.plan.OrigDuration
	}
	a.adFilter.restoreTargetOrig = targetOrig
	a.adFilter.restoreIsReplay = isReplay
	a.adFilter.restoreRangeIdx = rangeIdx

	oldID := a.adFilter.playbackID
	if a.proxy == nil || oldID == "" {
		a.failAdRestoreStart()
		return false
	}
	nextVer := a.nextAdPolicyVersion()
	newID, newLocalURL, err := a.proxy.RegisterRestoredSession(oldID, nextVer, nil)
	if err != nil {
		a.failAdRestoreStart()
		return false
	}
	newPlayer, err := a.openMediaURL(newLocalURL)
	if err != nil {
		a.proxy.RemoveSession(newID)
		a.failAdRestoreStart()
		return false
	}
	// Keep the staged player muted until commit so audio does not double up.
	newPlayer.SetMuted(true)
	if a.preferences.Rate > 0 {
		newPlayer.SetRate(a.player.Rate())
	}
	newPlayer.SetVolume(a.player.Volume())

	streams := make([]streamCopy, len(a.playingStreams))
	for i, s := range a.playingStreams {
		var hdr map[string]string
		if len(s.Headers) > 0 {
			hdr = make(map[string]string, len(s.Headers))
			for k, v := range s.Headers {
				hdr[k] = v
			}
		}
		streams[i] = streamCopy{
			URL:      s.URL,
			Label:    s.Label,
			Filename: s.Filename,
			IsHLS:    s.IsHLS,
			Headers:  hdr,
		}
	}

	a.adFilter.restoreErrMsg = ""
	a.adFilter.restoreFailed = false
	a.adFilter.restore = adRestoreState{
		active:            true,
		player:            newPlayer,
		oldSessionID:      oldID,
		newSessionID:      newID,
		newLocalURL:       newLocalURL,
		targetOrig:        targetOrig,
		isReplay:          isReplay,
		isAutoFallback:    isAutoFallback,
		wasPlaying:        a.player.Playing(),
		rate:              a.player.Rate(),
		volume:            a.player.Volume(),
		muted:             a.muted,
		aspect:            a.playerExtra.aspect,
		rotation:          a.playerExtra.rotation,
		loop:              a.playerExtra.loop,
		subDelay:          a.playerExtra.subDelay,
		panelOpen:         a.panelOpen,
		panelTouched:      a.panelTouched,
		panelSkipOpen:     a.panelSkipOpen,
		panelWasShown:     a.panelWasShown,
		startedAt:         a.adNow(time.Time{}),
		playingSource:     a.playingSource,
		playingEpisode:    a.playingEpisode,
		playingSourceIdx:  a.playingSourceIdx,
		playingEpisodeIdx: a.playingEpisodeIdx,
		playingStreams:    streams,
		playingStreamIdx:  a.playingStreamIdx,
		danmakuSourceURL:  a.danmaku.sourceURL,
		siteID:            a.adFilter.siteID,
		siteLabel:         a.adFilter.siteLabel,
		origDuration:      a.adFilter.plan.OrigDuration,
		origSegCount:      a.adFilter.plan.SegmentCountOrig,
		policyVersion:     nextVer,
	}
	if startOSD == "" {
		startOSD = "正在恢复原版…"
	}
	a.showPlayerOSD(startOSD)
	return true
}

func (a *app) renderStagedAdRestoreView(c *ui.Context, active mediaPlayer) {
	st := &a.adFilter.restore
	if !st.active || st.player == nil || st.player == active {
		return
	}
	ui.Box(c.Key("ad-restore-stage")).Absolute().Top(0).Left(0).Right(0).Bottom(0).
		IgnoreInput(true).AccessHidden(true).PassThrough().Children(func() {
		st.player.View(c).Key(st.player).Fill().Fit(a.playerVideoFit()).
			IgnoreInput(true).AccessHidden(true).PassThrough()
	})
	ui.Box(c.Key("ad-restore-cover")).Absolute().Top(0).Left(0).Right(0).Bottom(0).
		Background(ui.RGB(0, 0, 0)).IgnoreInput(true).AccessHidden(true).PassThrough()
}

func (a *app) failAdRestoreStart() {
	a.adFilter.restoreFailed = true
	a.adFilter.restoreErrMsg = "恢复失败，当前仍为过滤版"
	a.showPlayerOSD("恢复失败，当前仍为过滤版")
}

func (a *app) stepAdRestore(c *ui.Context) {
	st := &a.adFilter.restore
	if !st.active || st.player == nil {
		return
	}
	var fallbackNow time.Time
	if c != nil {
		fallbackNow = c.Now()
	}
	now := a.adNow(fallbackNow)
	if st.startedAt.IsZero() {
		st.startedAt = now
	}
	if st.player.Err() != nil {
		a.rollbackAdRestore()
		return
	}
	if now.Sub(st.startedAt) >= adRestoreTimeout {
		a.rollbackAdRestore()
		return
	}
	if !st.player.Ready() {
		if c != nil {
			c.After(50 * time.Millisecond)
		}
		return
	}
	if st.targetOrig > 0 {
		if !st.seekIssued {
			st.player.Seek(st.targetOrig)
			st.seekIssued = true
		}
		diff := st.player.Position() - st.targetOrig
		if diff < 0 {
			diff = -diff
		}
		if diff > time.Second {
			if c != nil {
				c.After(50 * time.Millisecond)
			}
			return
		}
	}
	a.commitAdRestore()
}

func (a *app) rollbackAdRestore() {
	st := a.adFilter.restore
	a.adFilter.restore = adRestoreState{}
	if st.player != nil {
		st.player.Close()
	}
	if a.proxy != nil && st.newSessionID != "" {
		a.proxy.RemoveSession(st.newSessionID)
	}
	a.adFilter.restoreFailed = true
	a.adFilter.restoreErrMsg = "恢复失败，当前仍为过滤版"
	a.showPlayerOSD("恢复失败，当前仍为过滤版")
}

func (a *app) commitAdRestore() {
	st := a.adFilter.restore
	// Snapshot latest control state from the active player before adoptPlayer closes it.
	wasPlaying, rate, volume, muted := st.wasPlaying, st.rate, st.volume, st.muted
	if cur := a.player; cur != nil && cur != st.player {
		wasPlaying = cur.Playing()
		if r := cur.Rate(); r > 0 {
			rate = r
		}
		volume = cur.Volume()
		muted = a.muted
	}
	// Detach restore before adoptPlayer so closeCurrentPlayer does not close st.player.
	a.adFilter.restore = adRestoreState{}
	nowFn := a.adFilter.nowFn
	statsOpen := a.playerExtra.statsOpen

	newPlayer := st.player
	a.adoptPlayer(newPlayer)

	// Restore session and playback metadata.
	a.proxySession = st.newSessionID
	a.setSeekPreviewMedia(seekPreviewMedia{target: st.newLocalURL})
	a.playingLive, a.playingDirect = false, false
	a.playingSource = st.playingSource
	a.playingEpisode = st.playingEpisode
	a.playingSourceIdx = st.playingSourceIdx
	a.playingEpisodeIdx = st.playingEpisodeIdx
	if len(st.playingStreams) > 0 {
		a.playingStreams = restoreStreamCopies(st.playingStreams)
		a.playingStreamIdx = st.playingStreamIdx
	}
	a.danmaku.sourceURL = st.danmakuSourceURL
	a.panelOpen = st.panelOpen
	a.panelTouched = st.panelTouched
	a.panelSkipOpen = st.panelSkipOpen
	a.panelWasShown = st.panelWasShown
	a.muted = muted
	newPlayer.SetMuted(muted)
	newPlayer.SetVolume(volume)
	if rate > 0 {
		newPlayer.SetRate(rate)
	}
	if st.aspect != aspectOriginal {
		a.setVideoAspect(newPlayer, st.aspect)
	}
	if st.rotation != 0 {
		a.playerExtra.rotation = st.rotation
		if ap, ok := newPlayer.(advancedMediaPlayer); ok {
			_ = ap.SetVideoRotate(st.rotation)
		}
	}
	if st.loop {
		a.playerExtra.loop = true
		if ap, ok := newPlayer.(advancedMediaPlayer); ok {
			_ = ap.SetLoop(true)
		}
	}
	if st.subDelay != 0 {
		a.playerExtra.subDelay = st.subDelay
		if ap, ok := newPlayer.(advancedMediaPlayer); ok {
			_ = ap.SetSubtitleDelay(st.subDelay)
		}
	}
	a.playerExtra.statsOpen = statsOpen
	a.playerExtra.statsCache = playerStatsCache{}
	if wasPlaying {
		newPlayer.Play()
	} else {
		newPlayer.Pause()
	}
	a.lastPosition = st.targetOrig
	a.resumeAt = 0
	a.resumeIssued = false
	a.playbackStarted = true

	// Install restored identity timeline and suppress opening skip (especially for replay or mid-episode fallback).
	suppressOpeningSkip := st.isReplay || st.targetOrig > 0
	tm := proxy.NewTimelineMap(st.origDuration, nil)
	a.adFilter = adPlaybackState{
		active:     true,
		playbackID: st.newSessionID,
		siteID:     st.siteID,
		siteLabel:  st.siteLabel,
		policy:     proxy.AdPolicy{Enabled: false, SiteID: st.siteID, Version: st.policyVersion},
		plan: proxy.AdPlan{
			PlaybackID:       st.newSessionID,
			Status:           proxy.AdStatusRestored,
			BypassReason:     proxy.BypassRestored,
			PolicyVersion:    st.policyVersion,
			OrigDuration:     st.origDuration,
			PlaybackDuration: st.origDuration,
			Timeline:         tm,
			SegmentCountOrig: st.origSegCount,
			SegmentCountKept: st.origSegCount,
		},
		planReady:           true,
		filteredOSDShown:    true,
		suppressOpeningSkip: suppressOpeningSkip,
		nowFn:               nowFn,
	}
	a.skipPlayback = seriesSkipPlayback{player: newPlayer, openingHandled: suppressOpeningSkip}
	if a.proxy != nil && st.oldSessionID != "" && st.oldSessionID != st.newSessionID {
		a.proxy.RemoveSession(st.oldSessionID)
	}
	a.status = "正在播放"
	a.syncNowPlaying()
	a.startDanmaku()
	if st.isAutoFallback {
		a.showPlayerOSD("已自动恢复本集原版")
	} else if st.isReplay {
		a.showPlayerOSD("已恢复原版并定位到该片段")
	} else {
		a.showPlayerOSD("已恢复本集原版")
	}
}

func restoreStreamCopies(in []streamCopy) []catalog.Stream {
	out := make([]catalog.Stream, len(in))
	for i, s := range in {
		var hdr map[string]string
		if len(s.Headers) > 0 {
			hdr = make(map[string]string, len(s.Headers))
			for k, v := range s.Headers {
				hdr[k] = v
			}
		}
		out[i] = catalog.Stream{
			URL:      s.URL,
			Label:    s.Label,
			Filename: s.Filename,
			IsHLS:    s.IsHLS,
			Headers:  hdr,
		}
	}
	return out
}

func (a *app) retryAdRestore() bool {
	if !a.adFilter.restoreFailed {
		return false
	}
	target := a.adFilter.restoreTargetOrig
	if !a.adFilter.restoreIsReplay {
		target = a.currentOriginalPosition(a.player)
	}
	return a.beginAdRestore(target, a.adFilter.restoreIsReplay, a.adFilter.restoreRangeIdx)
}

func adBypassReasonLabel(code string) string {
	switch code {
	case proxy.BypassDisabled:
		return "全局已关闭"
	case proxy.BypassSiteDisabled:
		return "本站已禁用"
	case proxy.BypassUnknownSite:
		return "站点身份不明"
	case proxy.BypassRestored:
		return "已恢复本集原版"
	case proxy.BypassNonEpisode:
		return "仅剧集点播启用"
	case proxy.BypassMasterPlaylist, proxy.BypassMasterVariant:
		return "多码率/主列表已旁路"
	case proxy.BypassAlternativeMedia:
		return "含独立音轨或外置字幕"
	case proxy.BypassLiveOrNoEndlist:
		return "直播或缺少 ENDLIST"
	case proxy.BypassEncrypted:
		return "含加密标签已旁路"
	case proxy.BypassByteRange:
		return "含 BYTERANGE 已旁路"
	case proxy.BypassInitMap:
		return "含初始化段 MAP 已旁路"
	case proxy.BypassIFramesOnly:
		return "仅 I 帧列表已旁路"
	case proxy.BypassLLHLS:
		return "低延迟列表已旁路"
	case proxy.BypassGap:
		return "含 GAP 标签已旁路"
	case proxy.BypassProgramDateTime:
		return "含绝对时间标签已旁路"
	case proxy.BypassUnsupportedTag:
		return "含暂不支持的控制标签"
	case proxy.BypassCueInvalid:
		return "CUE 标记异常已旁路"
	case proxy.BypassBadDuration:
		return "分片时长异常已旁路"
	case proxy.BypassNotMediaPlaylist:
		return "非 HLS 媒体已旁路"
	case proxy.BypassMalformed:
		return "播放列表格式不满足准入"
	case proxy.BypassPeriodicDiscont:
		return "周期封装保护旁路"
	case proxy.BypassMultiCDN:
		return "多 CDN 交替保护旁路"
	case proxy.BypassRangeTooLong:
		return "单段超过 90 秒保护旁路"
	case proxy.BypassRatioExceeded:
		return "删除占比超过 40% 保护旁路"
	case proxy.BypassNoContent:
		return "无有效正片已旁路"
	case proxy.BypassSequenceUnreliable:
		return "序列基值无法维护已旁路"
	case proxy.BypassVerifyFailed:
		return "改写复核未通过已旁路"
	default:
		if code == "" {
			return "已旁路"
		}
		return code
	}
}

func adReasonLabel(code string) string {
	switch code {
	case proxy.AdReasonExplicitCue:
		return "显式 CUE"
	case proxy.AdReasonStrongRepeat:
		return "同集强重复插播"
	case proxy.AdReasonRepeat:
		return "同集重复"
	case proxy.AdReasonStrongPath:
		return "强广告路径"
	case proxy.AdReasonDirDeviation:
		return "目录偏离"
	case proxy.AdReasonSeqBridge:
		return "序号续接"
	case proxy.AdReasonShortBetween:
		return "两长夹一短"
	case proxy.AdReasonIntroShort:
		return "片头短块"
	case proxy.AdReasonTwoSegment:
		return "两片插播"
	case proxy.AdReasonGridSpot:
		return "独立短段"
	default:
		return code
	}
}

func formatAdReasons(reasons []string) string {
	if len(reasons) == 0 {
		return "—"
	}
	parts := make([]string, len(reasons))
	for i, r := range reasons {
		parts[i] = adReasonLabel(r)
	}
	return strings.Join(parts, " + ")
}

func (a *app) adFilterSummaryText() string {
	if !a.adFilter.active {
		return "未启用"
	}
	if !a.adFilter.planReady {
		if a.adFilter.policy.Enabled {
			return "分析中…"
		}
		return "已关闭"
	}
	switch a.adFilter.plan.Status {
	case proxy.AdStatusFiltered:
		secs := max(1, int(math.Round(a.adFilter.plan.RemovedDuration().Seconds())))
		return fmt.Sprintf("已过滤 %d 段（共 %d 秒）", len(a.adFilter.plan.Removed), secs)
	case proxy.AdStatusNoAds:
		return "已开启 · 未发现高置信广告"
	case proxy.AdStatusRestored:
		return "已恢复本集原版"
	case proxy.AdStatusDisabled:
		return "未启用（" + adBypassReasonLabel(a.adFilter.plan.BypassReason) + "）"
	default:
		return "已旁路（" + adBypassReasonLabel(a.adFilter.plan.BypassReason) + "）"
	}
}

func (a *app) adFilterStatsSection(c *ui.Context) {
	if !a.hasEpisodes() || !a.adFilter.active {
		return
	}
	ui.Box(c).FillWidth().Height(1).Margin(4, 0).Background(ui.RGBA(255, 255, 255, 0.10)).PassThrough()
	ui.Column(c.Key("ad-filter-stats")).FillWidth().Gap(4).Children(func() {
		ui.Text(c, "智能去广："+a.adFilterSummaryText()).FontSize(11.5).Bold().TextColor(ui.RGBA(248, 249, 255, 0.92)).SingleLine()
		if a.adFilter.restore.active {
			ui.Text(c, "正在恢复原版…").FontSize(10.5).TextColor(ui.RGB(255, 198, 130)).SingleLine()
		}
		if a.adFilter.restoreFailed && a.adFilter.restoreErrMsg != "" {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, a.adFilter.restoreErrMsg).FontSize(10.5).TextColor(ui.RGB(252, 165, 165)).SingleLine()
				if playerPopoverSmallChip(c, "重试恢复原版", "重试恢复原版", "重试加载本集未删原版").Clicked() {
					a.retryAdRestore()
				}
			})
		}
		if a.adFilter.planReady && a.adFilter.plan.Filtered() {
			for idx, r := range a.adFilter.plan.Removed {
				i := idx
				rng := r
				secs := int(math.Round(rng.Duration().Seconds()))
				line := fmt.Sprintf("%s–%s · %d秒 · %s",
					playerClock(rng.Start), playerClock(rng.End), secs, formatAdReasons(rng.Reasons))
				ui.Row(c.Key(fmt.Sprintf("ad-range-%d", i))).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, line).FontSize(10.5).FontFeatures("tnum").TextColor(ui.RGBA(228, 234, 250, 0.86)).SingleLine()
					btn := playerPopoverSmallChip(c, "从此段回看", fmt.Sprintf("从此段回看 %d", i+1), "恢复原版并定位到此段原始起点")
					btn.Disabled(a.adFilter.restore.active)
					if btn.Clicked() {
						a.beginAdRestore(rng.Start, true, i)
					}
				})
			}
			restoreBtn := playerPopoverSmallChip(c, "恢复本集原版", "恢复本集原版", "临时恢复本集未删原版并保留原片进度")
			restoreBtn.Disabled(a.adFilter.restore.active)
			if restoreBtn.Clicked() {
				a.beginAdRestore(a.currentOriginalPosition(a.player), false, -1)
			}
		}
	})
}

func (a *app) adFilterMenuSection(m *ui.Menu, p mediaPlayer, iconTint func(bool) ui.Color) {
	if !a.hasEpisodes() {
		return
	}
	a.ensurePreferences()
	globalOn := a.preferences.AdFilter.Enabled
	siteID := a.currentEpisodeAdSiteID()
	siteDisabled := siteID != "" && a.preferences.AdFilter.isSiteDisabled(siteID)
	trailing := "已关"
	if globalOn && siteDisabled {
		trailing = "本站禁用"
	} else if a.adFilter.planReady && a.adFilter.plan.Filtered() {
		trailing = fmt.Sprintf("已滤%d段", len(a.adFilter.plan.Removed))
	} else if globalOn {
		trailing = "已开"
	}
	m.Submenu("智能去广", func(sub *ui.Menu) {
		if sub.Item("开启智能去广").ID("ad-filter-global").Checked(globalOn).Chosen() {
			a.toggleAdFilterGlobal(p)
		}
		if siteID != "" {
			if sub.Item("本站禁用去广").ID("ad-filter-site-disable").Checked(siteDisabled).Chosen() {
				a.toggleAdFilterSiteDisabled(p)
			}
		}
		if a.adFilter.active && a.adFilter.plan.Filtered() {
			sub.Separator()
			if sub.Item("恢复本集原版").ID("ad-filter-restore").Chosen() {
				a.beginAdRestore(a.currentOriginalPosition(p), false, -1)
			}
		}
		if a.adFilter.restoreFailed {
			if sub.Item("重试恢复原版").ID("ad-filter-restore-retry").Chosen() {
				a.retryAdRestore()
			}
		}
		sub.Separator()
		if sub.Item("查看去广明细").ID("ad-filter-details").Chosen() {
			a.playerExtra.statsOpen = true
			a.playerExtra.statsCache = playerStatsCache{}
		}
	}).Icon(menuIconInfo).IconColor(iconTint(globalOn && !siteDisabled)).Trailing(trailing)
}
