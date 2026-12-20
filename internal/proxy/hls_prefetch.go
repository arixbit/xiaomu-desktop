package proxy

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

const (
	hlsPrefetchAhead        = 2
	hlsPrefetchConcurrency  = 2
	hlsPrefetchMaxSegBytes  = 12 << 20 // 12 MiB cap per prefetched segment
	hlsPrefetchMaxTotalSize = 24 << 20 // 24 MiB total memory cap across all scopes
	hlsPrefetchTTL          = 30 * time.Second
	hlsPrefetchMaxScopes    = 8
)

type hlsPrefetchEntry struct {
	scope       string
	key         string
	done        chan struct{}
	cancel      context.CancelFunc
	contentType string
	data        []byte
	err         error
	expires     time.Time
}

type hlsPrefetcher struct {
	baseCtx    context.Context
	baseCancel context.CancelFunc
	sem        chan struct{}

	mu         sync.Mutex
	nextBySeg  map[string]map[string][]string // scope -> segURL -> upcoming segURLs
	scopeOrder []string
	entries    map[string]*hlsPrefetchEntry // scope+"|"+segURL -> entry
	totalBytes int64
	closed     bool
}

func newHLSPrefetcher() *hlsPrefetcher {
	ctx, cancel := context.WithCancel(context.Background())
	return &hlsPrefetcher{
		baseCtx:    ctx,
		baseCancel: cancel,
		sem:        make(chan struct{}, hlsPrefetchConcurrency),
		nextBySeg:  map[string]map[string][]string{},
		entries:    map[string]*hlsPrefetchEntry{},
	}
}

func isVODMediaPlaylist(raw []byte) bool {
	return bytes.Contains(raw, []byte("#EXT-X-ENDLIST")) && !bytes.Contains(raw, []byte("#EXT-X-STREAM-INF:"))
}

func (h *hlsPrefetcher) registerPlaylist(scope string, segments []string) {
	if h == nil || len(segments) <= 1 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	nextMap := make(map[string][]string, len(segments))
	for i, seg := range segments {
		end := min(len(segments), i+1+hlsPrefetchAhead)
		if i+1 < end {
			nextMap[seg] = append([]string(nil), segments[i+1:end]...)
		}
	}
	if _, exists := h.nextBySeg[scope]; !exists {
		h.scopeOrder = append(h.scopeOrder, scope)
		for len(h.scopeOrder) > hlsPrefetchMaxScopes {
			evict := h.scopeOrder[0]
			h.scopeOrder = h.scopeOrder[1:]
			delete(h.nextBySeg, evict)
			h.invalidateScopeLocked(evict)
		}
	}
	h.nextBySeg[scope] = nextMap
}

func (h *hlsPrefetcher) nextSegments(scope, segURL string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	m := h.nextBySeg[scope]
	if m == nil {
		return nil
	}
	list := m[segURL]
	if len(list) == 0 {
		return nil
	}
	return append([]string(nil), list...)
}

func (h *hlsPrefetcher) invalidateScope(scope string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.nextBySeg, scope)
	h.invalidateScopeLocked(scope)
}

func (h *hlsPrefetcher) invalidateScopeLocked(scope string) {
	for k, e := range h.entries {
		if e.scope == scope {
			e.cancel()
			h.totalBytes -= int64(len(e.data))
			delete(h.entries, k)
		}
	}
	if h.totalBytes < 0 {
		h.totalBytes = 0
	}
}

func (h *hlsPrefetcher) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	for k, e := range h.entries {
		e.cancel()
		delete(h.entries, k)
	}
	h.nextBySeg = nil
	h.scopeOrder = nil
	h.totalBytes = 0
	h.mu.Unlock()
	h.baseCancel()
}

func (h *hlsPrefetcher) pruneLocked(now time.Time) {
	for k, e := range h.entries {
		select {
		case <-e.done:
			if e.err != nil || now.After(e.expires) {
				h.totalBytes -= int64(len(e.data))
				delete(h.entries, k)
			}
		default:
		}
	}
	if h.totalBytes < 0 {
		h.totalBytes = 0
	}
}

