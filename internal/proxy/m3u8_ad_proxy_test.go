package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func buildProxyAdVOD() string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n")
	b.WriteString("#EXTINF:6.0,\nad_open_1.ts\n#EXTINF:6.0,\nad_open_2.ts\n")
	b.WriteString("#EXT-X-CUE-OUT:12.0\n#EXTINF:6.0,\nhttps://ad.example.org/spot/s1.ts\n#EXTINF:6.0,\nhttps://ad.example.org/spot/s2.ts\n#EXT-X-CUE-IN\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "#EXTINF:6.0,\nseg_%02d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func buildProxyAdVODCleanIntro() string {
	// Opening cue on another path, with enough following programme for v5.
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	b.WriteString("#EXT-X-CUE-OUT:20\n#EXTINF:10.0,\ninsert/ad_1.ts\n#EXTINF:10.0,\ninsert/ad_2.ts\n#EXT-X-CUE-IN\n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "#EXTINF:10.0,\nseg_%02d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func TestAdFilterProxyNoExtraRequestsAndPrefetchSkipsRemoved(t *testing.T) {
	playlist := buildProxyAdVODCleanIntro()
	var plHits, adHits, seg2Hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vod.m3u8":
			plHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, playlist)
		case "/insert/ad_1.ts", "/insert/ad_2.ts":
			adHits.Add(1)
			_, _ = io.WriteString(w, "AD")
		case "/seg_02.ts":
			seg2Hits.Add(1)
			_, _ = io.WriteString(w, "SEG2")
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	var planNotified atomic.Bool
	var bodyChecked atomic.Bool
	id, localURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/vod.m3u8",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:a", Version: 1},
		OnAdPlan: func(plan AdPlan) {
			if bodyChecked.Load() {
				t.Errorf("OnAdPlan fired after playlist body was returned")
			}
			if plan.Status != AdStatusFiltered || len(plan.Removed) != 1 {
				t.Errorf("unexpected plan: %+v", plan)
			}
			planNotified.Store(true)
		},
	})
	resp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	bodyChecked.Store(true)

	if !planNotified.Load() {
		t.Fatal("OnAdPlan was not notified")
	}
	if plHits.Load() != 1 {
		t.Fatalf("playlist upstream hits = %d, want 1", plHits.Load())
	}
	if strings.Contains(string(body), "ad_1.ts") || strings.Contains(string(body), "ad_2.ts") {
		t.Fatalf("filtered playlist still contains ad segments: %s", body)
	}

	// Requesting first kept segment prefetches seg_02, never removed ad segments.
	firstKept := extractURIsFromM3U8(string(body))[0]
	if !strings.Contains(firstKept, "seg_01.ts") {
		t.Fatalf("first kept URI = %q, want seg_01.ts", firstKept)
	}
	r0, err := http.Get(firstKept)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(r0.Body)
	r0.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && seg2Hits.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if seg2Hits.Load() == 0 {
		t.Fatal("expected prefetch of kept seg_02.ts")
	}
	if adHits.Load() != 0 {
		t.Fatalf("removed ad segments were requested/prefetched: hits=%d", adHits.Load())
	}

	// Second request (including preview) uses frozen body without extra upstream hit.
	for _, u := range []string{localURL, localURL + "&preview=1"} {
		r, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if string(b) != string(body) {
			t.Fatalf("subsequent/preview response diverged for %s", u)
		}
	}
	if plHits.Load() != 1 {
		t.Fatalf("extra upstream playlist hits after freeze: %d", plHits.Load())
	}

	p.RemoveSession(id)
	if _, ok := p.AdPlan(id); ok {
		t.Fatal("expected AdPlan cleared after RemoveSession")
	}
}

