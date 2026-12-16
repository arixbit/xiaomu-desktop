package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/httpx"
	"github.com/arixbit/xiaomu-desktop/internal/localart"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"
)

const (
	shareDownloadURL = "https://github.com/arixbit/xiaomu-desktop"

	shareCardWidth        = 360
	sharePosterWidth      = 324
	sharePosterDefaultH   = 454
	sharePosterMinHeight  = 182 // ~16:9 landscape artwork
	sharePosterMaxHeight  = 576 // ~9:16 tall vertical poster
	shareCardMovieChrome  = 160 // top/bottom padding + divider + footer
	shareCardSeriesChrome = 190 // top/bottom padding + progress row + divider + footer
	shareCardScale        = 2

	shareBrandRole = "桌面播放器"
	shareSlogan    = "本地视频、媒体库与弹幕，一处畅看"
	shareSubline   = "全平台原生体验 · 开源免费"
	shareQRHint    = "扫码下载"
)

type shareState struct {
	open    bool
	title   string
	picURL  string
	episode string
	preview *ui.Bitmap
	png     []byte
	cardW   int
	cardH   int
	err     string
	notice  string
	copied  bool
}

type shareCardSpec struct {
	title    string
	episode  string
	poster   *ui.Bitmap
	posterH  int
	dominant color.RGBA
	qr       *ui.Bitmap
}

var (
	shareQROnce   sync.Once
	shareQRBitmap *ui.Bitmap
	shareQRErr    error
)

func cachedShareQRBitmap() (*ui.Bitmap, error) {
	shareQROnce.Do(func() {
		img, err := renderQRImage(
			shareDownloadURL,
			256,
			1,
			color.RGBA{R: 19, G: 19, B: 22, A: 255},
			color.RGBA{R: 255, G: 255, B: 255, A: 255},
		)
		if err != nil {
			shareQRErr = err
			return
		}
		shareQRBitmap = ui.NewBitmap(img)
	})
	return shareQRBitmap, shareQRErr
}

// shareEpisodeLabel returns the formatted watching episode for a multi-episode
// series when local playback history exists. Movies and unwatched series return
// an empty string so the progress row stays hidden.
func (a *app) shareEpisodeLabel(t *titlePage) string {
	if t == nil {
		return ""
	}
	h, found := a.history.findByTitle(t.name)
	if !found {
		return ""
	}
	if h.Position <= 0 && h.Duration <= 0 && strings.TrimSpace(h.Episode) == "" {
		return ""
	}
	if t.detail != nil {
		if !detailIsMultiEpisode(*t.detail) {
			return ""
		}
		return formatShareEpisode(h.Episode)
	}
	// While detail metadata is still loading, only show progress when the saved
	// episode label clearly identifies a numbered series episode.
	label := formatShareEpisode(h.Episode)
	if !strings.HasPrefix(label, "第 ") {
		return ""
	}
	return label
}

func detailIsMultiEpisode(detail catalog.Detail) bool {
	for _, src := range detail.Sources {
		if len(src.Episodes) > 1 {
			return true
		}
	}
	return false
}

func formatShareEpisode(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if n, err := strconv.Atoi(episodeButtonLabel(s)); err == nil && n > 0 {
		return fmt.Sprintf("第 %d 集", n)
	}
	switch strings.ToUpper(s) {
	case "正片", "全集", "完整版", "HD", "BD", "TC", "TS", "抢先版", "蓝光", "超清", "高清", "1080P", "4K":
		return ""
	}
	return s
}

