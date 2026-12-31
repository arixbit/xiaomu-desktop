package hlsad

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const header = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n"
const disc = "#EXT-X-DISCONTINUITY\n"
const endTag = "#EXT-X-ENDLIST\n"

func seq(pre string, i, n int) string {
	var b strings.Builder
	makeSegLines(&b, pre, i, n, 10)
	return b.String()
}
func cue(n int, body string) string {
	return fmt.Sprintf("#EXT-X-CUE-OUT:%d\n%s#EXT-X-CUE-IN\n", n, body)
}
func cdn(i, n int) string {
	var b strings.Builder
	for k := i; k < i+n; k++ {
		makeSegLines(&b, fmt.Sprintf("https://c%d.example.com/show/ep", k%2), k, 1, 10)
	}
	return b.String()
}
func TestFilterVOD(t *testing.T) {
	main := func(i, n int) string { return seq("show/ep", i, n) }
	a, z := main(1, 20), main(21, 20)
	spot := seq("insert/spot", 1, 2)
	id := seq("pack/ident", 1, 2)
	cont := main(21, 2)
	tail := main(23, 20)
	periodic := main(1, 5) + disc + main(6, 5) + disc + main(11, 5) + disc + main(16, 5)
	marked := a + cue(20, spot) + z
	periodicInsert := main(1, 5) + disc + cue(50, seq("insert/spot", 1, 5)) + disc + main(6, 5) + disc + main(11, 5)
	after := main(21, 15)
	run := func(name, body string, cut ...int) {
		t.Run(name, func(t *testing.T) {
			raw := header + body + endTag
			out, plan := filterVOD(raw, "https://example.com/path/media")
			if len(plan.Cuts) != len(cut)/2 {
				t.Fatalf("cuts=%v want %v", plan.Cuts, cut)
			}
			if len(cut) == 0 && out != raw {
				t.Fatal("bypass changed original")
			}
			want := fixtureURIs(raw)
			for j := len(cut) - 2; j >= 0; j -= 2 {
				r := plan.Cuts[j/2]
				if r.Start != time.Duration(cut[j])*time.Second || r.End != time.Duration(cut[j+1])*time.Second {
					t.Error("wrong cut")
				}
				want = slices.Delete(want, cut[j]/10, cut[j+1]/10)
			}
			if !slices.Equal(fixtureURIs(out), want) {
				t.Fatal("retained sequence differs")
			}
		})
	}
	run("opening_ads", seq("ads/intro", 1, 2)+disc+a)
	run("opening_show", seq("show/intro", 1, 2)+disc+a)
	run("opening_no_boundary", seq("ads/intro", 1, 2)+a)
	run("marked_ident", id+disc+a+disc+cue(20, id)+disc+z+disc+id)
	run("marked_ident_rotating", id+disc+a+disc+cue(20, seq("https://cdn.example.com/path/pack/ident", 1, 2))+disc+z)
	run("id_repeated", id+disc+a+disc+id+disc+z+disc+id)
	run("id_repeated_no_bridge", id+disc+a+disc+id+disc+seq("partB/part", 1, 20)+disc+id)
	run("id_twice_bridge", id+disc+a+disc+id+disc+z)
	run("cue_real_content", a+cue(20, cont)+tail)
	run("cue_real_content_discs", a+disc+cue(20, cont)+disc+tail)
	run("codec_change", a+disc+cont+disc+tail)
	run("cue_mismatch", a+cue(16, spot)+z)
	run("periodic", periodic)
	run("rotating", cdn(1, 40))
	run("periodic_marked_insert", periodicInsert, 50, 100)
	run("periodic_elsewhere_insert", periodic+disc+main(21, 20)+cue(20, spot)+main(41, 20), 400, 420)
	run("rotating_marked_insert", cdn(1, 20)+cue(20, spot)+cdn(21, 20), 200, 220)
	run("periodic_cue_splits_block", main(1, 5)+disc+main(6, 1)+cue(20, main(7, 2))+main(9, 2)+disc+main(11, 5)+disc+main(16, 5))
	run("cdn_continuous_cue", cdn(1, 20)+cue(20, cdn(21, 2))+cdn(23, 20))
	run("rotating_structural_insert", cdn(1, 20)+disc+spot+disc+cdn(21, 20), 200, 220)
	run("marked_mid", marked, 200, 220)
	run("head_same_numbers", cue(20, spot)+main(3, 20))
	run("tail_same_numbers", a+cue(20, seq("other/clip", 21, 2)))
	run("marked_open", cue(20, spot)+a, 0, 20)
	run("marked_end", a+cue(20, spot), 200, 220)
	run("structure_mid", a+disc+spot+disc+after, 200, 220)
	pod := seq("slot/pod", 1, 3)
	run("duplicate_break_before_last_repeat", a+disc+pod+disc+z+disc+disc+pod, 200, 230, 430, 460)
	run("duplicate_break_without_insert", a+disc+disc+z)
	run("malformed_second_break", a+disc+pod+disc+z+disc+"#EXT-X-DISCONTINUITY:\n"+pod)
	run("breaks_separated_by_key", a+disc+pod+disc+z+disc+"#EXT-X-KEY:METHOD=NONE\n"+disc+pod)
	run("gap_not_bridged", a+disc+spot+disc+tail)
	run("ads_path_no_bridge", a+disc+seq("ads/spot", 1, 2)+disc+tail)

	// One accidental pair at either seam must not veto all exact copies.
	piece := func(name string) string { return "#EXTINF:10.0,\n" + name + ".ts\n" }
	repeat := piece("slot/pine5") + piece("slot/ash") + piece("slot/elm8")
	left := piece("show/cedar") + piece("show/maple4")
	right := piece("show/oak9") + piece("show/birch")
	run("repeat_isolated_right", a+disc+repeat+disc+right+z+disc+repeat, 200, 230, 450, 480)
	run("repeat_isolated_left", a+left+disc+repeat+disc+z+disc+repeat, 220, 250, 450, 480)
	run("repeat_both_isolated", repeat+disc+a+left+disc+repeat+disc+right+z+disc+repeat, 0, 30, 250, 280, 500, 530)

	// A single genuine continuation protects the entire group, even if
	// the other seam has an isolated pair or the directory changes.
	run("repeat_numbered_right", a+left+disc+repeat+disc+seq("show/part", 9, 2)+z+disc+repeat)
	run("repeat_numbered_left", a+seq("other/part", 3, 2)+disc+repeat+disc+right+z+disc+repeat)
	run("repeat_same_stem", a+disc+repeat+disc+piece("show/elm9")+piece("show/birch")+z+disc+repeat)
	run("repeat_same_dir", a+disc+repeat+disc+piece("slot/oak9")+piece("slot/birch")+z+disc+repeat)
	run("repeat_no_break", a+disc+repeat+right+z+disc+repeat)
	run("repeat_no_neighbour", repeat+disc+a+disc+repeat+disc+piece("show/oak9"))
	run("repeat_numbered_last_copy", repeat+disc+right+a+disc+repeat+disc+seq("show/part", 9, 2)+z)
	run("repeat_isolated_by_breaks", a+disc+repeat+disc+piece("show/oak9")+disc+piece("show/birch")+z+disc+repeat)
	letters := piece("slot/pine") + piece("slot/ash") + piece("slot/elm_a")
	run("repeat_letter_sequence", a+disc+letters+disc+piece("show/oak_b")+piece("show/birch")+z+disc+letters)
}

