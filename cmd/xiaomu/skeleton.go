package main

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	// skeletonShowDelay avoids flashing a skeleton on fast local-cache or LAN responses.
	skeletonShowDelay = 140 * time.Millisecond

	skeletonPulsePeriod  = 1500 * time.Millisecond
	skeletonPulseFPS     = float32(30)
	skeletonPulseMin     = float32(0.56)
	skeletonPulseMax     = float32(1.0)
	skeletonStaticFactor = float32(0.84)
)

// transSkeleton softly crossfades skeleton placeholders without spatial motion.
// Because MyGo keeps Exit snapshots out of layout flow, replacing a skeleton
// with real content causes zero layout push.
var transSkeleton = ui.ElementTransition{
	Animation:    &animFade,
	ExitDuration: 100 * time.Millisecond,
	ExitEase:     ui.EaseIn,
	Colors:       true,
	Enter:        &ui.Motion{Opacity: 0},
	Exit:         &ui.Motion{Opacity: 0},
}

// skeletonReady gates skeleton appearance behind delay so cached or fast
// responses never blink a placeholder. It uses Context's clock (c.Now/c.After)
// so headless tests advance deterministically without sleeping.
func skeletonReady(c *ui.Context, since *time.Time, active bool, delay time.Duration) bool {
	if !active {
		*since = time.Time{}
		return false
	}
	if delay <= 0 {
		return true
	}
	now := c.Now()
	if since.IsZero() {
		*since = now
	}
	elapsed := now.Sub(*since)
	if elapsed < 0 {
		*since = now
		elapsed = 0
	}
	if elapsed >= delay {
		return true
	}
	c.After(delay - elapsed)
	return false
}

// skeletonPulseFactor returns a shared cosine breathing factor in
// [skeletonPulseMin, skeletonPulseMax] derived purely from now so every
// visible skeleton surface breathes in phase.
func skeletonPulseFactor(now time.Time) float32 {
	period := int64(skeletonPulsePeriod)
	rem := now.UnixNano() % period
	if rem < 0 {
		rem += period
	}
	theta := 2 * math.Pi * float64(rem) / float64(period)
	wave := float32(0.5 - 0.5*math.Cos(theta))
	return skeletonPulseMin + (skeletonPulseMax-skeletonPulseMin)*wave
}

// skeletonPulse computes the current breathing factor inside a paint-only Draw
// callback. Under ReduceMotion it returns a static factor and schedules zero
// animation frames; otherwise it paces repaints at 30fps without rebuilding
// the UI tree.
func skeletonPulse(p *ui.Painter) float32 {
	if p.Preferences().ReduceMotion {
		return skeletonStaticFactor
	}
	p.AnimationFrameRate(skeletonPulseFPS)
	return skeletonPulseFactor(p.Now())
}

type skeletonShades struct {
	cardBg      ui.Color
	cardGlow    ui.Color
	block       ui.Color
	blockStrong ui.Color
	border      ui.Color
}

func skeletonShadesFor(pal appPalette, factor float32) skeletonShades {
	t := (factor - skeletonPulseMin) / (skeletonPulseMax - skeletonPulseMin)
	t = min(max(t, 0), 1)
	if pal.reduceTransparency {
		return skeletonShades{
			cardBg:      pal.cardPlaceholder,
			cardGlow:    pal.cardPlaceholder.Mix(pal.surfaceInner, 0.25+0.45*t),
			block:       pal.surfaceInner.Mix(pal.controlBg, 0.2+0.65*t),
			blockStrong: pal.controlBg.Mix(pal.surfaceSelected, 0.25+0.65*t),
			border:      pal.border,
		}
	}
	return skeletonShades{
		cardBg:      pal.cardPlaceholder,
		cardGlow:    ui.RGBA(255, 255, 255, 0.032*factor),
		block:       ui.RGBA(255, 255, 255, 0.068*factor),
		blockStrong: ui.RGBA(255, 255, 255, 0.115*factor),
		border:      pal.border,
	}
}

func drawSkeletonRect(p *ui.Painter, r ui.Rect, fill ui.Color, pal appPalette, radius float32) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	p.Fill(r, fill, radius)
	if pal.highContrast {
		p.Stroke(r, pal.border, radius, 1)
	}
}

