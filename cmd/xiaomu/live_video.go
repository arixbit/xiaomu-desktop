package main

import (
	"context"
	"image"
	"net/url"
	"strings"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo/ui"
)

type liveVideoCheck struct {
	probeMuted                  bool
	last                        time.Time
	position                    time.Duration
	errors                      uint64
	samples, gray, broken       int
	verified, failed, dismissed bool
}

func videoDecodeError(prefix, msg string) bool {
	if !strings.Contains(prefix, "video") && !strings.HasPrefix(prefix, "vd") {
		return false
	}
	return strings.Contains(msg, "error while decoding") || strings.Contains(msg, "Error while decoding") ||
		strings.Contains(msg, "invalid NAL") || strings.Contains(msg, "top block unavailable") || strings.Contains(msg, "Error submitting packet")
}

// Look for the uniform neutral fill of concealed H.264 macroblocks, not
// ordinary grayscale video, black letterboxing or a frozen colour image.
func concealedFrame(img *image.RGBA) bool {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w < 64 || h < 36 {
		return false
	}
	hits := 0
	for y := 1; y < 18; y++ {
		for x := 1; x < 32; x++ {
			c := img.RGBAAt(img.Rect.Min.X+w*x/32, img.Rect.Min.Y+h*y/18)
			if c.R >= 125 && c.R <= 133 && c.G == c.R && c.B == c.R {
				hits++
			}
		}
	}
	return hits*100 >= 97*31*17
}

func (v *liveVideoCheck) observe(gray, captured, errors bool) bool {
	v.samples++
	if captured && !gray {
		v.verified = true
	}
	if captured && gray {
		v.gray++
	} else {
		v.gray = 0
	}
	if errors && (!captured || gray) {
		v.broken++
	} else {
		v.broken = 0
	}
	return v.gray >= 4 || v.broken >= 3
}

// Decode under the native loading indicator until we have a usable frame.
// Bound the wait for platforms where screenshots are unavailable.
func (a *app) probingLiveVideo(p mediaPlayer) bool {
	l := &a.live
	_, mpv := p.(*mpvMediaPlayer)
	return mpv && a.playingLive && l.catchupProgram == nil && l.pageURL != "" &&
		!l.videoCheck.failed && (!l.videoCheck.verified || l.videoCheck.gray > 0) &&
		(l.videoCheck.samples < 6 || l.videoCheck.gray > 0) && time.Since(l.started) < 15*time.Second
}

func (a *app) coverLiveStartup(c *ui.Context, p mediaPlayer) {
	if !a.playingLive || a.live.catchupProgram != nil {
		return
	}
	_, web := p.(*liveWebPlayer)
	v := &a.live.videoCheck
	probing := a.probingLiveVideo(p)
	if !web && v.probeMuted && !probing && !a.running(jobPlay) {
		p.SetMuted(a.muted)
		v.probeMuted = false
	}
	if probing || (web && !p.Ready()) || (!web && v.failed && !v.dismissed) {
		ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Background(ui.RGB(0, 0, 0)).PassThrough()
		c.After(100 * time.Millisecond)
	}
}

func (a *app) checkLiveVideo(player mediaPlayer) {
	m, ok := player.(*mpvMediaPlayer)
	if !ok || !m.Playing() || m.Buffering() || a.running(jobLiveFrame) {
		return
	}
	v := &a.live.videoCheck
	if time.Since(v.last) < time.Second {
		return
	}
	n := m.decodeErrors.Load()
	if v.samples >= 6 && v.gray == 0 && v.broken == 0 && n == v.errors {
		return
	}
	pos := m.Position()
	if pos <= v.position {
		return
	}
	errors := n-v.errors >= 3
	v.errors, v.position, v.last = n, pos, time.Now()
	a.run(jobLiveFrame, "", func(ctx context.Context) (jobResult, error) {
		if ctx.Err() != nil {
			return jobResult{}, ctx.Err()
		}
		frame, err := m.p.Screenshot(mpvplayer.ScreenshotVideo)
		captured := err == nil && frame != nil
		gray := captured && concealedFrame(frame)
		return jobResult{apply: func() {
			if a.player != m || !a.playingLive || a.live.catchupProgram != nil || a.running(jobPlay) {
				return
			}
			if v.observe(gray, captured, errors) {
				a.failLiveVideo()
			}
		}}, nil
	}, nil)
}

func (a *app) failLiveVideo() {
	l := &a.live
	if l.videoCheck.failed || !a.liveResolveCurrent(l.playingChannel, l.playingStream, l.pageURL) {
		return
	}
	l.videoCheck.failed = true
	l.canRefresh = false
	count := len(l.channels[l.playingChannel].Streams)
	if l.attempts < count && a.startLiveChannel(l.playingChannel, (l.playingStream+1)%count, l.attempts) {
		return
	}
	a.tryLiveWeb()
}

func (a *app) liveVideoWarning(c *ui.Context, p mediaPlayer) bool {
	if _, web := p.(*liveWebPlayer); web && (p.Ready() || time.Since(a.live.started) < 15*time.Second) {
		return false
	}
	l := &a.live
	if !a.playingLive || l.catchupProgram != nil || !l.videoCheck.failed || l.videoCheck.dismissed || a.running(jobPlay) || !a.liveResolveCurrent(l.playingChannel, l.playingStream, l.pageURL) {
		return false
	}
	page, _, ok := liveHTTPTarget(l.pageURL)
	u, err := url.Parse(page)
	if !ok || err != nil || u.User != nil || u.Hostname() == "" {
		return false
	}
	ui.Column(c.Key("live-video-warning")).Absolute().Top(0).Bottom(0).Left(0).Right(0).Justify(ui.Center).AlignItems(ui.Center).PassThrough().Children(func() {
		ui.Column(c).Padding(20).Gap(10).Radius(14).Background(ui.RGBA(9, 15, 31, 0.94)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "直播画面解码异常").Bold().FontSize(17).TextColor(playerText)
			ui.Text(c, "可前往 "+u.Hostname()+" 观看，或继续收听。").FontSize(12.5).TextColor(playerMutedText).MaxWidth(320)
			ui.Row(c).Gap(10).Children(func() {
				if playerGlassButton(c, "继续收听").Clicked() {
					l.videoCheck.dismissed = true
				}
				if playerGlassButton(c, "打开原网页").Clicked() {
					p.Pause()
					c.OpenURL(page)
				}
			})
		})
	})
	return true
}