func makeSegLines(b *strings.Builder, prefix string, start, count, dur int) {
	for i := start; i < start+count; i++ {
		fmt.Fprintf(b, "#EXTINF:%d.0,\n%s%03d.ts\n", dur, prefix, i)
	}
}
func fixtureURIs(body string) (out []string) {
	for _, l := range strings.Split(body, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return
}

func markedVODFixture() string {
	return header + seq("show/main", 1, 20) + cue(20, seq("insert/spot", 1, 2)) + seq("show/main", 21, 20) + endTag
}

func TestVODVersion(t *testing.T) {
	for _, version := range []string{"", "#EXT-X-VERSION:2\n"} {
		raw := strings.Replace(markedVODFixture(), "#EXT-X-VERSION:3\n", version, 1)
		if out, p := filterVOD(raw, "https://example.com/v"); len(p.Cuts) != 0 || out != raw {
			t.Errorf("accepted fractional EXTINF with %q", version)
		}
		if _, p := filterVOD(strings.ReplaceAll(raw, "10.0,", "10,"), "https://example.com/v"); len(p.Cuts) != 1 {
			t.Errorf("lost integer EXTINF with %q", version)
		}
	}
}

func TestAdBypass(t *testing.T) {
	body := seq("show/ep", 1, 20) + cue(20, seq("insert/spot", 1, 2)) + seq("show/ep", 21, 20)
	for _, tag := range []string{"#EXT-X-MAP:URI=\"init.mp4\"", "#EXT-X-BYTERANGE:10@0", "#EXT-X-PLAYLIST-TYPE:EVENT", "#EXT-X-CUE-IN", "#EXT-X-STREAM-INF:BANDWIDTH=1", "#EXTINF:NaN,", "#EXT-X-ENDLIST"} {
		raw := header + tag + "\n" + body + endTag
		if out, _ := filterVOD(raw, "https://example.com/v"); out != raw {
			t.Errorf("accepted %q", tag)
		}
	}
	for _, tag := range []string{"#EXT-X-DATERANGE:ID=\"x\"", "#EXT-X-UNKNOWN", "ppvod-ad-injected v1"} {
		raw := header + tag + "\n" + body + endTag
		out, p := filterVOD(raw, "https://example.com/v")
		if len(p.Cuts) != 1 || strings.Contains(out, "insert/spot") {
			t.Errorf("metadata %q blocked the cue", tag)
		}
	}
	raw := header + "#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n" + body + endTag
	out, p := filterVOD(raw, "https://example.com/v")
	if len(p.Cuts) != 1 || strings.Contains(out, "insert/spot") || !strings.Contains(out, "#EXT-X-KEY:METHOD=AES-128,URI=\"key\"") {
		t.Fatalf("key not preserved %+v\n%s", p, out)
	}
	for _, attr := range []string{"AUDIO=\"a\",BANDWIDTH=1", "BANDWIDTH=1,BANDWIDTH=2", "BANDWIDTH=0", "SUBTITLES=\"s\"", "BANDWIDTH=1\na\n#EXT-X-STREAM-INF:BANDWIDTH=2"} {
		if singleVariant("#EXTM3U\n#EXT-X-STREAM-INF:"+attr+"\nv\n", "https://example.com/") != "" {
			t.Error(attr)
		}
	}
}

func TestVODKeyState(t *testing.T) {
	const base = "https://example.com/list"
	const aes = "#EXT-X-KEY:METHOD=AES-128,URI=\"key,IV=test\""
	const alt = "#EXT-X-KEY:METHOD=AES-128,URI=\"other\",KEYFORMAT=\"vendor\""
	const clear = "#EXT-X-KEY:METHOD=NONE\n"
	const fixed = aes + ",IV=0x000000000000000000000000000000aa\n"
	left, right := seq("show/ep", 1, 20), seq("show/ep", 21, 20)
	spot := seq("slot/clip", 1, 2)
	head := strings.Replace(header, "VERSION:3", "VERSION:5", 1) + "#EXT-X-MEDIA-SEQUENCE:8\n"
	filter := func(body string) string {
		t.Helper()
		out, p := filterVOD(head+body+endTag, base)
		if len(p.Cuts) != 1 || strings.Contains(out, "slot/clip") {
			t.Fatalf("missing cut %+v", p)
		}
		return out
	}
	out := filter(aes + "\n" + alt + "\n" + left + cue(20, spot) + right)
	if !strings.Contains(out, aes+"\n"+alt+"\n"+left) {
		t.Error("lost original key formats before cut")
	}
	for i := range 20 {
		iv := fmt.Sprintf(",IV=0x%032x\n", 30+i)
		if !strings.Contains(out, aes+iv+alt+iv+seq("show/ep", 21+i, 1)) {
			t.Fatalf("missing original IV or key format at segment %d", 21+i)
		}
	}
	for _, tc := range []struct{ name, body, want string }{
		{"only_ad", left + cue(20, fixed+spot) + clear + right, left + disc + right},
		{"clear_during_ad", fixed + left + cue(20, clear+spot) + right, fixed + left + disc + clear + right},
		{"key_during_ad", left + cue(20, fixed+spot) + right, left + disc + fixed + right},
		{"fixed_iv", fixed + left + cue(20, spot) + right, fixed + left + disc + right},
		{"duplicate_break_before_key", left + disc + disc + fixed + right + cue(20, spot), left + disc + fixed + right},
		{"rotate", fixed + left + cue(20, clear+spot) + aes + "\n" + right, disc + aes + ",IV=0x0000000000000000000000000000001e\n" + seq("show/ep", 21, 1)},
	} {
		if !strings.Contains(filter(tc.body), tc.want) {
			t.Errorf("%s: wrong key on retained segments", tc.name)
		}
	}
	pod := seq("slot/pod", 1, 3)
	out, p := filterVOD(head+disc+pod+disc+pod+disc+aes+"\n"+left+right+endTag, base)
	if len(p.Cuts) != 2 || !strings.Contains(out, "#EXT-X-MEDIA-SEQUENCE:14\n#EXT-X-DISCONTINUITY-SEQUENCE:3\n"+aes+"\n"+left) {
		t.Errorf("adjacent opening cuts changed sequence or IV: %+v", p)
	}
}

func TestVODKeyEdges(t *testing.T) {
	const base = "https://example.com/list"
	const aes = "#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n"
	const none = "#EXT-X-KEY:METHOD=NONE\n"
	left, right := seq("show/ep", 1, 20), seq("show/ep", 21, 20)
	spot := seq("slot/ad", 1, 2)
	for _, version := range []string{"", "#EXT-X-VERSION:1\n"} {
		raw := "#EXTM3U\n" + version + "#EXT-X-TARGETDURATION:10\n" + aes + left + cue(20, spot) + right + endTag
		out, p := filterVOD(strings.ReplaceAll(raw, "10.0,", "10,"), base)
		if len(p.Cuts) != 1 || strings.Count(out, "#EXT-X-VERSION:") != 1 || !strings.Contains(out, "#EXT-X-VERSION:2\n") || !strings.Contains(out, "IV=0x00000000000000000000000000000016\n") {
			t.Errorf("implicit IV on legacy playlist %q", version)
		}
	}
	for _, tag := range []string{
		"#EXT-X-KEY:METHOD=AES-128\n",
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"key\"\n",
		"#EXT-X-KEY:METHOD=AES-128,URI=\"a\",URI=\"b\"\n",
	} {
		raw := header + tag + left + cue(20, spot) + right + endTag
		if out, p := filterVOD(raw, base); out != raw || len(p.Cuts) != 0 {
			t.Error("rewrote an ambiguous key or unknown implicit IV")
		}
	}
	raw := header + left + cue(20, aes+spot) + none + right + endTag
	if out, p := filterVOD(raw, base); len(p.Cuts) != 1 || strings.Contains(out, "#EXT-X-KEY") {
		t.Error("ad key applied to a clear segment")
	}
	raw = header + aes + left + cue(20, "#EXT-X-KEY:METHOD=NONE,URI=\"unused\"\n"+spot) + right + endTag
	if out, p := filterVOD(raw, base); len(p.Cuts) != 1 || !strings.Contains(out, disc+none+right) || strings.Contains(out, "unused") {
		t.Error("METHOD=NONE was retained as a key")
	}
}

func TestAdTimeline(t *testing.T) {
	raw := header + cue(20, seq("insert/a", 1, 2)) + disc + seq("show/ep", 1, 20) + cue(20, seq("insert/b", 1, 2)) + seq("show/ep", 21, 20) + cue(20, seq("insert/c", 1, 2)) + endTag
	out, p := filterVOD(strings.Replace(raw, header, header+"#EXT-X-MEDIA-SEQUENCE:8\n", 1), "https://example.com/v")
	if len(p.Cuts) != 3 || p.Original != 460*time.Second || p.Playable != 400*time.Second || !strings.Contains(out, "#EXT-X-MEDIA-SEQUENCE:10\n") || strings.Count(out, disc) != 1 {
		t.Fatalf("bad reconstruction %+v\n%s", p, out)
	}
	for _, v := range [][3]time.Duration{{0, 0, 20}, {10, 0, 20}, {219, 199, 219}, {220, 200, 240}, {230, 200, 240}, {241, 201, 241}, {451, 400, 460}} {
		play := p.ToPlayback(v[0] * time.Second)
		if play != v[1]*time.Second || p.ToOriginal(play) != v[2]*time.Second {
			t.Errorf("bad mapping %v", v)
		}
	}
}

func TestIndependentInsertVariants(t *testing.T) {
	main := seq("show/ep", 1, 20)
	next := seq("show/ep", 21, 20)
	for _, tc := range []struct {
		name, body      string
		start, duration time.Duration
	}{
		{"adjacent", main + cue(10, seq("slot/ad", 1, 1)) + cue(10, seq("slot/ad", 2, 1)) + next, 200, 20},
		{"short_tail", seq("show/ep", 1, 9) + cue(10, seq("slot/ad", 1, 1)), 90, 10},
		{"separate_clips", main + disc + "#EXTINF:10,\nclip/spot_a.ts\n#EXTINF:10,\nclip/spot_b.ts\n" + disc + next, 200, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, p := filterVOD(header+tc.body+endTag, "https://example.com/list")
			if len(p.Cuts) != 1 || p.Cuts[0].Start != tc.start*time.Second || p.Cuts[0].End != (tc.start+tc.duration)*time.Second {
				t.Fatalf("plan %+v", p)
			}
		})
	}
}

