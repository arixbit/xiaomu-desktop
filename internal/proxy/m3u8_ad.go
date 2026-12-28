package proxy

import (
	"math"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/urljoin"
)

// Conservative V1 smart ad-filtering constants. Fixed in code with no tuning UI.
const (
	adMaxSingleRangeDur   = 90 * time.Second
	adMaxRemovedNum       = 2 // 2/5 == 40%
	adMaxRemovedDen       = 5
	adCueDurationTol      = 1 * time.Second
	adScoreThreshold      = 85
	adScoreCue            = 100
	adScoreStrongRepeat   = 95
	adScoreRepeat         = 85
	adScoreStrongPath     = 75
	adScoreDirDeviation   = 45
	adScoreSeqBridge      = 35
	adScoreShortBetween   = 35
	adScoreIntroShort     = 25
	adSandwichMaxCandDur  = 60 * time.Second
	adSandwichMinRefDur   = 120 * time.Second
	adSandwichMinRefRatio = 3
	adIntroMaxCandDur     = 30 * time.Second
	adIntroMinNextDur     = 120 * time.Second
	adPeriodicMinRuns     = 4
	adMultiCDNMinNum      = 1 // 1/5 == 20%
	adMultiCDNMinDen      = 5
	adMultiCDNMinSwitches = 3
	adRepeatMinSegments   = 2
	adMaxTotalDuration    = 100 * time.Hour

	adStrongRepeatMinBlocks   = 5
	adStrongRepeatMinCount    = 3
	adStrongRepeatMinSegs     = 2
	adStrongRepeatMinDur      = 5 * time.Second
	adStrongRepeatMaxDur      = 60 * time.Second
	adStrongRepeatMinGapDur   = 180 * time.Second
	adStrongRepeatMinGapRatio = 6
	adStrongRepeatEdgeMaxDur  = 60 * time.Second
	adStrongRepeatEdgeMaxDen  = 10 // 1/10 == 10%
	adStrongRepeatMidMinNum   = 1  // 1/5 == 20%
	adStrongRepeatMidMaxNum   = 4  // 4/5 == 80%
	adStrongRepeatMidDen      = 5
	adStrongRepeatMaxTotalNum = 1 // 1/5 == 20%
	adStrongRepeatMaxTotalDen = 5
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

func isStrongAdDirToken(seg string) bool {
	switch len(seg) {
	case 2:
		return strings.EqualFold(seg, "ad")
	case 3:
		return strings.EqualFold(seg, "ads")
	case 6:
		return strings.EqualFold(seg, "advert")
	case 13:
		return strings.EqualFold(seg, "advertisement")
	default:
		return false
	}
}

type adLine struct {
	text string // trimmed of trailing \r
}

type adHeaderTag struct {
	lineIdx int
	kind    adHeaderTagKind
}

type adHeaderTagKind uint8

const (
	adTagOther adHeaderTagKind = iota
	adTagMediaSeq
	adTagDiscontSeq
	adTagTargetDur
)

type adSegment struct {
	index            int
	startLine        int
	extinfLine       int
	uriLine          int
	rawURI           string
	host             string
	urlPath          string
	dir              string
	file             string
	rawQuery         string
	hasStrongAdDir   bool
	dur              time.Duration
	start            time.Duration
	end              time.Duration
	mediaSeq         int64
	discontBefore    bool
	cueOutBefore     bool
	cueOutHasDur     bool
	cueOutDur        time.Duration
	cueInAfter       bool
	cueInside        bool
	prefixTags       []int
	boundaryDiscont  []int
	hasKeyNonePrefix bool
}

// Parsing and verification each need a separate array of segment metadata.
// Bound the retained capacity and clear all URI and tag references before reuse.
const maxPooledAdSegments = 4096

var adSegmentPool sync.Pool

func takeAdSegments(n int) []adSegment {
	if n <= maxPooledAdSegments {
		if buf, ok := adSegmentPool.Get().(*[]adSegment); ok && cap(*buf) >= n {
			return *buf
		}
	}
	return make([]adSegment, 0, n)
}

func recycleAdSegments(segs []adSegment) {
	if cap(segs) > maxPooledAdSegments {
		return
	}
	clear(segs)
	segs = segs[:0]
	adSegmentPool.Put(&segs)
}

type parsedPlaylist struct {
	lines            []adLine
	headerLines      []int
	headerTags       []adHeaderTag
	hasMediaSeq      bool
	mediaSeq         int64
	hasDiscontSeq    bool
	discontSeq       int64
	hasTargetDur     bool
	targetDurLine    int
	hasEndlist       bool
	endlistLine      int
	trailingLines    []int
	trailingDisconts int
	trailingKeyTags  int
	segments         []adSegment
	totalDuration    time.Duration
	totalDisconts    int
	hasCueTags       bool
	bypassReason     string
}

type adBlock struct {
	index         int
	startSeg      int // inclusive
	endSeg        int // exclusive
	dur           time.Duration
	isCue         bool
	cueHasDur     bool
	cueDur        time.Duration
	discontBefore bool
	allStrongAd   bool
	anyStrongAd   bool
	repeatKey     string
}

type adCandidate struct {
	blockIdx int
	startSeg int
	endSeg   int
	start    time.Duration
	end      time.Duration
	score    int
	reasons  []string
}

type seqParts struct {
	prefix string
	num    int64
	suffix string
	ok     bool
}

// FilterVODPlaylist analyzes one complete HLS VOD media playlist without any
// network I/O and returns the rewritten playlist (before proxy URI wrapping)
// plus an immutable AdPlan audit record.
func FilterVODPlaylist(raw []byte, baseURL, playbackID string, policy AdPolicy) (string, AdPlan) {
	if !policy.Enabled {
		return string(raw), AdPlan{
			PlaybackID:    playbackID,
			Status:        AdStatusDisabled,
			BypassReason:  BypassDisabled,
			PolicyVersion: policy.Version,
		}
	}
	if strings.TrimSpace(policy.SiteID) == "" {
		return string(raw), AdPlan{
			PlaybackID:    playbackID,
			Status:        AdStatusBypassed,
			BypassReason:  BypassUnknownSite,
			PolicyVersion: policy.Version,
		}
	}

	parsed := parseHLSForAdFilter(string(raw), baseURL, true)
	defer recycleAdSegments(parsed.segments)
	if parsed.bypassReason != "" {
		return string(raw), bypassPlan(playbackID, policy.Version, parsed.bypassReason, parsed.totalDuration, len(parsed.segments))
	}

	blocks := buildAdBlocks(parsed.segments)
	if len(blocks) == 0 {
		return string(raw), bypassPlan(playbackID, policy.Version, BypassNoContent, parsed.totalDuration, 0)
	}

	// Whole-playlist protective bypasses run before any scoring.
	if isPeriodicDiscontinuity(blocks) {
		return string(raw), bypassPlan(playbackID, policy.Version, BypassPeriodicDiscont, parsed.totalDuration, len(parsed.segments))
	}
	if isUniformMultiCDN(parsed.segments) {
		return string(raw), bypassPlan(playbackID, policy.Version, BypassMultiCDN, parsed.totalDuration, len(parsed.segments))
	}

	queryIdent := queryDeterminesIdentity(parsed.segments)
	repeatCounts := countRepeatBlocks(blocks)
	strongRepeats := findStrongRepeatedAdBlocks(blocks, parsed.segments, parsed.totalDuration)

	var candidates []adCandidate
	for i := range blocks {
		isStrongRepeat := len(strongRepeats) > 0 && strongRepeats[i]
		score, reasons, remove := scoreAdBlock(i, blocks, parsed.segments, repeatCounts, queryIdent, isStrongRepeat)
		if !remove {
			continue
		}
		first := parsed.segments[blocks[i].startSeg]
		last := parsed.segments[blocks[i].endSeg-1]
		candidates = append(candidates, adCandidate{
			blockIdx: i,
			startSeg: blocks[i].startSeg,
			endSeg:   blocks[i].endSeg,
			start:    first.start,
			end:      last.end,
			score:    score,
			reasons:  reasons,
		})
	}

	if len(candidates) == 0 {
		tm := NewTimelineMap(parsed.totalDuration, nil)
		return string(raw), AdPlan{
			PlaybackID:       playbackID,
			Status:           AdStatusNoAds,
			PolicyVersion:    policy.Version,
			OrigDuration:     parsed.totalDuration,
			PlaybackDuration: parsed.totalDuration,
			Timeline:         tm,
			SegmentCountOrig: len(parsed.segments),
			SegmentCountKept: len(parsed.segments),
		}
	}

	mergedRanges, mergedSegSpans := mergeAdCandidates(candidates)

	// Enforce both caps on the merged set; never drop only the first few ranges.
	var totalRemoved time.Duration
	for _, r := range mergedRanges {
		dur := r.Duration()
		if dur > adMaxSingleRangeDur {
			return string(raw), bypassPlan(playbackID, policy.Version, BypassRangeTooLong, parsed.totalDuration, len(parsed.segments))
		}
		totalRemoved += dur
	}
	if totalRemoved*adMaxRemovedDen > parsed.totalDuration*adMaxRemovedNum {
		return string(raw), bypassPlan(playbackID, policy.Version, BypassRatioExceeded, parsed.totalDuration, len(parsed.segments))
	}

	keptMask := make([]bool, len(parsed.segments))
	keptCount := 0
	for i := range keptMask {
		keptMask[i] = true
		keptCount++
	}
	for _, sp := range mergedSegSpans {
		for i := sp[0]; i < sp[1]; i++ {
			if keptMask[i] {
				keptMask[i] = false
				keptCount--
			}
		}
	}
	if keptCount <= 0 || totalRemoved >= parsed.totalDuration {
		return string(raw), bypassPlan(playbackID, policy.Version, BypassNoContent, parsed.totalDuration, len(parsed.segments))
	}

	out, seamCount, expectedMediaSeq, expectedDiscontSeq, hasExpectedDiscontSeq, errCode := rebuildPlaylist(parsed, keptMask)
	if errCode != "" {
		return string(raw), bypassPlan(playbackID, policy.Version, errCode, parsed.totalDuration, len(parsed.segments))
	}

	if !verifyRewrittenPlaylist(out, baseURL, parsed, keptMask, totalRemoved, seamCount, expectedMediaSeq, expectedDiscontSeq, hasExpectedDiscontSeq) {
		return string(raw), bypassPlan(playbackID, policy.Version, BypassVerifyFailed, parsed.totalDuration, len(parsed.segments))
	}

	tm := NewTimelineMap(parsed.totalDuration, mergedRanges)
	return out, AdPlan{
		PlaybackID:       playbackID,
		Status:           AdStatusFiltered,
		PolicyVersion:    policy.Version,
		OrigDuration:     parsed.totalDuration,
		PlaybackDuration: tm.PlaybackDuration(),
		Removed:          tm.Removed(),
		Timeline:         tm,
		SegmentCountOrig: len(parsed.segments),
		SegmentCountKept: keptCount,
		SeamCount:        seamCount,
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

func parseHLSForAdFilter(body, baseURL string, resolveMeta bool) parsedPlaylist {
	var p parsedPlaylist
	lineCount := strings.Count(body, "\n") + 1
	p.lines = make([]adLine, 0, lineCount)
	start := 0
	for i := 0; i <= len(body); i++ {
		if i == len(body) || body[i] == '\n' {
			seg := body[start:i]
			if len(seg) > 0 && seg[len(seg)-1] == '\r' {
				seg = seg[:len(seg)-1]
			}
			p.lines = append(p.lines, adLine{text: seg})
			start = i + 1
		}
	}

	if len(p.lines) == 0 {
		p.bypassReason = BypassNotMediaPlaylist
		return p
	}

	seenHeader := false
	seenFirstSeg := false
	seenEndlist := false
	var (
		hasPendingExtinf  bool
		pendingExtinfLine int
		pendingExtinfDur  time.Duration
		pendingPrefix     []int
		pendingDiscont    []int
		pendingCueOut     bool
		pendingCueHasDur  bool
		pendingCueDur     time.Duration
		inCue             bool
		cueStartSeg       int
		cueHasDur         bool
		cueDeclaredDur    time.Duration
		cueActualDur      time.Duration
		curTime           time.Duration
	)

	var (
		baseParsed         *url.URL
		baseHost           string
		baseDir            string
		baseDirPrefix      string
		baseDirHasStrongAd bool
	)
	// Verification also records every segment to check URI order and seams.
	p.segments = takeAdSegments(lineCount / 2)
	if resolveMeta {
		if strings.TrimSpace(baseURL) != "" {
			if bu, err := url.Parse(strings.TrimSpace(baseURL)); err == nil {
				baseParsed = bu
				if bu.Scheme != "" && bu.Host != "" {
					baseHost = strings.ToLower(bu.Host)
					bp := bu.Path
					if bp == "" {
						bp = "/"
					}
					baseDir = path.Dir(bp)
					if baseDir == "/" {
						baseDirPrefix = "/"
					} else {
						baseDirPrefix = baseDir + "/"
					}
					baseDirHasStrongAd = dirHasStrongAdToken(baseDir)
				}
			}
		}
	}

	for idx, ln := range p.lines {
		raw := strings.TrimSpace(ln.text)
		if raw == "" {
			if !seenFirstSeg {
				p.headerLines = append(p.headerLines, idx)
			} else if !seenEndlist && !hasPendingExtinf {
				pendingPrefix = append(pendingPrefix, idx)
			}
			continue
		}
		if !seenHeader {
			first := strings.TrimPrefix(raw, "\uFEFF")
			if first != "#EXTM3U" {
				p.bypassReason = BypassNotMediaPlaylist
				return p
			}
			seenHeader = true
			p.headerLines = append(p.headerLines, idx)
			continue
		}
		if seenEndlist {
			if strings.HasPrefix(raw, "#") {
				if isControlTag(raw) {
					if code := classifyDisallowedTag(raw); code != "" {
						p.bypassReason = code
						return p
					}
					p.bypassReason = BypassMalformed
					return p
				}
				continue
			}
			p.bypassReason = BypassMalformed
			return p
		}

		if strings.HasPrefix(raw, "#") {
			if !isControlTag(raw) {
				if !seenFirstSeg {
					p.headerLines = append(p.headerLines, idx)
				} else {
					pendingPrefix = append(pendingPrefix, idx)
				}
				continue
			}
			if code := classifyDisallowedTag(raw); code != "" {
				p.bypassReason = code
				return p
			}
			if hasPendingExtinf {
				p.bypassReason = BypassMalformed
				return p
			}
			tag, val := splitTag(raw)
			upperTag := strings.ToUpper(tag)
			switch upperTag {
			case "#EXTM3U":
				p.bypassReason = BypassMalformed
				return p
			case "#EXT-X-VERSION":
				if seenFirstSeg {
					p.bypassReason = BypassUnsupportedTag
					return p
				}
				p.headerLines = append(p.headerLines, idx)
				p.headerTags = append(p.headerTags, adHeaderTag{lineIdx: idx, kind: adTagOther})
			case "#EXT-X-TARGETDURATION":
				if seenFirstSeg {
					p.bypassReason = BypassUnsupportedTag
					return p
				}
				td, ok := parsePositiveDecimalDuration(val)
				if !ok || td <= 0 {
					p.bypassReason = BypassBadDuration
					return p
				}
				p.hasTargetDur = true
				p.targetDurLine = idx
				p.headerLines = append(p.headerLines, idx)
				p.headerTags = append(p.headerTags, adHeaderTag{lineIdx: idx, kind: adTagTargetDur})
			case "#EXT-X-MEDIA-SEQUENCE":
				if seenFirstSeg || p.hasMediaSeq {
					p.bypassReason = BypassMalformed
					return p
				}
				seq, ok := parseNonNegInt64(val)
				if !ok {
					p.bypassReason = BypassSequenceUnreliable
					return p
				}
				p.hasMediaSeq = true
				p.mediaSeq = seq
				p.headerLines = append(p.headerLines, idx)
				p.headerTags = append(p.headerTags, adHeaderTag{lineIdx: idx, kind: adTagMediaSeq})
			case "#EXT-X-DISCONTINUITY-SEQUENCE":
				if seenFirstSeg || p.hasDiscontSeq {
					p.bypassReason = BypassMalformed
					return p
				}
				seq, ok := parseNonNegInt64(val)
				if !ok {
					p.bypassReason = BypassSequenceUnreliable
					return p
				}
				p.hasDiscontSeq = true
				p.discontSeq = seq
				p.headerLines = append(p.headerLines, idx)
				p.headerTags = append(p.headerTags, adHeaderTag{lineIdx: idx, kind: adTagDiscontSeq})
			case "#EXT-X-PLAYLIST-TYPE":
				if seenFirstSeg {
					p.bypassReason = BypassUnsupportedTag
					return p
				}
				pt := strings.ToUpper(strings.TrimSpace(val))
				if pt == "EVENT" {
					p.bypassReason = BypassLiveOrNoEndlist
					return p
				}
				if pt != "VOD" {
					p.bypassReason = BypassUnsupportedTag
					return p
				}
				p.headerLines = append(p.headerLines, idx)
			case "#EXT-X-ALLOW-CACHE", "#EXT-X-INDEPENDENT-SEGMENTS":
				if seenFirstSeg {
					p.bypassReason = BypassUnsupportedTag
					return p
				}
				p.headerLines = append(p.headerLines, idx)
			case "#EXT-X-DISCONTINUITY":
				pendingDiscont = append(pendingDiscont, idx)
				p.totalDisconts++
			case "#EXT-X-KEY":
				if !seenFirstSeg && len(pendingDiscont) == 0 && !pendingCueOut {
					p.headerLines = append(p.headerLines, idx)
				} else {
					pendingPrefix = append(pendingPrefix, idx)
				}
			case "#EXT-X-CUE-OUT":
				p.hasCueTags = true
				if inCue || pendingCueOut {
					p.bypassReason = BypassCueInvalid
					return p
				}
				dur, hasDur, ok := parseCueOutDuration(val)
				if !ok {
					p.bypassReason = BypassCueInvalid
					return p
				}
				pendingCueOut = true
				pendingCueHasDur = hasDur
				pendingCueDur = dur
				inCue = true
				cueStartSeg = len(p.segments)
				cueHasDur = hasDur
				cueDeclaredDur = dur
				cueActualDur = 0
			case "#EXT-X-CUE-OUT-CONT":
				p.hasCueTags = true
				if !inCue {
					p.bypassReason = BypassCueInvalid
					return p
				}
			case "#EXT-X-CUE-IN":
				p.hasCueTags = true
				if !inCue {
					p.bypassReason = BypassCueInvalid
					return p
				}
				cueSegCount := len(p.segments) - cueStartSeg
				if cueSegCount <= 0 {
					p.bypassReason = BypassCueInvalid
					return p
				}
				if cueHasDur && absDuration(cueActualDur-cueDeclaredDur) > adCueDurationTol {
					p.bypassReason = BypassCueInvalid
					return p
				}
				p.segments[len(p.segments)-1].cueInAfter = true
				inCue = false
				pendingCueOut = false
			case "#EXT-X-ENDLIST":
				if strings.TrimSpace(val) != "" {
					p.bypassReason = BypassMalformed
					return p
				}
				if inCue || pendingCueOut {
					p.bypassReason = BypassCueInvalid
					return p
				}
				seenEndlist = true
				p.endlistLine = idx
				p.hasEndlist = true
				p.trailingLines = append(p.trailingLines, pendingPrefix...)
				p.trailingDisconts = len(pendingDiscont)
				for _, li := range pendingPrefix {
					if isKeyTagLine(strings.TrimSpace(p.lines[li].text)) {
						p.trailingKeyTags++
					}
				}
				pendingPrefix = nil
				pendingDiscont = nil
			case "#EXTINF":
				durStr, _, _ := strings.Cut(val, ",")
				dur, ok := parsePositiveDecimalDuration(durStr)
				if !ok || dur <= 0 {
					p.bypassReason = BypassBadDuration
					return p
				}
				if curTime > adMaxTotalDuration-dur {
					p.bypassReason = BypassBadDuration
					return p
				}
				hasPendingExtinf = true
				pendingExtinfLine = idx
				pendingExtinfDur = dur
			default:
				p.bypassReason = BypassUnsupportedTag
				return p
			}
			continue
		}

		// URI line.
		if !hasPendingExtinf {
			p.bypassReason = BypassMalformed
			return p
		}
		seenFirstSeg = true
		segIdx := len(p.segments)
		if p.mediaSeq > math.MaxInt64-int64(segIdx) {
			p.bypassReason = BypassSequenceUnreliable
			return p
		}
		hasKeyNonePrefix := false
		for _, li := range pendingPrefix {
			if isKeyTagLine(strings.TrimSpace(p.lines[li].text)) {
				hasKeyNonePrefix = true
				break
			}
		}
		seg := adSegment{
			index:            segIdx,
			startLine:        pendingExtinfLine,
			extinfLine:       pendingExtinfLine,
			uriLine:          idx,
			rawURI:           raw,
			dur:              pendingExtinfDur,
			start:            curTime,
			end:              curTime + pendingExtinfDur,
			mediaSeq:         p.mediaSeq + int64(segIdx),
			discontBefore:    len(pendingDiscont) > 0,
			cueOutBefore:     pendingCueOut,
			cueOutHasDur:     pendingCueHasDur,
			cueOutDur:        pendingCueDur,
			cueInside:        inCue,
			prefixTags:       pendingPrefix,
			boundaryDiscont:  pendingDiscont,
			hasKeyNonePrefix: hasKeyNonePrefix,
		}
		if resolveMeta {
			populateSegmentMeta(&seg, baseURL, baseParsed, baseHost, baseDir, baseDirPrefix, baseDirHasStrongAd)
		}
		p.segments = append(p.segments, seg)
		curTime += pendingExtinfDur
		if inCue {
			cueActualDur += pendingExtinfDur
		}
		hasPendingExtinf = false
		pendingPrefix = nil
		pendingDiscont = nil
		pendingCueOut = false
		pendingCueHasDur = false
		pendingCueDur = 0
	}

	if !seenHeader {
		p.bypassReason = BypassNotMediaPlaylist
		return p
	}
	if hasPendingExtinf {
		p.bypassReason = BypassMalformed
		return p
	}
	if inCue || pendingCueOut {
		p.bypassReason = BypassCueInvalid
		return p
	}
	if !seenEndlist {
		p.bypassReason = BypassLiveOrNoEndlist
		return p
	}
	if len(p.segments) == 0 {
		p.bypassReason = BypassNoContent
		return p
	}
	p.totalDuration = curTime
	return p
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

func classifyDisallowedTag(raw string) string {
	tag, _ := splitTag(raw)
	switch strings.ToUpper(tag) {
	case "#EXT-X-STREAM-INF", "#EXT-X-I-FRAME-STREAM-INF", "#EXT-X-SESSION-DATA", "#EXT-X-CONTENT-STEERING":
		return BypassMasterPlaylist
	case "#EXT-X-MEDIA":
		return BypassAlternativeMedia
	case "#EXT-X-SESSION-KEY":
		return BypassEncrypted
	case "#EXT-X-KEY":
		_, val := splitTag(raw)
		if strings.TrimSpace(val) == "METHOD=NONE" {
			return ""
		}
		return BypassEncrypted
	case "#EXT-X-BYTERANGE":
		return BypassByteRange
	case "#EXT-X-MAP":
		return BypassInitMap
	case "#EXT-X-I-FRAMES-ONLY":
		return BypassIFramesOnly
	case "#EXT-X-PART", "#EXT-X-PART-INF", "#EXT-X-SERVER-CONTROL", "#EXT-X-PRELOAD-HINT", "#EXT-X-RENDITION-REPORT", "#EXT-X-SKIP":
		return BypassLLHLS
	case "#EXT-X-GAP":
		return BypassGap
	case "#EXT-X-PROGRAM-DATE-TIME", "#EXT-X-DATERANGE":
		return BypassProgramDateTime
	default:
		return ""
	}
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

// parsePositiveDecimalDuration parses a strict non-scientific positive decimal
// duration string into exact nanoseconds without float accumulation drift.
func parsePositiveDecimalDuration(val string) (time.Duration, bool) {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0, false
	}
	intPart := s
	fracPart := ""
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		intPart = s[:dot]
		fracPart = s[dot+1:]
		if strings.IndexByte(fracPart, '.') >= 0 {
			return 0, false
		}
	}
	if intPart == "" && fracPart == "" {
		return 0, false
	}
	var secs int64
	maxSecs := int64(adMaxTotalDuration / time.Second)
	for i := 0; i < len(intPart); i++ {
		ch := intPart[i]
		if ch < '0' || ch > '9' {
			return 0, false
		}
		if secs > maxSecs {
			return 0, false
		}
		secs = secs*10 + int64(ch-'0')
	}
	if secs > maxSecs {
		return 0, false
	}
	var nanos int64
	scale := int64(100_000_000)
	roundUp := false
	for i := 0; i < len(fracPart); i++ {
		ch := fracPart[i]
		if ch < '0' || ch > '9' {
			return 0, false
		}
		d := int64(ch - '0')
		if scale > 0 {
			nanos += d * scale
			scale /= 10
		} else if i == 9 && d >= 5 {
			roundUp = true
		}
	}
	if roundUp {
		nanos++
		if nanos >= 1_000_000_000 {
			nanos -= 1_000_000_000
			secs++
		}
	}
	if secs > maxSecs || (secs == maxSecs && nanos > 0) {
		return 0, false
	}
	total := time.Duration(secs)*time.Second + time.Duration(nanos)
	if total <= 0 {
		return 0, false
	}
	return total, true
}

func parseCueOutDuration(val string) (dur time.Duration, hasDur, ok bool) {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0, false, true
	}
	if d, valid := parsePositiveDecimalDuration(s); valid {
		return d, true, true
	}
	parts := strings.Split(s, ",")
	for _, part := range parts {
		k, v, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return 0, false, false
		}
		if strings.EqualFold(strings.TrimSpace(k), "DURATION") {
			if hasDur {
				return 0, false, false
			}
			d, valid := parsePositiveDecimalDuration(strings.Trim(strings.TrimSpace(v), `"`))
			if !valid {
				return 0, false, false
			}
			dur = d
			hasDur = true
		}
	}
	if !hasDur {
		return 0, false, false
	}
	return dur, true, true
}

func isPlainRelativeSegment(rawURI string) bool {
	if rawURI == "" || rawURI == "." || rawURI == ".." {
		return false
	}
	for i := 0; i < len(rawURI); i++ {
		switch rawURI[i] {
		case ':', '/', '?', '#', '%', '\\':
			return false
		}
	}
	return true
}

func populateSegmentMeta(seg *adSegment, baseURL string, baseParsed *url.URL, baseHost, baseDir, baseDirPrefix string, baseDirHasStrongAd bool) {
	rawURI := seg.rawURI
	if baseHost != "" && isPlainRelativeSegment(rawURI) {
		seg.host = baseHost
		seg.urlPath = baseDirPrefix + rawURI
		seg.dir = baseDir
		seg.file = rawURI
		seg.rawQuery = ""
		seg.hasStrongAdDir = baseDirHasStrongAd
		return
	}
	if baseParsed != nil && baseParsed.Scheme != "" && baseParsed.Host != "" &&
		!strings.Contains(rawURI, "://") && !strings.HasPrefix(rawURI, "//") {
		if ru, err := url.Parse(rawURI); err == nil && !ru.IsAbs() {
			u := baseParsed.ResolveReference(ru)
			seg.host = strings.ToLower(u.Host)
			seg.urlPath = u.Path
			seg.rawQuery = u.RawQuery
			finishSegmentPathMeta(seg)
			return
		}
	}
	joined := urljoin.Join(baseURL, rawURI)
	u, err := url.Parse(joined)
	if err != nil {
		p := joined
		if i := strings.IndexByte(p, '#'); i >= 0 {
			p = p[:i]
		}
		if i := strings.IndexByte(p, '?'); i >= 0 {
			seg.rawQuery = p[i+1:]
			p = p[:i]
		}
		seg.urlPath = p
		finishSegmentPathMeta(seg)
		return
	}
	seg.host = strings.ToLower(u.Host)
	seg.urlPath = u.Path
	seg.rawQuery = u.RawQuery
	finishSegmentPathMeta(seg)
}

func finishSegmentPathMeta(seg *adSegment) {
	p := seg.urlPath
	if p == "" {
		p = "/"
	}
	seg.dir = path.Dir(p)
	seg.file = path.Base(p)
	seg.hasStrongAdDir = dirHasStrongAdToken(seg.dir)
}

func dirHasStrongAdToken(dir string) bool {
	if dir == "" || dir == "/" || dir == "." {
		return false
	}
	start := 0
	for i := 0; i <= len(dir); i++ {
		if i == len(dir) || dir[i] == '/' {
			if i > start && isStrongAdDirToken(dir[start:i]) {
				return true
			}
			start = i + 1
		}
	}
	return false
}

func normalizePathTemplate(p string) string {
	hasDigit := false
	for i := 0; i < len(p); i++ {
		if p[i] >= '0' && p[i] <= '9' {
			hasDigit = true
			break
		}
	}
	if !hasDigit {
		return p
	}
	var b strings.Builder
	b.Grow(len(p))
	inDigit := false
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch >= '0' && ch <= '9' {
			if !inDigit {
				b.WriteByte('#')
				inDigit = true
			}
			continue
		}
		inDigit = false
		b.WriteByte(ch)
	}
	return b.String()
}

