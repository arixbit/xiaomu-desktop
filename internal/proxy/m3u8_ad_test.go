package proxy

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const testAdBaseURL = "https://vod.example.com/series/ep01/index.m3u8"

func testAdPolicy(enabled bool) AdPolicy {
	return AdPolicy{Enabled: enabled, SiteID: "site:fixture01", Version: 1}
}

func makeSegLines(b *strings.Builder, prefix string, start, count int, durSec int) {
	for i := 0; i < count; i++ {
		fmt.Fprintf(b, "#EXTINF:%d.0,\n%s%03d.ts\n", durSec, prefix, start+i)
	}
}

func makePlainSegLines(b *strings.Builder, uri string, count int, durSec int) {
	for i := 0; i < count; i++ {
		fmt.Fprintf(b, "#EXTINF:%d.0,\n%s\n", durSec, uri)
	}
}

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

func seqURIs(prefix string, start, count int) []string {
	out := make([]string, count)
	for i := 0; i < count; i++ {
		out[i] = fmt.Sprintf("%s%03d.ts", prefix, start+i)
	}
	return out
}

func TestAdFilterFixtureMatrix(t *testing.T) {
	type rangeExpect struct {
		start   time.Duration
		end     time.Duration
		score   int
		reasons []string
	}
	type fixture struct {
		name           string
		group          string // positive, protect, bypass, boundary
		baseURL        string
		playlist       string
		wantStatus     AdStatus
		wantBypass     string
		wantKeptURIs   []string
		wantRemoved    []rangeExpect
		wantOrigDur    time.Duration
		wantPlayDur    time.Duration
		wantSeams      int
		wantMediaSeq   int64
		wantDiscontSeq int64
		checkSeqs      bool
	}

	build := func(fn func(*strings.Builder)) string {
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n")
		fn(&b)
		b.WriteString("#EXT-X-ENDLIST\n")
		return b.String()
	}

	fixtures := []fixture{
		// ===== Group 1: Removable positives (7 fixtures, min 6) =====
		{
			name:  "pos_paired_cue_midroll",
			group: "positive",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 10, 6)
				b.WriteString("#EXT-X-CUE-OUT:12.0\n#EXTINF:6.0,\nhttps://cdn.example.net/spot/s1.ts\n#EXTINF:6.0,\nhttps://cdn.example.net/spot/s2.ts\n#EXT-X-CUE-IN\n")
				makeSegLines(b, "main_", 11, 10, 6)
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: append(seqURIs("main_", 1, 10), seqURIs("main_", 11, 10)...),
			wantRemoved: []rangeExpect{
				{start: 60 * time.Second, end: 72 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}},
			},
			wantOrigDur: 132 * time.Second,
			wantPlayDur: 120 * time.Second,
			wantSeams:   1,
		},
		{
			name:  "pos_strong_path_intro_with_nonzero_sequence",
			group: "positive",
			playlist: func() string {
				var b strings.Builder
				b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:100\n#EXT-X-DISCONTINUITY-SEQUENCE:2\n")
				b.WriteString("#EXTINF:5.0,\n/ads/intro_1.ts\n#EXTINF:10.0,\n/ads/intro_2.ts\n#EXT-X-DISCONTINUITY\n")
				makeSegLines(&b, "ep01_", 1, 30, 6) // 180s
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			}(),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: seqURIs("ep01_", 1, 30),
			wantRemoved: []rangeExpect{
				{start: 0, end: 15 * time.Second, score: 100, reasons: []string{AdReasonStrongPath, AdReasonIntroShort}},
			},
			wantOrigDur:    195 * time.Second,
			wantPlayDur:    180 * time.Second,
			wantSeams:      0,
			wantMediaSeq:   102,
			wantDiscontSeq: 3,
			checkSeqs:      true,
		},
		{
			name:  "pos_midroll_strong_path_and_short_between",
			group: "positive",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 20, 6) // 120s
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:6.0,\nhttps://ad.example.org/ADS/pre1.ts\n#EXTINF:6.0,\nhttps://ad.example.org/ADS/pre2.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "main_", 21, 20, 6) // 120s
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: append(seqURIs("main_", 1, 20), seqURIs("main_", 21, 20)...),
			wantRemoved: []rangeExpect{
				{start: 120 * time.Second, end: 132 * time.Second, score: 145, reasons: []string{AdReasonStrongPath, AdReasonSeqBridge, AdReasonShortBetween}},
			},
			wantOrigDur: 252 * time.Second,
			wantPlayDur: 240 * time.Second,
			wantSeams:   1,
		},
		{
			name:  "pos_midroll_dir_seq_and_sandwich_no_ad_dir",
			group: "positive",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "ep_", 1, 20, 6) // 120s
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:10.0,\n/promo/clip_a.ts\n#EXTINF:10.0,\n/promo/clip_b.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "ep_", 21, 20, 6) // 120s
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: append(seqURIs("ep_", 1, 20), seqURIs("ep_", 21, 20)...),
			wantRemoved: []rangeExpect{
				{start: 120 * time.Second, end: 140 * time.Second, score: 115, reasons: []string{AdReasonDirDeviation, AdReasonSeqBridge, AdReasonShortBetween}},
			},
			wantOrigDur: 260 * time.Second,
			wantPlayDur: 240 * time.Second,
			wantSeams:   1,
		},
		{
			name:  "pos_outro_cue",
			group: "positive",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "ep_", 1, 15, 6) // 90s
				b.WriteString("#EXT-X-CUE-OUT:DURATION=12.0\n#EXTINF:6.0,\nhttps://cdn.example.net/tail/t1.ts\n#EXTINF:6.0,\nhttps://cdn.example.net/tail/t2.ts\n#EXT-X-CUE-IN\n")
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: seqURIs("ep_", 1, 15),
			wantRemoved: []rangeExpect{
				{start: 90 * time.Second, end: 102 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}},
			},
			wantOrigDur: 102 * time.Second,
			wantPlayDur: 90 * time.Second,
			wantSeams:   0,
		},
		{
			name:  "pos_adjacent_merge",
			group: "positive",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "ep_", 1, 15, 6) // 90s
				b.WriteString("#EXT-X-CUE-OUT:6.0\n#EXTINF:6.0,\nhttps://cdn.example.net/c/a1.ts\n#EXT-X-CUE-IN\n")
				b.WriteString("#EXT-X-CUE-OUT:6.0\n#EXTINF:6.0,\nhttps://cdn.example.net/c/a2.ts\n#EXT-X-CUE-IN\n")
				makeSegLines(b, "ep_", 16, 15, 6) // 90s
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: append(seqURIs("ep_", 1, 15), seqURIs("ep_", 16, 15)...),
			wantRemoved: []rangeExpect{
				{start: 90 * time.Second, end: 102 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}},
			},
			wantOrigDur: 192 * time.Second,
			wantPlayDur: 180 * time.Second,
			wantSeams:   1,
		},
		{
			name:  "pos_multiple_independent_hits",
			group: "positive",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:15.0,\n/advert/open.ts\n#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "ep_", 1, 20, 6) // 120s [15,135)
				b.WriteString("#EXT-X-CUE-OUT:15\n#EXTINF:5.0,\n/slot/m1.ts\n#EXTINF:10.0,\n/slot/m2.ts\n#EXT-X-CUE-IN\n")
				makeSegLines(b, "ep_", 21, 25, 6) // 150s [150,300)
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: append(seqURIs("ep_", 1, 20), seqURIs("ep_", 21, 25)...),
			wantRemoved: []rangeExpect{
				{start: 0, end: 15 * time.Second, score: 100, reasons: []string{AdReasonStrongPath, AdReasonIntroShort}},
				{start: 135 * time.Second, end: 150 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}},
			},
			wantOrigDur: 300 * time.Second,
			wantPlayDur: 270 * time.Second,
			wantSeams:   1,
		},

		// ===== Group 2: Main-content protections (10 fixtures, min 8, zero false positives) =====
		{
			name:  "protect_periodic_five_segments_even_with_ads_dir",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				for g := 0; g < 4; g++ {
					if g > 0 {
						b.WriteString("#EXT-X-DISCONTINUITY\n")
					}
					prefix := "main_"
					if g == 1 {
						prefix = "/ads/block_"
					}
					makeSegLines(b, prefix, g*5, 5, 6)
				}
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "tail_", 1, 2, 6)
			}),
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassPeriodicDiscont,
			wantOrigDur: 132 * time.Second,
			wantPlayDur: 132 * time.Second,
		},
		{
			name:  "protect_uniform_multi_cdn",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				hosts := []string{"https://cdn1.example.com", "https://cdn2.example.com"}
				for i := 0; i < 12; i++ {
					fmt.Fprintf(b, "#EXTINF:6.0,\n%s/vod/seg_%03d.ts\n", hosts[i%2], i)
				}
			}),
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassMultiCDN,
			wantOrigDur: 72 * time.Second,
			wantPlayDur: 72 * time.Second,
		},
		{
			name:  "protect_repeated_flashback_only_85_single_group",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "a_", 1, 10, 6)
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:6.0,\nflash_1.ts\n#EXTINF:6.0,\nflash_2.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "b_", 1, 10, 6)
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:6.0,\nflash_1.ts\n#EXTINF:6.0,\nflash_2.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "c_", 1, 10, 6)
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 204 * time.Second,
			wantPlayDur: 204 * time.Second,
		},
		{
			name:  "protect_normal_short_intro",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:15.0,\nopen_001.ts\n#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "ep_", 1, 25, 6) // 150s
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 165 * time.Second,
			wantPlayDur: 165 * time.Second,
		},
		{
			name:  "protect_dir_deviation_plus_short_between_scores_80",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 20, 6) // 120s
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:10.0,\n/recap/scene_x.ts\n#EXTINF:10.0,\n/recap/scene_y.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "main_", 25, 20, 6) // gap in numbering -> no seq_bridge
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 260 * time.Second,
			wantPlayDur: 260 * time.Second,
		},
		{
			name:  "protect_path_substring_not_token",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:10.0,\n/download/broad_ad_content.ts\n#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:10.0,\n/shadow/ads2/advertisement_file.ts\n#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "main_", 1, 25, 6) // 150s
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 170 * time.Second,
			wantPlayDur: 170 * time.Second,
		},
		{
			name:  "protect_same_group_signals_do_not_double_count",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 10, 6) // 60s (< 120s so no short_between)
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:10.0,\n/ads/only_one.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "main_", 20, 10, 6) // gap -> no seq_bridge; strong_path(75) + dir_deviation(45) -> max 75
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 130 * time.Second,
			wantPlayDur: 130 * time.Second,
		},
		{
			name:  "protect_mutation_without_boundary",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:10.0,\n/ads/no_boundary.ts\n")
				makeSegLines(b, "main_", 1, 25, 6)
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 160 * time.Second,
			wantPlayDur: 160 * time.Second,
		},
		{
			name:  "protect_host_only_change_does_not_score_dir_deviation",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "https://a.example.com/series/ep01/seg_", 1, 20, 6)
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:10.0,\nhttps://b.example.com/series/ep01/alt_1.ts\n")
				b.WriteString("#EXT-X-DISCONTINUITY\n")
				makeSegLines(b, "https://a.example.com/series/ep01/seg_", 21, 20, 6) // short_between(35) + seq_bridge(35) = 70 < 85
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 250 * time.Second,
			wantPlayDur: 250 * time.Second,
		},
		{
			name:  "protect_query_determines_identity_disables_path_signals",
			group: "protect",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:10.0,\n/ads/play.php?id=1\n#EXT-X-DISCONTINUITY\n")
				b.WriteString("#EXTINF:150.0,\n/ads/play.php?id=2\n")
			}),
			wantStatus:  AdStatusNoAds,
			wantOrigDur: 160 * time.Second,
			wantPlayDur: 160 * time.Second,
		},

		// ===== Group 3: Eligibility bypasses (12 fixtures, min 10) =====
		{
			name:        "bypass_live_event_playlist",
			group:       "bypass",
			playlist:    "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXTINF:6.0,\na.ts\n",
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassLiveOrNoEndlist,
			wantOrigDur: 0,
		},
		{
			name:        "bypass_missing_endlist_even_with_comment",
			group:       "bypass",
			playlist:    "#EXTM3U\n#EXT-X-TARGETDURATION:6\n# not #EXT-X-ENDLIST\n#EXTINF:6.0,\na.ts\n#EXTINF:6.0,\nb.ts\n",
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassLiveOrNoEndlist,
			wantOrigDur: 0,
		},
		{
			name:        "bypass_master_playlist",
			group:       "bypass",
			playlist:    "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000,RESOLUTION=1280x720\n720p/index.m3u8\n",
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassMasterPlaylist,
			wantOrigDur: 0,
		},
		{
			name:        "bypass_alternative_media_track",
			group:       "bypass",
			playlist:    "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"zh\",URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=1000000,AUDIO=\"a\"\nvideo.m3u8\n",
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassAlternativeMedia,
			wantOrigDur: 0,
		},
		{
			name:  "bypass_aes128_key",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:6.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassEncrypted,
		},
		{
			name:  "bypass_sample_aes_key",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"key.bin\"\n#EXTINF:6.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassEncrypted,
		},
		{
			name:  "bypass_mixed_key_none_and_aes128",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-KEY:METHOD=NONE\n#EXTINF:6.0,\nseg0.ts\n#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:6.0,\nseg1.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassEncrypted,
		},
		{
			name:  "bypass_key_none_with_uri",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-KEY:METHOD=NONE,URI=\"https://example.com/k\"\n#EXTINF:6.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassEncrypted,
		},
		{
			name:  "bypass_key_malformed",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-KEY:METHOD=\"NONE\"\n#EXTINF:6.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassEncrypted,
		},
		{
			name:  "bypass_explicit_byterange",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:6.0,\n#EXT-X-BYTERANGE:1024@0\nall.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassByteRange,
		},
		{
			name:  "bypass_implicit_byterange",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:6.0,\n#EXT-X-BYTERANGE:1024\nall.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassByteRange,
		},
		{
			name:  "bypass_init_map",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:6.0,\nseg0.m4s\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassInitMap,
		},
		{
			name:  "bypass_ll_hls_part",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-PART-INF:PART-TARGET=1.0\n#EXT-X-PART:DURATION=1.0,URI=\"p0.ts\"\n#EXTINF:6.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassLLHLS,
		},
		{
			name:  "bypass_unknown_scoped_tag",
			group: "bypass",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXT-X-FUTURE-SCOPE:YES\n#EXTINF:6.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassUnsupportedTag,
		},

		// ===== Group 4: Boundaries and anomalies (10 fixtures, min 6) =====
		{
			name:  "boundary_exact_90s_allowed",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 20, 10) // 200s
				b.WriteString("#EXT-X-CUE-OUT:90.0\n")
				makePlainSegLines(b, "https://cdn.example.net/c/a.ts", 9, 10) // 90s
				b.WriteString("#EXT-X-CUE-IN\n")
				makeSegLines(b, "main_", 21, 20, 10) // 200s
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: append(seqURIs("main_", 1, 20), seqURIs("main_", 21, 20)...),
			wantRemoved: []rangeExpect{
				{start: 200 * time.Second, end: 290 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}},
			},
			wantOrigDur: 490 * time.Second,
			wantPlayDur: 400 * time.Second,
			wantSeams:   1,
		},
		{
			name:  "boundary_just_over_90s_bypassed",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 20, 10)
				b.WriteString("#EXT-X-CUE-OUT:91.0\n")
				makePlainSegLines(b, "https://cdn.example.net/c/a.ts", 9, 10)
				b.WriteString("#EXTINF:1.0,\nhttps://cdn.example.net/c/b.ts\n#EXT-X-CUE-IN\n")
				makeSegLines(b, "main_", 21, 20, 10)
			}),
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassRangeTooLong,
			wantOrigDur: 491 * time.Second,
			wantPlayDur: 491 * time.Second,
		},
		{
			name:  "boundary_exact_40_percent_allowed",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 6, 10) // 60s
				b.WriteString("#EXT-X-CUE-OUT:40.0\n")
				makePlainSegLines(b, "https://cdn.example.net/c/a.ts", 4, 10) // 40s (40/100 == 40%)
				b.WriteString("#EXT-X-CUE-IN\n")
			}),
			wantStatus:   AdStatusFiltered,
			wantKeptURIs: seqURIs("main_", 1, 6),
			wantRemoved: []rangeExpect{
				{start: 60 * time.Second, end: 100 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}},
			},
			wantOrigDur: 100 * time.Second,
			wantPlayDur: 60 * time.Second,
			wantSeams:   0,
		},
		{
			name:  "boundary_just_over_40_percent_bypassed",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 6, 10) // 60s
				b.WriteString("#EXT-X-CUE-OUT:41.0\n")
				makePlainSegLines(b, "https://cdn.example.net/c/a.ts", 4, 10)
				b.WriteString("#EXTINF:1.0,\nhttps://cdn.example.net/c/b.ts\n#EXT-X-CUE-IN\n") // 41/101 > 40%
			}),
			wantStatus:  AdStatusBypassed,
			wantBypass:  BypassRatioExceeded,
			wantOrigDur: 101 * time.Second,
			wantPlayDur: 101 * time.Second,
		},
		{
			name:  "boundary_bad_extinf_non_positive",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:0.0,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassBadDuration,
		},
		{
			name:  "boundary_bad_extinf_nan",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				b.WriteString("#EXTINF:NaN,\nseg0.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassBadDuration,
		},
		{
			name:  "boundary_unclosed_cue",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 5, 6)
				b.WriteString("#EXT-X-CUE-OUT:6.0\n#EXTINF:6.0,\nad.ts\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassCueInvalid,
		},
		{
			name:  "boundary_cue_duration_mismatch",
			group: "boundary",
			playlist: build(func(b *strings.Builder) {
				makeSegLines(b, "main_", 1, 5, 6)
				b.WriteString("#EXT-X-CUE-OUT:10.0\n#EXTINF:6.0,\nad.ts\n#EXT-X-CUE-IN\n")
			}),
			wantStatus: AdStatusBypassed,
			wantBypass: BypassCueInvalid,
		},
		{
			name:    "boundary_crlf_relative_comments_consecutive_discont",
			group:   "boundary",
			baseURL: "https://vod.example.com/drama/ep02/list.m3u8",
			playlist: strings.ReplaceAll(
				"#EXTM3U\n# ordinary comment\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:50\n"+
					"#EXTINF:6.0,\n../../ads/pre_1.ts\n#EXT-X-DISCONTINUITY\n#EXT-X-DISCONTINUITY\n"+
					"#EXTINF:6.0,\nep_01.ts\n#EXTINF:6.0,\nep_02.ts\n"+
					"#EXT-X-DISCONTINUITY\n#EXT-X-CUE-OUT:6.0\n#EXTINF:6.0,\nmid_ad.ts\n#EXT-X-CUE-IN\n#EXT-X-DISCONTINUITY\n"+
					"#EXTINF:6.0,\nep_03.ts\n#EXT-X-ENDLIST\n",
				"\n", "\r\n",
			),
			wantStatus:     AdStatusFiltered,
			wantKeptURIs:   []string{"../../ads/pre_1.ts", "ep_01.ts", "ep_02.ts", "ep_03.ts"},
			wantRemoved:    []rangeExpect{{start: 18 * time.Second, end: 24 * time.Second, score: 100, reasons: []string{AdReasonExplicitCue}}},
			wantOrigDur:    30 * time.Second,
			wantPlayDur:    24 * time.Second,
			wantSeams:      1,
			wantMediaSeq:   50,
			wantDiscontSeq: 0,
			checkSeqs:      true,
		},
		{
			name:       "boundary_non_m3u8_input",
			group:      "boundary",
			playlist:   "<html>not a playlist</html>",
			wantStatus: AdStatusBypassed,
			wantBypass: BypassNotMediaPlaylist,
		},
	}

	if len(fixtures) < 30 {
		t.Fatalf("fixture matrix has %d entries, want >= 30", len(fixtures))
	}
	counts := map[string]int{}
	for _, f := range fixtures {
		counts[f.group]++
	}
	for grp, minWant := range map[string]int{"positive": 6, "protect": 8, "bypass": 10, "boundary": 6} {
		if counts[grp] < minWant {
			t.Fatalf("group %q has %d fixtures, want >= %d", grp, counts[grp], minWant)
		}
	}

	falsePositives := 0
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			base := f.baseURL
			if base == "" {
				base = testAdBaseURL
			}
			// Disabled path must return byte-identical output.
			disabledOut, disabledPlan := FilterVODPlaylist([]byte(f.playlist), base, "pb-off", testAdPolicy(false))
			if disabledOut != f.playlist || disabledPlan.Status != AdStatusDisabled {
				t.Fatalf("disabled path altered playlist or status: status=%s", disabledPlan.Status)
			}

			out, plan := FilterVODPlaylist([]byte(f.playlist), base, "pb-1", testAdPolicy(true))
			if plan.Status != f.wantStatus {
				t.Fatalf("status = %s (bypass=%s), want %s (bypass=%s)", plan.Status, plan.BypassReason, f.wantStatus, f.wantBypass)
			}
			if f.group == "protect" && len(plan.Removed) > 0 {
				falsePositives++
				t.Fatalf("FALSE POSITIVE on protected sample: removed=%+v", plan.Removed)
			}
			if f.wantStatus == AdStatusBypassed && plan.BypassReason != f.wantBypass {
				t.Fatalf("bypass reason = %q, want %q", plan.BypassReason, f.wantBypass)
			}
			if f.wantStatus != AdStatusFiltered {
				if out != f.playlist {
					t.Fatalf("non-filtered playlist was modified")
				}
				if !plan.Timeline.IsIdentity() {
					t.Fatalf("non-filtered plan does not have identity timeline")
				}
				return
			}

			gotURIs := extractURIsFromM3U8(out)
			if !slices.Equal(gotURIs, f.wantKeptURIs) {
				t.Fatalf("kept URIs mismatch:\n got=%v\nwant=%v", gotURIs, f.wantKeptURIs)
			}
			if plan.OrigDuration != f.wantOrigDur || plan.PlaybackDuration != f.wantPlayDur {
				t.Fatalf("durations = (%s -> %s), want (%s -> %s)", plan.OrigDuration, plan.PlaybackDuration, f.wantOrigDur, f.wantPlayDur)
			}
			if plan.SeamCount != f.wantSeams {
				t.Fatalf("seam count = %d, want %d", plan.SeamCount, f.wantSeams)
			}
			if len(plan.Removed) != len(f.wantRemoved) {
				t.Fatalf("removed len = %d (%+v), want %d", len(plan.Removed), plan.Removed, len(f.wantRemoved))
			}
			for i, w := range f.wantRemoved {
				g := plan.Removed[i]
				if g.Start != w.start || g.End != w.end || g.Score != w.score || !slices.Equal(g.Reasons, w.reasons) {
					t.Fatalf("removed[%d] = %+v, want %+v", i, g, w)
				}
			}
			if f.checkSeqs {
				reparsed := parseHLSForAdFilter(out, base, false)
				if reparsed.mediaSeq != f.wantMediaSeq {
					t.Fatalf("media sequence = %d, want %d", reparsed.mediaSeq, f.wantMediaSeq)
				}
				if f.wantDiscontSeq > 0 && (!reparsed.hasDiscontSeq || reparsed.discontSeq != f.wantDiscontSeq) {
					t.Fatalf("discontinuity sequence = (%v,%d), want %d", reparsed.hasDiscontSeq, reparsed.discontSeq, f.wantDiscontSeq)
				}
			}
		})
	}
	if falsePositives > 0 {
		t.Fatalf("total false positives = %d, want 0", falsePositives)
	}
}

