package proxy

import (
	"slices"
	"time"
)

// PlaybackKind identifies the origin of a playback request so ad filtering
// applies exclusively to library episode VOD playback.
type PlaybackKind string

const (
	PlaybackKindOther   PlaybackKind = ""
	PlaybackKindEpisode PlaybackKind = "episode"
)

// AdPolicy is the immutable per-playback smart ad-filtering snapshot.
type AdPolicy struct {
	Enabled bool
	SiteID  string // anonymous config+site identifier; never a raw URL
	Version uint64
}

// AdStatus describes the outcome of smart ad-filtering for one playlist.
type AdStatus string

const (
	AdStatusDisabled AdStatus = "disabled"
	AdStatusBypassed AdStatus = "bypassed"
	AdStatusNoAds    AdStatus = "no_ads"
	AdStatusFiltered AdStatus = "filtered"
	AdStatusRestored AdStatus = "restored"
)

// Stable bypass reason codes.
const (
	BypassDisabled           = "disabled"
	BypassNonEpisode         = "non_episode"
	BypassRestored           = "restored"
	BypassSiteDisabled       = "site_disabled"
	BypassUnknownSite        = "unknown_site"
	BypassNotMediaPlaylist   = "not_media_playlist"
	BypassMasterPlaylist     = "master_playlist"
	BypassMasterVariant      = "master_variant"
	BypassLiveOrNoEndlist    = "live_or_no_endlist"
	BypassAlternativeMedia   = "alternative_media"
	BypassEncrypted          = "encrypted"
	BypassByteRange          = "byterange"
	BypassInitMap            = "init_map"
	BypassIFramesOnly        = "i_frames_only"
	BypassLLHLS              = "ll_hls"
	BypassGap                = "gap"
	BypassProgramDateTime    = "program_date_time"
	BypassUnsupportedTag     = "unsupported_tag"
	BypassMalformed          = "malformed"
	BypassBadDuration        = "bad_duration"
	BypassCueInvalid         = "cue_invalid"
	BypassPeriodicDiscont    = "periodic_discontinuity"
	BypassMultiCDN           = "multi_cdn"
	BypassRangeTooLong       = "range_too_long"
	BypassRatioExceeded      = "ratio_exceeded"
	BypassNoContent          = "no_content"
	BypassSequenceUnreliable = "sequence_unreliable"
	BypassVerifyFailed       = "verify_failed"
)

// Evidence reason codes recorded on each RemovedRange.
const (
	AdReasonExplicitCue  = "explicit_cue"
	AdReasonStrongRepeat = "strong_repeat_insert"
	AdReasonRepeat       = "same_ep_repeat"
	AdReasonStrongPath   = "strong_path"
	AdReasonDirDeviation = "dir_deviation"
	AdReasonSeqBridge    = "seq_bridge"
	AdReasonShortBetween = "short_between"
	AdReasonIntroShort   = "intro_short"
	AdReasonTwoSegment   = "two_segment"
	AdReasonGridSpot     = "grid_spot"
)

// RemovedRange is a half-open interval [Start, End) in Original playlist time.
type RemovedRange struct {
	Start   time.Duration
	End     time.Duration
	Score   int
	Reasons []string
}

// Duration returns the removed span length, clamped at zero.
func (r RemovedRange) Duration() time.Duration {
	if r.End <= r.Start {
		return 0
	}
	return r.End - r.Start
}

// Clone returns a copy with an independent Reasons slice.
func (r RemovedRange) Clone() RemovedRange {
	r.Reasons = slices.Clone(r.Reasons)
	return r
}

// TimelineMap maps between Original (upstream), Playback (player clock), and
// Content (main program) coordinates. V1 performs pre-playback removal only,
// so Playback and Content coordinates are identical.
type TimelineMap struct {
	origDuration     time.Duration
	playbackDuration time.Duration
	removed          []RemovedRange
}

// NewTimelineMap constructs an immutable TimelineMap from sorted, non-overlapping
// removed ranges in Original time.
func NewTimelineMap(origDuration time.Duration, removed []RemovedRange) TimelineMap {
	if origDuration < 0 {
		origDuration = 0
	}
	if len(removed) == 0 {
		return TimelineMap{
			origDuration:     origDuration,
			playbackDuration: origDuration,
		}
	}
	cloned := make([]RemovedRange, 0, len(removed))
	var skipped time.Duration
	for _, r := range removed {
		start, end := r.Start, r.End
		if origDuration > 0 {
			start = min(max(start, 0), origDuration)
			end = min(max(end, 0), origDuration)
		} else {
			if start < 0 {
				start = 0
			}
			if end < 0 {
				end = 0
			}
		}
		if end <= start {
			continue
		}
		if n := len(cloned); n > 0 && start <= cloned[n-1].End {
			prev := &cloned[n-1]
			if end > prev.End {
				skipped += end - prev.End
				prev.End = end
			}
			if r.Score > prev.Score {
				prev.Score = r.Score
			}
			prev.Reasons = mergeUniqueReasons(prev.Reasons, r.Reasons)
			continue
		}
		cloned = append(cloned, RemovedRange{
			Start:   start,
			End:     end,
			Score:   r.Score,
			Reasons: mergeUniqueReasons(nil, r.Reasons),
		})
		skipped += end - start
	}
	pbDur := origDuration - skipped
	if pbDur < 0 {
		pbDur = 0
	}
	return TimelineMap{
		origDuration:     origDuration,
		playbackDuration: pbDur,
		removed:          cloned,
	}
}