func skeletonBlock(c *ui.Context, key string, pal appPalette, w, h, radius float32, strong bool) ui.Element {
	el := ui.Box(c.Key(key)).Height(h).Shrink(0).PassThrough()
	if w > 0 {
		el.Width(w)
	} else {
		el.FillWidth()
	}
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		sh := skeletonShadesFor(pal, skeletonPulse(p))
		fill := sh.block
		if strong {
			fill = sh.blockStrong
		}
		drawSkeletonRect(p, r, fill, pal, radius)
	})
	return el
}

func posterGridSkeletonCols(availW, minW, gap float32) int {
	if availW <= 0 || minW <= 0 {
		return 1
	}
	return max(1, int((availW+gap)/(minW+gap)))
}

// posterGridSkeleton renders a single-element, paint-only grid matching
// videoCard's 152x252 adaptive GridView geometry without per-card view nodes.
func posterGridSkeleton(c *ui.Context, key, label string, showBadge bool) ui.Element {
	pal := paletteFor(c)
	return ui.Box(c.Key(key)).Grow(1).FillWidth().MinHeight(0).Clip().
		Label(label).Transition(transSkeleton).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			const (
				minCardW float32 = 152
				cardH    float32 = 252
				gap      float32 = 14
				radius   float32 = 11
				maxRows          = 8
			)
			availW := r.W - scrollGutter
			if availW < minCardW {
				availW = r.W
			}
			cols := posterGridSkeletonCols(availW, minCardW, gap)
			cardW := (availW - float32(cols-1)*gap) / float32(cols)
			if cardW <= 0 {
				return
			}
			rows := min(maxRows, max(1, int(math.Ceil(float64(r.H+gap)/float64(cardH+gap)))))
			sh := skeletonShadesFor(pal, skeletonPulse(p))

			titleFracs := [5]float32{0.78, 0.66, 0.82, 0.71, 0.75}
			metaFracs := [5]float32{0.46, 0.54, 0.42, 0.50, 0.44}

			for row := range rows {
				y := r.Y + float32(row)*(cardH+gap)
				if y >= r.Y+r.H {
					break
				}
				for col := range cols {
					x := r.X + float32(col)*(cardW+gap)
					card := ui.Rect{X: x, Y: y, W: cardW, H: cardH}
					p.Fill(card, sh.cardBg, radius)
					p.Fill(card, sh.cardGlow, radius)
					p.Stroke(card, sh.border, radius, 1)

					if showBadge && cardW >= 72 {
						badge := ui.Rect{X: x + 7, Y: y + 7, W: min(float32(48), cardW-14), H: 18}
						drawSkeletonRect(p, badge, sh.block, pal, 6)
					}

					innerW := max(float32(0), cardW-20)
					if innerW > 0 {
						idx := (row*cols + col) % len(titleFracs)
						metaRect := ui.Rect{
							X: x + 10,
							Y: y + cardH - 10 - 10,
							W: innerW * metaFracs[idx],
							H: 10,
						}
						titleRect := ui.Rect{
							X: x + 10,
							Y: metaRect.Y - 6 - 12,
							W: innerW * titleFracs[idx],
							H: 12,
						}
						drawSkeletonRect(p, titleRect, sh.blockStrong, pal, 4)
						drawSkeletonRect(p, metaRect, sh.block, pal, 4)
					}
				}
			}
		})
}

func detailHeroMetaSkeleton(c *ui.Context, pal appPalette, withScore bool) {
	widths := []float32{44, 58, 74}
	if withScore {
		widths = []float32{48, 68}
	}
	totalW := float32(0)
	for i, w := range widths {
		totalW += w
		if i > 0 {
			totalW += 8
		}
	}
	ui.Box(c.Key("detail-meta-skel")).Width(totalW).Height(16).Shrink(0).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			sh := skeletonShadesFor(pal, skeletonPulse(p))
			x := r.X
			y := r.Y + (r.H-13)/2
			for _, w := range widths {
				if x+w > r.X+r.W+0.5 {
					break
				}
				drawSkeletonRect(p, ui.Rect{X: x, Y: y, W: w, H: 13}, sh.block, pal, 4)
				x += w + 8
			}
		})
}