func TestAdFilterProxyDualSessionIsolationAndConcurrency(t *testing.T) {
	playlist := buildProxyAdVODCleanIntro()
	var onHits, offHits atomic.Int32
	gate := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Session") {
		case "on":
			if onHits.Add(1) == 1 {
				<-gate
			}
		case "off":
			offHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(w, playlist)
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	target := upstream.URL + "/shared.m3u8"
	var onPlans atomic.Int32
	onID, onURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          target,
		Headers:      map[string]string{"X-Session": "on", "Authorization": "Bearer on-token"},
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:1", Version: 1},
		OnAdPlan: func(AdPlan) {
			onPlans.Add(1)
		},
	})
	offID, offURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          target,
		Headers:      map[string]string{"X-Session": "off", "Authorization": "Bearer off-token"},
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: false, SiteID: "site:1", Version: 2},
	})

	// Launch concurrent initial GETs on the ad-filter-enabled session.
	var wg sync.WaitGroup
	bodies := make([]string, 3)
	for i := range 3 {
		wg.Go(func() {
			r, err := http.Get(onURL)
			if err != nil {
				t.Errorf("concurrent GET %d failed: %v", i, err)
				return
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			bodies[i] = string(b)
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()

	if onHits.Load() != 1 || onPlans.Load() != 1 {
		t.Fatalf("expected single-flight fetch and single plan publish: hits=%d plans=%d", onHits.Load(), onPlans.Load())
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] || strings.Contains(bodies[i], "ad_1.ts") {
			t.Fatalf("concurrent filtered responses diverged or kept ad")
		}
	}

	// Off session for exact same URL keeps ads and has isolated sid/plan/headers.
	rOff, err := http.Get(offURL)
	if err != nil {
		t.Fatal(err)
	}
	offBody, _ := io.ReadAll(rOff.Body)
	rOff.Body.Close()
	if !strings.Contains(string(offBody), "ad_1.ts") || !strings.Contains(string(offBody), "sid="+offID) || strings.Contains(string(offBody), "sid="+onID) {
		t.Fatalf("off session was contaminated by on session: %s", offBody)
	}
	offPlan, ok := p.AdPlan(offID)
	if !ok || offPlan.Status != AdStatusDisabled {
		t.Fatalf("off session plan = (%+v, %v), want disabled", offPlan, ok)
	}
	onPlan, ok := p.AdPlan(onID)
	if !ok || onPlan.Status != AdStatusFiltered {
		t.Fatalf("on session plan = (%+v, %v), want filtered", onPlan, ok)
	}
}

func TestAdFilterProxyPreviewHeadMasterLiveAndRestore(t *testing.T) {
	playlist := buildProxyAdVODCleanIntro()
	var (
		authSawCredsOnCrossOrigin atomic.Bool
		childHits                 atomic.Int32
		liveHits                  atomic.Int32
		vodHits                   atomic.Int32
	)
	cross := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			authSawCredsOnCrossOrigin.Store(true)
		}
		_, _ = io.WriteString(w, "CROSS")
	}))
	defer cross.Close()

	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect.m3u8":
			http.Redirect(w, r, "/nested/vod.m3u8", http.StatusFound)
		case "/nested/vod.m3u8":
			vodHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, strings.Replace(playlist, "seg_12.ts", cross.URL+"/seg_12.ts", 1))
		case "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000\nchild.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2000000\nchild_hd.m3u8\n")
		case "/child.m3u8":
			childHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, playlist)
		case "/live.m3u8":
			n := liveHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:6.0,\nl%d.ts\n", n, n)
		case "/nested/insert/ad_1.ts", "/nested/insert/ad_2.ts":
			if r.Header.Get("Authorization") != "Bearer secret" {
				http.Error(w, "missing auth", http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "AD")
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	// 1. Preview first + HEAD do not create/publish plan.
	var planCalls atomic.Int32
	id, localURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/redirect.m3u8",
		Headers:      map[string]string{"Authorization": "Bearer secret"},
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:r", Version: 1},
		OnAdPlan:     func(AdPlan) { planCalls.Add(1) },
	})
	headReq, _ := http.NewRequest(http.MethodHead, localURL, nil)
	if resp, err := http.DefaultClient.Do(headReq); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	prevResp, err := http.Get(localURL + "&preview=1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(prevResp.Body)
	prevResp.Body.Close()
	if planCalls.Load() != 0 {
		t.Fatalf("HEAD or preview-first published plan: calls=%d", planCalls.Load())
	}
	if _, ok := p.AdPlan(id); ok {
		t.Fatal("HEAD or preview-first unexpectedly created AdPlan")
	}

	// Main GET filters and records redirected baseURL for restore.
	mainResp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	mainBody, _ := io.ReadAll(mainResp.Body)
	mainResp.Body.Close()
	if planCalls.Load() != 1 || strings.Contains(string(mainBody), "ad_1.ts") {
		t.Fatalf("main GET did not filter once: calls=%d body=%s", planCalls.Load(), mainBody)
	}

	// Expire the ordinary 2-minute playlist cache; restore must still succeed from adFrozen.
	p.mu.Lock()
	for k := range p.playlists {
		delete(p.playlists, k)
	}
	p.mu.Unlock()
	vodHitsBeforeRestore := vodHits.Load()

	restoredID, restoredURL, err := p.RegisterRestoredSession(id, 2, nil)
	if err != nil {
		t.Fatalf("RegisterRestoredSession failed after cache eviction: %v", err)
	}
	if restoredID == id {
		t.Fatal("restored session reused old session id")
	}
	restResp, err := http.Get(restoredURL)
	if err != nil {
		t.Fatal(err)
	}
	restBody, _ := io.ReadAll(restResp.Body)
	restResp.Body.Close()
	if vodHits.Load() != vodHitsBeforeRestore {
		t.Fatalf("restore refetched upstream playlist: before=%d after=%d", vodHitsBeforeRestore, vodHits.Load())
	}
	if !strings.Contains(string(restBody), "ad_1.ts") || strings.Contains(string(restBody), "sid="+id) || !strings.Contains(string(restBody), "sid="+restoredID) {
		t.Fatalf("restored playlist invalid or reused old sid: %s", restBody)
	}
	// Verify redirected baseURL resolved /nested/ad_1.ts with same-origin Authorization,
	// while cross-origin segment does NOT leak Authorization.
	restURIs := extractURIsFromM3U8(string(restBody))
	if len(restURIs) < 3 {
		t.Fatalf("expected restored URIs, got %v", restURIs)
	}
	adResp, err := http.Get(restURIs[0])
	if err != nil {
		t.Fatal(err)
	}
	adData, _ := io.ReadAll(adResp.Body)
	adResp.Body.Close()
	if adResp.StatusCode != http.StatusOK || string(adData) != "AD" {
		t.Fatalf("restored same-origin segment failed: status=%d body=%q", adResp.StatusCode, adData)
	}
	var crossURI string
	for _, u := range restURIs {
		if strings.Contains(u, "seg_12.ts") {
			crossURI = u
			break
		}
	}
	if crossURI == "" {
		t.Fatal("restored playlist missing cross-origin segment")
	}
	crossResp, err := http.Get(crossURI)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(crossResp.Body)
	crossResp.Body.Close()
	if authSawCredsOnCrossOrigin.Load() {
		t.Fatal("restored session leaked Authorization header to cross-origin segment")
	}
	rPlan, ok := p.AdPlan(restoredID)
	if !ok || rPlan.Status != AdStatusRestored || !rPlan.Timeline.IsIdentity() {
		t.Fatalf("restored plan mismatch: (%+v, %v)", rPlan, ok)
	}

	// 2. Master playlist and its child both bypass.
	mID, mURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/master.m3u8",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:m", Version: 1},
	})
	mr, err := http.Get(mURL)
	if err != nil {
		t.Fatal(err)
	}
	mBody, _ := io.ReadAll(mr.Body)
	mr.Body.Close()
	childURL := extractURIsFromM3U8(string(mBody))[0]
	cr, err := http.Get(childURL)
	if err != nil {
		t.Fatal(err)
	}
	cBody, _ := io.ReadAll(cr.Body)
	cr.Body.Close()
	if !strings.Contains(string(cBody), "ad_1.ts") || childHits.Load() != 1 {
		t.Fatalf("master child was not bypassed: hits=%d body=%s", childHits.Load(), cBody)
	}
	mPlan, _ := p.AdPlan(mID)
	if mPlan.Status != AdStatusBypassed || mPlan.BypassReason != BypassMasterPlaylist {
		t.Fatalf("master plan = %+v, want bypassed master_playlist", mPlan)
	}

	// 3. Live playlist is never frozen and continues refreshing.
	lID, lURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/live.m3u8",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:l", Version: 1},
	})
	for i := 1; i <= 2; i++ {
		lr, err := http.Get(lURL)
		if err != nil {
			t.Fatal(err)
		}
		lb, _ := io.ReadAll(lr.Body)
		lr.Body.Close()
		if !strings.Contains(string(lb), fmt.Sprintf("l%d.ts", i)) {
			t.Fatalf("live playlist stopped refreshing on call %d: %s", i, lb)
		}
	}
	lPlan, _ := p.AdPlan(lID)
	if lPlan.Status != AdStatusBypassed || lPlan.BypassReason != BypassLiveOrNoEndlist {
		t.Fatalf("live plan = %+v, want bypassed live_or_no_endlist", lPlan)
	}
}

