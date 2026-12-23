package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/resolve"
)

func (a *app) pageSniffer() resolve.Sniffer {
	if a.sniff != nil {
		return a.sniff
	}
	return a.sniffPage
}

// A stalled page can consume the whole play job. Give a fresh isolated
// session one more chance within the original deadline.
func (a *app) sniffLivePage(ctx context.Context, play catalog.Playback) (catalog.Playback, error) {
	sniff := a.pageSniffer()
	first, cancel := context.WithTimeout(ctx, 10*time.Second)
	out, err := sniff(first, play)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return sniff(ctx, play)
	}
	return out, err
}

// liveHTTPTarget unwraps webpage-live prefixes and reports whether playback
// must extract a media URL before opening the player.
func liveHTTPTarget(raw string) (target string, needsResolve bool, ok bool) {
	target, _ = iptv.LivePlayTarget(raw)
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil || u.Host == "" {
		return target, false, false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return target, false, false
	}
	return target, !liveDirectMedia(target), true
}

func liveDirectMedia(raw string) bool {
	if resolve.Direct(raw) {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(path.Ext(u.Path), ".m3u")
}

func (a *app) finishLiveOpen(index, streamIndex int, pageURL string, startedWasLive, panelOpen, panelTouched bool) {
	channel := a.live.channels[index]
	a.cancelJob(jobLiveFrame)
	a.live.videoCheck = liveVideoCheck{}
	if m, ok := a.player.(*mpvMediaPlayer); ok && pageURL != "" {
		m.SetMuted(true)
		a.live.videoCheck.probeMuted = true
	}
	a.live.pageURL, a.live.canRefresh = pageURL, false
	if startedWasLive {
		a.panelOpen, a.panelTouched = panelOpen, panelTouched
	}
	a.playingLive = true
	a.live.catchupProgram = nil
	if a.player != nil {
		a.player.SetRate(1)
	}
	a.recordLastLiveChannel(index, streamIndex)
	a.ensureChannelEPG(channel)
	a.syncNowPlaying()
}

func (a *app) resolveLivePage(index, streamIndex, attempts int, rawURL, pageURL string, headers map[string]string, wasLive, panelOpen, panelTouched bool) {
	headers = maps.Clone(headers)
	a.run(jobPlay, "解析网页直播", func(ctx context.Context) (jobResult, error) {
		play, err := resolve.Resolver{Sniff: a.sniffLivePage}.Resolve(ctx, catalog.Playback{URL: pageURL, Headers: headers})
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if !a.liveResolveCurrent(index, streamIndex, rawURL) {
				return
			}
			opened := a.openPlaybackURL(play.URL, play.Headers, wasLive && a.live.videoCheck.failed)
			if opened || a.player == nil {
				a.live.playingChannel, a.live.playingStream = index, streamIndex
				a.live.started, a.live.attempts = time.Now(), attempts
			}
			if !opened {
				a.failLiveStream(index, streamIndex, attempts)
				return
			}
			a.finishLiveOpen(index, streamIndex, rawURL, wasLive, panelOpen, panelTouched)
		}}, nil
	}, func(err error) {
		if errors.Is(err, context.Canceled) {
			return
		}
		if !a.liveResolveCurrent(index, streamIndex, rawURL) {
			return
		}
		a.status = jobError("解析网页直播", err)
		a.failLiveStream(index, streamIndex, attempts)
	})
}

func (a *app) liveResolveCurrent(index, streamIndex int, rawURL string) bool {
	if index < 0 || index >= len(a.live.channels) {
		return false
	}
	streams := a.live.channels[index].Streams
	return streamIndex >= 0 && streamIndex < len(streams) && streams[streamIndex].URL == rawURL
}

func (a *app) failLiveStream(index, streamIndex, attempts int) {
	if index < 0 || index >= len(a.live.channels) {
		return
	}
	count := len(a.live.channels[index].Streams)
	if attempts < count && a.startLiveChannel(index, (streamIndex+1)%count, attempts) {
		return
	}
	if attempts >= count {
		a.status = fmt.Sprintf("该频道的 %d 条线路均未能启动，请稍后重试", count)
	}
	// A failed switch can leave another channel playing with its own retry budget.
	if a.live.playingChannel == index {
		a.live.attempts = count
		a.tryLiveWeb()
	}
}