func (p *Proxy) serveOrPrefetchHLSSegment(w http.ResponseWriter, r *http.Request, scope, target string, bh boundHeaders) bool {
	h := p.hlsPrefetch
	if h == nil {
		return false
	}
	upcoming := h.nextSegments(scope, target)
	for _, nextURL := range upcoming {
		p.scheduleHLSPrefetch(scope, nextURL, bh)
	}

	key := scope + "|" + target
	h.mu.Lock()
	h.pruneLocked(time.Now())
	entry := h.entries[key]
	h.mu.Unlock()
	if entry == nil {
		return false
	}

	select {
	case <-r.Context().Done():
		return true
	case <-entry.done:
	}

	h.mu.Lock()
	if h.entries[key] == entry {
		h.totalBytes -= int64(len(entry.data))
		if h.totalBytes < 0 {
			h.totalBytes = 0
		}
		delete(h.entries, key)
	}
	h.mu.Unlock()

	if entry.err != nil || len(entry.data) == 0 || time.Now().After(entry.expires) {
		return false
	}
	if entry.contentType != "" {
		w.Header().Set("Content-Type", entry.contentType)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(entry.data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(entry.data)
	return true
}

func (p *Proxy) scheduleHLSPrefetch(scope, segURL string, bh boundHeaders) {
	h := p.hlsPrefetch
	if h == nil || segURL == "" {
		return
	}
	key := scope + "|" + segURL
	now := time.Now()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.pruneLocked(now)
	if _, exists := h.entries[key]; exists || h.totalBytes >= hlsPrefetchMaxTotalSize {
		h.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(h.baseCtx, upstreamIdleTimeout)
	entry := &hlsPrefetchEntry{
		scope:  scope,
		key:    key,
		done:   make(chan struct{}),
		cancel: cancel,
	}
	h.entries[key] = entry
	h.mu.Unlock()

	go func() {
		defer close(entry.done)
		defer cancel()

		select {
		case h.sem <- struct{}{}:
			defer func() { <-h.sem }()
		case <-ctx.Done():
			entry.err = ctx.Err()
			h.dropEntry(entry)
			return
		}

		resp, err := p.doPrefetchRequest(ctx, segURL, bh, "")
		if err != nil {
			entry.err = err
			h.dropEntry(entry)
			return
		}
		defer httpx.DrainAndClose(resp.Body)
		if resp.StatusCode != http.StatusOK {
			entry.err = http.ErrAbortHandler
			h.dropEntry(entry)
			return
		}
		ct := resp.Header.Get("Content-Type")
		if strings.Contains(strings.ToLower(ct), "mpegurl") {
			entry.err = http.ErrAbortHandler
			h.dropEntry(entry)
			return
		}
		data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, hlsPrefetchMaxSegBytes)
		if err != nil || exceeded || len(data) == 0 {
			if err == nil {
				err = http.ErrAbortHandler
			}
			entry.err = err
			h.dropEntry(entry)
			return
		}

		h.mu.Lock()
		if h.closed || h.entries[key] != entry || h.totalBytes+int64(len(data)) > hlsPrefetchMaxTotalSize {
			if h.entries[key] == entry {
				delete(h.entries, key)
			}
			h.mu.Unlock()
			entry.err = http.ErrAbortHandler
			return
		}
		entry.contentType = ct
		entry.data = data
		entry.expires = time.Now().Add(hlsPrefetchTTL)
		h.totalBytes += int64(len(data))
		h.mu.Unlock()
	}()
}

func (h *hlsPrefetcher) dropEntry(entry *hlsPrefetchEntry) {
	h.mu.Lock()
	if h.entries[entry.key] == entry {
		delete(h.entries, entry.key)
	}
	h.mu.Unlock()
}