func detailHeroSynopsisSkeleton(c *ui.Context, pal appPalette) {
	ui.Box(c.Key("detail-synopsis-skel")).FillWidth().Height(36).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 {
				return
			}
			sh := skeletonShadesFor(pal, skeletonPulse(p))
			maxLineW := min(r.W, float32(680))
			drawSkeletonRect(p, ui.Rect{X: r.X, Y: r.Y + 2, W: maxLineW * 0.90, H: 13}, sh.block, pal, 4)
			drawSkeletonRect(p, ui.Rect{X: r.X, Y: r.Y + 21, W: maxLineW * 0.62, H: 13}, sh.block, pal, 4)
		})
}

func detailSourceChipsSkeleton(c *ui.Context, pal appPalette) {
	ui.Box(c.Key("detail-sources-skel")).FillWidth().Height(44).Label("正在查找来源…").
		Transition(transSkeleton).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 {
				return
			}
			sh := skeletonShadesFor(pal, skeletonPulse(p))
			widths := [3]float32{104, 122, 92}
			x := r.X
			for _, w := range widths {
				if x+w > r.X+r.W {
					if x == r.X {
						w = r.W
					} else {
						break
					}
				}
				chip := ui.Rect{X: x, Y: r.Y, W: w, H: 32}
				p.Fill(chip, sh.block, 9)
				p.Stroke(chip, sh.border, 9, 1)
				x += w + 8
			}
		})
}

func detailPlaybackSkeleton(c *ui.Context, cols int) {
	pal := paletteFor(c)
	if cols < 1 {
		cols = 5
	}
	const (
		tabRowH float32 = 26
		rowGap  float32 = 14
		epH     float32 = 38
		epGap   float32 = 8
		epRows          = 2
		totalH          = tabRowH + rowGap + epRows*epH + (epRows-1)*epGap
	)
	ui.Box(c.Key("detail-playback-skel")).FillWidth().Height(totalH).Label("正在加载选集…").
		Transition(transSkeleton).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			sh := skeletonShadesFor(pal, skeletonPulse(p))
			// Play-line tab placeholders + active underline cue.
			tab1W := min(float32(64), r.W)
			drawSkeletonRect(p, ui.Rect{X: r.X, Y: r.Y + 4, W: tab1W, H: 13}, sh.blockStrong, pal, 4)
			p.Fill(ui.Rect{X: r.X, Y: r.Y + tabRowH - 2.5, W: tab1W, H: 2.5}, sh.blockStrong, 1.5)
			if r.W >= tab1W+18+76 {
				drawSkeletonRect(p, ui.Rect{X: r.X + tab1W + 18, Y: r.Y + 4, W: 76, H: 13}, sh.block, pal, 4)
			}

			// Episode grid placeholders matching detailEpisodeButton geometry.
			cellW := (r.W - float32(cols-1)*epGap) / float32(cols)
			if cellW <= 0 {
				return
			}
			gridTop := r.Y + tabRowH + rowGap
			for row := range epRows {
				y := gridTop + float32(row)*(epH+epGap)
				for col := range cols {
					x := r.X + float32(col)*(cellW+epGap)
					cell := ui.Rect{X: x, Y: y, W: cellW, H: epH}
					p.Fill(cell, sh.block, 8)
					p.Stroke(cell, sh.border, 8, 1)
				}
			}
		})
}

// horizontalTabsSkeleton renders a single-line underlineTab placeholder strip
// (matching home discovery tabs and site category tabs) with zero extra nodes.
func horizontalTabsSkeleton(c *ui.Context, key string, widths []float32) {
	pal := paletteFor(c)
	ui.Box(c.Key(key)).FillWidth().Height(26).Padding(0, scrollGutter, 0, 0).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			sh := skeletonShadesFor(pal, skeletonPulse(p))
			x := r.X
			right := r.X + max(float32(0), r.W-scrollGutter)
			for i, w := range widths {
				if x+w > right {
					break
				}
				fill := sh.block
				if i == 0 {
					fill = sh.blockStrong
				}
				drawSkeletonRect(p, ui.Rect{X: x, Y: r.Y + 4, W: w, H: 13}, fill, pal, 4)
				if i == 0 {
					p.Fill(ui.Rect{X: x, Y: r.Y + r.H - 2.5, W: w, H: 2.5}, sh.blockStrong, 1.5)
				}
				x += w + 18
			}
		})
}