func TestAdFilterRepeatedCopiesScoredIndependently(t *testing.T) {
	// Copy 1 at intro has strong_path(75) + repeat(85) + intro_short(25) => deleted.
	// Copy 2 in the middle lacks strong_path (wait: no, same URI has strong_path!).
	// Use non-strong-path repeated block: Copy 1 sits between sequential ep_010 and ep_011 (repeat 85 + seq 35 + dir 45 + short 35 => deleted);
	// Copy 2 sits between ep_020 and ep_025 (no seq_bridge) with 60s neighbors (no short_between) and different hosts (no dir_deviation) => repeat 85 alone, 1 group => KEPT!
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n")
	makeSegLines(&b, "ep_", 1, 20, 6) // 120s
	b.WriteString("#EXT-X-DISCONTINUITY\n")
	b.WriteString("#EXTINF:6.0,\n/promo/spot_a.ts\n#EXTINF:6.0,\n/promo/spot_b.ts\n")
	b.WriteString("#EXT-X-DISCONTINUITY\n")
	makeSegLines(&b, "ep_", 21, 20, 6) // 120s (copy 1: dir+seq+repeat+short => removed)
	b.WriteString("#EXT-X-DISCONTINUITY\n")
	b.WriteString("#EXTINF:6.0,\n/promo/spot_a.ts\n#EXTINF:6.0,\n/promo/spot_b.ts\n")
	b.WriteString("#EXT-X-DISCONTINUITY\n")
	makeSegLines(&b, "https://alt.example.org/other/seg_", 1, 5, 6) // copy 2: only repeat(85), 1 group => MUST KEEP
	b.WriteString("#EXT-X-ENDLIST\n")

	out, plan := FilterVODPlaylist([]byte(b.String()), testAdBaseURL, "pb-rep", testAdPolicy(true))
	if plan.Status != AdStatusFiltered {
		t.Fatalf("status = %s (%s), want filtered", plan.Status, plan.BypassReason)
	}
	if len(plan.Removed) != 1 || plan.Removed[0].Start != 120*time.Second || plan.Removed[0].End != 132*time.Second {
		t.Fatalf("expected only copy 1 removed, got %+v", plan.Removed)
	}
	if count := strings.Count(out, "/promo/spot_a.ts"); count != 1 {
		t.Fatalf("expected second copy preserved exactly once, found %d", count)
	}
}