// OrigDuration returns the upstream playlist duration.
func (m TimelineMap) OrigDuration() time.Duration { return m.origDuration }

// PlaybackDuration returns the filtered playlist duration seen by the player.
func (m TimelineMap) PlaybackDuration() time.Duration { return m.playbackDuration }

// RemovedDuration returns the total duration removed from the original timeline.
func (m TimelineMap) RemovedDuration() time.Duration {
	if m.origDuration >= m.playbackDuration && len(m.removed) > 0 {
		return m.origDuration - m.playbackDuration
	}
	var total time.Duration
	for _, r := range m.removed {
		total += r.Duration()
	}
	return total
}

// IsIdentity reports whether no intervals were removed.
func (m TimelineMap) IsIdentity() bool { return len(m.removed) == 0 }

// Removed returns a defensive copy of the sorted, disjoint removed ranges.
func (m TimelineMap) Removed() []RemovedRange {
	if len(m.removed) == 0 {
		return nil
	}
	out := make([]RemovedRange, len(m.removed))
	for i, r := range m.removed {
		out[i] = r.Clone()
	}
	return out
}

// OrigToPlayback converts an Original timestamp to Playback time. Positions
// inside a removed interval map to the resulting seam.
func (m TimelineMap) OrigToPlayback(orig time.Duration) time.Duration {
	orig = clampDuration(orig, m.origDuration)
	if len(m.removed) == 0 {
		return orig
	}
	var skipped time.Duration
	for _, r := range m.removed {
		if orig < r.Start {
			break
		}
		if orig < r.End {
			return clampDuration(r.Start-skipped, m.playbackDuration)
		}
		skipped += r.End - r.Start
	}
	return clampDuration(orig-skipped, m.playbackDuration)
}

// PlaybackToOrig converts a Playback timestamp to Original time. At a seam,
// it resolves to the start of the kept segment on the right; at the end seam
// after a removed tail, it resolves to origDuration.
func (m TimelineMap) PlaybackToOrig(pb time.Duration) time.Duration {
	pb = clampDuration(pb, m.playbackDuration)
	if len(m.removed) == 0 {
		return pb
	}
	orig := pb
	for _, r := range m.removed {
		if orig < r.Start {
			break
		}
		orig += r.End - r.Start
	}
	return clampDuration(orig, m.origDuration)
}

// PlaybackToContent maps Playback time to Content time. In V1 (plan A only),
// Playback and Content share the same timeline.
func (m TimelineMap) PlaybackToContent(pb time.Duration) time.Duration {
	return clampDuration(pb, m.playbackDuration)
}

// ContentToPlayback maps Content time to Playback time. In V1 (plan A only),
// Playback and Content share the same timeline.
func (m TimelineMap) ContentToPlayback(ct time.Duration) time.Duration {
	return clampDuration(ct, m.playbackDuration)
}

// AdPlan is the read-only audit record and timeline contract for one playback.
// It never exposes raw playlist text, full URIs, or request headers.
type AdPlan struct {
	PlaybackID       string
	Status           AdStatus
	BypassReason     string
	PolicyVersion    uint64
	OrigDuration     time.Duration
	PlaybackDuration time.Duration
	Removed          []RemovedRange
	Timeline         TimelineMap
	SegmentCountOrig int
	SegmentCountKept int
	SeamCount        int
}

// RemovedDuration returns the total removed duration in this plan.
func (p AdPlan) RemovedDuration() time.Duration {
	var total time.Duration
	for _, r := range p.Removed {
		total += r.Duration()
	}
	return total
}

// Filtered reports whether at least one range was removed.
func (p AdPlan) Filtered() bool {
	return p.Status == AdStatusFiltered && len(p.Removed) > 0
}

// Clone returns an independent deep copy of p.
func (p AdPlan) Clone() AdPlan {
	out := p
	if len(p.Removed) > 0 {
		out.Removed = make([]RemovedRange, len(p.Removed))
		for i, r := range p.Removed {
			out.Removed[i] = r.Clone()
		}
	}
	out.Timeline = NewTimelineMap(p.Timeline.origDuration, p.Timeline.removed)
	return out
}

func clampDuration(d, limit time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if limit > 0 && d > limit {
		return limit
	}
	return d
}

func mergeUniqueReasons(base, extra []string) []string {
	out := slices.Clone(base)
	for _, r := range extra {
		if r == "" || slices.Contains(out, r) {
			continue
		}
		out = append(out, r)
	}
	return out
}