func buildAdBlocks(segs []adSegment) []adBlock {
	var blocks []adBlock
	i := 0
	for i < len(segs) {
		if segs[i].cueOutBefore {
			start := i
			cueHasDur := segs[i].cueOutHasDur
			cueDur := segs[i].cueOutDur
			discont := segs[i].discontBefore
			var dur time.Duration
			allAd := true
			anyAd := false
			for i < len(segs) {
				dur += segs[i].dur
				if segs[i].hasStrongAdDir {
					anyAd = true
				} else {
					allAd = false
				}
				closed := segs[i].cueInAfter
				i++
				if closed {
					break
				}
			}
			blocks = append(blocks, adBlock{
				index:         len(blocks),
				startSeg:      start,
				endSeg:        i,
				dur:           dur,
				isCue:         true,
				cueHasDur:     cueHasDur,
				cueDur:        cueDur,
				discontBefore: discont,
				allStrongAd:   allAd,
				anyStrongAd:   anyAd,
				repeatKey:     buildRepeatKey(segs[start:i]),
			})
			continue
		}
		start := i
		discont := segs[i].discontBefore
		var dur time.Duration
		allAd := true
		anyAd := false
		for i < len(segs) {
			if i > start && (segs[i].discontBefore || segs[i].cueOutBefore) {
				break
			}
			dur += segs[i].dur
			if segs[i].hasStrongAdDir {
				anyAd = true
			} else {
				allAd = false
			}
			i++
		}
		blocks = append(blocks, adBlock{
			index:         len(blocks),
			startSeg:      start,
			endSeg:        i,
			dur:           dur,
			discontBefore: discont,
			allStrongAd:   allAd,
			anyStrongAd:   anyAd,
			repeatKey:     buildRepeatKey(segs[start:i]),
		})
	}
	return blocks
}

