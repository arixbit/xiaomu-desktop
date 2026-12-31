package proxy

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

const (
	prefetchChunkSize    = 1 << 20 // 1 MiB per ranged upstream chunk
	prefetchWorkers      = 6       // 6 independent HTTP/1.1 TCP lanes for per-connection throttled hosts
	prefetchWindow       = 16      // max in-flight/buffered chunks (~16 MiB cap per stream)
	prefetchChunkRetries = 2       // bounded retries on transient errors or 429/503
)

// servePrefetch accelerates large non-HLS range streams (such as cloud-drive 4K MP4/MKV
// files throttled per connection) using bounded concurrent range reads.
// Returns true if the response was completely handled; false falls back to direct proxy.
func (p *Proxy) servePrefetch(w http.ResponseWriter, r *http.Request, sess *proxySession, target string, headers boundHeaders, releaseFlight func()) bool {
	reqStart, reqEnd, hasRange, ok := parseSingleByteRange(r.Header.Get("Range"))
	if !ok {
		return false
	}
	if !hasRange {
		reqStart, reqEnd = 0, -1
	}
	// Small explicit probes (e.g. player reading initial 64 KiB header or trailer) do not need chunking.
	if reqEnd >= 0 && reqEnd-reqStart < prefetchChunkSize {
		return false
	}

	firstEnd := reqStart + min(prefetchChunkSize-1, math.MaxInt64-reqStart)
	if reqEnd >= 0 && reqEnd < firstEnd {
		firstEnd = reqEnd
	}
	firstRange := fmt.Sprintf("bytes=%d-%d", reqStart, firstEnd)
	resp, err := p.doPrefetchRequest(r.Context(), target, headers, firstRange)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return true
		}
		return false
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		if newURL, newHdr, refreshed := sess.tryRefresh(r.Context()); refreshed {
			httpx.DrainAndClose(resp.Body)
			target, headers = newURL, newHdr
			resp, err = p.doPrefetchRequest(r.Context(), target, headers, firstRange)
			if err != nil {
				return errors.Is(err, context.Canceled)
			}
		}
	}
	if resp.StatusCode != http.StatusPartialContent {
		httpx.DrainAndClose(resp.Body)
		return false
	}
	actualStart, actualEnd, total, validCR := parseContentRange(resp.Header.Get("Content-Range"))
	if !validCR || actualStart != reqStart || actualEnd != min(firstEnd, total-1) {
		httpx.DrainAndClose(resp.Body)
		return false
	}

	// Read first chunk completely before committing headers so errors can still fall back cleanly.
	firstData, err := readPrefetchBody(resp, actualEnd-actualStart+1)
	ct := resp.Header.Get("Content-Type")
	httpx.DrainAndClose(resp.Body)
	if err != nil {
		return errors.Is(err, context.Canceled)
	}
	if playlist(ct, "") || (actualStart == 0 && (hasEXTM3UPrefix(firstData) || couldBeM3U8Prefix(firstData, actualEnd < total-1))) {
		return false
	}

	finalEnd := total - 1
	if reqEnd >= 0 && reqEnd < finalEnd {
		finalEnd = reqEnd
	}
	if finalEnd < reqStart {
		return false
	}

	var (
		plan      AdPlan
		onPlan    func(AdPlan)
		published bool
	)
	if sess != nil && sess.adFilterActive() && (actualStart == 0 || isDefiniteNonHLSContentType(ct)) {
		plan, onPlan, published = sess.publishNonHLSBypass()
	}
	if releaseFlight != nil {
		releaseFlight()
	}
	if published && onPlan != nil {
		onPlan(plan)
	}

	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(finalEnd-reqStart+1, 10))
	if hasRange {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", reqStart, finalEnd, total))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}

	if _, err := w.Write(firstData); err != nil {
		return true
	}
	_ = http.NewResponseController(w).Flush()
	nextOffset := actualEnd + 1
	if nextOffset > finalEnd {
		return true
	}

	// Stream remaining chunks with a bounded sliding window of concurrent workers.
	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	type chunkRange struct {
		start int64
		end   int64
	}
	type chunkSlot struct {
		done chan struct{}
		data []byte
		err  error
	}

	jobs := make(chan struct {
		r    chunkRange
		slot *chunkSlot
	}, prefetchWindow)

	var wg sync.WaitGroup
	for range prefetchWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				curTarget, curHeaders := sess.snapshot()
				data, fetchErr := p.fetchChunk(streamCtx, sess, curTarget, curHeaders, job.r.start, job.r.end, total)
				job.slot.data, job.slot.err = data, fetchErr
				close(job.slot.done)
				if fetchErr != nil {
					cancel()
				}
			}
		}()
	}

	ordered := make(chan *chunkSlot, prefetchWindow)
	go func() {
		defer close(jobs)
		defer close(ordered)
		for off := nextOffset; off <= finalEnd; {
			end := off + min(prefetchChunkSize-1, finalEnd-off)
			slot := &chunkSlot{done: make(chan struct{})}
			select {
			case <-streamCtx.Done():
				return
			case ordered <- slot:
			}
			select {
			case <-streamCtx.Done():
				slot.err = streamCtx.Err()
				close(slot.done)
				return
			case jobs <- struct {
				r    chunkRange
				slot *chunkSlot
			}{r: chunkRange{start: off, end: end}, slot: slot}:
			}
			off = end + 1
		}
	}()

	for slot := range ordered {
		select {
		case <-streamCtx.Done():
			cancel()
			wg.Wait()
			return true
		case <-slot.done:
		}
		if slot.err != nil || streamCtx.Err() != nil {
			cancel()
			wg.Wait()
			return true
		}
		if len(slot.data) > 0 {
			if _, err := w.Write(slot.data); err != nil {
				cancel()
				wg.Wait()
				return true
			}
		}
	}
	wg.Wait()
	return true
}