// liveChannelListSkeleton renders a paint-only placeholder matching liveView's
// 164px group sidebar + responsive 1/2-column 72px channel card list.
func liveChannelListSkeleton(c *ui.Context, key, label string) ui.Element {
	pal := paletteFor(c)
	return ui.Box(c.Key(key)).Grow(1).FillWidth().MinHeight(0).Clip().
		Label(label).Transition(transSkeleton).PassThrough().
		Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			sh := skeletonShadesFor(pal, skeletonPulse(p))

			const (
				sideW    float32 = 164
				sidePadR float32 = 10
				splitGap float32 = 16
				grpH     float32 = 36
				grpGap   float32 = 3
				cardH    float32 = 72
				cardGap  float32 = 10
				maxRows          = 14
			)

			listX := r.X
			listW := max(float32(0), r.W-scrollGutter)
			if r.W >= 420 {
				groupW := sideW - sidePadR
				grpRows := min(10, max(1, int(math.Ceil(float64(r.H+grpGap)/float64(grpH+grpGap)))))
				grpWidths := [5]float32{0.62, 0.48, 0.56, 0.44, 0.52}
				for i := range grpRows {
					y := r.Y + float32(i)*(grpH+grpGap)
					if y >= r.Y+r.H {
						break
					}
					rowRect := ui.Rect{X: r.X, Y: y, W: groupW, H: grpH}
					if i == 0 {
						p.Fill(rowRect, sh.block, 9)
						p.Stroke(rowRect, sh.border, 9, 1)
					} else {
						p.Fill(rowRect, sh.cardGlow, 9)
					}
					labelW := max(float32(24), (groupW-44)*grpWidths[i%len(grpWidths)])
					fill := sh.block
					if i == 0 {
						fill = sh.blockStrong
					}
					drawSkeletonRect(p, ui.Rect{X: r.X + 12, Y: y + (grpH-12)/2, W: labelW, H: 12}, fill, pal, 4)
					drawSkeletonRect(p, ui.Rect{X: r.X + groupW - 28, Y: y + (grpH-10)/2, W: 18, H: 10}, sh.block, pal, 4)
				}
				listX = r.X + sideW + splitGap
				listW = max(float32(0), r.W-sideW-splitGap-scrollGutter)
			}
			if listW <= 0 {
				return
			}

			cols := 1
			if listW+scrollGutter >= liveChannelTwoColumnsAt {
				cols = 2
			}
			cardW := (listW - float32(cols-1)*cardGap) / float32(cols)
			if cardW <= 0 {
				return
			}
			rows := min(maxRows, max(1, int(math.Ceil(float64(r.H+cardGap)/float64(cardH+cardGap)))))
			nameFracs := [4]float32{0.58, 0.46, 0.64, 0.52}
			metaFracs := [4]float32{0.42, 0.50, 0.36, 0.44}

			for row := range rows {
				y := r.Y + float32(row)*(cardH+cardGap)
				if y >= r.Y+r.H {
					break
				}
				for col := range cols {
					x := listX + float32(col)*(cardW+cardGap)
					card := ui.Rect{X: x, Y: y, W: cardW, H: cardH}
					p.Fill(card, sh.cardBg, 11)
					p.Fill(card, sh.cardGlow, 11)
					p.Stroke(card, sh.border, 11, 1)

					// Channel logo placeholder (38x38)
					logo := ui.Rect{X: x + 12, Y: y + (cardH-38)/2, W: 38, H: 38}
					drawSkeletonRect(p, logo, sh.block, pal, 8)

					// Favorite star button placeholder (30x30)
					starX := x + cardW - 12 - 30
					if starX > logo.X+logo.W+24 {
						star := ui.Rect{X: starX, Y: y + (cardH-30)/2, W: 30, H: 30}
						drawSkeletonRect(p, star, sh.block, pal, 8)
					}

					// Channel name + EPG/meta lines
					textX := logo.X + logo.W + 10
					textMaxW := max(float32(0), starX-10-textX)
					if textMaxW >= 32 {
						idx := (row*cols + col) % len(nameFracs)
						drawSkeletonRect(p, ui.Rect{X: textX, Y: y + 17, W: textMaxW * nameFracs[idx], H: 13}, sh.blockStrong, pal, 4)
						drawSkeletonRect(p, ui.Rect{X: textX, Y: y + 36, W: textMaxW * metaFracs[idx], H: 10}, sh.block, pal, 4)
						drawSkeletonRect(p, ui.Rect{X: textX, Y: y + 51, W: textMaxW * 0.28, H: 9}, sh.block, pal, 4)
					}
				}
			}
		})
}