func buildRepeatKey(segs []adSegment) string {
	if len(segs) < adRepeatMinSegments {
		return ""
	}
	var b strings.Builder
	var digits [20]byte
	b.Grow(len(segs) * 48)
	for i := range segs {
		s := &segs[i]
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(s.host)
		b.WriteByte(0)
		b.WriteString(s.urlPath)
		b.WriteByte(0)
		b.Write(strconv.AppendInt(digits[:0], int64(s.dur), 10))
	}
	return b.String()
}

// isPeriodicDiscontinuity detects >= 4 consecutive DISCONTINUITY-separated
// equal-segment-count blocks (allowing a shorter trailing tail).
func isPeriodicDiscontinuity(blocks []adBlock) bool {
	if len(blocks) < adPeriodicMinRuns {
		return false
	}
	runLen := 1
	prevCount := blocks[0].endSeg - blocks[0].startSeg
	for i := 1; i < len(blocks); i++ {
		count := blocks[i].endSeg - blocks[i].startSeg
		if blocks[i].discontBefore && count == prevCount && count > 0 {
			runLen++
			if runLen >= adPeriodicMinRuns {
				return true
			}
			continue
		}
		prevCount = count
		runLen = 1
	}
	return false
}

// isUniformMultiCDN detects >= 2 hosts each carrying >= 20% of segments and
// alternating on the same normalized path template.
func isUniformMultiCDN(segs []adSegment) bool {
	total := len(segs)
	if total < adMultiCDNMinSwitches+1 {
		return false
	}
	hostCounts := make(map[string]int, 4)
	for i := range segs {
		if segs[i].host != "" {
			hostCounts[segs[i].host]++
		}
	}
	if len(hostCounts) < 2 {
		return false
	}
	majorHosts := make(map[string]struct{}, len(hostCounts))
	for h, cnt := range hostCounts {
		if cnt*adMultiCDNMinDen >= total*adMultiCDNMinNum {
			majorHosts[h] = struct{}{}
		}
	}
	if len(majorHosts) < 2 {
		return false
	}
	type tplState struct {
		lastHost string
		hosts    map[string]struct{}
		switches int
	}
	byTpl := make(map[string]*tplState, 4)
	for i := range segs {
		h := segs[i].host
		if _, ok := majorHosts[h]; !ok {
			continue
		}
		tpl := normalizePathTemplate(segs[i].urlPath)
		st := byTpl[tpl]
		if st == nil {
			st = &tplState{
				lastHost: h,
				hosts:    map[string]struct{}{h: {}},
			}
			byTpl[tpl] = st
			continue
		}
		st.hosts[h] = struct{}{}
		if h != st.lastHost {
			st.switches++
			st.lastHost = h
		}
	}
	for _, st := range byTpl {
		if len(st.hosts) >= 2 && st.switches >= adMultiCDNMinSwitches {
			return true
		}
	}
	return false
}

