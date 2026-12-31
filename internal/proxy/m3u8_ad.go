package proxy

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/hlsad"
	"github.com/arixbit/xiaomu-desktop/internal/urljoin"
)

type masterKind uint8

const (
	masterNone masterKind = iota
	masterSafeSingleVariant
	masterUnsafe
)

type masterInspectResult struct {
	kind         masterKind
	variantURL   string
	bypassReason string
}

// inspectMasterPlaylist classifies whether body is a safe single-variant HLS
// master playlist whose unique child media playlist may be filtered.
func inspectMasterPlaylist(body []byte, playlistURL string) masterInspectResult {
	lines := strings.Split(string(body), "\n")
	seenHeader := false
	hasMasterTag := false
	hasVersion := false
	seenStreamInf := false
	expectingVariantURI := false
	seenVariantURI := false
	variantURL := ""
	unsafeReason := ""
	setUnsafe := func(reason string) {
		if reason == "" {
			reason = BypassMasterPlaylist
		}
		if unsafeReason == "" || reason == BypassEncrypted || (reason == BypassAlternativeMedia && unsafeReason != BypassEncrypted) {
			unsafeReason = reason
		}
	}

	for _, line := range lines {
		raw := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if raw == "" {
			continue
		}
		if !seenHeader {
			first := strings.TrimPrefix(raw, "\uFEFF")
			if first != "#EXTM3U" {
				return masterInspectResult{kind: masterNone}
			}
			seenHeader = true
			continue
		}
		if strings.HasPrefix(raw, "#") {
			if expectingVariantURI {
				hasMasterTag = true
				setUnsafe(BypassMasterPlaylist)
				expectingVariantURI = false
			}
			if !isControlTag(raw) {
				continue
			}
			tag, val := splitTag(raw)
			upper := strings.ToUpper(tag)
			switch upper {
			case "#EXT-X-VERSION":
				if hasVersion {
					setUnsafe(BypassMasterPlaylist)
					continue
				}
				if _, ok := parseNonNegInt64(val); !ok {
					setUnsafe(BypassMasterPlaylist)
					continue
				}
				hasVersion = true
			case "#EXT-X-INDEPENDENT-SEGMENTS":
				if strings.TrimSpace(val) != "" {
					setUnsafe(BypassMasterPlaylist)
				}
			case "#EXT-X-STREAM-INF":
				hasMasterTag = true
				if seenStreamInf {
					setUnsafe(BypassMasterPlaylist)
					continue
				}
				seenStreamInf = true
				if reason := validateSingleVariantStreamInf(val); reason != "" {
					setUnsafe(reason)
				}
				expectingVariantURI = true
			case "#EXT-X-MEDIA":
				hasMasterTag = true
				setUnsafe(BypassAlternativeMedia)
			case "#EXT-X-SESSION-KEY", "#EXT-X-KEY":
				if upper == "#EXT-X-SESSION-KEY" {
					hasMasterTag = true
				}
				setUnsafe(BypassEncrypted)
			case "#EXT-X-I-FRAME-STREAM-INF", "#EXT-X-SESSION-DATA", "#EXT-X-CONTENT-STEERING":
				hasMasterTag = true
				setUnsafe(BypassMasterPlaylist)
			default:
				setUnsafe(BypassMasterPlaylist)
			}
			continue
		}

		// URI line.
		if !expectingVariantURI {
			setUnsafe(BypassMasterPlaylist)
			continue
		}
		expectingVariantURI = false
		if seenVariantURI {
			setUnsafe(BypassMasterPlaylist)
			continue
		}
		joined := urljoin.Join(playlistURL, raw)
		u, err := url.Parse(joined)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			setUnsafe(BypassMasterPlaylist)
			continue
		}
		if joined == playlistURL {
			setUnsafe(BypassMasterPlaylist)
			continue
		}
		if bu, err := url.Parse(playlistURL); err == nil && u.String() == bu.String() {
			setUnsafe(BypassMasterPlaylist)
			continue
		}
		seenVariantURI = true
		variantURL = joined
	}

	if !hasMasterTag {
		return masterInspectResult{kind: masterNone}
	}
	if expectingVariantURI || !seenVariantURI || variantURL == "" {
		setUnsafe(BypassMasterPlaylist)
	}
	if unsafeReason != "" {
		return masterInspectResult{kind: masterUnsafe, bypassReason: unsafeReason}
	}
	return masterInspectResult{kind: masterSafeSingleVariant, variantURL: variantURL}
}