func (a *app) shareButton(c *ui.Context) {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key("detail-share")).Height(38).Padding(0, 15).Gap(7).Radius(9).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("分享").Tooltip("生成分享卡片")
	bg := p.controlBg
	border := p.borderControl
	fg := p.text
	if btn.Hovered() {
		bg = p.controlHover
		border = ui.RGBA(255, 255, 255, 0.20)
	}
	animFg := animateButtonChrome(btn, "share-btn", bg, border, fg)
	applyPressPose(btn)
	btn.Children(func() {
		ui.Icon(c, iconShare).Size(15, 15).TextColor(animFg).PassThrough()
		ui.Text(c, "分享").FontSize(13).TextColor(animFg).SingleLine().PassThrough()
	})
	if btn.Clicked() {
		a.openShareDialog()
	}
}

func (a *app) openShareDialog() {
	t := a.title
	if t == nil {
		return
	}
	pic := strings.TrimSpace(t.pic)
	if pic == "" && t.detail != nil {
		pic = strings.TrimSpace(t.detail.Pic)
	}
	a.openShareCard(t.name, pic, "", a.shareEpisodeLabel(t))
}

func (a *app) canShareInPlayer() bool {
	if a.player == nil || a.playingLive || a.playingDirect {
		return false
	}
	return a.title != nil || a.playingMedia || a.playingSMB || a.playingFile
}

func (a *app) openPlayerShareDialog() {
	if !a.canShareInPlayer() {
		return
	}
	switch {
	case a.playingMedia:
		ep := ""
		if len(a.mediaPlayback.episodes) > 1 {
			ep = formatShareEpisode(a.playingMediaEpisode)
		} else if candidate := formatShareEpisode(a.playingMediaEpisode); strings.HasPrefix(candidate, "第 ") {
			ep = candidate
		}
		a.openShareCard(a.playingMediaName, a.playingMediaPic, "", ep)
	case a.playingSMB:
		ep := ""
		if len(a.smbPlayback.work.Episodes) > 1 {
			ep = formatShareEpisode(a.playingSMBEpisode)
		} else if candidate := formatShareEpisode(a.playingSMBEpisode); strings.HasPrefix(candidate, "第 ") {
			ep = candidate
		}
		picURL, localName := splitSharePosterRef(a.playingSMBPic)
		a.openShareCard(a.playingSMBName, picURL, localName, ep)
	case a.playingFile:
		ep := ""
		if len(a.localPlaylist) > 1 {
			ep = formatShareEpisode(a.playingEpisode)
			if ep == "" && a.localPlaylistIdx >= 0 && a.localPlaylistIdx < len(a.localPlaylist) {
				ep = fmt.Sprintf("第 %d 集", a.localPlaylistIdx+1)
			}
		}
		a.openShareCard(a.playingName, "", a.localPlayingPosterName(), ep)
	case a.title != nil:
		t := a.title
		pic := strings.TrimSpace(t.pic)
		if pic == "" && t.detail != nil {
			pic = strings.TrimSpace(t.detail.Pic)
		}
		ep := a.playerVODShareEpisode(t)
		a.openShareCard(t.name, pic, "", ep)
	}
}

func (a *app) playerVODShareEpisode(t *titlePage) string {
	if t == nil {
		return ""
	}
	if t.detail != nil && !detailIsMultiEpisode(*t.detail) {
		return ""
	}
	if ep := formatShareEpisode(a.playingEpisode); ep != "" {
		if t.detail != nil || strings.HasPrefix(ep, "第 ") {
			return ep
		}
	}
	return a.shareEpisodeLabel(t)
}

func (a *app) localPlayingPosterName() string {
	clean := filepath.Clean(a.playingFilePath)
	if clean == "" || clean == "." {
		return ""
	}
	if a.localPoster.autoPath == clean && a.localPoster.pending != "" {
		return a.localPoster.pending
	}
	for _, e := range a.history.entries {
		if e.isLocal() && filepath.Clean(e.VideoID) == clean && e.LocalPoster != "" {
			return e.LocalPoster
		}
	}
	return ""
}

func splitSharePosterRef(raw string) (picURL, localName string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if u, err := url.Parse(s); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
		return s, ""
	}
	return "", s
}