func queryDeterminesIdentity(segs []adSegment) bool {
	hasQuery := false
	for i := range segs {
		if segs[i].rawQuery != "" {
			hasQuery = true
			break
		}
	}
	if !hasQuery {
		return false
	}
	type hpKey struct {
		host string
		path string
	}
	seen := make(map[hpKey]string, len(segs))
	for i := range segs {
		k := hpKey{host: segs[i].host, path: segs[i].urlPath}
		if prevQ, exists := seen[k]; exists {
			if prevQ != segs[i].rawQuery {
				return true
			}
		} else {
			seen[k] = segs[i].rawQuery
		}
	}
	return false
}

func countRepeatBlocks(blocks []adBlock) map[string]int {
	var counts map[string]int
	for i := range blocks {
		k := blocks[i].repeatKey
		if k == "" {
			continue
		}
		if counts == nil {
			counts = make(map[string]int)
		}
		counts[k]++
	}
	return counts
}

func buildExactRepeatKey(segs []adSegment) string {
	var b strings.Builder
	for i, s := range segs {
		if i > 0 {
			b.WriteByte('\n')
		}
		// All entries share a playlist base. Keep the scheme, escaping and
		// query intact instead of comparing decoded path components.
		b.WriteString(s.rawURI)
		b.WriteByte(0)
		b.WriteString(strconv.FormatInt(int64(s.dur), 10))
	}
	return b.String()
}

