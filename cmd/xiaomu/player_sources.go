package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/resolve"
	"github.com/arixbit/xiaomu-desktop/internal/source"
)

// A saved entry opens its recorded episode first. Discover the other sites
// independently so the viewer can switch without leaving playback.
func (a *app) savedEpisodeResult(t *titlePage, play catalog.Playback, episode catalog.Episode, at time.Duration, deadline time.Time) jobResult {
	return jobResult{discard: t.session.Close, apply: func() {
		a.clearTitle()
		a.title = t
		t.failed = map[string]string{}
		t.seeds = a.candidates() // keep already known sources available while the others respond
		lineName := ""
		if t.detail != nil && t.line >= 0 && t.line < len(t.detail.Sources) {
			lineName = t.detail.Sources[t.line].Name
		}
		note := t.routeNote
		exhausted := t.routeExhausted
		originLine := t.routeOriginLine
		originEp := t.routeOriginEpisode
		t.routeNote, t.routeExhausted = "", nil
		t.routeOriginLine, t.routeOriginEpisode = "", catalog.Episode{}
		if originLine == "" {
			originLine = lineName
		}
		if originEp.Name == "" && originEp.ID == "" {
			originEp = episode
		}
		origin := failoverOrigin{title: t, item: t.item, line: originLine, episode: originEp, at: at}
		a.armRouteWalk(t.item, lineName, episode, at, exhausted, deadline, origin)
		if opening := a.startEpisode(play, lineName, episode, at); note != "" && opening != nil {
			opening.confirmation = note
			opening.autoFailover = true
			opening.failoverOrigin = origin
			multi := t.detail != nil && len(t.detail.Sources) > 1
			if switched := formatRouteLabel(t.item.Entry, lineName, multi); switched != "" {
				opening.failoverLabel = "已自动换到 " + switched
			} else {
				opening.failoverLabel = note
			}
		}
		if a.player == nil && a.route() != routeDetail && !(a.routeWalk.on && a.running(jobPlay)) {
			a.clearTitle()
			return
		}
		if key := titleKey(t.name); a.playFailure == nil && key != "" && a.library.root != nil {
			t.sourceScan = &libraryScan{exactTitle: key}
			a.startScan(t.sourceScan, t.name, false)
		}
	}}
}

// episodeOpening follows the requested target independently of the media
// currently on screen. The resolver uses its job generation, and startup
// uses the identity of the newly adopted player.
type episodeOpening struct {
	title          *titlePage
	sourceLabel    string
	line           string
	episode        string
	jobGen         uint64
	player         mediaPlayer
	confirmation   string
	autoFailover   bool
	failoverLabel  string
	failoverOrigin failoverOrigin
}

func (a *app) beginEpisodeOpening(sourceLabel, line, episode string) *episodeOpening {
	opening := &episodeOpening{title: a.title, sourceLabel: sourceLabel, line: line, episode: episode}
	a.episodeOpening = opening
	return opening
}

func (a *app) pendingEpisodeOpening() *episodeOpening {
	opening := a.episodeOpening
	if opening == nil || opening.title != a.title {
		return nil
	}
	if opening.player != nil {
		if opening.player == a.player {
			return opening
		}
	} else if a.running(jobPlay) && opening.jobGen == a.jobGen(jobPlay) {
		return opening
	}
	return nil
}

func (o *episodeOpening) message() string {
	if o.line == "" && o.episode == "" {
		return "正在读取来源：" + o.sourceLabel
	}
	parts := make([]string, 0, 3)
	for _, label := range []string{o.sourceLabel, o.line, o.episode} {
		if label != "" {
			parts = append(parts, label)
		}
	}
	return "正在打开：" + strings.Join(parts, " · ")
}

func (a *app) finishEpisodeOpening(p mediaPlayer) {
	opening := a.episodeOpening
	if opening == nil || opening.player != p || p != a.player || opening.title != a.title {
		return
	}
	if a.playFailure != nil || p.Err() != nil {
		a.episodeOpening = nil
		return
	}
	if !p.Ready() || p.Buffering() || a.resumeAt > 0 || a.resumeIssued {
		return
	}
	if mpv, ok := p.(*mpvMediaPlayer); ok && !mpv.firstFrameReady() {
		return
	}
	a.episodeOpening = nil
	if opening.autoFailover && opening.failoverLabel != "" {
		a.showFailoverUndo(opening.failoverLabel, opening.failoverOrigin)
		return
	}
	a.showPlayerOSD(opening.confirmation)
}

func (a *app) titleSearch() *libraryScan {
	if t := a.title; t != nil && t.sourceScan != nil {
		return t.sourceScan
	}
	return &a.library.search
}