func TestAdFilterProxyPartial206AndRemoveSessionLateResponse(t *testing.T) {
	playlist := buildProxyAdVODCleanIntro()
	entered := make(chan struct{})
	release := make(chan struct{})
	var partialHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/partial.m3u8":
			partialHits.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Header().Set("Content-Range", "bytes 0-19/200")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:6,\n")
		case "/slow.m3u8":
			close(entered)
			<-release
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, playlist)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	// (a) Persistent 206 Partial Content (retry still non-200) must never publish AdPlan.
	var partialPlanCalls atomic.Int32
	partID, partURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/partial.m3u8",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:p206", Version: 1},
		OnAdPlan:     func(AdPlan) { partialPlanCalls.Add(1) },
	})
	resp, err := http.Get(partURL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("persistent 206 status = %d, want 502", resp.StatusCode)
	}
	if partialHits.Load() < 2 {
		t.Fatalf("expected retry without Range on 206, hits=%d", partialHits.Load())
	}
	if partialPlanCalls.Load() != 0 {
		t.Fatalf("206 response unexpectedly published OnAdPlan: %d", partialPlanCalls.Load())
	}
	if _, ok := p.AdPlan(partID); ok {
		t.Fatal("206 response unexpectedly stored AdPlan")
	}

	// (b) RemoveSession while initial playlist request is in flight: late response
	// must not publish AdPlan, call OnAdPlan, or store playlist cache.
	var latePlanCalls atomic.Int32
	slowID, slowURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/slow.m3u8",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:late", Version: 1},
		OnAdPlan:     func(AdPlan) { latePlanCalls.Add(1) },
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, err := http.Get(slowURL)
		if err == nil {
			_, _ = io.ReadAll(r.Body)
			r.Body.Close()
		}
	}()
	<-entered
	p.RemoveSession(slowID)
	close(release)
	<-done

	if latePlanCalls.Load() != 0 {
		t.Fatalf("late response after RemoveSession called OnAdPlan: %d", latePlanCalls.Load())
	}
	if _, ok := p.AdPlan(slowID); ok {
		t.Fatal("late response after RemoveSession published AdPlan")
	}
	p.mu.RLock()
	for k := range p.playlists {
		if strings.HasPrefix(k, "u:"+slowID+"|") {
			p.mu.RUnlock()
			t.Fatalf("late response after RemoveSession polluted cache: %q", k)
		}
	}
	p.mu.RUnlock()
}