func (a *app) openShareCard(title, picURL, localPosterName, episode string) {
	title = strings.TrimSpace(title)
	picURL = strings.TrimSpace(picURL)
	localPosterName = strings.TrimSpace(localPosterName)
	episode = strings.TrimSpace(episode)

	s := &a.share
	a.cancelJob(jobShareCard)
	s.open = true
	s.title = title
	s.picURL = picURL
	s.episode = episode
	s.preview = nil
	s.png = nil
	s.cardW = shareCardWidth
	s.cardH = shareCardHeightFor(sharePosterDefaultH, episode != "")
	s.err = ""
	s.notice = ""
	s.copied = false

	cacheDir := a.localPosterCacheDir()
	a.run(jobShareCard, "生成分享卡片", func(ctx context.Context) (jobResult, error) {
		var posterImg image.Image
		if localPosterName != "" && cacheDir != "" {
			if data, err := localart.ReadCached(cacheDir, localPosterName); err == nil {
				if img, _, err := image.Decode(bytes.NewReader(data)); err == nil {
					posterImg = img
				}
			}
		}
		if posterImg == nil && picURL != "" {
			if img, err := fetchSharePosterImage(ctx, picURL); err == nil {
				posterImg = img
			}
		}
		if err := ctx.Err(); err != nil {
			return jobResult{}, err
		}
		rgba, pngBytes, err := buildShareCard(title, episode, posterImg)
		if err != nil {
			return jobResult{}, err
		}
		cardW := rgba.Bounds().Dx() / shareCardScale
		cardH := rgba.Bounds().Dy() / shareCardScale
		bmp := ui.NewBitmap(rgba)
		return jobResult{apply: func() {
			if !a.share.open || a.share.title != title || a.share.picURL != picURL || a.share.episode != episode {
				return
			}
			a.share.preview = bmp
			a.share.png = pngBytes
			a.share.cardW = cardW
			a.share.cardH = cardH
			a.share.err = ""
		}}, nil
	}, func(err error) {
		if a.share.open {
			a.share.err = "生成分享卡片失败：" + err.Error()
		}
	})
}

func (a *app) closeShareDialog() {
	s := &a.share
	if s.open || a.running(jobShareCard) {
		a.cancelJob(jobShareCard)
	}
	*s = shareState{}
}

func sharePosterHeight(img image.Image) int {
	if img == nil {
		return sharePosterDefaultH
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return sharePosterDefaultH
	}
	natural := int(math.Round(float64(sharePosterWidth) * float64(h) / float64(w)))
	return min(sharePosterMaxHeight, max(sharePosterMinHeight, natural))
}

func shareCardHeightFor(posterH int, hasEpisode bool) int {
	if hasEpisode {
		return posterH + shareCardSeriesChrome
	}
	return posterH + shareCardMovieChrome
}

