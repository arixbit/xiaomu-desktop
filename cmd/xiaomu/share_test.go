package main

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/egoist/mygo/ui"
)

func makeTestPosterImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		t := float64(y) / float64(max(1, h-1))
		r := uint8(14 + 30*(1-t))
		g := uint8(34 + 58*(1-t))
		b := uint8(58 + 78*(1-t))
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func TestShareEpisodeLabelRules(t *testing.T) {
	seriesDetail := &catalog.Detail{
		Sources: []catalog.Source{{
			Name: "默认线路",
			Episodes: []catalog.Episode{
				{Name: "第1集", ID: "ep-1"},
				{Name: "第2集", ID: "ep-2"},
			},
		}},
	}
	movieDetail := &catalog.Detail{
		Sources: []catalog.Source{{
			Name:     "默认线路",
			Episodes: []catalog.Episode{{Name: "HD", ID: "hd"}},
		}},
	}

	cases := []struct {
		name   string
		detail *catalog.Detail
		hist   *historyEntry
		want   string
	}{
		{
			name:   "series with numeric episode history",
			detail: seriesDetail,
			hist:   &historyEntry{Name: "雾港十四夜", Episode: "第14集", Position: 420, Duration: 2700},
			want:   "第 14 集",
		},
		{
			name:   "series with bare digits episode",
			detail: seriesDetail,
			hist:   &historyEntry{Name: "雾港十四夜", Episode: "08", Position: 60, Duration: 2700},
			want:   "第 8 集",
		},
		{
			name:   "series with special episode name",
			detail: seriesDetail,
			hist:   &historyEntry{Name: "雾港十四夜", Episode: "番外篇", Position: 60, Duration: 1200},
			want:   "番外篇",
		},
		{
			name:   "series without watch history hides progress",
			detail: seriesDetail,
			hist:   nil,
			want:   "",
		},
		{
			name:   "movie with watch history hides progress",
			detail: movieDetail,
			hist:   &historyEntry{Name: "雾港十四夜", Episode: "HD", Position: 600, Duration: 7200},
			want:   "",
		},
		{
			name:   "movie even with numbered label hides progress",
			detail: movieDetail,
			hist:   &historyEntry{Name: "雾港十四夜", Episode: "第1集", Position: 600, Duration: 7200},
			want:   "",
		},
		{
			name:   "series with generic feature label hides progress",
			detail: seriesDetail,
			hist:   &historyEntry{Name: "雾港十四夜", Episode: "正片", Position: 600, Duration: 2700},
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{}
			if tc.hist != nil {
				a.history.entries = []historyEntry{*tc.hist}
			}
			tp := &titlePage{name: "雾港十四夜", detail: tc.detail}
			if got := a.shareEpisodeLabel(tp); got != tc.want {
				t.Fatalf("shareEpisodeLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildShareCardDimensionsAndFallback(t *testing.T) {
	poster := makeTestPosterImage(400, 600) // 2:3 -> 324x486 DIP
	wantPosterH := sharePosterHeight(poster)
	if wantPosterH != 486 {
		t.Fatalf("sharePosterHeight(400x600) = %d, want 486", wantPosterH)
	}

	seriesRGBA, seriesPNG, err := buildShareCard("雾港十四夜", "第 14 集", poster)
	if err != nil {
		t.Fatalf("buildShareCard(series) failed: %v", err)
	}
	wantSeriesH := shareCardHeightFor(wantPosterH, true) * shareCardScale
	if seriesRGBA.Bounds().Dx() != shareCardWidth*shareCardScale || seriesRGBA.Bounds().Dy() != wantSeriesH {
		t.Fatalf("series card size = %v, want %dx%d", seriesRGBA.Bounds().Size(), shareCardWidth*shareCardScale, wantSeriesH)
	}
	if _, err := png.Decode(bytes.NewReader(seriesPNG)); err != nil {
		t.Fatalf("series PNG invalid: %v", err)
	}

	movieRGBA, moviePNG, err := buildShareCard("白昼之海", "", poster)
	if err != nil {
		t.Fatalf("buildShareCard(movie) failed: %v", err)
	}
	wantMovieH := shareCardHeightFor(wantPosterH, false) * shareCardScale
	if movieRGBA.Bounds().Dx() != shareCardWidth*shareCardScale || movieRGBA.Bounds().Dy() != wantMovieH {
		t.Fatalf("movie card size = %v, want %dx%d", movieRGBA.Bounds().Size(), shareCardWidth*shareCardScale, wantMovieH)
	}
	if _, err := png.Decode(bytes.NewReader(moviePNG)); err != nil {
		t.Fatalf("movie PNG invalid: %v", err)
	}

	// Fallback card when no poster is available must still render cleanly.
	fallbackRGBA, fallbackPNG, err := buildShareCard("无海报演示片", "", nil)
	if err != nil {
		t.Fatalf("buildShareCard(fallback) failed: %v", err)
	}
	wantFallbackH := shareCardHeightFor(sharePosterDefaultH, false) * shareCardScale
	if fallbackRGBA.Bounds().Dx() != shareCardWidth*shareCardScale || fallbackRGBA.Bounds().Dy() != wantFallbackH || len(fallbackPNG) == 0 {
		t.Fatalf("fallback card output invalid: bounds=%v wantH=%d bytes=%d", fallbackRGBA.Bounds(), wantFallbackH, len(fallbackPNG))
	}
}

func TestShareCardPreservesFullPosterAcrossAspectRatios(t *testing.T) {
	// Draw bright edge bands on all four sides of a synthetic poster and verify
	// none of the bands are cropped away for standard landscape/square/portrait
	// and tall 9:16 posters.
	makeMarkedPoster := func(w, h int) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		band := max(12, min(w, h)/16)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				c := color.RGBA{R: 28, G: 44, B: 68, A: 255}
				switch {
				case y < band:
					c = color.RGBA{R: 240, G: 40, B: 40, A: 255} // top red
				case y >= h-band:
					c = color.RGBA{R: 40, G: 220, B: 60, A: 255} // bottom green
				case x < band:
					c = color.RGBA{R: 40, G: 140, B: 250, A: 255} // left blue
				case x >= w-band:
					c = color.RGBA{R: 250, G: 210, B: 40, A: 255} // right yellow
				}
				img.SetRGBA(x, y, c)
			}
		}
		return img
	}

	cases := []struct {
		name string
		w, h int
	}{
		{"2:3 vertical", 600, 900},
		{"9:16 tall series", 540, 960},
		{"1:1 square", 600, 600},
		{"16:9 landscape", 960, 540},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			poster := makeMarkedPoster(tc.w, tc.h)
			rgba, _, err := buildShareCard("测试片", "第 14 集", poster)
			if err != nil {
				t.Fatalf("buildShareCard(%s) failed: %v", tc.name, err)
			}
			posterH := sharePosterHeight(poster)
			// Poster box in device pixels (scale = 2, padding = 18 DIP, border = 1 DIP).
			x0 := (18 + 1) * shareCardScale
			y0 := (18 + 1) * shareCardScale
			pw := (sharePosterWidth - 2) * shareCardScale
			ph := (posterH - 2) * shareCardScale

			topPx := rgba.RGBAAt(x0+pw/2, y0+4)
			botPx := rgba.RGBAAt(x0+pw/2, y0+ph-5)
			leftPx := rgba.RGBAAt(x0+4, y0+ph/2)
			rightPx := rgba.RGBAAt(x0+pw-5, y0+ph/2)

			if topPx.R < 180 || topPx.G > 90 {
				t.Fatalf("%s: top edge cropped, got pixel %+v", tc.name, topPx)
			}
			if botPx.G < 160 || botPx.R > 90 {
				t.Fatalf("%s: bottom edge cropped, got pixel %+v", tc.name, botPx)
			}
			if leftPx.B < 180 || leftPx.R > 90 {
				t.Fatalf("%s: left edge cropped, got pixel %+v", tc.name, leftPx)
			}
			if rightPx.R < 180 || rightPx.G < 150 || rightPx.B > 90 {
				t.Fatalf("%s: right edge cropped, got pixel %+v", tc.name, rightPx)
			}
		})
	}

	// Extreme aspect ratios stay bounded.
	if h := sharePosterHeight(makeTestPosterImage(200, 2000)); h != sharePosterMaxHeight {
		t.Fatalf("extreme tall poster height = %d, want %d", h, sharePosterMaxHeight)
	}
	if h := sharePosterHeight(makeTestPosterImage(2000, 200)); h != sharePosterMinHeight {
		t.Fatalf("extreme wide poster height = %d, want %d", h, sharePosterMinHeight)
	}
}