func TestLegacyVariant(t *testing.T) {
	const base = "https://example.com/a"
	for _, id := range []string{"0", "1", "x", "-1", "1.2", "1,PROGRAM-ID=2"} {
		raw := "#EXTM3U\n#EXT-X-STREAM-INF:PROGRAM-ID=" + id + ",BANDWIDTH=500000,RESOLUTION=720x576\nmain.m3u8\n"
		if (singleVariant(raw, base) != "") != (id == "0" || id == "1") {
			t.Errorf("program id %s", id)
		}
	}
}

func TestSingleVariantTrailingBlankLines(t *testing.T) {
	const base = "https://example.com/path/master.m3u8"
	const head = "#EXTM3U\n#EXT-X-STREAM-INF:PROGRAM-ID=1,BANDWIDTH=500000\n"
	const child = "main.m3u8?quality=1"
	for _, raw := range []string{head + child + "\n\n", strings.ReplaceAll(head+child+"\n\n\n", "\n", "\r\n")} {
		if got := singleVariant(raw, base); got != "https://example.com/path/"+child {
			t.Errorf("trailing blank lines in %q: got %q", raw, got)
		}
	}
	for _, tail := range []string{"", child + " ", child + "\n#EXT-X-STREAM-INF:BANDWIDTH=900000\nother.m3u8"} {
		if singleVariant(head+tail+"\n\n", base) != "" {
			t.Errorf("accepted invalid or multiple variants with tail %q", tail)
		}
	}
}