func validateSingleVariantStreamInf(val string) string {
	parts, ok := splitHLSAttrList(val)
	if !ok {
		return BypassMasterPlaylist
	}
	seenKeys := make(map[string]struct{}, len(parts))
	hasBandwidth := false
	for _, part := range parts {
		k, v, found := strings.Cut(part, "=")
		if !found {
			return BypassMasterPlaylist
		}
		key := strings.TrimSpace(k)
		if key == "" || !isValidHLSAttrKey(key) {
			return BypassMasterPlaylist
		}
		if _, dup := seenKeys[key]; dup {
			return BypassMasterPlaylist
		}
		seenKeys[key] = struct{}{}
		av := strings.TrimSpace(v)
		switch key {
		case "AUDIO", "SUBTITLES", "VIDEO":
			return BypassAlternativeMedia
		case "CLOSED-CAPTIONS":
			if av != "NONE" {
				return BypassAlternativeMedia
			}
		case "HDCP-LEVEL":
			if av != "NONE" {
				return BypassEncrypted
			}
		case "BANDWIDTH", "AVERAGE-BANDWIDTH":
			n, valid := parseNonNegInt64(av)
			if !valid || n <= 0 {
				return BypassMasterPlaylist
			}
			hasBandwidth = hasBandwidth || key == "BANDWIDTH"
		case "CODECS", "RESOLUTION", "FRAME-RATE", "VIDEO-RANGE", "PROGRAM-ID", "SCORE", "STABLE-VARIANT-ID":
			if av == "" {
				return BypassMasterPlaylist
			}
		default:
			return BypassMasterPlaylist
		}
	}
	if !hasBandwidth {
		return BypassMasterPlaylist
	}
	return ""
}

func isValidHLSAttrKey(key string) bool {
	for i := 0; i < len(key); i++ {
		ch := key[i]
		isUpper := ch >= 'A' && ch <= 'Z'
		isDigit := ch >= '0' && ch <= '9'
		if !isUpper && !isDigit && ch != '-' {
			return false
		}
	}
	return true
}

func splitHLSAttrList(val string) ([]string, bool) {
	s := strings.TrimSpace(val)
	if s == "" {
		return nil, false
	}
	var parts []string
	start := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				part := strings.TrimSpace(s[start:i])
				if part == "" {
					return nil, false
				}
				parts = append(parts, part)
				start = i + 1
			}
		}
	}
	if inQuote {
		return nil, false
	}
	last := strings.TrimSpace(s[start:])
	if last == "" {
		return nil, false
	}
	parts = append(parts, last)
	return parts, true
}
func isControlTag(raw string) bool {
	if len(raw) < 4 || raw[0] != '#' {
		return false
	}
	return (raw[1] == 'E' || raw[1] == 'e') &&
		(raw[2] == 'X' || raw[2] == 'x') &&
		(raw[3] == 'T' || raw[3] == 't')
}

func splitTag(raw string) (tag, val string) {
	if i := strings.IndexByte(raw, ':'); i >= 0 {
		return raw[:i], raw[i+1:]
	}
	return raw, ""
}