// findStrongRepeatedAdBlocks marks short, multi-segment, DISCONTINUITY-bounded
// blocks whose exact URLs (including query parameters) and durations repeat at
// least 3 times across head, interior, and tail separated by long main gaps.
func findStrongRepeatedAdBlocks(blocks []adBlock, segs []adSegment, totalDur time.Duration) []bool {
	if len(blocks) < adStrongRepeatMinBlocks || totalDur <= 0 {
		return nil
	}
	groups := make(map[string][]int)
	for i, b := range blocks {
		if b.isCue {
			continue
		}
		if b.endSeg-b.startSeg < adStrongRepeatMinSegs {
			continue
		}
		if b.dur < adStrongRepeatMinDur || b.dur > adStrongRepeatMaxDur {
			continue
		}
		if i > 0 && !b.discontBefore {
			continue
		}
		if i+1 < len(blocks) && !blocks[i+1].discontBefore {
			continue
		}
		key := buildExactRepeatKey(segs[b.startSeg:b.endSeg])
		groups[key] = append(groups[key], i)
	}
	var mask []bool
	for _, idxs := range groups {
		if len(idxs) < adStrongRepeatMinCount {
			continue
		}
		var groupDur time.Duration
		for _, bi := range idxs {
			groupDur += blocks[bi].dur
		}
		if groupDur*adStrongRepeatMaxTotalDen > totalDur*adStrongRepeatMaxTotalNum {
			continue
		}
		blockDur := blocks[idxs[0]].dur
		minGap := max(adStrongRepeatMinGapDur, blockDur*adStrongRepeatMinGapRatio)
		gapsOK := true
		for k := 1; k < len(idxs); k++ {
			prevIdx, idx := idxs[k-1], idxs[k]
			gap := segs[blocks[idx].startSeg].start - segs[blocks[prevIdx].endSeg-1].end
			if idx <= prevIdx+1 || gap < minGap {
				gapsOK = false
				break
			}
		}
		if !gapsOK {
			continue
		}
		firstStart := segs[blocks[idxs[0]].startSeg].start
		if firstStart > adStrongRepeatEdgeMaxDur || firstStart*adStrongRepeatEdgeMaxDen > totalDur {
			continue
		}
		lastEnd := segs[blocks[idxs[len(idxs)-1]].endSeg-1].end
		tailGap := totalDur - lastEnd
		if tailGap > adStrongRepeatEdgeMaxDur || tailGap*adStrongRepeatEdgeMaxDen > totalDur {
			continue
		}
		hasInterior := false
		for k := 1; k < len(idxs)-1; k++ {
			b := blocks[idxs[k]]
			st := segs[b.startSeg].start
			ed := segs[b.endSeg-1].end
			if st*adStrongRepeatMidDen >= totalDur*adStrongRepeatMidMinNum &&
				ed*adStrongRepeatMidDen <= totalDur*adStrongRepeatMidMaxNum {
				hasInterior = true
				break
			}
		}
		if !hasInterior {
			continue
		}
		if mask == nil {
			mask = make([]bool, len(blocks))
		}
		for _, bi := range idxs {
			mask[bi] = true
		}
	}
	return mask
}