func TestRepeatedSplices(t *testing.T) {
	var b strings.Builder
	for i := range 6 {
		fmt.Fprintf(&b, "#EXTINF:2.94,\nslot/file.ts?id=%d\n", i)
	}
	ad := disc + "#EXT-X-KEY:METHOD=NONE\n" + b.String()
	main := func(n int) string { return disc + seq("show/ep", n, 75) }
	for _, lead := range []string{"#EXTINF:5.68,\nlead.ts\n", seq("show/ep", 0, 75)} {
		raw := header + lead + ad + main(75) + ad + main(150) + ad + endTag
		out, p := filterVOD(raw, "https://example.com/a")
		if len(p.Cuts) != 3 || p.Original-p.Playable != 52920*time.Millisecond || strings.Contains(out, "slot/") || strings.Count(out, disc) != 2 {
			t.Errorf("repeat plan %+v", p)
		}
		for _, bad := range []string{
			strings.Replace(raw, "2.94", "2.95", 1),
			strings.ReplaceAll(raw, "file.ts?id=", "file.ts#"),
		} {
			if out, _ := filterVOD(bad, "https://example.com/a"); out != bad {
				t.Error("unsafe repeat")
			}
		}
		// A shared suffix is not an independent copy of the full insert.
		changed := strings.Replace(raw, "file.ts?id=1", "file.ts?id=10", 1)
		out, p = filterVOD(changed, "https://example.com/a")
		if len(p.Cuts) != 0 || out != changed {
			t.Errorf("removed partial copies %+v", p)
		}
		two := header + lead + ad + main(75) + strings.Replace(ad, "file.ts?id=1", "file.ts?id=10", 1) + main(150) + endTag
		if out, p := filterVOD(two, "https://example.com/a"); out != two || len(p.Cuts) != 0 {
			t.Errorf("removed shared tail of two distinct runs %+v", p)
		}
		for _, body := range []string{
			strings.ReplaceAll(raw, "slot/", "show/"),
			strings.Replace(raw, main(75), disc+seq("show/ep", 75, 3), 1),
			strings.Replace(raw, "METHOD=NONE", "METHOD=AES-128,URI=\"key\"", 1),
			strings.Replace(raw, "METHOD=NONE", "METHOD=NONE,URI=\"bad\"", 1),
		} {
			out, p := filterVOD(body, "https://example.com/a")
			if len(p.Cuts) != 3 || strings.Contains(out, "file.ts?id=") {
				t.Errorf("repeat still required the old layout %+v", p)
			}
		}
		aes := strings.Replace(raw, "METHOD=NONE", "METHOD=AES-128,URI=\"key\"", 1)
		if out, _ := filterVOD(aes, "https://example.com/a"); !strings.Contains(out, "#EXT-X-KEY:METHOD=AES-128,URI=\"key\"") {
			t.Error("encrypted programme lost its key")
		}
	}
}