func TestAdFilterUnknownSiteBypass(t *testing.T) {
	raw := []byte("#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-CUE-OUT:6\n#EXTINF:6.0,\nad.ts\n#EXT-X-CUE-IN\n#EXTINF:6.0,\nep.ts\n#EXT-X-ENDLIST\n")
	out, plan := FilterVODPlaylist(raw, testAdBaseURL, "pb-anon", AdPolicy{Enabled: true, SiteID: "", Version: 1})
	if plan.Status != AdStatusBypassed || plan.BypassReason != BypassUnknownSite || out != string(raw) {
		t.Fatalf("unexpected result for empty SiteID: status=%s reason=%s", plan.Status, plan.BypassReason)
	}
}

func buildTypicalStrongRepeatPlaylist(queryMain bool, adQuery string) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	// Block 0: leading normal segment (5.68s)
	b.WriteString("#EXTINF:5.68,\nhttps://vod.example.com/main/lead.ts\n")
	writeAd := func() {
		b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
		for i := range 6 {
			fmt.Fprintf(&b, "#EXTINF:2.94,\nhttps://vod.example.com/slot/chunk_%d.ts%s\n", i, adQuery)
		}
	}
	// Block 1: ad copy 1 (17.64s) -> [5.68, 23.32)
	writeAd()
	// Block 2: 539 main segments (538*3.00 + 3.04 = 1617.04s) -> [23.32, 1640.36)
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	for i := range 539 {
		dur := "3.00"
		if i == 538 {
			dur = "3.04"
		}
		if queryMain {
			fmt.Fprintf(&b, "#EXTINF:%s,\nhttps://vod.example.com/main/seg.ts?id=%d\n", dur, i)
		} else {
			fmt.Fprintf(&b, "#EXTINF:%s,\nhttps://vod.example.com/main/seg_%04d.ts\n", dur, i)
		}
	}
	// Block 3: ad copy 2 (17.64s) -> [1640.36, 1658.00)
	writeAd()
	// Block 4: 362 main segments (361*3.00 + 0.52 = 1083.52s) -> [1658.00, 2741.52)
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	for i := range 362 {
		dur := "3.00"
		if i == 361 {
			dur = "0.52"
		}
		if queryMain {
			fmt.Fprintf(&b, "#EXTINF:%s,\nhttps://vod.example.com/main/seg.ts?id=%d\n", dur, 539+i)
		} else {
			fmt.Fprintf(&b, "#EXTINF:%s,\nhttps://vod.example.com/main/seg_%04d.ts\n", dur, 539+i)
		}
	}
	// Block 5: ad copy 3 (17.64s) -> [2741.52, 2759.16)
	writeAd()
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func TestAdFilterKeyMethodNoneAllowedAndCleaned(t *testing.T) {
	// Intro ad with DISCONTINUITY+METHOD=NONE, mid-roll CUE with METHOD=NONE, trailing METHOD=NONE before ENDLIST.
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:0\n")
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n#EXTINF:10.0,\n/ads/intro_1.ts\n")
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	makeSegLines(&b, "ep_", 1, 20, 6)
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n#EXT-X-CUE-OUT:12.0\n#EXTINF:6.0,\n/slot/m1.ts\n#EXTINF:6.0,\n/slot/m2.ts\n#EXT-X-CUE-IN\n")
	b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
	makeSegLines(&b, "ep_", 21, 20, 6)
	b.WriteString("#EXT-X-KEY:METHOD=NONE\n#EXT-X-ENDLIST\n")

	out, plan := FilterVODPlaylist([]byte(b.String()), testAdBaseURL, "pb-key-none", testAdPolicy(true))
	if plan.Status != AdStatusFiltered {
		t.Fatalf("status = %s (%s), want filtered", plan.Status, plan.BypassReason)
	}
	if strings.Contains(out, "EXT-X-KEY") {
		t.Fatalf("leftover EXT-X-KEY tag remained after cleaning:\n%s", out)
	}
	if len(plan.Removed) != 2 || plan.SeamCount != 1 {
		t.Fatalf("unexpected removed=%+v seams=%d", plan.Removed, plan.SeamCount)
	}

	// Lowercase method=none and extra whitespace/trailing comma still bypass.
	for _, bad := range []string{
		"#EXT-X-KEY:METHOD=none",
		"#EXT-X-KEY:METHOD=NONE,IV=0x0",
		"#EXT-X-KEY:METHOD=NONE,",
		"#EXT-X-SESSION-KEY:METHOD=NONE",
	} {
		raw := "#EXTM3U\n#EXT-X-TARGETDURATION:6\n" + bad + "\n#EXTINF:6.0,\na.ts\n#EXT-X-ENDLIST\n"
		_, bp := FilterVODPlaylist([]byte(raw), testAdBaseURL, "pb-bad", testAdPolicy(true))
		if bp.Status != AdStatusBypassed || bp.BypassReason != BypassEncrypted {
			t.Fatalf("%q: got status=%s reason=%s, want bypassed encrypted", bad, bp.Status, bp.BypassReason)
		}
	}
}

