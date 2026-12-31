// Package hlsad recognizes and removes independently inserted HLS VOD
// segments. It does not fetch media, read site names, or inspect picture
// text. Callers that cannot apply the rewritten playlist must play the
// original bytes.
package hlsad

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/urljoin"
)

// AdCut is a half-open interval on the original clock. At is its seam
// on the playable clock, including any preceding cuts.
type AdCut struct {
	Start, End, At time.Duration
	Kind           string // cue, repeat, pair, or grid; empty when unused
}
type AdPlan struct {
	Original, Playable time.Duration
	Cuts               []AdCut
}

func (p AdPlan) ToPlayback(t time.Duration) time.Duration {
	if len(p.Cuts) == 0 {
		return t
	}
	t = max(0, min(t, p.Original))
	var removed time.Duration
	for _, c := range p.Cuts {
		if t < c.Start {
			break
		}
		if t < c.End {
			return c.At
		}
		removed += c.End - c.Start
	}
	return t - removed
}

func (p AdPlan) ToOriginal(t time.Duration) time.Duration {
	if len(p.Cuts) == 0 {
		return t
	}
	t = max(0, min(t, p.Playable))
	result := t
	for _, c := range p.Cuts {
		if t < c.At {
			break
		}
		result += c.End - c.Start
	}
	return result
}

var (
	variantAttr = regexp.MustCompile(`^([A-Z-]+)=("[a-zA-Z0-9., -]+"|[0-9]+(?:[.x][0-9]+)?)(,|$)`)
	keyAttr     = regexp.MustCompile(`^([A-Z0-9-]+)=("[^"]*"|[^",\s]+)(,|$)`)
	seqFile     = regexp.MustCompile(`^(.*?)([0-9]+)(\.[a-zA-Z0-9]+)$`)
	clipFile    = regexp.MustCompile(`^(.*[_-])([a-z])(\.[a-zA-Z0-9]+)$`)
	seconds     = regexp.MustCompile(`^[0-9]+(?:\.[0-9]{1,9})?$`)
)

func playlist(ct, pth string) bool {
	lct := strings.ToLower(ct)
	lp := strings.ToLower(pth)
	return strings.Contains(lct, "mpegurl") || strings.Contains(lct, "m3u8") || strings.HasSuffix(lp, ".m3u8")
}

func mediaURI(base, raw string) *url.URL {
	if raw == "" || strings.ContainsAny(raw, " \t\r#{}\\") {
		return nil
	}
	u, err := url.Parse(urljoin.Join(base, raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	return u
}

// Only one ordinary muxed variant. Unknown attributes may reference
// additional renditions, keys or a different child selection policy.
func singleVariant(body, base string) string {
	if len(body) > 64<<10 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(body, "\r\n", "\n"), "\n"), "\n")
	if len(lines) < 3 || lines[0] != "#EXTM3U" {
		return ""
	}
	seen := map[string]bool{}
	for _, l := range lines[1 : len(lines)-2] {
		if l == "" {
			continue
		}
		key, v, _ := strings.Cut(l, ":")
		if seen[key] || !(l == "#EXT-X-INDEPENDENT-SEGMENTS" || key == "#EXT-X-VERSION" && positiveInt(v)) {
			return ""
		}
		seen[key] = true
	}
	attrs, ok := strings.CutPrefix(lines[len(lines)-2], "#EXT-X-STREAM-INF:")
	if !ok || strings.HasSuffix(attrs, ",") {
		return ""
	}
	for attrs != "" {
		m := variantAttr.FindStringSubmatch(attrs)
		if m == nil || seen[m[1]] {
			return ""
		}
		seen[m[1]] = true
		switch m[1] {
		case "PROGRAM-ID":
			if _, err := strconv.ParseUint(m[2], 10, 64); err != nil {
				return ""
			}
		case "BANDWIDTH", "AVERAGE-BANDWIDTH":
			if !positiveInt(m[2]) {
				return ""
			}
		case "RESOLUTION":
			w, h, _ := strings.Cut(m[2], "x")
			if !positiveInt(w) || !positiveInt(h) {
				return ""
			}
		case "FRAME-RATE":
			if parseSeconds(m[2]) <= 0 {
				return ""
			}
		case "CODECS":
			if !strings.HasPrefix(m[2], "\"") {
				return ""
			}
		default:
			return ""
		}
		attrs = attrs[len(m[0]):]
	}
	u := mediaURI(base, lines[len(lines)-1])
	if !seen["BANDWIDTH"] || u == nil || u.String() == base {
		return ""
	}
	return u.String()
}