func (p *Proxy) fetchChunk(ctx context.Context, sess *proxySession, target string, headers boundHeaders, start, end, total int64) ([]byte, error) {
	rng := fmt.Sprintf("bytes=%d-%d", start, end)
	var lastErr error
	for attempt := 0; attempt <= prefetchChunkRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if attempt > 0 {
			target, headers = sess.snapshot()
		}
		resp, err := p.doPrefetchRequest(ctx, target, headers, rng)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil || attempt == prefetchChunkRetries {
				return nil, err
			}
			if !sleepWithContext(ctx, prefetchRetryDelay(attempt, 0)) {
				return nil, ctx.Err()
			}
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			if newURL, newHdr, refreshed := sess.tryRefresh(ctx); refreshed {
				httpx.DrainAndClose(resp.Body)
				resp, err = p.doPrefetchRequest(ctx, newURL, newHdr, rng)
				if err != nil {
					return nil, err
				}
			}
		}
		if resp.StatusCode != http.StatusPartialContent {
			status := resp.StatusCode
			httpx.DrainAndClose(resp.Body)
			lastErr = fmt.Errorf("upstream chunk HTTP %d", status)
			if isRetryableChunkStatus(status) && attempt < prefetchChunkRetries {
				if !sleepWithContext(ctx, prefetchRetryDelay(attempt, status)) {
					return nil, ctx.Err()
				}
				continue
			}
			return nil, lastErr
		}
		gotStart, gotEnd, gotTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || gotStart != start || gotEnd != end || gotTotal != total {
			httpx.DrainAndClose(resp.Body)
			return nil, fmt.Errorf("upstream chunk content range does not match %d-%d/%d", start, end, total)
		}
		data, err := readPrefetchBody(resp, end-start+1)
		httpx.DrainAndClose(resp.Body)
		if err != nil {
			lastErr = err
			// Protocol length mismatch (e.g. truncated/oversized body) must not
			// retry blindly; only retry transport-level read failures.
			if isRetryableChunkReadErr(err) && ctx.Err() == nil && attempt < prefetchChunkRetries {
				if !sleepWithContext(ctx, prefetchRetryDelay(attempt, 0)) {
					return nil, ctx.Err()
				}
				continue
			}
			return nil, err
		}
		return data, nil
	}
	return nil, lastErr
}

func isRetryableChunkStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isRetryableChunkReadErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	return !strings.Contains(err.Error(), "does not match expected length")
}

func prefetchRetryDelay(attempt, status int) time.Duration {
	if status == http.StatusTooManyRequests {
		if attempt == 0 {
			return 700 * time.Millisecond
		}
		return 1500 * time.Millisecond
	}
	if attempt == 0 {
		return 250 * time.Millisecond
	}
	return 600 * time.Millisecond
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func readPrefetchBody(resp *http.Response, expected int64) ([]byte, error) {
	data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, expected)
	if err != nil {
		return nil, err
	}
	if exceeded || int64(len(data)) != expected {
		return nil, fmt.Errorf("upstream chunk body does not match expected length %d", expected)
	}
	return data, nil
}

// parseSingleByteRange parses an HTTP Range header like "bytes=0-" or "bytes=100-200".
// Multi-range or suffix-range headers return ok=false so callers fall back to direct proxy.
func parseSingleByteRange(hdr string) (start, end int64, hasRange, ok bool) {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		return 0, -1, false, true
	}
	if !strings.HasPrefix(strings.ToLower(hdr), "bytes=") {
		return 0, 0, false, false
	}
	spec := strings.TrimSpace(hdr[len("bytes="):])
	if strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	sStr, eStr, found := strings.Cut(spec, "-")
	if !found || strings.TrimSpace(sStr) == "" {
		return 0, 0, false, false
	}
	s, err := strconv.ParseInt(strings.TrimSpace(sStr), 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false, false
	}
	e := int64(-1)
	if strings.TrimSpace(eStr) != "" {
		e, err = strconv.ParseInt(strings.TrimSpace(eStr), 10, 64)
		if err != nil || e < s {
			return 0, 0, false, false
		}
	}
	return s, e, true, true
}

func parseContentRange(hdr string) (start, end, total int64, ok bool) {
	hdr = strings.TrimSpace(hdr)
	if !strings.HasPrefix(strings.ToLower(hdr), "bytes ") {
		return 0, 0, 0, false
	}
	rest := strings.TrimSpace(hdr[len("bytes "):])
	span, totalStr, found := strings.Cut(rest, "/")
	if !found || totalStr == "*" {
		return 0, 0, 0, false
	}
	sStr, eStr, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(strings.TrimSpace(sStr), 10, 64)
	e, err2 := strconv.ParseInt(strings.TrimSpace(eStr), 10, 64)
	t, err3 := strconv.ParseInt(strings.TrimSpace(totalStr), 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || s < 0 || e < s || t <= e {
		return 0, 0, 0, false
	}
	return s, e, t, true
}