func TestAdFilterStrongRepeatTypical6BlocksAndQueryIdentity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		queryMain bool
	}{
		{"typical_6blocks_exact", false},
		{"query_identity_main", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTypicalStrongRepeatPlaylist(tc.queryMain, "?t=abc&k=1")
			out, plan := FilterVODPlaylist([]byte(raw), testAdBaseURL, "pb-sr", testAdPolicy(true))
			if plan.Status != AdStatusFiltered {
				t.Fatalf("status = %s (%s), want filtered", plan.Status, plan.BypassReason)
			}
			if plan.OrigDuration != 2759160*time.Millisecond || plan.PlaybackDuration != 2706240*time.Millisecond || plan.RemovedDuration() != 52920*time.Millisecond {
				t.Fatalf("durations = (orig=%s play=%s removed=%s), want (2759.16s, 2706.24s, 52.92s)",
					plan.OrigDuration, plan.PlaybackDuration, plan.RemovedDuration())
			}
			if plan.SegmentCountOrig != 920 || plan.SegmentCountKept != 902 || plan.SeamCount != 2 {
				t.Fatalf("counts = (orig=%d kept=%d seams=%d), want (920, 902, 2)",
					plan.SegmentCountOrig, plan.SegmentCountKept, plan.SeamCount)
			}
			wantRanges := [][2]time.Duration{
				{5680 * time.Millisecond, 23320 * time.Millisecond},
				{1640360 * time.Millisecond, 1658000 * time.Millisecond},
				{2741520 * time.Millisecond, 2759160 * time.Millisecond},
			}
			if len(plan.Removed) != len(wantRanges) {
				t.Fatalf("removed = %+v, want %d ranges", plan.Removed, len(wantRanges))
			}
			for i, w := range wantRanges {
				r := plan.Removed[i]
				if r.Start != w[0] || r.End != w[1] || r.Score != adScoreStrongRepeat || !slices.Equal(r.Reasons, []string{AdReasonStrongRepeat}) {
					t.Fatalf("removed[%d] = %+v, want [%s,%s) score=%d reason=%s", i, r, w[0], w[1], adScoreStrongRepeat, AdReasonStrongRepeat)
				}
			}
			if !strings.Contains(out, "https://vod.example.com/main/lead.ts") {
				t.Fatal("leading normal segment was not preserved")
			}
			if strings.Contains(out, "https://vod.example.com/slot/chunk_") {
				t.Fatal("repeated ad chunk leaked into filtered playlist")
			}
			if strings.Contains(out, "EXT-X-KEY") {
				t.Fatal("METHOD=NONE tag leaked into filtered playlist")
			}
			// Exact timeline conversions.
			if got := plan.Timeline.OrigToPlayback(5680 * time.Millisecond); got != 5680*time.Millisecond {
				t.Fatalf("OrigToPlayback(5.68s) = %s, want 5.68s", got)
			}
			if got := plan.Timeline.OrigToPlayback(1650 * time.Second); got != 1622720*time.Millisecond {
				t.Fatalf("OrigToPlayback(1650s) = %s, want 1622.72s", got)
			}
			if got := plan.Timeline.OrigToPlayback(2750 * time.Second); got != 2706240*time.Millisecond {
				t.Fatalf("OrigToPlayback(2750s) = %s, want 2706.24s", got)
			}
			if got := plan.Timeline.PlaybackToOrig(1622720 * time.Millisecond); got != 1658*time.Second {
				t.Fatalf("PlaybackToOrig(1622.72s) = %s, want 1658s", got)
			}
		})
	}
}