func positiveInt(s string) bool {
	n, err := strconv.ParseUint(s, 10, 63)
	return err == nil && n > 0
}

func parseSeconds(s string) time.Duration {
	if !seconds.MatchString(s) {
		return 0
	}
	d, err := time.ParseDuration(s + "s")
	if err != nil {
		return 0
	}
	return d
}

const opaqueNumber = -1000
const maxVODBytes = 2 << 20

// Each KEYFORMAT stays active until replaced. Retained segments may share
// the same snapshot, so never change a previously published slice.
type vodKey struct {
	line, format, implicitMethod string
}

func updateKeys(keys []vodKey, line, attrs string) ([]vodKey, bool) {
	values := make(map[string]string)
	for attrs != "" {
		match := keyAttr.FindStringSubmatch(attrs)
		if match == nil || values[match[1]] != "" {
			return nil, false
		}
		values[match[1]] = match[2]
		attrs = attrs[len(match[0]):]
	}
	method := values["METHOD"]
	if method == "NONE" {
		return nil, true
	}
	if method == "" || len(values["URI"]) < 3 || values["URI"][0] != '"' || strings.ContainsAny(values["URI"], "{}") {
		return nil, false
	}
	key := vodKey{line: line, format: values["KEYFORMAT"]}
	if key.format == "" {
		key.format = "\"identity\""
	}
	if values["IV"] == "" {
		key.implicitMethod = method
	}
	for i := range keys {
		if keys[i].format == key.format {
			keys = slices.Clone(keys)
			keys[i] = key
			return keys, true
		}
	}
	return append(keys[:len(keys):len(keys)], key), true
}

type vodSegment struct {
	uri, inf, stem, dir string
	keys                []vodKey
	seq                 uint64
	number              int64
	start, duration     time.Duration
	disc                bool
}
type interval struct {
	lo, hi int
	kind   string
}
type vodList struct {
	header            []string
	segments          []vodSegment
	cues              []interval
	total             time.Duration
	mediaSeq, discSeq uint64
}