func scoreAdBlock(i int, blocks []adBlock, segs []adSegment, repeatCounts map[string]int, queryIdent, strongRepeat bool) (int, []string, bool) {
	b := blocks[i]
	if b.isCue {
		return adScoreCue, []string{AdReasonExplicitCue}, true
	}
	if strongRepeat {
		return adScoreStrongRepeat, []string{AdReasonStrongRepeat}, true
	}

	var (
		pathScore    int
		pathReason   string
		hasStrongAd  bool
		durScore     int
		durReason    string
		repeatScore  int
		seqScore     int
		hasSeqBridge bool
	)

	if !queryIdent {
		if b.allStrongAd && strongAdRefsClean(i, blocks) {
			pathScore = adScoreStrongPath
			pathReason = AdReasonStrongPath
			hasStrongAd = true
		} else if i > 0 && i+1 < len(blocks) && isDirDeviation(blocks[i-1], b, blocks[i+1], segs) {
			pathScore = adScoreDirDeviation
			pathReason = AdReasonDirDeviation
		}

		if i > 0 && i+1 < len(blocks) && isSeqBridge(blocks[i-1], b, blocks[i+1], segs) {
			seqScore = adScoreSeqBridge
			hasSeqBridge = true
		}

		if b.repeatKey != "" && repeatCounts[b.repeatKey] >= 2 {
			repeatScore = adScoreRepeat
		}
	}

	if i > 0 && i+1 < len(blocks) && isShortBetween(blocks[i-1], b, blocks[i+1]) {
		durScore = adScoreShortBetween
		durReason = AdReasonShortBetween
	} else if i == 0 && len(blocks) >= 2 && isIntroShort(b, blocks[1]) {
		durScore = adScoreIntroShort
		durReason = AdReasonIntroShort
	}

	totalScore := pathScore + durScore + repeatScore + seqScore
	groups := 0
	var reasons []string
	if pathScore > 0 {
		groups++
		reasons = append(reasons, pathReason)
	}
	if seqScore > 0 {
		groups++
		reasons = append(reasons, AdReasonSeqBridge)
	}
	if repeatScore > 0 {
		groups++
		reasons = append(reasons, AdReasonRepeat)
	}
	if durScore > 0 {
		groups++
		reasons = append(reasons, durReason)
	}

	if totalScore >= adScoreThreshold && groups >= 2 && (hasStrongAd || hasSeqBridge) {
		return totalScore, reasons, true
	}
	return totalScore, reasons, false
}

