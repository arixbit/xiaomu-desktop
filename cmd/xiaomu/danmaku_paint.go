package main

import (
	"math"

	"github.com/egoist/mygo/ui"
)

// Reuse the four outline passes and fill as one image while text scrolls.
// Limit both retained pixels and the work caused by a seek into a busy scene.
const danmakuPixelBudget = 8 << 20

func paintOutlinedText(p *ui.Painter, layout *ui.TextLayout, x, y, step float32, outline, color ui.Color) {
	p.TextLayout(layout, x-step, y, outline)
	p.TextLayout(layout, x+step, y, outline)
	p.TextLayout(layout, x, y-step, outline)
	p.TextLayout(layout, x, y+step, outline)
	p.TextLayout(layout, x, y, color)
}

func (s *danmakuState) paintComment(p *ui.Painter, text string, x, y, size float32, outline, color ui.Color, smooth bool) {
	e := s.layoutEntry(text, size)
	layout := e.layout
	scale := max(p.Scale(), 1)
	const pad = 2
	if e.bitmap != nil && (e.scale != scale || e.color != color || e.outline != outline) {
		// Same text in different colors may be visible simultaneously.
		if e.scale == scale && e.color.A == color.A && e.outline == outline {
			paintOutlinedText(p, layout, x, y, 1, outline, color)
			return
		}
		w, h := e.bitmap.Size()
		s.cachedPixels -= w * h
		e.bitmap = nil
	}
	if e.bitmap == nil {
		w, h := layout.Size()
		if s.newBitmaps >= 4 || (w+2*pad)*scale > 4096 || s.cachedPixels+int(w*h*scale*scale) > danmakuPixelBudget {
			paintOutlinedText(p, layout, x, y, 1, outline, color)
			return
		}
		if scale != 1 {
			layout = ui.ShapeText(text, ui.Font{Size: size * scale}, 0)
			w, h = layout.Size()
		}
		pw, ph := int(math.Ceil(float64(w+2*pad*scale))), int(math.Ceil(float64(h+2*pad*scale)))
		if pw > 4096 || ph > 512 || s.cachedPixels+pw*ph > danmakuPixelBudget {
			paintOutlinedText(p, e.layout, x, y, 1, outline, color)
			return
		}
		cv := ui.NewCanvas(pw, ph)
		cv.Draw(p, func(cp *ui.Painter) { paintOutlinedText(cp, layout, pad*scale, pad*scale, scale, outline, color) })
		e.bitmap, e.color, e.outline, e.scale = cv.Bitmap(), color, outline, scale
		s.cachedPixels += pw * ph
		s.newBitmaps++
	}
	w, h := e.bitmap.Size()
	// ImageRegion snaps to pixels without a transform. Keep fractional
	// horizontal movement at slow speeds, but align the baseline to pixels.
	dst := ui.Rect{Y: float32(math.Round(float64((y-pad)*scale))) / scale, W: float32(w) / scale, H: float32(h) / scale}
	if !smooth {
		dst.X = x - pad
		p.ImageRegion(e.bitmap, ui.Rect{}, dst, ui.ImageOptions{})
		return
	}
	p.Transform(ui.Translation(x-pad, 0), 0, 0, func() {
		p.ImageRegion(e.bitmap, ui.Rect{}, dst, ui.ImageOptions{})
	})
}