func fetchSharePosterImage(ctx context.Context, raw string) (image.Image, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("海报地址为空")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("不支持的海报地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := posterNetClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, maxPosterBytes)
	if err != nil {
		return nil, err
	}
	if exceeded {
		return nil, fmt.Errorf("海报超过 %d 字节", maxPosterBytes)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return img, nil
}

// extractPosterDominantRGB computes a saturation-weighted average color for
// Scheme A's restrained dark ambient glow.
func extractPosterDominantRGB(img image.Image) color.RGBA {
	fallback := color.RGBA{R: 44, G: 92, B: 138, A: 255}
	if img == nil {
		return fallback
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return fallback
	}
	const cols, rows = 24, 36
	var rSum, gSum, bSum, wSum float64
	for ry := 0; ry < rows; ry++ {
		y := b.Min.Y + (ry*h)/rows
		for rx := 0; rx < cols; rx++ {
			x := b.Min.X + (rx*w)/cols
			cr, cg, cb, ca := img.At(x, y).RGBA()
			if ca == 0 {
				continue
			}
			pr := float64(cr>>8) / 255.0
			pg := float64(cg>>8) / 255.0
			pb := float64(cb>>8) / 255.0
			hi := max(pr, max(pg, pb))
			lo := min(pr, min(pg, pb))
			sat := 0.0
			if hi > 0 {
				sat = (hi - lo) / hi
			}
			weight := 0.35 + sat*1.6
			rSum += pr * 255.0 * weight
			gSum += pg * 255.0 * weight
			bSum += pb * 255.0 * weight
			wSum += weight
		}
	}
	if wSum == 0 {
		return fallback
	}
	return color.RGBA{
		R: uint8(min(255, max(0, int(rSum/wSum+0.5)))),
		G: uint8(min(255, max(0, int(gSum/wSum+0.5)))),
		B: uint8(min(255, max(0, int(bSum/wSum+0.5)))),
		A: 255,
	}
}

func buildShareCard(title, episode string, posterImg image.Image) (*image.RGBA, []byte, error) {
	qrBmp, err := cachedShareQRBitmap()
	if err != nil {
		return nil, nil, err
	}
	posterH := sharePosterHeight(posterImg)
	spec := shareCardSpec{
		title:    strings.TrimSpace(title),
		episode:  strings.TrimSpace(episode),
		posterH:  posterH,
		dominant: extractPosterDominantRGB(posterImg),
		qr:       qrBmp,
	}
	if posterImg != nil {
		spec.poster = ui.NewBitmap(posterImg)
	}
	h := shareCardHeightFor(posterH, spec.episode != "")
	rgba := ui.Render(func(c *ui.Context) {
		renderShareCardView(c, spec)
	}, shareCardWidth, h, shareCardScale)
	var buf bytes.Buffer
	if err := png.Encode(&buf, rgba); err != nil {
		return nil, nil, err
	}
	return rgba, buf.Bytes(), nil
}

// renderShareCardView lays out Scheme A (暗夜影院) + Copy A2 (清爽实用).
// The outer frame fills the full rectangular canvas with solid dark ink so the
// exported PNG never shows white or matted corners on dark chat backgrounds.
func renderShareCardView(c *ui.Context, spec shareCardSpec) {
	posterH := spec.posterH
	if posterH <= 0 {
		posterH = sharePosterDefaultH
	}
	h := float32(shareCardHeightFor(posterH, spec.episode != ""))
	card := ui.Box(c).Size(shareCardWidth, h).Clip().
		Background(ui.RGB(18, 18, 22))

	card.Children(func() {
		// Ambient glow sampled from the poster's dominant color.
		ui.Box(c).Absolute().Top(-30).Left(-30).Right(-30).Bottom(-30).PassThrough().
			RadialGradient(ui.RadialGradient{
				Center: ui.Point{X: 0.5, Y: 0.24},
				Radius: 270,
				Oklab:  true,
				Stops: []ui.GradientStop{
					{Color: ui.RGBA(spec.dominant.R, spec.dominant.G, spec.dominant.B, 0.36), At: 0},
					{Color: ui.RGBA(spec.dominant.R, spec.dominant.G, spec.dominant.B, 0.08), At: 0.56},
					{Color: ui.Transparent, At: 1},
				},
			})

		ui.Column(c).Fill().Padding(18, 18, 20, 18).Children(func() {
			// Poster frame adapts its height to the poster's natural aspect ratio
			// (clamped to [182, 576] DIP) so 16:9, 3:4, 2:3, and 9:16 posters
			// render without clipping titles or edges.
			posterShell := ui.Box(c).Size(sharePosterWidth, float32(posterH)).Shrink(0).Radius(12).Clip().
				Background(ui.RGB(27, 28, 34)).
				Border(1, ui.RGBA(255, 255, 255, 0.10)).
				Shadow(0, 14, 34, 0, ui.RGBA(0, 0, 0, 0.55))
			posterShell.Children(func() {
				if spec.poster != nil {
					ui.Image(c, spec.poster).Fill().Fit(ui.Cover)
				} else {
					renderShareFallbackPoster(c, spec.title, spec.dominant)
				}
			})

			// Optional watching progress row for multi-episode series.
			if spec.episode != "" {
				ui.Row(c).FillWidth().Padding(14, 2, 0, 2).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(7, 7).Radius(3.5).Shrink(0).
						Background(ui.RGB(255, 90, 64)).
						Shadow(0, 0, 10, 0, ui.RGBA(255, 90, 64, 0.72))
					ui.Row(c).Gap(5).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Text(c, "追到").FontSize(13).TextColor(ui.RGBA(243, 239, 231, 0.56)).SingleLine()
						ui.Text(c, spec.episode).FontSize(13).Bold().TextColor(ui.RGB(243, 239, 231)).SingleLine()
					})
					ui.Box(c).Grow(1).Height(1).Margin(0, 0, 0, 6).LinearGradient(ui.LinearGradient{
						Angle: 90,
						Stops: []ui.GradientStop{
							{Color: ui.RGBA(255, 255, 255, 0.12), At: 0},
							{Color: ui.Transparent, At: 1},
						},
					})
				})
				ui.Box(c).FillWidth().Height(1).Margin(13, 0, 15, 0).LinearGradient(ui.LinearGradient{
					Angle: 90,
					Stops: []ui.GradientStop{
						{Color: ui.RGBA(255, 255, 255, 0.10), At: 0},
						{Color: ui.RGBA(255, 255, 255, 0.03), At: 0.72},
						{Color: ui.Transparent, At: 1},
					},
				})
			} else {
				ui.Box(c).FillWidth().Height(1).Margin(16, 0, 16, 0).LinearGradient(ui.LinearGradient{
					Angle: 90,
					Stops: []ui.GradientStop{
						{Color: ui.RGBA(255, 255, 255, 0.10), At: 0},
						{Color: ui.RGBA(255, 255, 255, 0.03), At: 0.72},
						{Color: ui.Transparent, At: 1},
					},
				})
			}

			// Brand recommendation + scannable QR code footer.
			ui.Row(c).FillWidth().Padding(0, 2, 0, 2).Gap(14).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(5).Children(func() {
					ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
						ui.Box(c).Size(22, 22).Radius(5.5).Clip().Shrink(0).
							Shadow(0, 2, 6, 0, ui.RGBA(0, 0, 0, 0.35)).
							Children(func() {
								ui.Image(c, sidebarLogo).Fill().Fit(ui.Contain)
							})
						ui.Text(c, "小幕").FontSize(15.5).Bold().TextColor(ui.RGB(243, 239, 231)).SingleLine()
						ui.Text(c, "·").FontSize(12).TextColor(ui.RGBA(243, 239, 231, 0.26)).SingleLine()
						ui.Text(c, shareBrandRole).FontSize(11.5).TextColor(ui.RGBA(243, 239, 231, 0.54)).SingleLine()
					})
					ui.Text(c, shareSlogan).FontSize(12.2).TextColor(ui.RGBA(243, 239, 231, 0.86)).SingleLine().Margin(3, 0, 0, 0)
					ui.Text(c, shareSubline).FontSize(10.5).TextColor(ui.RGBA(243, 239, 231, 0.44)).SingleLine()
				})

				ui.Column(c).AlignItems(ui.Center).Gap(5).Shrink(0).Children(func() {
					ui.Box(c).Size(68, 68).Padding(4).Radius(9).
						Background(ui.RGB(255, 255, 255)).
						Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.36)).
						Children(func() {
							if spec.qr != nil {
								ui.Image(c, spec.qr).Fill().Fit(ui.Contain)
							}
						})
					ui.Text(c, shareQRHint).FontSize(9.5).TextColor(ui.RGBA(243, 239, 231, 0.48)).SingleLine()
				})
			})
		})
	})
}