// Parse the subset we can reconstruct. A key line stays with the segments
// it covers. One long EXTINF, a dangling discontinuity before ENDLIST, or
// an unknown tag does not reject the list. Init maps, byte ranges and
// extra renditions still bypass the filter because the rewrite would drop
// bytes the player needs.
func parseVOD(body, base string) *vodList {
	if len(body) > maxVODBytes || !strings.HasPrefix(body, "#EXTM3U") {
		return nil
	}
	v := &vodList{}
	seen := map[string]bool{}
	var seg vodSegment
	var keys []vodKey
	keyBudget := maxVODBytes
	var target, cueDuration time.Duration
	version := uint64(1) // An absent compatibility version means version 1.
	cueIndex := -1
	ended := false
	var previous string
	for l := range strings.SplitSeq(body, "\n") {
		l = strings.TrimSuffix(l, "\r")
		if l == "" {
			continue
		}
		if ended || strings.TrimSpace(l) != l {
			return nil
		}
		// Adjacent bare discontinuities describe a single boundary.
		if l == "#EXT-X-DISCONTINUITY" && previous == l {
			continue
		}
		previous = l
		n := len(v.segments)
		if seg.inf != "" && !strings.HasPrefix(l, "#") {
			u := mediaURI(base, l)
			if u == nil || n >= 20000 || playlist("", u.Path) {
				return nil
			}
			// Opaque names can prove exact repeats, never sequence continuity.
			name := path.Base(u.Path)
			seg.dir = path.Dir(u.Path)
			seg.number, seg.stem = opaqueNumber, name
			if file := seqFile.FindStringSubmatch(name); file != nil {
				if num, err := strconv.ParseInt(file[2], 10, 53); err == nil {
					seg.number, seg.stem = num, file[1]+file[3]
				}
			} else if file := clipFile.FindStringSubmatch(name); file != nil {
				seg.number, seg.stem = int64(file[2][0])-128, file[1]+file[3]
			}
			seg.start, seg.uri, seg.keys = v.total, l, keys
			seg.seq = v.mediaSeq + uint64(n)
			v.segments = append(v.segments, seg)
			v.total += seg.duration
			seg = vodSegment{}
			continue
		}
		key, val, colon := strings.Cut(l, ":")
		switch key {
		case "#EXTINF":
			if seg.inf != "" {
				return nil
			}
			d, _, comma := strings.Cut(val, ",")
			if version < 3 && strings.Contains(d, ".") {
				return nil
			}
			seg.duration = parseSeconds(d)
			// A provider duration above TARGETDURATION is still a segment.
			// Rejecting the list here dropped every later repeated insert.
			if !comma || seg.duration <= 0 || v.total+seg.duration < v.total || strings.Contains(l, "URI=") || target == 0 {
				return nil
			}
			seg.inf = l
		case "#EXT-X-KEY":
			// Bound the total number of shared key references copied even
			// on malformed inputs with thousands of different KEYFORMATs.
			keyBudget -= len(keys)
			if keyBudget < 0 {
				return nil
			}
			var ok bool
			keys, ok = updateKeys(keys, l, val)
			if !ok {
				return nil
			}
		case "#EXT-X-DISCONTINUITY":
			if colon || seg.disc {
				return nil
			}
			seg.disc = true
		case "#EXT-X-CUE-OUT":
			if cueIndex >= 0 {
				return nil
			}
			cueDuration = parseSeconds(strings.TrimPrefix(val, "DURATION="))
			cueIndex = n
		case "#EXT-X-CUE-IN":
			if colon || cueIndex < 0 || cueIndex == n || v.total-v.segments[cueIndex].start != cueDuration {
				return nil
			}
			if last := len(v.cues) - 1; last >= 0 && v.cues[last].hi == cueIndex {
				v.cues[last].hi = n
			} else {
				v.cues = append(v.cues, interval{lo: cueIndex, hi: n, kind: "cue"})
			}
			cueIndex = -1
		case "#EXT-X-ENDLIST":
			if n == 0 || seg.inf != "" {
				return nil
			}
			// A trailing discontinuity or an unclosed cue is not media.
			seg = vodSegment{}
			cueIndex = -1
			ended = true
		default:
			if blocksMedia(key) {
				return nil
			}
			if !knownHeader(key) {
				continue
			}
			if n != 0 || seg.inf != "" || seg.disc || cueIndex >= 0 || seen[key] {
				return nil
			}
			seen[key] = true
			switch key {
			case "#EXTM3U", "#EXT-X-INDEPENDENT-SEGMENTS":
				if colon {
					return nil
				}
			case "#EXT-X-PLAYLIST-TYPE":
				if val != "VOD" {
					return nil
				}
			case "#EXT-X-VERSION":
				ver, err := strconv.ParseUint(val, 10, 63)
				if err != nil || ver == 0 {
					return nil
				}
				version = ver
			case "#EXT-X-TARGETDURATION":
				sec, err := strconv.ParseUint(val, 10, 16)
				if err != nil || sec == 0 || sec > 3600 {
					return nil
				}
				target = time.Duration(sec) * time.Second
			case "#EXT-X-MEDIA-SEQUENCE", "#EXT-X-DISCONTINUITY-SEQUENCE":
				seq, err := strconv.ParseUint(val, 10, 63)
				if err != nil {
					return nil
				}
				if key == "#EXT-X-MEDIA-SEQUENCE" {
					v.mediaSeq = seq
				} else {
					v.discSeq = seq
				}
				continue
			default:
				continue
			}
			v.header = append(v.header, l)
		}
	}
	if !ended || !seen["#EXTM3U"] || v.header[0] != "#EXTM3U" {
		return nil
	}
	return v
}

func knownHeader(key string) bool {
	switch key {
	case "#EXTM3U", "#EXT-X-INDEPENDENT-SEGMENTS", "#EXT-X-PLAYLIST-TYPE", "#EXT-X-VERSION",
		"#EXT-X-TARGETDURATION", "#EXT-X-MEDIA-SEQUENCE", "#EXT-X-DISCONTINUITY-SEQUENCE":
		return true
	default:
		return false
	}
}

