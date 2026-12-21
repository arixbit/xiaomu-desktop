package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSessionPrefetchFallsBackBeforeWritingUnexpectedRange(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 2*prefetchChunkSize)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 1-%d/%d", prefetchChunkSize, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(bytes.Repeat([]byte("y"), prefetchChunkSize))
	}))
	defer upstream.Close()
	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	_, localURL := p.RegisterSession(SessionConfig{URL: upstream.URL + "/movie.mp4", Prefetch: true})
	resp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("prefetch with wrong first range: length=%d err=%v, want %d correct bytes", len(got), err, len(payload))
	}
}

func TestSessionPrefetchDoesNotAppendUnexpectedChunk(t *testing.T) {
	first := bytes.Repeat([]byte("x"), prefetchChunkSize)
	for _, result := range []string{"full response", "different range", "different total", "short body", "long body"} {
		t.Run(result, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == fmt.Sprintf("bytes=0-%d", prefetchChunkSize-1) {
					w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", prefetchChunkSize-1, 2*prefetchChunkSize))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(first)
					return
				}
				if result == "full response" {
					_, _ = w.Write(first)
					return
				}
				start, total, length := prefetchChunkSize, 2*prefetchChunkSize, prefetchChunkSize
				switch result {
				case "different range":
					start--
				case "different total":
					total++
				case "short body":
					length--
				case "long body":
					length++
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, 2*prefetchChunkSize-1, total))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(bytes.Repeat([]byte("y"), length))
			}))
			defer upstream.Close()
			p, err := Start(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			_, localURL := p.RegisterSession(SessionConfig{URL: upstream.URL + "/movie.mp4", Prefetch: true})
			resp, err := http.Get(localURL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			if err != io.ErrUnexpectedEOF || !bytes.Equal(got, first) {
				t.Fatalf("prefetch with %s: length=%d err=%v, want %d verified bytes and %v", result, len(got), err, len(first), io.ErrUnexpectedEOF)
			}
		})
	}
}

func TestSessionRefreshCoalescesConcurrentRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var calls atomic.Int32
		s := &proxySession{refresh: func(context.Context) (string, map[string]string, error) {
			calls.Add(1)
			<-gate
			return "https://example.com/refreshed", nil, nil
		}}
		for range 3 {
			go func() {
				target, _, ok := s.tryRefresh(t.Context())
				if !ok || target != "https://example.com/refreshed" {
					t.Errorf("tryRefresh: target=%q ok=%v, want refreshed URL and success", target, ok)
				}
			}()
		}
		synctest.Wait()
		if got := calls.Load(); got != 1 {
			t.Errorf("concurrent tryRefresh called upstream %d times, want 1", got)
		}
		close(gate)
		synctest.Wait()
	})
}

func TestSessionRefreshRetriesAfterOwnerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		s := &proxySession{refresh: func(ctx context.Context) (string, map[string]string, error) {
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return "", nil, ctx.Err()
			}
			return "https://example.com/refreshed", nil, nil
		}}
		owner, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			if _, _, ok := s.tryRefresh(owner); ok {
				t.Error("tryRefresh with cancelled owner succeeded, want failure")
			}
		}()
		synctest.Wait()
		go func() {
			target, _, ok := s.tryRefresh(t.Context())
			if !ok || target != "https://example.com/refreshed" {
				t.Errorf("tryRefresh for live waiter: target=%q ok=%v, want refreshed URL and success", target, ok)
			}
		}()
		synctest.Wait()
		if got := calls.Load(); got != 1 {
			t.Errorf("tryRefresh before owner cancellation called upstream %d times, want 1", got)
		}
		cancel()
		synctest.Wait()
		if got := calls.Load(); got != 2 {
			t.Errorf("tryRefresh after owner cancellation called upstream %d times, want 2", got)
		}
	})
}