// The chooser owns an alternate site's session while the current player,
// history and recovery controls still belong to the original site.
type playerSourceChoice struct {
	item    library.Item
	session source.Session
	detail  *catalog.Detail
	line    string
	episode catalog.Episode
	message string
	failed  bool
	retried bool
}

func (a *app) clearPanelChoice() {
	if choice := a.panelChoice; choice != nil {
		a.closeSession(choice.session)
		a.panelChoice = nil
		a.panelSource = -1
	}
}

// singleMovieMatch allows switching directly between single-episode movie lines
// whose labels differ across providers (e.g. cloud-drive "电影.2026.2160p.4K"
// vs CMS "HD1080P" / "正片"), while never guessing for multi-episode series or
// numbered episodes.
func (a *app) singleMovieMatch(currentLine int, requested catalog.Episode, target catalog.Source) (catalog.Episode, bool) {
	if a.title == nil || a.title.detail == nil || currentLine < 0 || currentLine >= len(a.title.detail.Sources) {
		return catalog.Episode{}, false
	}
	if len(a.title.detail.Sources[currentLine].Episodes) != 1 || len(target.Episodes) != 1 {
		return catalog.Episode{}, false
	}
	candidate := target.Episodes[0]
	if episodeMatchNumber(requested.Name) != 0 || episodeMatchNumber(candidate.Name) != 0 {
		return catalog.Episode{}, false
	}
	return candidate, true
}

func (a *app) switchSource(item library.Item) {
	a.cancelMidPlaybackPending()
	a.clearFailoverUndo()
	a.stopRouteWalk()
	a.switchSourceInternal(item, false)
}

func (a *app) revertToFailoverOrigin(origin failoverOrigin, pos time.Duration) {
	t := a.title
	if t == nil || origin.title != t {
		return
	}
	a.cancelMidPlaybackPending()
	a.clearFailoverUndo()
	a.stopRouteWalk()
	a.midRecovery.suppressed = true
	if t.isCurrent(origin.item) || (origin.item.Entry.Config == nil && origin.item.Entry.Site.API == "") {
		a.playEpisodeAt(origin.line, origin.episode, pos)
	} else {
		a.switchToSpecificRoute(origin.item, origin.line, origin.episode, pos)
	}
	a.showPlayerOSD("已切回原线路")
}

func (a *app) switchToSpecificRoute(item library.Item, lineName string, episode catalog.Episode, at time.Duration) {
	t := a.title
	if t == nil {
		return
	}
	a.cancelJob(jobPlay)
	a.clearPanelChoice()
	a.cancelJob(jobTitle)
	choice := &playerSourceChoice{item: item, message: "正在切回原来源…"}
	a.panelChoice = choice
	opening := a.beginEpisodeOpening(item.Entry.Label(), "", "")
	assets := strings.TrimSpace(a.browser.assets)
	a.run(jobPlay, "读取来源", func(ctx context.Context) (jobResult, error) {
		session, detail, err := openItem(ctx, item, assets)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{discard: session.Close, apply: func() {
			if a.title != t || a.panelChoice != choice {
				session.Close()
				return
			}
			a.episodeOpening = nil
			choice.session, choice.detail = session, &detail
			choice.failed = false
			if len(detail.Sources) == 0 {
				choice.failed = true
				choice.message = "原来源已没有可播放线路"
				a.showPlayerOSD("切回原来源失败")
				return
			}
			lineIdx := 0
			for i, src := range detail.Sources {
				if src.Name == lineName {
					lineIdx = i
					break
				}
			}
			a.panelSource = lineIdx
			only := catalog.Detail{Sources: detail.Sources[lineIdx : lineIdx+1]}
			if _, ep, ok := matchEpisode(only, episode.Name, -1); ok {
				a.playPanelEpisodeInternal(lineIdx, ep, at, false)
				return
			}
			curLine := t.line
			if singleEp, ok := a.singleMovieMatch(curLine, episode, detail.Sources[lineIdx]); ok {
				a.playPanelEpisodeInternal(lineIdx, singleEp, at, false)
				return
			}
			for _, candidate := range detail.Sources[lineIdx].Episodes {
				if candidate.ID == episode.ID && episode.ID != "" {
					a.playPanelEpisodeInternal(lineIdx, candidate, at, false)
					return
				}
			}
			choice.message = "请选择要播放的分集"
			a.showPlayerOSD("未匹配原分集，请在右侧选集")
		}}, nil
	}, func(err error) {
		if a.panelChoice != choice {
			return
		}
		a.episodeOpening = nil
		choice.failed = true
		choice.message = jobError("读取来源", err)
		a.status = ""
		a.showPlayerOSD("切回原来源失败")
	})
	opening.jobGen = a.jobGen(jobPlay)
}