func parseNonNegInt64(val string) (int64, bool) {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// FilterVODPlaylist applies the shared v5 VOD rules when policy.Enabled.
// Unsafe or unchanged playlists are returned byte-for-byte with a bypass or
// no-ads plan. SiteID is not an input to detection.
func FilterVODPlaylist(raw []byte, baseURL, playbackID string, policy AdPolicy) (string, AdPlan) {
	if !policy.Enabled {
		return string(raw), AdPlan{
			PlaybackID:    playbackID,
			Status:        AdStatusDisabled,
			BypassReason:  BypassDisabled,
			PolicyVersion: policy.Version,
		}
	}
	body := string(raw)
	out, plan := hlsad.Filter(body, baseURL)
	if len(plan.Cuts) == 0 {
		if plan.Original > 0 {
			tm := NewTimelineMap(plan.Original, nil)
			n := countPlaylistURIs(body)
			return body, AdPlan{
				PlaybackID:       playbackID,
				Status:           AdStatusNoAds,
				PolicyVersion:    policy.Version,
				OrigDuration:     plan.Original,
				PlaybackDuration: plan.Original,
				Timeline:         tm,
				SegmentCountOrig: n,
				SegmentCountKept: n,
			}
		}
		return body, bypassPlan(playbackID, policy.Version, classifyUnfiltered(body), 0, 0)
	}
	removed := make([]RemovedRange, len(plan.Cuts))
	for i, cut := range plan.Cuts {
		removed[i] = RemovedRange{Start: cut.Start, End: cut.End, Reasons: []string{adCutReason(cut.Kind)}}
	}
	tm := NewTimelineMap(plan.Original, removed)
	if tm.PlaybackDuration() != plan.Playable || len(tm.Removed()) != len(plan.Cuts) {
		return body, bypassPlan(playbackID, policy.Version, BypassVerifyFailed, plan.Original, countPlaylistURIs(body))
	}
	return out, AdPlan{
		PlaybackID:       playbackID,
		Status:           AdStatusFiltered,
		PolicyVersion:    policy.Version,
		OrigDuration:     plan.Original,
		PlaybackDuration: plan.Playable,
		Removed:          tm.Removed(),
		Timeline:         tm,
		SegmentCountOrig: countPlaylistURIs(body),
		SegmentCountKept: countPlaylistURIs(out),
		SeamCount:        strings.Count(out, "#EXT-X-DISCONTINUITY"),
	}
}

func adCutReason(kind string) string {
	switch kind {
	case "cue":
		return AdReasonExplicitCue
	case "repeat":
		return AdReasonStrongRepeat
	case "pair":
		return AdReasonTwoSegment
	case "grid":
		return AdReasonGridSpot
	default:
		return ""
	}
}

func countPlaylistURIs(body string) int {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line != "" && !strings.HasPrefix(line, "#") {
			n++
		}
	}
	return n
}

// classifyUnfiltered explains why a playlist was left unchanged. Detection
// itself stays in hlsad; these codes only describe an unsafe rewrite.
func classifyUnfiltered(body string) string {
	switch {
	case strings.Contains(body, "#EXT-X-STREAM-INF"), strings.Contains(body, "#EXT-X-I-FRAME-STREAM-INF"):
		return BypassMasterPlaylist
	case strings.Contains(body, "#EXT-X-MEDIA:"):
		return BypassAlternativeMedia
	case strings.Contains(body, "#EXT-X-SESSION-KEY"):
		return BypassEncrypted
	case strings.Contains(body, "#EXT-X-MAP:"):
		return BypassInitMap
	case strings.Contains(body, "#EXT-X-BYTERANGE:"):
		return BypassByteRange
	case strings.Contains(body, "#EXT-X-I-FRAMES-ONLY"):
		return BypassIFramesOnly
	case strings.Contains(body, "#EXT-X-PART:"), strings.Contains(body, "#EXT-X-PRELOAD-HINT"):
		return BypassLLHLS
	case strings.Contains(body, "#EXT-X-GAP:"):
		return BypassGap
	case strings.Contains(body, "METHOD=AES-128"), strings.Contains(body, "METHOD=SAMPLE-AES"):
		return BypassEncrypted
	case strings.Contains(body, "#EXTM3U") && !strings.Contains(body, "#EXT-X-ENDLIST"):
		return BypassLiveOrNoEndlist
	case !strings.Contains(body, "#EXTM3U"):
		return BypassNotMediaPlaylist
	default:
		return BypassMalformed
	}
}

func bypassPlan(playbackID string, version uint64, reason string, origDur time.Duration, segCount int) AdPlan {
	if origDur < 0 {
		origDur = 0
	}
	return AdPlan{
		PlaybackID:       playbackID,
		Status:           AdStatusBypassed,
		BypassReason:     reason,
		PolicyVersion:    version,
		OrigDuration:     origDur,
		PlaybackDuration: origDur,
		Timeline:         NewTimelineMap(origDur, nil),
		SegmentCountOrig: segCount,
		SegmentCountKept: segCount,
	}
}
