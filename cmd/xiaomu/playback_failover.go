package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/arixbit/xiaomu-desktop/internal/resolve"
	"github.com/arixbit/xiaomu-desktop/internal/source"
)

// routeWalkMax is how many alternate lines or sources a "just play" request
// may try after the first one fails. Explicit episode clicks never walk.
const routeWalkMax = 3

// Allow a full 30-second startup wait and leave time for a backup. All
// automatic attempts, including resolving their URLs, share this budget.
const routeWalkLimit = 60 * time.Second

var errRouteWalkTimeout = fmt.Errorf("自动尝试播放超过 %d 秒，可重试或换一条线路", routeWalkLimit/time.Second)

// routeWalk follows a play request that means "play this episode", not
// "play this exact line". It tries the next matching line, then another
// known source, and stops at the first open that succeeds.
type routeWalk struct {
	on       bool
	hops     int
	tried    map[string]struct{}
	deadline time.Time
	line     string
	episode  catalog.Episode
	at       time.Duration
}

func routeTryKey(item library.Item, line string) string {
	return "line\x00" + sourceMemoryItemKey(item) + "\x00" + line
}

func routeSourceKey(item library.Item) string {
	return "src\x00" + sourceMemoryItemKey(item)
}

func (a *app) stopRouteWalk() {
	a.routeWalk = routeWalk{}
}

func (a *app) beginRouteWalk() {
	a.routeWalk = routeWalk{on: true, tried: map[string]struct{}{}, deadline: time.Now().Add(routeWalkLimit)}
	a.playbackStarted = false
}

// armRouteWalk continues a walk that already rejected some lines while
// resolving a saved episode. The opened line is remembered so a later
// startup error does not retry it.
func (a *app) armRouteWalk(item library.Item, line string, episode catalog.Episode, at time.Duration, exhausted []string, deadline time.Time) {
	tried := make(map[string]struct{}, len(exhausted)+1)
	for _, name := range exhausted {
		tried[routeTryKey(item, name)] = struct{}{}
	}
	if line != "" {
		tried[routeTryKey(item, line)] = struct{}{}
	}
	a.routeWalk = routeWalk{on: true, hops: len(exhausted), tried: tried, deadline: deadline, line: line, episode: episode, at: at}
	a.playbackStarted = false
}

func (a *app) rememberWalkEpisode(line string, episode catalog.Episode, at time.Duration) {
	if !a.routeWalk.on || a.title == nil {
		return
	}
	if a.routeWalk.tried == nil {
		a.routeWalk.tried = map[string]struct{}{}
	}
	a.routeWalk.tried[routeTryKey(a.title.item, line)] = struct{}{}
	a.routeWalk.line = line
	a.routeWalk.episode = episode
	a.routeWalk.at = at
}

func (w *routeWalk) canAdvance(cause error) bool {
	if !w.on || w.hops >= routeWalkMax || cause == nil || errors.Is(cause, context.Canceled) ||
		errors.Is(cause, errRouteWalkTimeout) || w.expired(time.Now()) {
		return false
	}
	_, needAuth := pan.AuthRequiredProvider(cause)
	return !needAuth
}

func (w *routeWalk) expired(now time.Time) bool {
	return w.on && !now.Before(w.deadline)
}

// advanceRouteWalk starts the next matching line or source.
// It reports whether another attempt is now running.
func (a *app) advanceRouteWalk(failedLine string, episode catalog.Episode, at time.Duration, cause error) bool {
	if a.title == nil || !a.routeWalk.canAdvance(cause) {
		return false
	}
	if a.routeWalk.tried == nil {
		a.routeWalk.tried = map[string]struct{}{}
	}
	a.routeWalk.tried[routeTryKey(a.title.item, failedLine)] = struct{}{}
	a.routeWalk.line = failedLine
	a.routeWalk.episode = episode
	a.routeWalk.at = at
	t := a.title
	current := t.line
	if t.detail != nil {
		for i, src := range t.detail.Sources {
			if src.Name == failedLine {
				current = i
				break
			}
		}
	}
	if line, ep, ok := a.nextWalkLine(t.item, t.detail, current, episode); ok {
		name := t.detail.Sources[line].Name
		a.routeWalk.hops++
		a.routeWalk.line = name
		a.routeWalk.episode = ep
		a.routeWalk.tried[routeTryKey(a.title.item, name)] = struct{}{}
		a.announceRouteHop(name, false)
		before := a.jobGen(jobPlay)
		a.loadEpisode(name, ep, at, false)
		if a.jobGen(jobPlay) != before {
			return true
		}
	}
	a.routeWalk.tried[routeSourceKey(a.title.item)] = struct{}{}
	item, ok := a.nextWalkSource()
	if !ok {
		return false
	}
	a.routeWalk.hops++
	a.routeWalk.tried[routeSourceKey(item)] = struct{}{}
	a.announceRouteHop(item.Entry.Label(), true)
	a.switchSourceInternal(item, false)
	return true
}

func (a *app) continueRouteWalk(cause error) bool {
	w := &a.routeWalk
	return w.on && a.hopOrFail(w.line, w.episode, w.at, cause, cause, false)
}