func renderShareFallbackPoster(c *ui.Context, title string, dominant color.RGBA) {
	ui.Box(c).Fill().LinearGradient(ui.LinearGradient{
		Angle: 180,
		Oklab: true,
		Stops: []ui.GradientStop{
			{Color: ui.RGB(24, 34, 48), At: 0},
			{Color: ui.RGBA(dominant.R, dominant.G, dominant.B, 0.42), At: 0.48},
			{Color: ui.RGB(14, 16, 22), At: 1},
		},
	}).Children(func() {
		ui.Column(c).Fill().Padding(32).Gap(18).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Box(c).Size(52, 52).Radius(13).Clip().Opacity(0.88).Children(func() {
				ui.Image(c, sidebarLogo).Fill().Fit(ui.Contain)
			})
			if title != "" {
				ui.Text(c, title).FontSize(26).Bold().TextColor(ui.RGB(243, 239, 231)).TextAlign(ui.Center)
			}
		})
	})
}

func (a *app) shareDialog(c *ui.Context) {
	s := &a.share
	p := paletteFor(c)
	_, winH := c.Size()

	keyedDialog(c, "dlg-share-card", &s.open, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		maxPanelH := max(float32(360), winH-36)
		panel.Width(420).MaxHeight(maxPanelH).Padding(20).Gap(14).Radius(22).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, "分享卡片").FontSize(dialogTitleFontSize).Bold().Grow(1)
			closeBtn := ui.ButtonBase(c.Key("share-close")).Size(28, 28).Radius(8).
				AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Label("关闭").Tooltip("关闭")
			bg := ui.Transparent
			fg := p.textMuted
			if closeBtn.Hovered() {
				bg = p.surfaceHover
				fg = p.text
			}
			closeBtn.Background(closeBtn.AnimateColor("share-close-bg", bg, animColor))
			closeBtn.Children(func() {
				ui.Icon(c, iconClose).Size(14, 14).TextColor(fg).PassThrough()
			})
			if closeBtn.Clicked() {
				a.closeShareDialog()
			}
		})

		// Scale preview cleanly so the full card always fits inside the window.
		cardW := float32(s.cardW)
		cardH := float32(s.cardH)
		if cardW <= 0 {
			cardW = shareCardWidth
		}
		if cardH <= 0 {
			cardH = float32(shareCardHeightFor(sharePosterDefaultH, false))
		}
		availH := max(float32(220), maxPanelH-152)
		availW := float32(348)
		scale := min(availW/cardW, availH/cardH)
		if scale > 1 {
			scale = 1
		}
		prevW := cardW * scale
		prevH := cardH * scale

		busy := a.running(jobShareCard)
		ui.Box(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			frame := ui.Box(c).Size(prevW, prevH).Radius(16).Clip().
				Background(ui.RGB(18, 18, 22)).
				Border(1, ui.RGBA(255, 255, 255, 0.10)).
				Shadow(0, 14, 34, 0, ui.RGBA(0, 0, 0, 0.48))
			frame.Children(func() {
				if s.preview != nil {
					ui.Image(c, s.preview).Fill().Fit(ui.Contain)
					return
				}
				ui.Column(c).Fill().Gap(10).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					if busy {
						loadingIndicator(c, 18, p.textMuted)
						ui.Text(c, "正在生成分享卡片…").FontSize(12.5).TextColor(p.textMuted)
					} else {
						ui.Text(c, "未能生成卡片预览").FontSize(12.5).TextColor(p.textMuted)
					}
				})
			})
		})

		if s.err != "" {
			ui.Text(c, s.err).FontSize(12).TextColor(p.warning)
		} else if s.notice != "" {
			ui.Text(c, s.notice).FontSize(12).TextColor(p.textMuted)
		}

		ready := len(s.png) > 0 && !busy
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			saveBtn := glassButton(c.Key("share-save"), "保存图片").Grow(1).Height(38).Disabled(!ready || a.fileDialogOpen)
			if saveBtn.Clicked() {
				a.saveShareCard()
			}
			copyLabel := "复制图片"
			if s.copied {
				copyLabel = "已复制图片"
			}
			copyBtn := primaryButton(c.Key("share-copy"), copyLabel).Grow(1).Height(38).Disabled(!ready)
			if copyBtn.Clicked() {
				a.copyShareCard()
			}
		})
	})

	if !s.open && (s.title != "" || s.preview != nil || a.running(jobShareCard)) {
		a.closeShareDialog()
	}
}