func (a *app) switchSourceInternal(item library.Item, isRetry bool) {
	t := a.title
	if t == nil {
		return
	}
	prevMessage := ""
	if isRetry && a.panelChoice != nil && sourceMemoryItemKey(a.panelChoice.item) == sourceMemoryItemKey(item) {
		prevMessage = a.panelChoice.message
	}
	a.cancelJob(jobPlay)
	a.clearPanelChoice()
	if t.isCurrent(item) {
		a.status = ""
		return
	}
	a.cancelJob(jobTitle)
	msg := "正在读取线路…"
	if prevMessage != "" {
		msg = prevMessage
	}
	choice := &playerSourceChoice{item: item, message: msg}
	a.panelChoice = choice
	opening := a.beginEpisodeOpening(item.Entry.Label(), "", "")
	assets := strings.TrimSpace(a.browser.assets)
	a.runUntil(jobPlay, "读取来源", a.routeWalk.deadline, func(ctx context.Context) (jobResult, error) {
		start := time.Now()
		session, detail, err := openItem(ctx, item, assets)
		elapsed := time.Since(start)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{discard: session.Close, apply: func() {
			if a.title != t || a.panelChoice != choice {
				session.Close()
				return
			}
			a.episodeOpening = nil
			choice.session, choice.detail = session, &detail
			choice.failed = false
			a.recordLatency(item.Entry.Key(), elapsed)
			a.panelSource = a.preferredLine(t.name, item, detail)
			if len(detail.Sources) == 0 {
				a.failureUI.retrying = false
				a.failureUI.retryJobGen = 0
				a.failureUI.copySeq++
				a.failureUI.copied = false
				a.failureUI.copyFailed = false
				if a.continueRouteWalk(errors.New("这个来源没有提供可播放线路")) {
					return
				}
				choice.failed = true
				choice.retried = isRetry
				choice.message = "这个来源没有提供可播放线路"
				if a.playFailure != nil {
					a.showPlayerOSD("切换失败：" + item.Entry.Label())
				} else {
					a.showPlayerOSD("该来源无可播放线路")
				}
				return
			}
			curLine, _, requested, at, ok := a.recoveryEpisode()
			if a.routeWalk.on && (a.routeWalk.episode.Name != "" || a.routeWalk.episode.ID != "") {
				requested, at, ok = a.routeWalk.episode, a.routeWalk.at, true
				curLine = t.line
				if t.detail != nil {
					for i, line := range t.detail.Sources {
						if line.Name == a.routeWalk.line {
							curLine = i
							break
						}
					}
				}
			}
			if ok {
				line, ep, found := rememberedEpisode(detail, detail.Sources[a.panelSource].Name, requested.Name)
				if !found {
					if singleEp, matched := a.singleMovieMatch(curLine, requested, detail.Sources[a.panelSource]); matched {
						line, ep, found = a.panelSource, singleEp, true
					}
				}
				if found {
					a.panelSource = line
					a.playPanelEpisodeInternal(line, ep, at, isRetry)
					return
				}
			}
			if a.continueRouteWalk(errors.New("未匹配当前分集")) {
				return
			}
			a.failureUI.retrying = false
			a.failureUI.retryJobGen = 0
			choice.failed = false
			choice.message = "请选择要播放的分集"
			a.showPlayerOSD("未匹配当前分集，请在右侧选集")
		}}, nil
	}, func(err error) {
		if a.panelChoice != choice {
			return
		}
		a.episodeOpening = nil
		a.failureUI.retrying = false
		a.failureUI.retryJobGen = 0
		a.failureUI.copySeq++
		a.failureUI.copied = false
		a.failureUI.copyFailed = false
		_ = a.sourceMemory.record(t.name, item, "", 0, false, time.Now())
		a.recordWalkFailureHealth(item, err)
		if a.continueRouteWalk(err) {
			return
		}
		choice.failed = true
		choice.retried = isRetry
		choice.message = jobError("读取来源", err)
		a.status = ""
		if a.playFailure != nil {
			a.showPlayerOSD("切换失败：" + item.Entry.Label())
		} else {
			a.showPlayerOSD("切换来源失败，继续播放原视频")
		}
	})
	opening.jobGen = a.jobGen(jobPlay)
}