func TestAdFilterProxyNonHLSRootBypassRangePrefetchAndExtensionlessHLS(t *testing.T) {
	mp4Bytes := make([]byte, 2<<20) // 2 MiB synthetic MP4 for chunked prefetch
	copy(mp4Bytes, []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00})
	playlist := buildProxyAdVODCleanIntro()
	liveSeq := atomic.Int32{}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "movie.mp4", time.Time{}, bytes.NewReader(mp4Bytes))
		case "/stream":
			// Extensionless HLS served with generic octet-stream content type.
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "stream", time.Time{}, strings.NewReader(playlist))
		case "/stream.bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "stream.bin", time.Time{}, strings.NewReader(playlist))
		case "/live-noext":
			n := liveSeq.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:6.0,\nl%d.ts\n", n, n)
		case "/seg_01.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = io.WriteString(w, "TSSEG")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	// 1. Ordinary MP4 via /u?sid= with HEAD, preview, small Range, and full GET.
	var mp4Plans atomic.Int32
	var mp4BodyReturned atomic.Bool
	mp4ID, mp4URL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/movie.mp4",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:mp4", Version: 1},
		OnAdPlan: func(plan AdPlan) {
			if mp4BodyReturned.Load() {
				t.Errorf("non-HLS OnAdPlan fired after response body was returned")
			}
			if plan.Status != AdStatusBypassed || plan.BypassReason != BypassNotMediaPlaylist || !plan.Timeline.IsIdentity() {
				t.Errorf("unexpected non-HLS plan: %+v", plan)
			}
			mp4Plans.Add(1)
		},
	})
	headReq, _ := http.NewRequest(http.MethodHead, mp4URL, nil)
	if r, err := http.DefaultClient.Do(headReq); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
	}
	prevResp, err := http.Get(mp4URL + "&preview=1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(prevResp.Body)
	prevResp.Body.Close()
	if mp4Plans.Load() != 0 {
		t.Fatalf("HEAD or preview published non-HLS plan: %d", mp4Plans.Load())
	}

	// Range bytes=0-1 immediately publishes BypassNotMediaPlaylist once.
	rngReq, _ := http.NewRequest(http.MethodGet, mp4URL, nil)
	rngReq.Header.Set("Range", "bytes=0-1")
	rngResp, err := http.DefaultClient.Do(rngReq)
	if err != nil {
		t.Fatal(err)
	}
	rngBody, _ := io.ReadAll(rngResp.Body)
	rngResp.Body.Close()
	mp4BodyReturned.Store(true)
	if rngResp.StatusCode != http.StatusPartialContent || len(rngBody) != 2 {
		t.Fatalf("MP4 range response = %d len=%d", rngResp.StatusCode, len(rngBody))
	}
	if mp4Plans.Load() != 1 {
		t.Fatalf("MP4 range did not publish exactly one plan: %d", mp4Plans.Load())
	}
	// Follow-up Range bytes=100-199 must not overwrite or double-notify.
	rng2Req, _ := http.NewRequest(http.MethodGet, mp4URL, nil)
	rng2Req.Header.Set("Range", "bytes=100-199")
	rng2Resp, err := http.DefaultClient.Do(rng2Req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(rng2Resp.Body)
	rng2Resp.Body.Close()
	if mp4Plans.Load() != 1 {
		t.Fatalf("follow-up Range double-notified plan: %d", mp4Plans.Load())
	}
	// Unrelated segment path on the same session must not mutate plan.
	segResp, err := http.Get(p.wrapWithSID(mp4ID, upstream.URL+"/seg_01.ts"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(segResp.Body)
	segResp.Body.Close()
	if got, ok := p.AdPlan(mp4ID); !ok || got.Status != AdStatusBypassed || got.BypassReason != BypassNotMediaPlaylist {
		t.Fatalf("MP4 plan mutated after follow-up requests: (%+v, %v)", got, ok)
	}

	// 2. Dedicated /s/<id>/movie.mp4 with Prefetch: true (>= 1 MiB chunked prefetch + concurrent small Range).
	var pfPlans atomic.Int32
	pfID, pfURL := p.RegisterSession(SessionConfig{
		URL:          upstream.URL + "/movie.mp4",
		Filename:     "movie.mp4",
		Prefetch:     true,
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:pf", Version: 2},
		OnAdPlan: func(plan AdPlan) {
			if plan.Status != AdStatusBypassed || plan.BypassReason != BypassNotMediaPlaylist {
				t.Errorf("unexpected prefetch bypass plan: %+v", plan)
			}
			pfPlans.Add(1)
		},
	})
	var wg sync.WaitGroup
	var pfErrs atomic.Int32
	wg.Go(func() {
		r, err := http.Get(pfURL)
		if err != nil {
			pfErrs.Add(1)
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || n != int64(len(mp4Bytes)) {
			pfErrs.Add(1)
		}
	})
	wg.Go(func() {
		req, _ := http.NewRequest(http.MethodGet, pfURL, nil)
		req.Header.Set("Range", "bytes=0-65535")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			pfErrs.Add(1)
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusPartialContent || n != 65536 {
			pfErrs.Add(1)
		}
	})
	wg.Wait()
	if pfErrs.Load() != 0 {
		t.Fatalf("concurrent prefetch MP4 requests failed: %d", pfErrs.Load())
	}
	if pfPlans.Load() != 1 {
		t.Fatalf("prefetch MP4 published %d plans, want 1", pfPlans.Load())
	}
	if got, ok := p.AdPlan(pfID); !ok || got.Status != AdStatusBypassed || got.BypassReason != BypassNotMediaPlaylist {
		t.Fatalf("prefetch MP4 plan mismatch: (%+v, %v)", got, ok)
	}

	// 3. Extensionless HLS with octet-stream: 2-byte Range probe "#E" must NOT bypass prematurely.
	var extPlans atomic.Int32
	extID, extURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/stream",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:ext", Version: 3},
		OnAdPlan: func(plan AdPlan) {
			if plan.Status != AdStatusFiltered {
				t.Errorf("extensionless HLS premature/wrong plan: %+v", plan)
			}
			extPlans.Add(1)
		},
	})
	probeReq, _ := http.NewRequest(http.MethodGet, extURL, nil)
	probeReq.Header.Set("Range", "bytes=0-1")
	probeResp, err := http.DefaultClient.Do(probeReq)
	if err != nil {
		t.Fatal(err)
	}
	probeBody, _ := io.ReadAll(probeResp.Body)
	probeResp.Body.Close()
	if string(probeBody) != "#E" {
		t.Fatalf("expected truncated '#E' probe, got %q", probeBody)
	}
	if extPlans.Load() != 0 {
		t.Fatalf("truncated '#E' probe prematurely published plan")
	}
	fullResp, err := http.Get(extURL)
	if err != nil {
		t.Fatal(err)
	}
	fullBody, _ := io.ReadAll(fullResp.Body)
	fullResp.Body.Close()
	if strings.Contains(string(fullBody), "ad_1.ts") || extPlans.Load() != 1 {
		t.Fatalf("extensionless HLS was not filtered cleanly: plans=%d body=%s", extPlans.Load(), fullBody)
	}
	if got, ok := p.AdPlan(extID); !ok || got.Status != AdStatusFiltered {
		t.Fatalf("extensionless HLS plan mismatch: (%+v, %v)", got, ok)
	}

	// 4. Extensionless HLS routed via /s/<id>/stream.bin with Prefetch: true falls back and filters.
	var pfExtPlans atomic.Int32
	pfExtID, pfExtURL := p.RegisterSession(SessionConfig{
		URL:          upstream.URL + "/stream.bin",
		Filename:     "stream.bin",
		Prefetch:     true,
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:pfext", Version: 4},
		OnAdPlan: func(plan AdPlan) {
			if plan.Status != AdStatusFiltered {
				t.Errorf("prefetch extensionless HLS wrong plan: %+v", plan)
			}
			pfExtPlans.Add(1)
		},
	})
	pfExtResp, err := http.Get(pfExtURL)
	if err != nil {
		t.Fatal(err)
	}
	pfExtBody, _ := io.ReadAll(pfExtResp.Body)
	pfExtResp.Body.Close()
	if strings.Contains(string(pfExtBody), "ad_1.ts") || pfExtPlans.Load() != 1 {
		t.Fatalf("prefetch extensionless HLS was not filtered: plans=%d body=%s", pfExtPlans.Load(), pfExtBody)
	}
	if got, ok := p.AdPlan(pfExtID); !ok || got.Status != AdStatusFiltered {
		t.Fatalf("prefetch extensionless HLS plan mismatch: (%+v, %v)", got, ok)
	}

	// 5. Extensionless live playlist refresh never overwrites the published plan or double-notifies.
	var livePlans atomic.Int32
	liveID, liveURL := p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:          upstream.URL + "/live-noext",
		PlaybackKind: PlaybackKindEpisode,
		AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:live", Version: 5},
		OnAdPlan:     func(AdPlan) { livePlans.Add(1) },
	})
	for i := range 2 {
		r, err := http.Get(liveURL)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if !strings.Contains(string(b), fmt.Sprintf("l%d.ts", i+1)) {
			t.Fatalf("live-noext did not refresh on attempt %d: %s", i+1, b)
		}
	}
	if livePlans.Load() != 1 {
		t.Fatalf("live-noext double-notified plan: %d", livePlans.Load())
	}
	if got, ok := p.AdPlan(liveID); !ok || got.Status != AdStatusBypassed || got.BypassReason != BypassLiveOrNoEndlist {
		t.Fatalf("live-noext plan mismatch: (%+v, %v)", got, ok)
	}
}