func strongAdRefsClean(i int, blocks []adBlock) bool {
	found := false
	for l := i - 1; l >= 0; l-- {
		if blocks[l].allStrongAd {
			continue
		}
		if blocks[l].anyStrongAd {
			return false
		}
		found = true
		break
	}
	for r := i + 1; r < len(blocks); r++ {
		if blocks[r].allStrongAd {
			continue
		}
		if blocks[r].anyStrongAd {
			return false
		}
		found = true
		break
	}
	return found
}

func isDirDeviation(prev, cand, next adBlock, segs []adSegment) bool {
	p0 := segs[prev.startSeg]
	refHost, refDir := p0.host, p0.dir
	for idx := prev.startSeg + 1; idx < prev.endSeg; idx++ {
		if segs[idx].host != refHost || segs[idx].dir != refDir {
			return false
		}
	}
	for idx := next.startSeg; idx < next.endSeg; idx++ {
		if segs[idx].host != refHost || segs[idx].dir != refDir {
			return false
		}
	}
	for idx := cand.startSeg; idx < cand.endSeg; idx++ {
		if segs[idx].dir == refDir {
			return false
		}
	}
	return true
}

func extractTrailingSeq(file string) seqParts {
	end := -1
	for i := len(file) - 1; i >= 0; i-- {
		if file[i] >= '0' && file[i] <= '9' {
			end = i + 1
			break
		}
	}
	if end < 0 {
		return seqParts{}
	}
	start := end - 1
	for start > 0 && file[start-1] >= '0' && file[start-1] <= '9' {
		start--
	}
	n, err := strconv.ParseInt(file[start:end], 10, 64)
	if err != nil {
		return seqParts{}
	}
	return seqParts{
		prefix: file[:start],
		num:    n,
		suffix: file[end:],
		ok:     true,
	}
}

func isSeqBridge(prev, cand, next adBlock, segs []adSegment) bool {
	pLast := segs[prev.endSeg-1]
	nFirst := segs[next.startSeg]
	ps := extractTrailingSeq(pLast.file)
	ns := extractTrailingSeq(nFirst.file)
	if !ps.ok || !ns.ok || ps.prefix != ns.prefix || ps.suffix != ns.suffix {
		return false
	}
	if ps.num == math.MaxInt64 || ns.num != ps.num+1 {
		return false
	}
	for idx := cand.startSeg; idx < cand.endSeg; idx++ {
		cs := extractTrailingSeq(segs[idx].file)
		if cs.ok && cs.prefix == ps.prefix && cs.suffix == ps.suffix {
			if segs[idx].dir == pLast.dir || cs.num == ps.num || cs.num == ns.num {
				return false
			}
		}
	}
	return true
}

func isShortBetween(prev, cand, next adBlock) bool {
	return cand.dur > 0 &&
		cand.dur <= adSandwichMaxCandDur &&
		prev.dur >= adSandwichMinRefDur &&
		next.dur >= adSandwichMinRefDur &&
		prev.dur >= cand.dur*adSandwichMinRefRatio &&
		next.dur >= cand.dur*adSandwichMinRefRatio
}

func isIntroShort(first, second adBlock) bool {
	return first.dur > 0 && first.dur <= adIntroMaxCandDur && second.dur >= adIntroMinNextDur
}

func mergeAdCandidates(cands []adCandidate) ([]RemovedRange, [][2]int) {
	if len(cands) == 0 {
		return nil, nil
	}
	ranges := make([]RemovedRange, 0, len(cands))
	spans := make([][2]int, 0, len(cands))
	for _, c := range cands {
		if n := len(ranges); n > 0 && c.startSeg <= spans[n-1][1] {
			if c.end > ranges[n-1].End {
				ranges[n-1].End = c.end
			}
			if c.endSeg > spans[n-1][1] {
				spans[n-1][1] = c.endSeg
			}
			if c.score > ranges[n-1].Score {
				ranges[n-1].Score = c.score
			}
			ranges[n-1].Reasons = mergeUniqueReasons(ranges[n-1].Reasons, c.reasons)
			continue
		}
		ranges = append(ranges, RemovedRange{
			Start:   c.start,
			End:     c.end,
			Score:   c.score,
			Reasons: mergeUniqueReasons(nil, c.reasons),
		})
		spans = append(spans, [2]int{c.startSeg, c.endSeg})
	}
	return ranges, spans
}