func TestDifferentSplices(t *testing.T) {
	var id int
	block := func(values ...string) string {
		var b strings.Builder
		b.WriteString(disc)
		for _, value := range values {
			id++
			fmt.Fprintf(&b, "#EXTINF:%s,\nstream.ts?id=%d\n", value, id)
		}
		return b.String()
	}
	programme := func(count int, last string) string {
		v := make([]string, count)
		for i := range v {
			v[i] = "4.04"
			if i%2 == 0 {
				v[i] = "3.96"
			}
		}
		v[count-1] = last
		return block(v...)
	}
	a, b, c := programme(89, "3.8"), programme(330, "5.28"), programme(268, "5.44")
	first := block("4.866667", "3.333333", "5.6", "2.866667", "2.966667")
	second := block("6.033333", "3.333333", "5.766667", "2.233333")
	raw := header + a + first + b + second + c + endTag
	out, p := filterVOD(raw, "https://example.com/x")
	if len(p.Cuts) != 2 || len(fixtureURIs(out)) != 687 || p.Cuts[0].Start != 355800*time.Millisecond || p.Cuts[1].Start != 1696673334*time.Microsecond || p.Playable != 2750440*time.Millisecond {
		t.Errorf("different splices %+v", p)
	}
	dup := header + a + first + b + first + c + endTag
	if out, p := filterVOD(dup, "https://example.com/x"); len(p.Cuts) != 2 || sharesURI(out, first) {
		t.Errorf("two identical spots %+v", p)
	}
	short := programme(4, "3.8")
	gap := header + a + first + b + short + second + c + endTag
	if out, p := filterVOD(gap, "https://example.com/x"); len(p.Cuts) != 1 || sharesURI(out, first) || !sharesURI(out, second) || !sharesURI(out, short) {
		t.Errorf("short neighbour %+v", p)
	}
	one := header + a + first + b + endTag
	if out, p := filterVOD(one, "https://example.com/x"); len(p.Cuts) != 1 || sharesURI(out, first) {
		t.Errorf("single evidenced spot %+v", p)
	}
	mid := block("4.04", "5.08", "4.04", "3.28")
	mixed := header + a + first + b + mid + c + endTag
	if out, p := filterVOD(mixed, "https://example.com/x"); len(p.Cuts) != 1 || sharesURI(out, first) || !sharesURI(out, mid) {
		t.Errorf("extra break rejected the evidenced spot %+v", p)
	}
	broken := header + strings.Replace(a+first+b+second+c, "4.866667", "4.91", 1) + endTag
	if out, p := filterVOD(broken, "https://example.com/x"); len(p.Cuts) != 1 || !sharesURI(out, first) || sharesURI(out, second) {
		t.Errorf("off-grid spot %+v", p)
	}
}