func TestAdFilterProxySafeSingleVariantMasterFlowAndRestore(t *testing.T) {
	var rb strings.Builder
	rb.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	rb.WriteString("#EXT-X-KEY:METHOD=NONE\n#EXT-X-CUE-OUT:20\n#EXTINF:10.0,\ninsert/ad_1.ts\n#EXTINF:10.0,\ninsert/ad_2.ts\n#EXT-X-CUE-IN\n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&rb, "#EXTINF:10.0,\nseg_%02d.ts\n", i)
	}
	rb.WriteString("#EXT-X-ENDLIST\n")
	relChild := rb.String()

	var crossSawCreds atomic.Bool
	cross := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			crossSawCreds.Store(true)
		}
		_, _ = io.WriteString(w, "CROSS")
	}))
	defer cross.Close()

	runMode := func(name string, useSessionRoute bool) {
		t.Run(name, func(t *testing.T) {
			var masterHits, childHits, adHits, seg2Hits atomic.Int32
			masterGate := make(chan struct{})
			childGate := make(chan struct{})
			var gateMaster, gateChild, masterGated, childGated atomic.Bool
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/entry/master.m3u8":
					http.Redirect(w, r, "/redir/master.m3u8", http.StatusFound)
				case "/redir/master.m3u8":
					if r.Method == http.MethodGet && r.Header.Get("X-Mode") == "on" && gateMaster.Load() && masterHits.Add(1) == 1 {
						masterGated.Store(true)
						<-masterGate
					}
					w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
					_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-STREAM-INF:BANDWIDTH=1200000,CLOSED-CAPTIONS=NONE\nsub/index.m3u8\n")
				case "/redir/sub/index.m3u8":
					http.Redirect(w, r, "/cdn/v2/playlist.m3u8", http.StatusFound)
				case "/cdn/v2/playlist.m3u8":
					if r.Method == http.MethodGet && r.Header.Get("X-Mode") == "on" && gateChild.Load() && childHits.Add(1) == 1 {
						childGated.Store(true)
						<-childGate
					}
					w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
					_, _ = io.WriteString(w, strings.Replace(relChild, "seg_12.ts", cross.URL+"/seg_12.ts", 1))
				case "/cdn/v2/insert/ad_1.ts", "/cdn/v2/insert/ad_2.ts":
					adHits.Add(1)
					if r.Header.Get("Authorization") != "Bearer master-tok" {
						http.Error(w, "missing auth", http.StatusUnauthorized)
						return
					}
					_, _ = io.WriteString(w, "AD")
				case "/cdn/v2/seg_02.ts":
					seg2Hits.Add(1)
					_, _ = io.WriteString(w, "SEG2")
				default:
					_, _ = io.WriteString(w, "OK")
				}
			}))
			defer srv.Close()

			p, err := Start(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()

			var plans atomic.Int32
			register := func(cfg SessionConfig) (string, string) {
				if useSessionRoute {
					cfg.Filename = "master.m3u8"
					return p.RegisterSession(cfg)
				}
				return p.RegisterWrapSessionWithConfig(cfg)
			}
			onID, onURL := register(SessionConfig{
				URL:          srv.URL + "/entry/master.m3u8",
				Headers:      map[string]string{"X-Mode": "on", "Authorization": "Bearer master-tok"},
				PlaybackKind: PlaybackKindEpisode,
				AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:sv", Version: 1},
				OnAdPlan:     func(AdPlan) { plans.Add(1) },
			})
			offID, offURL := register(SessionConfig{
				URL:          srv.URL + "/entry/master.m3u8",
				Headers:      map[string]string{"X-Mode": "off", "Authorization": "Bearer off-tok"},
				PlaybackKind: PlaybackKindEpisode,
				AdPolicy:     AdPolicy{Enabled: false, SiteID: "site:sv", Version: 2},
			})

			// HEAD and preview before main GET do not mutate plan.
			hReq, _ := http.NewRequest(http.MethodHead, onURL, nil)
			if r, err := http.DefaultClient.Do(hReq); err != nil {
				t.Fatal(err)
			} else {
				r.Body.Close()
			}
			prevSep := "&"
			if !strings.Contains(onURL, "?") {
				prevSep = "?"
			}
			if r, err := http.Get(onURL + prevSep + "preview=1"); err != nil {
				t.Fatal(err)
			} else {
				_, _ = io.ReadAll(r.Body)
				r.Body.Close()
			}
			if plans.Load() != 0 {
				t.Fatalf("HEAD/preview published plan: %d", plans.Load())
			}

			// Concurrent master GETs coalesce to 1 upstream hit and publish NO plan yet.
			gateMaster.Store(true)
			var wg sync.WaitGroup
			masterBodies := make([]string, 3)
			for i := range 3 {
				wg.Go(func() {
					r, err := http.Get(onURL)
					if err != nil {
						t.Errorf("master GET %d: %v", i, err)
						return
					}
					b, _ := io.ReadAll(r.Body)
					r.Body.Close()
					masterBodies[i] = string(b)
				})
			}
			deadline := time.Now().Add(2 * time.Second)
			for !masterGated.Load() && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(30 * time.Millisecond)
			close(masterGate)
			wg.Wait()

			if masterHits.Load() != 1 || plans.Load() != 0 {
				t.Fatalf("master single-flight mismatch: hits=%d plans=%d", masterHits.Load(), plans.Load())
			}
			if _, ok := p.AdPlan(onID); ok {
				t.Fatal("master GET prematurely published AdPlan")
			}
			childURIs := extractURIsFromM3U8(masterBodies[0])
			if len(childURIs) != 1 {
				t.Fatalf("expected 1 wrapped child URI, got %v", childURIs)
			}
			childURL := childURIs[0]

			// Concurrent child GETs coalesce to 1 upstream hit and publish 1 filtered plan.
			gateChild.Store(true)
			childBodies := make([]string, 3)
			for i := range 3 {
				wg.Go(func() {
					r, err := http.Get(childURL)
					if err != nil {
						t.Errorf("child GET %d: %v", i, err)
						return
					}
					b, _ := io.ReadAll(r.Body)
					r.Body.Close()
					childBodies[i] = string(b)
				})
			}
			deadline = time.Now().Add(2 * time.Second)
			for !childGated.Load() && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(30 * time.Millisecond)
			close(childGate)
			wg.Wait()

			if childHits.Load() != 1 || plans.Load() != 1 {
				t.Fatalf("child single-flight mismatch: hits=%d plans=%d", childHits.Load(), plans.Load())
			}
			if strings.Contains(childBodies[0], "ad_1.ts") || strings.Contains(childBodies[0], "EXT-X-KEY") {
				t.Fatalf("filtered child leaked ad or METHOD=NONE: %s", childBodies[0])
			}
			plan, ok := p.AdPlan(onID)
			if !ok || plan.Status != AdStatusFiltered || plan.OrigDuration != 140*time.Second || plan.PlaybackDuration != 120*time.Second {
				t.Fatalf("unexpected child plan: (%+v, %v)", plan, ok)
			}

			// Prefetch fetches kept seg_02, never removed ad_1/ad_2.
			firstKept := extractURIsFromM3U8(childBodies[0])[0]
			r0, err := http.Get(firstKept)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(r0.Body)
			r0.Body.Close()
			deadline = time.Now().Add(2 * time.Second)
			for seg2Hits.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if seg2Hits.Load() == 0 || adHits.Load() != 0 {
				t.Fatalf("prefetch mismatch: seg2Hits=%d adHits=%d", seg2Hits.Load(), adHits.Load())
			}

			// Off session for exact same master stays isolated and keeps ads.
			offMR, err := http.Get(offURL)
			if err != nil {
				t.Fatal(err)
			}
			offMB, _ := io.ReadAll(offMR.Body)
			offMR.Body.Close()
			offChild := extractURIsFromM3U8(string(offMB))[0]
			offCR, err := http.Get(offChild)
			if err != nil {
				t.Fatal(err)
			}
			offCB, _ := io.ReadAll(offCR.Body)
			offCR.Body.Close()
			if !strings.Contains(string(offCB), "ad_1.ts") {
				t.Fatalf("off session child was filtered: %s", offCB)
			}
			if offPlan, ok := p.AdPlan(offID); !ok || offPlan.Status != AdStatusDisabled {
				t.Fatalf("off plan mismatch: (%+v, %v)", offPlan, ok)
			}

			// Evict cache; restore must rebuild from redirected CHILD snapshot with 0 upstream hits.
			p.mu.Lock()
			for k := range p.playlists {
				delete(p.playlists, k)
			}
			p.mu.Unlock()
			childHitsBefore := childHits.Load()
			masterHitsBefore := masterHits.Load()

			restID, restURL, err := p.RegisterRestoredSession(onID, 2, nil)
			if err != nil {
				t.Fatalf("RegisterRestoredSession failed: %v", err)
			}
			restR, err := http.Get(restURL)
			if err != nil {
				t.Fatal(err)
			}
			restBody, _ := io.ReadAll(restR.Body)
			restR.Body.Close()
			if childHits.Load() != childHitsBefore || masterHits.Load() != masterHitsBefore {
				t.Fatalf("restore refetched upstream playlists: master %d->%d child %d->%d",
					masterHitsBefore, masterHits.Load(), childHitsBefore, childHits.Load())
			}
			if !strings.Contains(string(restBody), "ad_1.ts") || strings.Contains(string(restBody), onID) || !strings.Contains(string(restBody), restID) {
				t.Fatalf("restored child playlist invalid: %s", restBody)
			}
			restURIs := extractURIsFromM3U8(string(restBody))
			adR, err := http.Get(restURIs[0])
			if err != nil {
				t.Fatal(err)
			}
			adBody, _ := io.ReadAll(adR.Body)
			adR.Body.Close()
			if adR.StatusCode != http.StatusOK || string(adBody) != "AD" {
				t.Fatalf("restored redirected child same-origin segment failed: %d %q", adR.StatusCode, adBody)
			}
			var crossURI string
			for _, u := range restURIs {
				if strings.Contains(u, "seg_12.ts") {
					crossURI = u
					break
				}
			}
			if crossURI == "" {
				t.Fatal("restored child missing cross-origin segment")
			}
			crossR, err := http.Get(crossURI)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(crossR.Body)
			crossR.Body.Close()
			if crossSawCreds.Load() {
				t.Fatal("restored single-variant session leaked Authorization cross-origin")
			}
		})
	}
	runMode("wrap_u_route", false)
	runMode("session_s_route", true)

	// Unsafe master and unsafe child variants all bypass cleanly.
	t.Run("unsafe_masters_and_children_bypass", func(t *testing.T) {
		cases := []struct {
			name       string
			master     string
			child      string
			wantReason string
			checkChild bool
		}{
			{
				name:       "multi_variant",
				master:     "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nc.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=1600000\nc2.m3u8\n",
				wantReason: BypassMasterPlaylist,
			},
			{
				name:       "ext_x_media",
				master:     "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"zh\",URI=\"aud.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=800000,AUDIO=\"a\"\nc.m3u8\n",
				wantReason: BypassAlternativeMedia,
			},
			{
				name:       "session_key",
				master:     "#EXTM3U\n#EXT-X-SESSION-KEY:METHOD=AES-128,URI=\"k.bin\"\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nc.m3u8\n",
				wantReason: BypassEncrypted,
			},
			{
				name:       "nested_single_variant",
				master:     "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nc.m3u8\n",
				child:      "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=600000\ngrandchild.m3u8\n",
				wantReason: BypassMasterPlaylist,
				checkChild: true,
			},
			{
				name:       "encrypted_child",
				master:     "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nc.m3u8\n",
				child:      "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-KEY:METHOD=AES-128,URI=\"k.bin\"\n#EXTINF:6.0,\na.ts\n#EXT-X-ENDLIST\n",
				wantReason: BypassEncrypted,
				checkChild: true,
			},
			{
				name:       "live_child",
				master:     "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nc.m3u8\n",
				child:      "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nlive.ts\n",
				wantReason: BypassLiveOrNoEndlist,
				checkChild: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
					if r.URL.Path == "/m.m3u8" {
						_, _ = io.WriteString(w, tc.master)
						return
					}
					_, _ = io.WriteString(w, tc.child)
				}))
				defer srv.Close()
				p, err := Start(nil)
				if err != nil {
					t.Fatal(err)
				}
				defer p.Close()
				id, urlStr := p.RegisterWrapSessionWithConfig(SessionConfig{
					URL:          srv.URL + "/m.m3u8",
					PlaybackKind: PlaybackKindEpisode,
					AdPolicy:     AdPolicy{Enabled: true, SiteID: "site:u", Version: 1},
				})
				mr, err := http.Get(urlStr)
				if err != nil {
					t.Fatal(err)
				}
				mb, _ := io.ReadAll(mr.Body)
				mr.Body.Close()
				if tc.checkChild {
					if _, ok := p.AdPlan(id); ok {
						t.Fatal("safe master prematurely published plan before child fetch")
					}
					cr, err := http.Get(extractURIsFromM3U8(string(mb))[0])
					if err != nil {
						t.Fatal(err)
					}
					_, _ = io.ReadAll(cr.Body)
					cr.Body.Close()
				}
				got, ok := p.AdPlan(id)
				if !ok || got.Status != AdStatusBypassed || got.BypassReason != tc.wantReason {
					t.Fatalf("plan = (%+v, %v), want bypassed %s", got, ok, tc.wantReason)
				}
			})
		}
	})
}