func TestAdFilterStrongRepeatRequiresIdenticalURIs(t *testing.T) {
	const first = "https://vod.example.com/slot/chunk_0.ts"
	for _, changed := range []string{
		"http://vod.example.com/slot/chunk_0.ts",
		"https://vod.example.com/slot%2Fchunk_0.ts",
	} {
		raw := strings.Replace(buildTypicalStrongRepeatPlaylist(true, "?x=1"), first, changed, 1)
		if _, p := FilterVODPlaylist([]byte(raw), testAdBaseURL, "uri", testAdPolicy(true)); p.Status != AdStatusNoAds {
			t.Errorf("differing segment %q yielded %s", changed, p.Status)
		}
	}
}

func TestAdFilterStrongRepeatCounterexamples(t *testing.T) {
	writeBlock := func(b *strings.Builder, prefix string, count int, dur string, query string, discont bool) {
		if discont {
			b.WriteString("#EXT-X-DISCONTINUITY\n#EXT-X-KEY:METHOD=NONE\n")
		}
		for i := range count {
			fmt.Fprintf(b, "#EXTINF:%s,\nhttps://vod.example.com/%s%d.ts%s\n", dur, prefix, i, query)
		}
	}
	header := func() *strings.Builder {
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
		return &b
	}

	cases := []struct {
		name       string
		build      func() string
		wantStatus AdStatus
		wantBypass string
	}{
		{
			name: "only_two_copies",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m1_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "single_segment_block",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 1, "10.00", "?t=1", true)
				writeBlock(b, "m1_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 1, "10.00", "?t=1", true)
				writeBlock(b, "m2_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 1, "10.00", "?t=1", true)
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "query_mismatch",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m1_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=2", true)
				writeBlock(b, "m2_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=3", true)
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "duration_mismatch",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m1_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.10", "?t=1", true)
				writeBlock(b, "m2_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "short_gaps_clustered",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m1_", 20, "3.00", "", true) // 60s < 180s
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m2_", 20, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "no_tail_occurrence",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m1_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "m2_", 80, "3.00", "", true)
				writeBlock(b, "rep_", 3, "5.00", "?t=1", true)
				writeBlock(b, "tail_", 40, "3.00", "", true) // 120s after last copy
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "block_over_60s",
			build: func() string {
				b := header()
				writeBlock(b, "lead_", 1, "5.00", "", false)
				writeBlock(b, "rep_", 7, "9.00", "?t=1", true) // 63s > 60s
				writeBlock(b, "m1_", 200, "3.00", "", true)
				writeBlock(b, "rep_", 7, "9.00", "?t=1", true)
				writeBlock(b, "m2_", 200, "3.00", "", true)
				writeBlock(b, "rep_", 7, "9.00", "?t=1", true)
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusNoAds,
		},
		{
			name: "periodic_muxing_protected",
			build: func() string {
				b := header()
				for g := range 4 {
					writeBlock(b, "rep_", 3, "5.00", "?t=1", g > 0)
				}
				b.WriteString("#EXT-X-ENDLIST\n")
				return b.String()
			},
			wantStatus: AdStatusBypassed,
			wantBypass: BypassPeriodicDiscont,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.build()
			out, plan := FilterVODPlaylist([]byte(raw), testAdBaseURL, "pb-ce", testAdPolicy(true))
			if plan.Status != tc.wantStatus || plan.BypassReason != tc.wantBypass || len(plan.Removed) != 0 || out != raw {
				t.Fatalf("got status=%s reason=%s removed=%+v, want status=%s reason=%s removed=0",
					plan.Status, plan.BypassReason, plan.Removed, tc.wantStatus, tc.wantBypass)
			}
		})
	}
}

func TestInspectMasterPlaylist(t *testing.T) {
	base := "https://vod.example.com/dir/master.m3u8"
	cases := []struct {
		name       string
		body       string
		wantKind   masterKind
		wantURL    string
		wantReason string
	}{
		{
			name:       "unknown_variant_attribute",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,X-UNKNOWN=1\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
		{
			name:     "safe_relative",
			body:     "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-STREAM-INF:BANDWIDTH=1200000,RESOLUTION=1920x1080,CODECS=\"avc1.640028,mp4a.40.2\",CLOSED-CAPTIONS=NONE,HDCP-LEVEL=NONE\n1080p/index.m3u8\n",
			wantKind: masterSafeSingleVariant,
			wantURL:  "https://vod.example.com/dir/1080p/index.m3u8",
		},
		{
			name:     "safe_absolute_with_query",
			body:     "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nhttps://cdn.example.net/v/child.m3u8?tok=1\n",
			wantKind: masterSafeSingleVariant,
			wantURL:  "https://cdn.example.net/v/child.m3u8?tok=1",
		},
		{
			name:     "media_playlist_is_none",
			body:     "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nseg.ts\n#EXT-X-ENDLIST\n",
			wantKind: masterNone,
		},
		{
			name:       "multi_variant_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\na.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=1600000\nb.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
		{
			name:       "ext_x_media_rejected",
			body:       "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"zh\",URI=\"aud.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=800000,AUDIO=\"a\"\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassAlternativeMedia,
		},
		{
			name:       "stream_inf_audio_attr_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,AUDIO=\"a\"\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassAlternativeMedia,
		},
		{
			name:       "stream_inf_subtitles_attr_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,SUBTITLES=\"s\"\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassAlternativeMedia,
		},
		{
			name:       "stream_inf_closed_captions_quoted_none_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,CLOSED-CAPTIONS=\"NONE\"\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassAlternativeMedia,
		},
		{
			name:       "session_key_rejected",
			body:       "#EXTM3U\n#EXT-X-SESSION-KEY:METHOD=AES-128,URI=\"k.bin\"\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassEncrypted,
		},
		{
			name:       "hdcp_type_0_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,HDCP-LEVEL=TYPE-0\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassEncrypted,
		},
		{
			name:       "iframe_stream_inf_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nv.m3u8\n#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=100000,URI=\"i.m3u8\"\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
		{
			name:       "self_loop_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nmaster.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
		{
			name:       "dangling_stream_inf_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
		{
			name:       "malformed_unclosed_quote_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,CODECS=\"avc1.640028\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
		{
			name:       "missing_bandwidth_rejected",
			body:       "#EXTM3U\n#EXT-X-STREAM-INF:RESOLUTION=1280x720\nv.m3u8\n",
			wantKind:   masterUnsafe,
			wantReason: BypassMasterPlaylist,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inspectMasterPlaylist([]byte(tc.body), base)
			if got.kind != tc.wantKind || got.variantURL != tc.wantURL || got.bypassReason != tc.wantReason {
				t.Fatalf("got %+v, want kind=%d url=%q reason=%q", got, tc.wantKind, tc.wantURL, tc.wantReason)
			}
		})
	}
}