func sharesURI(body, part string) bool {
	have := map[string]bool{}
	for _, u := range fixtureURIs(body) {
		have[u] = true
	}
	for _, u := range fixtureURIs(part) {
		if have[u] {
			return true
		}
	}
	return false
}

func TestRepeatedPods(t *testing.T) {
	var pod strings.Builder
	makeSegLines(&pod, "show/ad", 1, 6, 3)
	raw := header + pod.String() + seq("show/ep", 1, 20) + pod.String() + seq("show/ep", 21, 20) + endTag
	out, p := filterVOD(raw, "https://example.com/a")
	if len(p.Cuts) != 2 || sharesURI(out, pod.String()) || len(fixtureURIs(out)) != 40 {
		t.Fatalf("two copies without a break %+v kept %d", p, len(fixtureURIs(out)))
	}
	over := strings.Replace(header, "TARGETDURATION:10", "TARGETDURATION:2", 1) + pod.String() + seq("show/ep", 1, 30) + pod.String() + seq("show/ep", 31, 30) + "#EXT-X-DISCONTINUITY\n" + endTag
	if _, p := filterVOD(over, "https://example.com/a"); len(p.Cuts) != 2 {
		t.Fatalf("long EXTINF or trailing break blocked repeats %+v", p)
	}
	tagged := header + "ppvod-ad-injected v1\n" + pod.String() + seq("show/ep", 1, 20) + pod.String() + seq("show/ep", 21, 20) + endTag
	if out, p := filterVOD(tagged, "https://example.com/a"); len(p.Cuts) != 2 || strings.Contains(out, "ppvod") {
		t.Fatalf("unknown tag became a signal %+v", p)
	}
	var many strings.Builder
	many.WriteString(header)
	many.WriteString(seq("show/ep", 1, 20))
	for range 13 {
		many.WriteString(disc)
		many.WriteString(pod.String())
	}
	many.WriteString(endTag)
	full := many.String()
	if out, _ := filterVOD(full, "https://example.com/a"); out != full {
		t.Fatal("thirteen copies exceeded the cap and were still cut")
	}
	var wide strings.Builder
	makeSegLines(&wide, "show/ad", 1, 6, 10)
	tooLong := header + seq("show/ep", 1, 20) + wide.String() + seq("show/ep", 21, 20) + wide.String() + seq("show/ep", 41, 20) + endTag
	if out, _ := filterVOD(tooLong, "https://example.com/a"); out != tooLong {
		t.Fatal("sixty-second repeat removed")
	}
}