func TestShareFilenameSanitize(t *testing.T) {
	if got := shareDefaultFilename(`雾港:十四夜 / 第一季?`); got != "小幕-雾港-十四夜 - 第一季.png" {
		t.Fatalf("shareDefaultFilename() = %q", got)
	}
	if got := shareDefaultFilename("   "); got != "小幕-分享卡片.png" {
		t.Fatalf("shareDefaultFilename(empty) = %q", got)
	}
	if got := ensurePNGExtension("/tmp/card"); got != "/tmp/card.png" {
		t.Fatalf("ensurePNGExtension() = %q", got)
	}
	if got := ensurePNGExtension("/tmp/card.PNG"); got != "/tmp/card.PNG" {
		t.Fatalf("ensurePNGExtension(upper) = %q", got)
	}
}

func TestDetailShareDialogCopySaveAndErrorIsolation(t *testing.T) {
	var posterBuf bytes.Buffer
	if err := png.Encode(&posterBuf, makeTestPosterImage(320, 480)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(posterBuf.Bytes())
	}))
	defer srv.Close()

	var copiedPNG []byte
	var savedDefault string
	outPath := filepath.Join(t.TempDir(), "exported-card")

	a := &app{
		nav: []routeKind{routeHome, routeDetail},
		title: &titlePage{
			name: "雾港十四夜",
			pic:  srv.URL + "/poster.png",
			detail: &catalog.Detail{
				Name: "雾港十四夜",
				Pic:  srv.URL + "/poster.png",
				Sources: []catalog.Source{{
					Name: "默认线路",
					Episodes: []catalog.Episode{
						{Name: "第1集", ID: "ep-1"},
						{Name: "第2集", ID: "ep-2"},
					},
				}},
			},
		},
		copyShareImage: func(data []byte) error {
			copiedPNG = append([]byte(nil), data...)
			return nil
		},
		saveShareFile: func(defaultName string) (string, error) {
			savedDefault = defaultName
			return outPath, nil
		},
	}
	a.history.entries = []historyEntry{{
		Name:     "雾港十四夜",
		Episode:  "第14集",
		Position: 320,
		Duration: 2700,
	}}
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 1120, 760)
	if !tt.HasText("分享") {
		t.Fatalf("detail page missing 分享 button: %v", tt.Texts())
	}

	if err := tt.Click("分享"); err != nil {
		t.Fatalf("click 分享 failed: %v", err)
	}
	if !a.share.open || a.share.episode != "第 14 集" {
		t.Fatalf("share dialog state unexpected: open=%v episode=%q err=%q", a.share.open, a.share.episode, a.share.err)
	}
	if len(a.share.png) == 0 || a.share.preview == nil {
		t.Fatalf("share card was not rendered: bytes=%d preview=%v err=%q", len(a.share.png), a.share.preview != nil, a.share.err)
	}
	if !tt.HasText("分享卡片") || !tt.HasText("复制图片") || !tt.HasText("保存图片") {
		t.Fatalf("share dialog missing expected controls: %v", tt.Texts())
	}

	// Copy image to clipboard.
	if err := tt.Click("复制图片"); err != nil {
		t.Fatalf("click 复制图片 failed: %v", err)
	}
	if !bytes.Equal(copiedPNG, a.share.png) {
		t.Fatalf("clipboard bytes mismatch: got %d want %d", len(copiedPNG), len(a.share.png))
	}
	if !tt.HasText("已复制图片") {
		t.Fatalf("copy button did not reflect copied state: %v", tt.Texts())
	}

	// Save image to disk.
	if err := tt.Click("保存图片"); err != nil {
		t.Fatalf("click 保存图片 failed: %v", err)
	}
	if savedDefault != "小幕-雾港十四夜.png" {
		t.Fatalf("default save filename = %q, want 小幕-雾港十四夜.png", savedDefault)
	}
	written, err := os.ReadFile(outPath + ".png")
	if err != nil {
		t.Fatalf("saved PNG not readable: %v", err)
	}
	if !bytes.Equal(written, a.share.png) {
		t.Fatalf("saved PNG bytes mismatch: got %d want %d", len(written), len(a.share.png))
	}

	// Copy failure stays inside dialog and clears cleanly on close.
	a.copyShareImage = func([]byte) error { return errors.New("clipboard busy") }
	if err := tt.Click("已复制图片"); err != nil {
		t.Fatalf("click copy retry failed: %v", err)
	}
	if a.share.err == "" || a.status != "" {
		t.Fatalf("share error leaked into global status: share.err=%q status=%q", a.share.err, a.status)
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("click 关闭 failed: %v", err)
	}
	if a.share.open || a.share.err != "" || a.status != "" {
		t.Fatalf("closing share dialog left stale state: open=%v err=%q status=%q", a.share.open, a.share.err, a.status)
	}

	// Reopening and leaving the detail page closes the dialog cleanly.
	if err := tt.Click("分享"); err != nil {
		t.Fatalf("reopen 分享 failed: %v", err)
	}
	if !a.share.open {
		t.Fatal("share dialog did not reopen")
	}
	a.clearTitle()
	if a.share.open || a.share.preview != nil {
		t.Fatalf("clearTitle left share dialog open: open=%v preview=%v", a.share.open, a.share.preview != nil)
	}
}