func (a *app) announceRouteHop(label string, source bool) {
	label = strings.TrimSpace(label)
	text := "这条没开起来，正在换一条线路"
	if source {
		if label == "" {
			text = "这条没开起来，正在换一个来源"
		} else {
			text = "这条没开起来，正在换来源「" + label + "」"
		}
	} else if label != "" {
		text = "这条没开起来，正在换「" + label + "」"
	}
	if a.player != nil {
		a.showPlayerOSD(text)
	}
}

func (a *app) nextWalkLine(item library.Item, detail *catalog.Detail, current int, episode catalog.Episode) (int, catalog.Episode, bool) {
	if detail == nil {
		return 0, catalog.Episode{}, false
	}
	lines := detail.Sources
	for step := 1; step < len(lines); step++ {
		i := step
		if current >= 0 && current < len(lines) {
			i = (current + step) % len(lines)
		}
		src := lines[i]
		if _, seen := a.routeWalk.tried[routeTryKey(item, src.Name)]; seen {
			continue
		}
		only := catalog.Detail{Sources: lines[i : i+1]}
		if _, ep, ok := matchEpisode(only, episode.Name, -1); ok {
			return i, ep, true
		}
		if current >= 0 && current < len(lines) {
			if ep, ok := unmatchedSingleMovie(lines[current], src, episode); ok {
				return i, ep, true
			}
		}
	}
	return 0, catalog.Episode{}, false
}

func (a *app) nextWalkSource() (library.Item, bool) {
	if a.title == nil || a.routeWalk.hops >= routeWalkMax {
		return library.Item{}, false
	}
	for _, item := range a.candidates() {
		if a.title.isCurrent(item) {
			continue
		}
		if _, seen := a.routeWalk.tried[routeSourceKey(item)]; seen {
			continue
		}
		if a.title.failed[itemKey(item)] != "" {
			continue
		}
		if item.Entry.Config == nil && item.Entry.Site.API == "" && item.Video.ID == "" {
			continue
		}
		return item, true
	}
	return library.Item{}, false
}

// resolvePlayableLine tries the requested line, then other lines that carry
// the same episode. Auth failures stop the walk so the caller can ask for login.
func resolvePlayableLine(ctx context.Context, session source.Session, resolver resolve.Resolver, detail catalog.Detail, line int, episode catalog.Episode) (catalog.Playback, int, catalog.Episode, []string, error) {
	if session == nil || line < 0 || line >= len(detail.Sources) {
		return catalog.Playback{}, 0, catalog.Episode{}, nil, errors.New("没有可播放的线路")
	}
	var exhausted []string
	var last error
	attempts := 0
	for step := 0; step < len(detail.Sources) && attempts < routeWalkMax+1; step++ {
		if err := ctx.Err(); err != nil {
			return catalog.Playback{}, 0, catalog.Episode{}, exhausted, err
		}
		idx := line
		if step > 0 {
			idx = (line + step) % len(detail.Sources)
		}
		src := detail.Sources[idx]
		selected := episode
		if step > 0 {
			only := catalog.Detail{Sources: detail.Sources[idx : idx+1]}
			_, matched, ok := matchEpisode(only, episode.Name, -1)
			if !ok {
				matched, ok = unmatchedSingleMovie(detail.Sources[line], src, episode)
			}
			if !ok {
				continue
			}
			selected = matched
		}
		attempts++
		play, err := resolvePlay(ctx, session, resolver, src.Name, selected)
		if err == nil {
			return play, idx, selected, exhausted, nil
		}
		if _, needAuth := pan.AuthRequiredProvider(err); needAuth || errors.Is(err, context.Canceled) {
			return catalog.Playback{}, 0, catalog.Episode{}, exhausted, err
		}
		exhausted = append(exhausted, src.Name)
		last = err
	}
	if last == nil {
		last = errors.New("没有其他可播放线路")
	}
	return catalog.Playback{}, 0, catalog.Episode{}, exhausted, last
}

func unmatchedSingleMovie(current, target catalog.Source, requested catalog.Episode) (catalog.Episode, bool) {
	if len(current.Episodes) != 1 || len(target.Episodes) != 1 {
		return catalog.Episode{}, false
	}
	candidate := target.Episodes[0]
	if episodeMatchNumber(requested.Name) != 0 || episodeMatchNumber(candidate.Name) != 0 {
		return catalog.Episode{}, false
	}
	return candidate, true
}

func noteSwitchedLine(detail catalog.Detail, from string, line int) string {
	if from == "" || line < 0 || line >= len(detail.Sources) {
		return ""
	}
	name := detail.Sources[line].Name
	if name == from {
		return ""
	}
	return "已换到能播的线路：" + name
}

// hopOrFail either starts another route or records shown on the failure card.
// cause is the raw error used to decide whether another route is safe.
func (a *app) hopOrFail(line string, episode catalog.Episode, at time.Duration, cause, shown error, retried bool) bool {
	if a.advanceRouteWalk(line, episode, at, cause) {
		return true
	}
	if shown == nil {
		shown = cause
	}
	if errors.Is(cause, context.DeadlineExceeded) && a.routeWalk.expired(time.Now()) {
		shown = errRouteWalkTimeout
	}
	if a.routeWalk.hops > 0 && shown != nil {
		shown = fmt.Errorf("已自动换过 %d 条线路，%w", a.routeWalk.hops, shown)
	}
	a.playFailure = &episodeFailure{line: line, episode: episode, at: at, err: shown, retried: retried}
	a.stopRouteWalk()
	if a.player != nil {
		a.player.Pause()
	}
	a.status = ""
	return false
}