// blocksMedia reports tags whose removal would change which bytes play.
func blocksMedia(key string) bool {
	switch key {
	case "#EXT-X-MAP", "#EXT-X-BYTERANGE", "#EXT-X-STREAM-INF", "#EXT-X-I-FRAME-STREAM-INF",
		"#EXT-X-MEDIA", "#EXT-X-SESSION-KEY", "#EXT-X-SESSION-DATA", "#EXT-X-CONTENT-STEERING",
		"#EXT-X-I-FRAMES-ONLY", "#EXT-X-PART", "#EXT-X-PRELOAD-HINT",
		"#EXT-X-GAP", "#EXT-X-SKIP", "#EXT-X-PART-INF", "#EXT-X-SERVER-CONTROL":
		return true
	default:
		return false
	}
}

func follows(a, b vodSegment) bool {
	return a.dir == b.dir && a.stem == b.stem && a.number+1 == b.number
}

// Check evidence locally. Host rotation and unrelated discontinuities
// elsewhere are immaterial. A marker alone can be an unfilled break.
func (v *vodList) independent(r interval, marked bool) bool {
	s := v.segments
	a, b := r.lo, r.hi
	block := s[a:b]
	duration := block[len(block)-1].start + block[len(block)-1].duration - block[0].start
	if block[0].number == opaqueNumber || duration > 90*time.Second || duration < 3*time.Second || a == 0 && b == len(s) {
		return false
	}
	for i := 1; i < len(block); i++ {
		if block[i].disc || !follows(block[i-1], block[i]) {
			return false
		}
	}
	// At an edge there is only one neighbour. Consecutive numbering
	// across the boundary can be the same programme under another path.
	if a == 0 && s[b-1].number+1 == s[b].number || b == len(s) && s[a-1].number+1 == s[a].number {
		return false
	}
	if a > 0 && b < len(s) && !follows(s[a-1], s[b]) {
		return false
	}
	// A different directory or an encoding switch alone is insufficient.
	left, right := a, b
	for left > 0 && (left == a || !s[left].disc && follows(s[left-1], s[left])) {
		left--
	}
	for right < len(s) && (right == b || !s[right].disc && follows(s[right-1], s[right])) {
		right++
	}
	for _, side := range [][]vodSegment{s[left:a], s[b:right]} {
		if len(side) == 0 {
			continue
		}
		if len(side) < 3 || side[0].number < 0 || side[0].stem == block[0].stem {
			return false
		}
		span := side[len(side)-1].start + side[len(side)-1].duration - side[0].start
		if !marked || a == 0 || b == len(s) {
			minimum := 120 * time.Second
			if marked {
				minimum = 90 * time.Second
			}
			if block[0].dir == side[0].dir || span < minimum || span < duration*3 {
				return false
			}
		}
	}
	return true
}