func TestPlayerHeaderShareButtonAndDialog(t *testing.T) {
	var posterBuf bytes.Buffer
	if err := png.Encode(&posterBuf, makeTestPosterImage(320, 480)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(posterBuf.Bytes())
	}))
	defer srv.Close()

	a := newPlayerTestApp(t)
	a.title = &titlePage{
		name: "雾港十四夜",
		pic:  srv.URL + "/poster.png",
		detail: &catalog.Detail{
			Name: "雾港十四夜",
			Pic:  srv.URL + "/poster.png",
			Sources: []catalog.Source{{
				Name: "默认线路",
				Episodes: []catalog.Episode{
					{Name: "第1集", ID: "ep-1"},
					{Name: "第16集", ID: "ep-16"},
				},
			}},
		},
	}
	a.playingEpisode = "第16集"
	a.fullScreen = true

	tt := ui.NewTester(a.view, 1120, 760)
	if _, ok := tt.Find("分享"); !ok {
		t.Fatalf("player header missing 分享 button: %v", tt.Texts())
	}

	if err := tt.Click("分享"); err != nil {
		t.Fatalf("click player 分享 failed: %v", err)
	}
	if a.player == nil {
		t.Fatal("opening share dialog exited the player")
	}
	if !a.share.open || a.share.episode != "第 16 集" || len(a.share.png) == 0 {
		t.Fatalf("player share state unexpected: open=%v episode=%q bytes=%d err=%q", a.share.open, a.share.episode, len(a.share.png), a.share.err)
	}
	if !tt.HasText("分享卡片") || !tt.HasText("复制图片") || !tt.HasText("保存图片") {
		t.Fatalf("player share dialog missing controls: %v", tt.Texts())
	}

	// While share dialog is open, Space does not toggle playback and Esc closes
	// the dialog first without exiting fullscreen.
	playingBefore := a.player.Playing()
	tt.Key(0, ui.KeySpace)
	if a.player.Playing() != playingBefore {
		t.Fatal("Space toggled playback while share dialog was open")
	}
	tt.Key(0, ui.KeyEscape)
	if a.share.open || !a.fullScreen {
		t.Fatalf("Esc did not close share dialog cleanly: share.open=%v fullScreen=%v", a.share.open, a.fullScreen)
	}

	// Closing player also dismisses an open share dialog.
	if err := tt.Click("分享"); err != nil {
		t.Fatalf("reopen player 分享 failed: %v", err)
	}
	a.closeCurrentPlayer()
	if a.share.open {
		t.Fatal("closeCurrentPlayer left share dialog open")
	}

	// Live IPTV and direct URL streams do not show a share button.
	aLive := newPlayerTestApp(t)
	aLive.playingLive = true
	ttLive := ui.NewTester(aLive.view, 1120, 760)
	if _, ok := ttLive.Find("分享"); ok {
		t.Fatal("live IPTV player should not show 分享 button")
	}

	aDirect := newPlayerTestApp(t)
	aDirect.playingDirect = true
	ttDirect := ui.NewTester(aDirect.view, 1120, 760)
	if _, ok := ttDirect.Find("分享"); ok {
		t.Fatal("direct URL player should not show 分享 button")
	}
}