func TestKeepProgrammeRuns(t *testing.T) {
	main := func(i, n int) string { return seq("show/ep", i, n) }
	var wide strings.Builder
	makeSegLines(&wide, "slot/clip", 1, 41, 1)
	programme := func(start int) string {
		return strings.ReplaceAll(main(start, 50), "10.0,", "4.04,")
	}
	short := strings.ReplaceAll(main(101, 4), "10.0,", "3.333333,")
	for _, tc := range []struct{ name, body string }{
		{"recap", main(1, 40) + seq("recap/pre", 1, 2) + main(21, 4) + main(41, 20)},
		{"right_continuous", programme(1) + disc + short + disc + programme(105)},
		{"opening_continuous", disc + short + disc + programme(105)},
		{"dir_change", programme(51) + disc + strings.ReplaceAll(short, "show/", "other/") + disc + programme(200)},
		{"transition", programme(1) + disc + strings.ReplaceAll(seq("slot/pad", 1, 4), "10.0,", "4,") + disc + programme(51)},
		{"old_alternation", main(1, 20) + disc + wide.String() + disc + main(21, 20) + disc + wide.String() + disc + main(41, 20) + disc + wide.String()},
	} {
		raw := header + tc.body + endTag
		if out, p := filterVOD(raw, "https://example.com/list"); out != raw || len(p.Cuts) != 0 {
			t.Errorf("%s: removed programme %+v", tc.name, p)
		}
	}
}

func TestMixedAdRules(t *testing.T) {
	const base = "https://example.com/list"
	a, b := seq("show/ep", 1, 20), seq("show/ep", 21, 20)
	c, d := seq("show/ep", 41, 20), seq("show/ep", 61, 20)
	two, marked := seq("insert/spot", 1, 2), seq("marked/clip", 1, 2)
	pod := strings.ReplaceAll(seq("slot/pod", 1, 3), "10.0,", "2,")
	left := strings.ReplaceAll(seq("film/ep", 1, 50), "10.0,", "4.04,")
	right := strings.ReplaceAll(seq("film/ep", 51, 50), "10.0,", "4.04,")
	grid := strings.ReplaceAll(seq("insert/grid", 1, 4), "10.0,", "3.333333,")
	// Grid-only candidates still require the original numbering guard.
	guardedGrid := strings.Replace(grid, "insert/grid003.ts", "insert/elm.ts", 1)
	guardedRight := strings.NewReplacer("film/ep051.ts", "film/oak005.ts", "film/ep052.ts", "film/ash.ts").Replace(right)
	pad := strings.ReplaceAll(seq("transition/card", 1, 4), "10.0,", "4,")
	for _, tc := range []struct {
		name, body, kept string
		count            int
	}{
		{"all", a + disc + two + disc + b + cue(20, marked) + c + pod + d + pod + disc + left + disc + grid + disc + right, a + b + c + d + left + right, 5},
		{"two_grid", a + disc + two + disc + b + disc + left + disc + grid + disc + right, a + b + left + right, 2},
		{"opening", grid + disc + left, left, 1},
		{"closing", left + disc + grid, left, 1},
		{"no_boundary", grid + left, grid + left, 0},
		{"grid_isolated_numbers", left + disc + guardedGrid + disc + guardedRight, left + guardedGrid + guardedRight, 0},
		{"weak_after_strong", grid + disc + left + disc + pad + disc + right, left + pad + right, 1},
		{"reused_spot_uri", left + disc + grid + disc + right + disc + seq("insert/grid", 2, 1), left + grid + right + seq("insert/grid", 2, 1), 0},
	} {
		out, p := filterVOD(header+tc.body+endTag, base)
		if len(p.Cuts) != tc.count || !slices.Equal(fixtureURIs(out), fixtureURIs(tc.kept)) {
			t.Errorf("%s: incorrect retained sequence %+v", tc.name, p)
		}
		for i, cut := range p.Cuts {
			if i > 0 && cut.Start < p.Cuts[i-1].End || p.ToPlayback(cut.Start) != cut.At || p.ToOriginal(cut.At) != cut.End {
				t.Errorf("%s: inconsistent seam %+v", tc.name, cut)
			}
		}
	}
}

func TestRepeatGroupLimits(t *testing.T) {
	const base = "https://example.com/list"
	pod := strings.ReplaceAll(seq("slot/ad", 1, 3), "10.0,", "2,")
	main := seq("show/ep", 1, 100)
	large := strings.ReplaceAll(seq("other/ad", 1, 4), "10.0,", "8,")
	thirty := seq("other/ad", 1, 3)
	var over, programme strings.Builder
	for i := range 10 {
		part := seq("main/part", 20*i+1, 20)
		over.WriteString(part + large)
		programme.WriteString(part)
	}
	for _, tc := range []struct {
		name, body, kept string
		count            int
	}{
		{"adjacent", strings.Repeat(pod, 3) + main, main, 3},
		{"adjacent_breaks", strings.Repeat(disc+pod, 3) + disc + main, main, 3},
		{"twelve", strings.Repeat(pod, 12) + main, main, 12},
		{"thirteen", strings.Repeat(pod, 13) + main, "", 0},
		{"cap_and_safe", over.String() + pod + main + pod, over.String() + main, 2},
		{"cap_and_bridge", over.String() + main + disc + seq("insert/two", 1, 2) + disc + seq("show/ep", 101, 20), over.String() + main + seq("show/ep", 101, 20), 1},
		{"exactly_300", strings.ReplaceAll(over.String(), large, thirty), programme.String(), 10},
		{"over_300", over.String(), "", 0},
		{"exactly_90", pod + seq("main/ep", 1, 9) + pod, seq("main/ep", 1, 9), 2},
		{"below_90", pod + seq("main/ep", 1, 8) + pod, "", 0},
		{"exactly_75_percent", thirty + seq("main/ep", 1, 18) + thirty, seq("main/ep", 1, 18), 2},
		{"below_75_percent", thirty + seq("main/ep", 1, 17) + thirty, "", 0},
		{"reuse_elsewhere", pod + main + pod + seq("slot/ad", 1, 1), "", 0},
	} {
		raw := header + tc.body + endTag
		out, p := filterVOD(raw, base)
		if len(p.Cuts) != tc.count || tc.count == 0 && out != raw || tc.count > 0 && !slices.Equal(fixtureURIs(out), fixtureURIs(tc.kept)) {
			t.Errorf("%s: unexpected repeat plan %+v", tc.name, p)
		}
	}
}