func filterVOD(body, base string) (string, AdPlan) {
	v := parseVOD(body, base)
	if v == nil {
		return body, AdPlan{}
	}
	s := v.segments
	cuts := v.adCuts()
	if len(cuts) == 0 {
		return body, AdPlan{Original: v.total, Playable: v.total}
	}
	plan := AdPlan{Original: v.total, Playable: v.total}
	var kept []vodSegment
	next := 0
	for _, r := range cuts {
		kept = append(kept, s[next:r.lo]...)
		start := s[r.lo].start
		end := s[r.hi-1].start + s[r.hi-1].duration
		plan.Cuts = append(plan.Cuts, AdCut{Start: start, End: end, At: start - (plan.Original - plan.Playable), Kind: r.kind})
		plan.Playable -= end - start
		if len(kept) > 0 && r.hi < len(s) {
			s[r.hi].disc = true
		}
		next = r.hi
	}
	kept = append(kept, s[next:]...)
	if len(kept) == 0 || !v.withinCaps(cuts) {
		return body, AdPlan{}
	}
	if cuts[0].lo == 0 {
		leading := kept[0].seq - v.mediaSeq
		v.mediaSeq = kept[0].seq
		for _, seg := range s[:leading] {
			if seg.disc {
				v.discSeq++
			}
		}
		// The first surviving discontinuity moves into the sequence header.
		if kept[0].disc {
			v.discSeq++
			kept[0].disc = false
		}
	}
	if !v.restoreIVs(kept) {
		return body, AdPlan{}
	}
	var out strings.Builder
	out.WriteString(strings.Join(v.header, "\n") + "\n")
	fmt.Fprintf(&out, "#EXT-X-MEDIA-SEQUENCE:%d\n", v.mediaSeq)
	if v.discSeq != 0 {
		fmt.Fprintf(&out, "#EXT-X-DISCONTINUITY-SEQUENCE:%d\n", v.discSeq)
	}
	var prevKeys []vodKey
	for _, seg := range kept {
		if seg.disc {
			out.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if !slices.Equal(prevKeys, seg.keys) {
			if len(prevKeys) > 0 && !slices.EqualFunc(prevKeys, seg.keys, func(a, b vodKey) bool { return a.format == b.format }) {
				out.WriteString("#EXT-X-KEY:METHOD=NONE\n")
			}
			for _, key := range seg.keys {
				if out.Len()+len(key.line) > maxVODBytes {
					return body, AdPlan{}
				}
				out.WriteString(key.line + "\n")
			}
			prevKeys = seg.keys
		}
		out.WriteString(seg.inf + "\n" + seg.uri + "\n")
	}
	out.WriteString("#EXT-X-ENDLIST\n")
	check := parseVOD(out.String(), base)
	if check == nil || check.total != plan.Playable || check.mediaSeq != v.mediaSeq || check.discSeq != v.discSeq || !slices.EqualFunc(kept, check.segments, func(a, b vodSegment) bool {
		return a.uri == b.uri && a.duration == b.duration && a.disc == b.disc && slices.Equal(a.keys, b.keys)
	}) {
		return body, AdPlan{}
	}
	return out.String(), plan
}

// An implicit AES-128 IV uses the original media sequence (RFC 8216 §5.2).
// A discontinuity cannot restore that sequence after an interior cut.
func (v *vodList) restoreIVs(kept []vodSegment) bool {
	expanded := 0
	for i := range kept {
		seg := &kept[i]
		if seg.seq == v.mediaSeq+uint64(i) || !slices.ContainsFunc(seg.keys, func(k vodKey) bool { return k.implicitMethod != "" }) {
			continue
		}
		seg.keys = slices.Clone(seg.keys)
		for j, key := range seg.keys {
			if key.implicitMethod == "" {
				continue
			}
			expanded += len(key.line) + len(",IV=0x") + 32
			if key.implicitMethod != "AES-128" || expanded > maxVODBytes {
				return false
			}
			seg.keys[j].line += fmt.Sprintf(",IV=0x%032x", seg.seq)
			seg.keys[j].implicitMethod = ""
		}
	}
	if expanded == 0 {
		return true
	}
	// Explicit IVs require compatibility version 2 or later.
	for i, line := range v.header {
		if val, ok := strings.CutPrefix(line, "#EXT-X-VERSION:"); ok {
			if strings.TrimLeft(val, "0") == "1" {
				v.header[i] = "#EXT-X-VERSION:2"
			}
			return true
		}
	}
	v.header = append(v.header, "#EXT-X-VERSION:2")
	return true
}

// Decide against the original timeline. No rule can borrow evidence from
// another cut or spend part of a repeat group's budget.
func (v *vodList) adCuts() []interval {
	s := v.segments
	type family struct{ dir, stem string }
	type file struct {
		family
		number int64
	}
	pos := make(map[string][]int)
	families := make(map[family]int)
	files := make(map[file]int)
	for i, seg := range s {
		pos[seg.uri] = append(pos[seg.uri], i)
		f := family{seg.dir, seg.stem}
		families[f]++
		if len(v.cues) > 0 {
			files[file{f, seg.number}]++
		}
	}
	// Preserve the conservative cue checks, including aliases on other CDNs.
	for _, r := range v.cues {
		if !v.independent(r, true) {
			return nil
		}
		for _, seg := range s[r.lo:r.hi] {
			if files[file{family{seg.dir, seg.stem}, seg.number}] != 1 {
				return nil
			}
		}
	}
	cuts := slices.Clone(v.cues)
	if len(cuts) > 0 && !v.withinCaps(cuts) {
		return nil
	}
	add := func(group ...interval) {
		if len(group) == 0 || len(cuts)+len(group) > 12 {
			return
		}
		for _, r := range group {
			if overlaps(r, cuts) {
				return
			}
		}
		if next := append(cuts, group...); v.withinCaps(next) {
			cuts = next
		}
	}
	for i, seg := range s {
		starts := pos[seg.uri]
		if starts[0] == i && len(starts) >= 2 && len(starts) <= 12 {
			group := v.repeatGroup(pos, starts)
			for gi := range group {
				group[gi].kind = "repeat"
			}
			add(group...)
		}
	}
	runs := v.discRuns()
	for i, r := range runs {
		// Keep the legacy two-piece bridge. Longer unmarked runs must
		// independently qualify as repeats or cadence changes.
		if r.hi-r.lo == 2 && i > 0 && i+1 < len(runs) {
			first := s[r.lo]
			if families[family{first.dir, first.stem}] == 2 && v.independent(r, false) {
				r.kind = "pair"
				add(r)
			}
			continue
		}
		if !v.spotShape(runs, i) || v.continuesProgramme(r) || !v.gridExclusive(runs, i) {
			continue
		}
		if slices.ContainsFunc(s[r.lo:r.hi], func(seg vodSegment) bool { return len(pos[seg.uri]) != 1 }) {
			continue
		}
		r.kind = "grid"
		add(r)
	}
	slices.SortFunc(cuts, func(a, b interval) int { return a.lo - b.lo })
	return cuts
}

func (v *vodList) numberedSeam(i int) bool {
	s := v.segments
	return i > 0 && i < len(s) && s[i-1].number != opaqueNumber && s[i-1].number+1 == s[i].number
}

// A directory switch cannot turn a continuous sequence into an insert.
// Check both seams, including the only seam of an opening or closing run.
func (v *vodList) continuesProgramme(r interval) bool {
	return v.numberedSeam(r.lo) || v.numberedSeam(r.hi)
}

// Only exact repeats can discount coincidental decimal suffixes. Require a
// break between unrelated names and an unnumbered neighbour on each side.
func (v *vodList) isolatedSuffixes(i int) bool {
	s := v.segments
	if i < 2 || i+1 >= len(s) {
		return false
	}
	a, b := s[i-1], s[i]
	return b.disc && !a.disc && !s[i+1].disc &&
		a.number >= 0 && a.dir != b.dir && a.stem != b.stem &&
		s[i-2].number == opaqueNumber && s[i+1].number == opaqueNumber
}

// Each address must occur at exactly the same offset in every copy and
// nowhere else. Looking at all positions together also separates adjacent
// copies instead of matching overlapping multiples of the same clip.
func (v *vodList) repeatGroup(pos map[string][]int, starts []int) []interval {
	s := v.segments
	first := starts[0]
	n := 0
	const maxPieces = 40
	const maxSpan = 45 * time.Second
	for n <= maxPieces && first+n < len(s) {
		seg := s[first+n]
		positions := pos[seg.uri]
		if len(positions) != len(starts) || positions[0] != first+n {
			break
		}
		aligned := true
		for i, start := range starts {
			if positions[i] != start+n || s[positions[i]].duration != seg.duration {
				aligned = false
				break
			}
		}
		if !aligned {
			break
		}
		n++
	}
	if n < 3 || n > maxPieces {
		return nil
	}
	duration := v.span(interval{lo: first, hi: first + n})
	if duration < 5*time.Second || duration > maxSpan {
		return nil
	}
	group := make([]interval, 0, len(starts))
	// Two otherwise different clips can share a prefix and a suffix.
	// Reject matching fragments separated by a changed URI in the same
	// short run. Always check the immediate neighbours to prevent trimming
	// a longer match to fit the caps, but never inspect an adjacent copy.
	type neighbour struct {
		uri    string
		offset int
	}
	seen := make(map[neighbour]bool)
	for i, start := range starts {
		r := interval{lo: start, hi: start + n}
		for _, edge := range []int{r.lo, r.hi} {
			if v.numberedSeam(edge) && !v.isolatedSuffixes(edge) {
				return nil
			}
		}
		lo, hi := 0, len(s)
		if i > 0 {
			lo = starts[i-1] + n
		}
		if i+1 < len(starts) {
			hi = starts[i+1]
		}
		for _, step := range []int{-1, 1} {
			edge := start
			if step > 0 {
				edge = r.hi - 1
			}
			for d := 1; d <= max(1, maxPieces-n); d++ {
				j := edge + step*d
				if j < lo || j >= hi {
					break
				}
				crossed := s[max(j, j-step)].disc
				if d > 1 && (crossed || v.span(interval{lo: min(j, start), hi: max(j+1, r.hi)}) > maxSpan) {
					break
				}
				if len(pos[s[j].uri]) > 1 {
					k := neighbour{s[j].uri, step * d}
					if seen[k] {
						return nil
					}
					seen[k] = true
				}
				if crossed {
					break
				}
			}
		}
		group = append(group, r)
	}
	return group
}

func overlaps(c interval, cuts []interval) bool {
	for _, o := range cuts {
		if c.lo < o.hi && o.lo < c.hi {
			return true
		}
	}
	return false
}

func (v *vodList) withinCaps(cuts []interval) bool {
	if len(cuts) == 0 || len(cuts) > 12 {
		return false
	}
	var gone time.Duration
	for _, r := range cuts {
		gone += v.span(r)
	}
	return v.total-gone >= 90*time.Second && gone <= v.total/4 && gone <= 5*time.Minute
}

func (v *vodList) span(r interval) time.Duration {
	s := v.segments
	return s[r.hi-1].start + s[r.hi-1].duration - s[r.lo].start
}

func (v *vodList) discRuns() []interval {
	s := v.segments
	if len(s) == 0 {
		return nil
	}
	var runs []interval
	start := 0
	for i := 1; i < len(s); i++ {
		if s[i].disc {
			runs = append(runs, interval{lo: start, hi: i})
			start = i
		}
	}
	return append(runs, interval{lo: start, hi: len(s)})
}

func (v *vodList) spotShape(runs []interval, i int) bool {
	r := runs[i]
	if len(runs) < 2 || r.hi-r.lo < 4 {
		return false
	}
	if d := v.span(r); d < 10*time.Second || d > 30*time.Second {
		return false
	}
	long := func(j int) time.Duration { return v.span(runs[j]) }
	switch {
	case i == 0:
		return long(i+1) >= 180*time.Second
	case i == len(runs)-1:
		return long(i-1) >= 180*time.Second
	default:
		return long(i-1) >= 90*time.Second && long(i+1) >= 90*time.Second && (long(i-1) >= 180*time.Second || long(i+1) >= 180*time.Second)
	}
}

func (v *vodList) gridExclusive(runs []interval, i int) bool {
	s := v.segments
	if !gridRole(s[runs[i].lo:runs[i].hi], true) {
		return false
	}
	for _, j := range []int{i - 1, i + 1} {
		if j < 0 || j >= len(runs) {
			continue
		}
		if !gridRole(s[runs[j].lo:runs[j].hi], false) {
			return false
		}
	}
	return true
}

func gridRole(part []vodSegment, spot bool) bool {
	exclusive := 0
	for _, seg := range part {
		fit25, fit30 := onFrameGrid(seg.duration, 25), onFrameGrid(seg.duration, 30)
		if spot && !fit30 || !spot && !fit25 {
			return false
		}
		if fit25 != fit30 {
			exclusive++
		}
	}
	n := len(part)
	if spot {
		return exclusive*3 >= 2*n
	}
	return exclusive*5 >= n
}

// EXTINF values may be rounded to milliseconds.
func onFrameGrid(d time.Duration, fps int) bool {
	frames := d * time.Duration(fps)
	return (frames - frames.Round(time.Second)).Abs() <= time.Duration(fps)*time.Millisecond
}

// Filter rewrites one complete VOD media playlist. The original text and a
// plan with no cuts are returned when nothing can be removed safely.
func Filter(body, base string) (string, AdPlan) { return filterVOD(body, base) }

// Parseable reports whether body is a VOD media playlist this package can
// reconstruct. Callers play the original when it is false.
func Parseable(body, base string) bool { return parseVOD(body, base) != nil }

// SingleVariant returns the only media-playlist URL of a simple one-variant
// master. An empty result means body is not that exact shape.
func SingleVariant(body, base string) string { return singleVariant(body, base) }