func rebuildPlaylist(parsed parsedPlaylist, keptMask []bool) (out string, seamCount int, expectedMediaSeq, expectedDiscontSeq int64, hasExpectedDiscontSeq bool, errCode string) {
	firstKept := -1
	lastKept := -1
	for i, kept := range keptMask {
		if kept {
			if firstKept < 0 {
				firstKept = i
			}
			lastKept = i
		}
	}
	if firstKept < 0 {
		return "", 0, 0, 0, false, BypassNoContent
	}

	prefixRemoved := firstKept > 0
	suffixRemoved := lastKept < len(keptMask)-1

	expectedMediaSeq = parsed.mediaSeq
	if prefixRemoved {
		if parsed.mediaSeq > math.MaxInt64-int64(firstKept) {
			return "", 0, 0, 0, false, BypassSequenceUnreliable
		}
		expectedMediaSeq = parsed.mediaSeq + int64(firstKept)
	}

	droppedDisconts := int64(0)
	if prefixRemoved {
		for i := 0; i <= firstKept; i++ {
			droppedDisconts += int64(len(parsed.segments[i].boundaryDiscont))
		}
	} else {
		droppedDisconts = int64(len(parsed.segments[0].boundaryDiscont))
	}
	expectedDiscontSeq = parsed.discontSeq
	hasExpectedDiscontSeq = parsed.hasDiscontSeq
	if droppedDisconts > 0 {
		if parsed.discontSeq > math.MaxInt64-droppedDisconts {
			return "", 0, 0, 0, false, BypassSequenceUnreliable
		}
		expectedDiscontSeq = parsed.discontSeq + droppedDisconts
		hasExpectedDiscontSeq = true
	}

	var b strings.Builder
	b.Grow(len(parsed.lines) * 32)
	writeLine := func(s string) {
		b.WriteString(s)
		b.WriteByte('\n')
	}

	wroteMediaSeq := false
	wroteDiscontSeq := false
	seqInsertAfter := -1
	for _, ht := range parsed.headerTags {
		if ht.kind == adTagTargetDur {
			seqInsertAfter = ht.lineIdx
		}
	}
	for _, lineIdx := range parsed.headerLines {
		raw := strings.TrimSpace(parsed.lines[lineIdx].text)
		tag, _ := splitTag(raw)
		upper := strings.ToUpper(tag)
		switch upper {
		case "#EXT-X-MEDIA-SEQUENCE":
			writeLine("#EXT-X-MEDIA-SEQUENCE:" + strconv.FormatInt(expectedMediaSeq, 10))
			wroteMediaSeq = true
		case "#EXT-X-DISCONTINUITY-SEQUENCE":
			writeLine("#EXT-X-DISCONTINUITY-SEQUENCE:" + strconv.FormatInt(expectedDiscontSeq, 10))
			wroteDiscontSeq = true
		default:
			writeLine(parsed.lines[lineIdx].text)
			if lineIdx == seqInsertAfter {
				if prefixRemoved && !parsed.hasMediaSeq && !wroteMediaSeq && expectedMediaSeq > 0 {
					writeLine("#EXT-X-MEDIA-SEQUENCE:" + strconv.FormatInt(expectedMediaSeq, 10))
					wroteMediaSeq = true
				}
				if hasExpectedDiscontSeq && !parsed.hasDiscontSeq && !wroteDiscontSeq && droppedDisconts > 0 {
					writeLine("#EXT-X-DISCONTINUITY-SEQUENCE:" + strconv.FormatInt(expectedDiscontSeq, 10))
					wroteDiscontSeq = true
				}
			}
		}
	}
	if prefixRemoved && !parsed.hasMediaSeq && !wroteMediaSeq && expectedMediaSeq > 0 {
		writeLine("#EXT-X-MEDIA-SEQUENCE:" + strconv.FormatInt(expectedMediaSeq, 10))
	}
	if hasExpectedDiscontSeq && !parsed.hasDiscontSeq && !wroteDiscontSeq && droppedDisconts > 0 {
		writeLine("#EXT-X-DISCONTINUITY-SEQUENCE:" + strconv.FormatInt(expectedDiscontSeq, 10))
	}

	prevKept := -1
	for i := range parsed.segments {
		if !keptMask[i] {
			continue
		}
		seg := parsed.segments[i]
		if prevKept < 0 {
			for _, li := range seg.prefixTags {
				t := strings.TrimSpace(parsed.lines[li].text)
				if prefixRemoved {
					if !isCueTagLine(t) && !isControlTag(t) {
						writeLine(parsed.lines[li].text)
					}
				} else if !isCueTagLine(t) {
					writeLine(parsed.lines[li].text)
				}
			}
		} else if i == prevKept+1 {
			for _, li := range seg.boundaryDiscont {
				writeLine(parsed.lines[li].text)
			}
			for _, li := range seg.prefixTags {
				t := strings.TrimSpace(parsed.lines[li].text)
				if !isCueTagLine(t) {
					writeLine(parsed.lines[li].text)
				}
			}
		} else {
			writeLine("#EXT-X-DISCONTINUITY")
			seamCount++
			for _, li := range seg.prefixTags {
				t := strings.TrimSpace(parsed.lines[li].text)
				if !isCueTagLine(t) && !isControlTag(t) {
					writeLine(parsed.lines[li].text)
				}
			}
		}
		writeLine(parsed.lines[seg.extinfLine].text)
		writeLine(parsed.lines[seg.uriLine].text)
		prevKept = i
	}

	if !suffixRemoved {
		for _, li := range parsed.trailingLines {
			t := strings.TrimSpace(parsed.lines[li].text)
			if !isCueTagLine(t) && !isKeyTagLine(t) {
				writeLine(parsed.lines[li].text)
			}
		}
	}
	writeLine("#EXT-X-ENDLIST")
	return strings.TrimSuffix(b.String(), "\n"), seamCount, expectedMediaSeq, expectedDiscontSeq, hasExpectedDiscontSeq, ""
}

func isKeyTagLine(trimmed string) bool {
	if !isControlTag(trimmed) {
		return false
	}
	tag, _ := splitTag(trimmed)
	return strings.EqualFold(tag, "#EXT-X-KEY")
}

func isCueTagLine(trimmed string) bool {
	if !isControlTag(trimmed) {
		return false
	}
	tag, _ := splitTag(trimmed)
	switch strings.ToUpper(tag) {
	case "#EXT-X-CUE-OUT", "#EXT-X-CUE-OUT-CONT", "#EXT-X-CUE-IN":
		return true
	default:
		return false
	}
}

func verifyRewrittenPlaylist(
	out, baseURL string,
	orig parsedPlaylist,
	keptMask []bool,
	totalRemoved time.Duration,
	seamCount int,
	expectedMediaSeq, expectedDiscontSeq int64,
	hasExpectedDiscontSeq bool,
) bool {
	check := parseHLSForAdFilter(out, baseURL, false)
	defer recycleAdSegments(check.segments)
	if check.bypassReason != "" || !check.hasEndlist {
		return false
	}
	if check.hasCueTags {
		return false
	}
	if orig.hasTargetDur && !check.hasTargetDur {
		return false
	}
	if check.mediaSeq != expectedMediaSeq {
		return false
	}
	if hasExpectedDiscontSeq && (!check.hasDiscontSeq || check.discontSeq != expectedDiscontSeq) {
		return false
	}
	if check.trailingDisconts > 0 || check.trailingKeyTags > 0 {
		return false
	}
	if check.totalDuration+totalRemoved != orig.totalDuration {
		return false
	}

	keptIdx := 0
	prevOrig := -1
	actualSeams := 0
	for i := range orig.segments {
		if !keptMask[i] {
			continue
		}
		if keptIdx >= len(check.segments) {
			return false
		}
		os := orig.segments[i]
		cs := check.segments[keptIdx]
		if cs.rawURI != os.rawURI || cs.dur != os.dur {
			return false
		}
		if keptIdx == 0 && len(cs.boundaryDiscont) > 0 {
			return false
		}
		if keptIdx == 0 && i > 0 && cs.hasKeyNonePrefix {
			return false
		}
		if prevOrig >= 0 && i > prevOrig+1 {
			if len(cs.boundaryDiscont) != 1 || cs.hasKeyNonePrefix {
				return false
			}
			actualSeams++
		}
		prevOrig = i
		keptIdx++
	}
	return keptIdx == len(check.segments) && actualSeams == seamCount
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