func TestSessionRoutingHeadersRefreshAndHLS(t *testing.T) {
	var expired atomic.Bool
	expired.Store(true)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "sid=fresh" && expired.Load() && r.URL.Path == "/old.m3u8" {
			http.Error(w, "expired", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/fresh.m3u8":
			if r.Header.Get("Cookie") != "sid=fresh" || r.Header.Get("Referer") != "https://pan.example.com/" {
				http.Error(w, "bad headers", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:5.0,\nseg0.ts\n"))
		case "/seg0.ts":
			if r.Header.Get("Cookie") != "sid=fresh" {
				http.Error(w, "missing cookie on segment", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("SEGMENT-BYTES"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	p, err := Start(map[string]string{"Referer": "https://other.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	id, localURL := p.RegisterSession(SessionConfig{
		URL:      upstream.URL + "/old.m3u8",
		Headers:  map[string]string{"Cookie": "sid=old", "Referer": "https://pan.example.com/"},
		Filename: "4k.m3u8",
		Refresh: func(context.Context) (string, map[string]string, error) {
			expired.Store(false)
			return upstream.URL + "/fresh.m3u8", map[string]string{
				"Cookie":  "sid=fresh",
				"Referer": "https://pan.example.com/",
			}, nil
		},
	})
	if !strings.HasSuffix(localURL, "/4k.m3u8") {
		t.Fatalf("expected filename preserved in local URL, got %s", localURL)
	}

	resp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	var segURL string
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "http://") {
			segURL = strings.TrimSpace(line)
		}
	}
	if !strings.Contains(segURL, "/s/"+id+"/sub?url=") {
		t.Fatalf("segment URL did not stay in session route: %s", segURL)
	}

	segResp, err := http.Get(segURL)
	if err != nil {
		t.Fatal(err)
	}
	segData, _ := io.ReadAll(segResp.Body)
	segResp.Body.Close()
	if segResp.StatusCode != http.StatusOK || string(segData) != "SEGMENT-BYTES" {
		t.Fatalf("segment status=%d data=%q", segResp.StatusCode, segData)
	}

	p.RemoveSession(id)
	gone, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	gone.Body.Close()
	if gone.StatusCode != http.StatusNotFound {
		t.Fatalf("removed session returned %d, want 404", gone.StatusCode)
	}
}

func TestSessionRangePrefetchIntegrityAndSeek(t *testing.T) {
	payload := make([]byte, 3*1024*1024+12345) // > 3 MiB across 4 prefetch chunks
	_, _ = rand.Read(payload)

	var rangeRequests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "token=ok" {
			http.Error(w, "unauthorized", http.StatusForbidden)
			return
		}
		if r.Header.Get("Range") != "" {
			rangeRequests.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "movie.mp4", time.Unix(0, 0), bytes.NewReader(payload))
	}))
	defer upstream.Close()

	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	_, localURL := p.RegisterSession(SessionConfig{
		URL:      upstream.URL + "/movie.mp4",
		Headers:  map[string]string{"Cookie": "token=ok"},
		Filename: "4K原画.mp4",
		Prefetch: true,
	})

	// 1. Full stream via concurrent range prefetch.
	resp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("full prefetch mismatch: status=%d len=%d want=%d", resp.StatusCode, len(got), len(payload))
	}
	if rangeRequests.Load() < 3 {
		t.Fatalf("expected multi-chunk range prefetch requests, got %d", rangeRequests.Load())
	}

	// 2. Mid-file range seek spanning multiple chunks.
	req, _ := http.NewRequest(http.MethodGet, localURL, nil)
	req.Header.Set("Range", "bytes=1500000-")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got2, err := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusPartialContent || !bytes.Equal(got2, payload[1500000:]) {
		t.Fatalf("seek prefetch mismatch: status=%d len=%d want=%d", resp2.StatusCode, len(got2), len(payload)-1500000)
	}
}

func TestPreviewBypassesPrefetchAndCachesVODPlaylist(t *testing.T) {
	payload := make([]byte, 2*1024*1024+4096)
	_, _ = rand.Read(payload)

	var mp4Reqs, vodM3U8Reqs, liveM3U8Reqs atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie.mp4":
			mp4Reqs.Add(1)
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "movie.mp4", time.Unix(0, 0), bytes.NewReader(payload))
		case "/vod.m3u8":
			vodM3U8Reqs.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\nseg0.ts\n#EXT-X-ENDLIST\n")
		case "/live.m3u8":
			liveM3U8Reqs.Add(1)
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\nseg0.ts\n")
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

	// 1. Preview request (?preview=1) on a prefetch-enabled MP4 session bypasses
	// multi-chunk prefetch and issues only a single direct upstream request.
	_, mp4URL := p.RegisterSession(SessionConfig{
		URL:      upstream.URL + "/movie.mp4",
		Filename: "movie.mp4",
		Prefetch: true,
	})
	resp, err := http.Get(mp4URL + "?preview=1")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !bytes.Equal(body, payload) {
		t.Fatalf("preview direct stream failed: status=%d err=%v len=%d", resp.StatusCode, err, len(body))
	}
	if got := mp4Reqs.Load(); got != 1 {
		t.Fatalf("preview request unexpectedly triggered prefetch chunks: upstream requests=%d, want 1", got)
	}

	// 2. VOD playlist (#EXT-X-ENDLIST) is cached across main + preview requests
	// and invalidated when session is removed.
	vodID, vodURL := p.RegisterSession(SessionConfig{
		URL:      upstream.URL + "/vod.m3u8",
		Filename: "vod.m3u8",
	})
	for _, u := range []string{vodURL, vodURL + "?preview=1"} {
		r, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || !strings.Contains(string(b), "#EXT-X-ENDLIST") {
			t.Fatalf("vod playlist failed for %s: status=%d body=%s", u, r.StatusCode, b)
		}
	}
	if got := vodM3U8Reqs.Load(); got != 1 {
		t.Fatalf("VOD playlist not cached: upstream hits=%d, want 1", got)
	}
	p.RemoveSession(vodID)

	// 3. Live playlist (no #EXT-X-ENDLIST / #EXT-X-STREAM-INF) is NEVER cached.
	liveURL := p.Wrap(upstream.URL + "/live.m3u8")
	for range 2 {
		r, err := http.Get(liveURL)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}
	if got := liveM3U8Reqs.Load(); got != 2 {
		t.Fatalf("live playlist was wrongly cached: upstream hits=%d, want 2", got)
	}
}