func (a *app) selectPanelLine(detail *catalog.Detail, line int) {
	a.panelSource = line
	curLine, index, requested, at, ok := a.recoveryEpisode()
	if !ok {
		return
	}
	if a.panelChoice == nil && a.playFailure == nil && curLine == line {
		// Clicking back to the line already playing should cancel any pending
		// switch attempt without restarting the active stream.
		a.cancelJob(jobPlay)
		return
	}
	if a.panelChoice != nil {
		index = -1 // episode order can differ between sites
	}
	ep, found := catalog.Episode{}, false
	if _, matchedEp, ok := matchEpisode(catalog.Detail{Sources: detail.Sources[line : line+1]}, requested.Name, index); ok {
		ep, found = matchedEp, true
	} else if singleEp, ok := a.singleMovieMatch(curLine, requested, detail.Sources[line]); ok {
		ep, found = singleEp, true
	}
	if found {
		a.playPanelEpisode(line, ep, at)
		return
	}
	a.cancelJob(jobPlay)
	if a.panelChoice != nil {
		a.status = ""
		a.panelChoice.failed = false
		a.panelChoice.message = "请选择要播放的分集"
		a.showPlayerOSD("该线路无对应分集，请在右侧选集")
	} else {
		a.showPlayerOSD("该线路无对应分集，请在右侧选集")
	}
}

func (a *app) playPanelEpisode(line int, episode catalog.Episode, at time.Duration) {
	a.cancelMidPlaybackPending()
	a.clearFailoverUndo()
	a.stopRouteWalk()
	a.playPanelEpisodeInternal(line, episode, at, false)
}

func (a *app) playPanelEpisodeInternal(line int, episode catalog.Episode, at time.Duration, isRetry bool) {
	choice := a.panelChoice
	if choice == nil {
		a.playEpisodeAt(a.title.detail.Sources[line].Name, episode, at)
		return
	}
	name := choice.detail.Sources[line].Name
	resolver := resolve.Resolver{Sniff: a.sniffPage, Parsers: entryParsers(choice.item.Entry)}
	choice.line = name
	choice.episode = episode
	opening := a.beginEpisodeOpening(choice.item.Entry.Label(), name, episode.Name)
	if !isRetry {
		choice.failed = false
		choice.retried = false
		choice.message = "正在解析分集…"
	}
	start := time.Now()
	fail := func(cause error, message string) {
		if a.panelChoice != choice {
			return
		}
		a.episodeOpening = nil
		a.failureUI.retrying = false
		a.failureUI.retryJobGen = 0
		a.failureUI.copySeq++
		a.failureUI.copied = false
		a.failureUI.copyFailed = false
		a.recordWalkFailureHealth(choice.item, cause)
		if a.routeWalk.canAdvance(cause) {
			a.routeWalk.tried[routeTryKey(choice.item, name)] = struct{}{}
			if next, matched, ok := a.nextWalkLine(choice.item, choice.detail, line, episode); ok {
				a.routeWalk.hops++
				a.panelSource = next
				a.announceRouteHop(choice.detail.Sources[next].Name, false)
				a.playPanelEpisodeInternal(next, matched, at, false)
				return
			}
		}
		if a.continueRouteWalk(cause) {
			return
		}
		choice.failed = true
		choice.retried = isRetry
		choice.message, a.status = message, ""
		if a.playFailure != nil {
			route := formatRouteLabel(choice.item.Entry, name, choice.detail != nil && len(choice.detail.Sources) > 1)
			a.showPlayerOSD("切换失败：" + route)
		} else {
			a.showPlayerOSD("切换失败，继续播放原视频")
		}
		if a.title != nil {
			_ = a.sourceMemory.record(a.title.name, choice.item, name, time.Since(start), false, time.Now())
		}
	}
	a.runUntil(jobPlay, "切换来源", a.routeWalk.deadline, func(ctx context.Context) (jobResult, error) {
		play, err := resolvePlay(ctx, choice.session, resolver, name, episode)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.title == nil || a.panelChoice != choice {
				return
			}
			a.flushHistory()
			if !a.openEpisodeMediaForEntry(play, choice.item.Entry) {
				fail(errors.New(a.status), a.status)
				return
			}
			t := a.title
			a.closeSession(t.session)
			t.session, t.item, t.auto = choice.session, choice.item, false
			t.applyDetail(*choice.detail)
			t.line, t.chunk = line, 0
			delete(t.failed, itemKey(t.item))
			a.panelChoice = nil // session ownership moved to the title
			a.panelSource = line
			a.beginSourceAttempt(t.item, name, episode.Name)
			a.sourceAttempt.started = start
			started := a.notePlayingEpisode(name, episode, at)
			started.sourceLabel = opening.sourceLabel
			if a.routeWalk.on && a.routeWalk.hops > 0 {
				if switched := formatRouteLabel(t.item.Entry, name, true); switched != "" {
					started.autoFailover = true
					started.failoverLabel = "已自动换到 " + switched
					started.failoverOrigin = a.routeWalk.origin
					started.confirmation = started.failoverLabel
				}
			} else if switched := formatRouteLabel(t.item.Entry, name, true); switched != "" {
				started.confirmation = "已切换：" + switched
			}
		}}, nil
	}, func(err error) {
		fail(err, jobError("解析分集", err))
	})
	opening.jobGen = a.jobGen(jobPlay)
}
