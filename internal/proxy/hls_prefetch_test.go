package proxy

import (
	"bytes"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

func TestPrefetchHTTPClientDisablesHTTP2ForParallelLanes(t *testing.T) {
	c := newPrefetchHTTPClient()
	defer c.CloseIdleConnections()
	trWrapper, ok := c.Transport.(*httpx.TracingRoundTripper)
	if !ok {
		t.Fatalf("unexpected transport type %T", c.Transport)
	}
	tr, ok := trWrapper.Base.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected base transport type %T", trWrapper.Base)
	}
	if tr.ForceAttemptHTTP2 {
		t.Fatal("prefetch transport should disable ForceAttemptHTTP2 so workers open parallel TCP lanes")
	}
	if tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 {
		t.Fatalf("prefetch transport TLSNextProto = %v, want non-nil empty map", tr.TLSNextProto)
	}
	if tr.ReadBufferSize < 128<<10 {
		t.Fatalf("prefetch transport ReadBufferSize = %d, want >= 128 KiB", tr.ReadBufferSize)
	}
}

func TestSessionRangePrefetchRetriesTransient503(t *testing.T) {
	payload := make([]byte, 3*prefetchChunkSize+4321)
	_, _ = rand.Read(payload)

	var failedOnce atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" && !strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			if failedOnce.CompareAndSwap(false, true) {
				http.Error(w, "temporary overload", http.StatusServiceUnavailable)
				return
			}
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "4k.mp4", time.Unix(0, 0), bytes.NewReader(payload))
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	_, localURL := p.RegisterSession(SessionConfig{
		URL:      upstream.URL + "/4k.mp4",
		Filename: "4k.mp4",
		Prefetch: true,
	})
	resp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("stream failed despite retryable 503: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("body mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	if !failedOnce.Load() {
		t.Fatal("expected test server to inject one 503")
	}
}

func TestVODHLSSegmentPrefetchHitsCacheAndSkipsLive(t *testing.T) {
	var seg1Hits, seg2Hits, live1Hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vod.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg0.ts\n#EXTINF:4.0,\nseg1.ts\n#EXTINF:4.0,\nseg2.ts\n#EXT-X-ENDLIST\n")
		case "/seg0.ts":
			_, _ = io.WriteString(w, "VOD-SEG-0")
		case "/seg1.ts":
			seg1Hits.Add(1)
			_, _ = io.WriteString(w, "VOD-SEG-1")
		case "/seg2.ts":
			seg2Hits.Add(1)
			_, _ = io.WriteString(w, "VOD-SEG-2")
		case "/live.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nlive0.ts\n#EXTINF:4.0,\nlive1.ts\n")
		case "/live0.ts":
			_, _ = io.WriteString(w, "LIVE-SEG-0")
		case "/live1.ts":
			live1Hits.Add(1)
			_, _ = io.WriteString(w, "LIVE-SEG-1")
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

	// 1. Fetch VOD playlist so proxy registers segment order.
	resp, err := http.Get(p.Wrap(upstream.URL + "/vod.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	plBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	var segURLs []string
	for _, line := range strings.Split(string(plBody), "\n") {
		if strings.HasPrefix(line, "http://") {
			segURLs = append(segURLs, strings.TrimSpace(line))
		}
	}
	if len(segURLs) != 3 {
		t.Fatalf("expected 3 rewritten VOD segment URLs, got %d", len(segURLs))
	}

	// Requesting seg0 triggers background prefetch of seg1 and seg2.
	r0, err := http.Get(segURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	d0, _ := io.ReadAll(r0.Body)
	r0.Body.Close()
	if string(d0) != "VOD-SEG-0" {
		t.Fatalf("seg0 = %q", d0)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (seg1Hits.Load() == 0 || seg2Hits.Load() == 0) {
		time.Sleep(10 * time.Millisecond)
	}
	if seg1Hits.Load() != 1 || seg2Hits.Load() != 1 {
		t.Fatalf("expected seg1 and seg2 prefetched once, got seg1=%d seg2=%d", seg1Hits.Load(), seg2Hits.Load())
	}

	// Fetching seg1 should be served from prefetch cache without hitting upstream again.
	r1, err := http.Get(segURLs[1])
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := io.ReadAll(r1.Body)
	r1.Body.Close()
	if string(d1) != "VOD-SEG-1" {
		t.Fatalf("seg1 = %q", d1)
	}
	if seg1Hits.Load() != 1 {
		t.Fatalf("seg1 hit upstream %d times, want 1 (served from prefetch cache)", seg1Hits.Load())
	}

	// 2. Live playlist (no #EXT-X-ENDLIST) must NOT prefetch future segments.
	lr, err := http.Get(p.Wrap(upstream.URL + "/live.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	lBody, _ := io.ReadAll(lr.Body)
	lr.Body.Close()
	var liveURLs []string
	for _, line := range strings.Split(string(lBody), "\n") {
		if strings.HasPrefix(line, "http://") {
			liveURLs = append(liveURLs, strings.TrimSpace(line))
		}
	}
	lr0, err := http.Get(liveURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(lr0.Body)
	lr0.Body.Close()
	time.Sleep(80 * time.Millisecond)
	if live1Hits.Load() != 0 {
		t.Fatalf("live playlist unexpectedly prefetched live1.ts (%d hits)", live1Hits.Load())
	}
}