func TestSessionSubRequestPreservesRangeForSingleFileHLS(t *testing.T) {
	var ranges []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5,\n#EXT-X-BYTERANGE:4@0\nclip.ts\n#EXT-X-ENDLIST\n")
		case "/clip.ts":
			ranges = append(ranges, r.Header.Get("Range"))
			http.ServeContent(w, r, "clip.ts", time.Unix(0, 0), strings.NewReader("AAAABBBB"))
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

	_, localURL := p.RegisterSession(SessionConfig{
		URL:      upstream.URL + "/stream.m3u8",
		Filename: "stream.m3u8",
	})
	playlistResp, err := http.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	playlistBody, err := io.ReadAll(playlistResp.Body)
	playlistResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var segmentURL string
	for _, line := range strings.Split(string(playlistBody), "\n") {
		if strings.HasPrefix(line, "http://") {
			segmentURL = strings.TrimSpace(line)
			break
		}
	}
	if segmentURL == "" {
		t.Fatalf("rewritten playlist has no segment URL: %q", playlistBody)
	}

	req, err := http.NewRequest(http.MethodGet, segmentURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=4-7")
	segmentResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	segmentBody, err := io.ReadAll(segmentResp.Body)
	segmentResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("status=%d upstreamRanges=%v body=%q", segmentResp.StatusCode, ranges, segmentBody)
	if segmentResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status=%d, want 206", segmentResp.StatusCode)
	}
	if got, want := string(segmentBody), "BBBB"; got != want {
		t.Fatalf("body=%q, want %q", got, want)
	}
	if len(ranges) != 1 || ranges[0] != "bytes=4-7" {
		t.Fatalf("upstream ranges=%v, want [bytes=4-7]", ranges)
	}
}