func (a *app) copyShareCard() {
	s := &a.share
	if len(s.png) == 0 {
		return
	}
	s.err = ""
	copyFn := a.copyShareImage
	if copyFn == nil {
		if !a.windowReady {
			s.err = "当前环境无法写入剪贴板"
			return
		}
		copyFn = mygo.Clipboard.WriteImage
	}
	if err := copyFn(s.png); err != nil {
		s.copied = false
		s.notice = ""
		s.err = "复制图片失败：" + err.Error()
		return
	}
	s.copied = true
	s.notice = "已复制到剪贴板，可直接粘贴发送"
}

func (a *app) saveShareCard() {
	s := &a.share
	if a.closed || a.fileDialogOpen || len(s.png) == 0 {
		return
	}
	s.err = ""
	defaultName := shareDefaultFilename(s.title)
	pngBytes := append([]byte(nil), s.png...)
	pick := a.saveShareFile
	if pick == nil {
		if !a.windowReady || a.window == nil {
			s.err = "当前环境无法打开保存对话框"
			return
		}
		win := a.window
		pick = func(name string) (string, error) {
			return mygo.Dialog.Save(mygo.SaveDialogOptions{
				Parent:            win,
				Title:             "保存分享卡片",
				DefaultPath:       name,
				CreateDirectories: true,
				Filters: []mygo.FileFilter{{
					Name:       "PNG 图片",
					Extensions: []string{"png"},
				}},
			})
		}
	}
	a.fileDialogOpen = true
	dispatch := a.dispatch
	run := func() {
		path, err := pick(defaultName)
		var writeErr error
		if err == nil && strings.TrimSpace(path) != "" {
			path = ensurePNGExtension(strings.TrimSpace(path))
			writeErr = os.WriteFile(path, pngBytes, 0o644)
		}
		apply := func() {
			a.fileDialogOpen = false
			if a.closed {
				return
			}
			if err != nil {
				if a.share.open {
					a.share.err = "选择保存位置失败：" + err.Error()
				}
				return
			}
			if strings.TrimSpace(path) == "" {
				return
			}
			if writeErr != nil {
				if a.share.open {
					a.share.err = "保存图片失败：" + writeErr.Error()
				}
				return
			}
			if a.share.open {
				a.share.err = ""
				a.share.notice = "已保存到 " + filepath.Base(path)
			}
		}
		if dispatch != nil {
			dispatch(apply)
		} else {
			apply()
		}
	}
	if dispatch != nil {
		go run()
	} else {
		run()
	}
}

func shareDefaultFilename(title string) string {
	clean := sanitizeShareFilename(title)
	if clean == "" {
		return "小幕-分享卡片.png"
	}
	return "小幕-" + clean + ".png"
}

func sanitizeShareFilename(name string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(name) {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\n', '\r', '\t':
			if !prevSpace {
				b.WriteByte('-')
				prevSpace = true
			}
		default:
			if r < 0x20 {
				continue
			}
			b.WriteRune(r)
			prevSpace = false
		}
	}
	return strings.Trim(b.String(), " .-_")
}

func ensurePNGExtension(path string) string {
	if strings.EqualFold(filepath.Ext(path), ".png") {
		return path
	}
	return path + ".png"
}