func TestVODBoundaries(t *testing.T) {
	const base = "https://example.com/list"
	body := seq("show/ep", 1, 20) + cue(20, seq("other/ad", 1, 2)) + seq("show/ep", 21, 20)
	for _, tag := range []string{"#EXT-X-SESSION-DATA:DATA-ID=\"com.example.test\",VALUE=\"x\"", "#EXT-X-MEDIA:TYPE=AUDIO", "#EXT-X-SESSION-KEY:METHOD=AES-128,URI=\"key\"", "#EXT-X-MAP:URI=\"init\"", "#EXT-X-BYTERANGE:8@1", "#EXTINF:8,"} {
		raw := header + strings.Replace(body, "show/ep001.ts", tag+"\nshow/ep001.ts", 1) + endTag
		if out, p := filterVOD(raw, base); out != raw || len(p.Cuts) != 0 {
			t.Errorf("unsafe rewrite with %s", tag)
		}
	}
	for _, sample := range []string{
		strings.Replace(body, "show/ep001.ts", "#EXT-X-UNRECOGNIZED\nshow/ep001.ts", 1),
		strings.Replace(body, "10.0,", "12.0,", 1),
		body + disc, body + "#EXT-X-CUE-OUT:20\n", body + "#EXT-X-CUE-OUT\n",
	} {
		out, p := filterVOD(header+sample+endTag, base)
		if len(p.Cuts) != 1 || !slices.Equal(fixtureURIs(out), fixtureURIs(seq("show/ep", 1, 40))) {
			t.Errorf("lost cue or programme %+v", p)
		}
	}
}

func TestSpotRuns(t *testing.T) {
	programme := func(start, count int) string {
		var b strings.Builder
		for i := start; i < start+count; i++ {
			d := "4.04"
			if i%2 == 1 {
				d = "3.96"
			}
			fmt.Fprintf(&b, "#EXTINF:%s,\nshow/ep%03d.ts\n", d, i)
		}
		return b.String()
	}
	spot := func(name string, durs ...string) string {
		var b strings.Builder
		b.WriteString(disc)
		for i, d := range durs {
			fmt.Fprintf(&b, "#EXTINF:%s,\n%s%02d.ts\n", d, name, i)
		}
		return b.String()
	}
	ad := []string{"4.866667", "3.333333", "5.6", "2.866667"}
	left, right := programme(1, 89), programme(200, 89)
	var bridge strings.Builder
	bridge.WriteString(disc)
	for i, d := range []string{"3.333333", "3.333333", "3.333333", "3.333333"} {
		fmt.Fprintf(&bridge, "#EXTINF:%s,\nshow/ep%03d.ts\n", d, 90+i)
	}
	raw := header + left + bridge.String() + disc + right + endTag
	if out, _ := filterVOD(raw, "https://example.com/x"); out != raw {
		t.Fatal("numbering continued across the break")
	}
	whole := spot("insert/pad", "4.000", "4.000", "4.000", "4.000")
	raw = header + left + whole + disc + right + endTag
	if out, _ := filterVOD(raw, "https://example.com/x"); out != raw {
		t.Fatal("whole-second bumper removed")
	}
	a := spot("slot/a", ad...)
	b := spot("slot/b", "6.033333", "3.333333", "5.766667", "2.233333")
	raw = header + left + a + disc + programme(300, 50) + disc + programme(350, 50) + b + disc + right + endTag
	out, p := filterVOD(raw, "https://example.com/x")
	if len(p.Cuts) != 2 || sharesURI(out, a) || sharesURI(out, b) {
		t.Fatalf("extra programme break blocked both spots %+v", p)
	}
}
