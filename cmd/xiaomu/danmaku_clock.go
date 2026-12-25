package main

import "time"

// Video timestamps often advance only once per decoded frame. Keep the
// overlay moving between samples without changing the player's own clock.
type danmakuClock struct {
	at               time.Time
	report, position time.Duration
	rate             float64
}

func (c *danmakuClock) sample(now time.Time, report time.Duration, playing bool, rate float64) time.Duration {
	if !playing || rate <= 0 {
		*c = danmakuClock{}
		return report
	}
	if c.at.IsZero() || now.Before(c.at) {
		*c = danmakuClock{now, report, report, rate}
		return report
	}
	// Never run indefinitely if the decoder stops without reporting buffering.
	elapsed := min(now.Sub(c.at), 250*time.Millisecond)
	pos := c.position + time.Duration(float64(elapsed)*c.rate)
	if report == c.report {
		return pos
	}
	drift := report - pos
	switch {
	case drift > 250*time.Millisecond || drift < -250*time.Millisecond:
		pos = report // seek or discontinuity
	case drift > 25*time.Millisecond || drift < -25*time.Millisecond:
		// Correct drift over time, without reversing a row or restarting it.
		rate *= 1 + min(0.12, max(-0.12, drift.Seconds()))
	}
	*c = danmakuClock{now, report, pos, rate}
	return pos
}
