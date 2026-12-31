package proxy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const testAdBaseURL = "https://vod.example.com/series/ep01/index.m3u8"

func extractURIsFromM3U8(body string) []string {
	var uris []string
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		uris = append(uris, line)
	}
	return uris
}

func v5OpeningCuePlaylist() string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	b.WriteString("#EXT-X-CUE-OUT:20\n#EXTINF:10.0,\ninsert/ad_1.ts\n#EXTINF:10.0,\ninsert/ad_2.ts\n#EXT-X-CUE-IN\n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "#EXTINF:10.0,\nseg_%02d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func TestFilterVODPlaylistV5CueTimeline(t *testing.T) {
	raw := v5OpeningCuePlaylist()
	base := "https://cdn.example.com/vod/index.m3u8"

	off, disabled := FilterVODPlaylist([]byte(raw), base, "pb", AdPolicy{Enabled: false, Version: 3})
	if off != raw || disabled.Status != AdStatusDisabled || disabled.BypassReason != BypassDisabled {
		t.Fatalf("disabled policy changed playback: status=%s", disabled.Status)
	}

	out, plan := FilterVODPlaylist([]byte(raw), base, "pb", AdPolicy{Enabled: true, Version: 3})
	if plan.Status != AdStatusFiltered || len(plan.Removed) != 1 {
		t.Fatalf("plan = %+v\n%s", plan, out)
	}
	if plan.Removed[0].Start != 0 || plan.Removed[0].End != 20*time.Second {
		t.Fatalf("cut = %+v", plan.Removed[0])
	}
	if plan.OrigDuration != 140*time.Second || plan.PlaybackDuration != 120*time.Second {
		t.Fatalf("duration %s -> %s", plan.OrigDuration, plan.PlaybackDuration)
	}
	if got := plan.Timeline.OrigToPlayback(10 * time.Second); got != 0 {
		t.Fatalf("position inside the cut mapped to %s", got)
	}
	if got := plan.Timeline.PlaybackToOrig(0); got != 20*time.Second {
		t.Fatalf("seam mapped back to %s", got)
	}
	if strings.Contains(out, "ad_1.ts") || !strings.Contains(out, "seg_01.ts") {
		t.Fatalf("rewrite mismatch:\n%s", out)
	}
	if plan.SegmentCountOrig != 14 || plan.SegmentCountKept != 12 {
		t.Fatalf("segments %d -> %d", plan.SegmentCountOrig, plan.SegmentCountKept)
	}

	_, anon := FilterVODPlaylist([]byte(raw), base, "pb", AdPolicy{Enabled: true, Version: 1})
	if anon.Status != AdStatusFiltered || len(anon.Removed) != 1 {
		t.Fatalf("empty site id bypassed: %+v", anon)
	}
}

func TestFilterVODPlaylistKeepsOriginalWhenUnsafe(t *testing.T) {
	base := "https://cdn.example.com/vod/index.m3u8"
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "#EXTINF:10.0,\nshow/ep_%02d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	programme := b.String()
	out, plan := FilterVODPlaylist([]byte(programme), base, "pb", AdPolicy{Enabled: true, Version: 1})
	if out != programme || plan.Status != AdStatusNoAds || len(plan.Removed) != 0 {
		t.Fatalf("programme changed: %s %+v", plan.Status, plan.Removed)
	}

	live := "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nlive.ts\n"
	liveOut, livePlan := FilterVODPlaylist([]byte(live), base, "pb", AdPolicy{Enabled: true, Version: 1})
	if liveOut != live || livePlan.Status != AdStatusBypassed || livePlan.BypassReason != BypassLiveOrNoEndlist {
		t.Fatalf("live = %s %s", livePlan.Status, livePlan.BypassReason)
	}

	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nchild.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=200000\nother.m3u8\n"
	masterOut, masterPlan := FilterVODPlaylist([]byte(master), base, "pb", AdPolicy{Enabled: true, Version: 1})
	if masterOut != master || masterPlan.BypassReason != BypassMasterPlaylist {
		t.Fatalf("master = %s %s", masterPlan.Status, masterPlan.BypassReason)
	}
}
