package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/egoist/mygo/ui"
)

const (
	discoveryDownloads   = 12
	discoveryPrefetch    = 2
	discoveryDecodes     = 4
	discoveryWarmPosters = 64
	discoveryDiskLimit   = 256 << 20
)

type discoveryPoster struct {
	src     ui.ImageSource
	frame   uint64
	cancel  context.CancelFunc
	retryAt time.Time
}

type discoveryPosters struct {
	mu          sync.Mutex
	entries     map[string]*discoveryPoster
	pending     int
	frame       uint64
	decodeSlots chan struct{}
	pruneOnce   sync.Once
}

type posterScroll struct {
	up              bool
	lastY, sampleY  float32
	sampled, resume time.Time
}

// Skip speculative requests while moving a row or more in 100 ms.
func (s *posterScroll) paused(c *ui.Context, y float32) bool {
	const interval = 100 * time.Millisecond
	now := c.Now()
	if now.Sub(s.sampled) >= interval {
		s.sampled, s.sampleY = now, s.lastY
	}

	if y != s.lastY {
		s.up = y < s.lastY
		s.lastY = y
		delta := y - s.sampleY
		if delta >= discoveryCardHeight || delta <= -discoveryCardHeight {
			s.resume = now.Add(interval)
		}
	}

	if wait := s.resume.Sub(now); wait > 0 {
		c.After(wait)
		return true
	}
	return false
}

// Run after the visible cards. Count only outstanding requests, so cache
// hits don't waste a slot and a card entering the viewport reuses its load.
func (p *discoveryPosters) prefetch(c *ui.Context, row []douban.Subject) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Only visible cards have marked this frame so far. Let them finish
	// decoding before spending CPU or bandwidth on the next row.
	if p.pending > 0 {
		for _, e := range p.entries {
			if e.frame == p.frame && e.cancel != nil {
				return
			}
		}
	}

	remaining := discoveryPrefetch
	for _, subject := range row {
		e := p.requestLocked(c, subject.Cover, true)
		if e == nil || e.cancel == nil {
			continue
		}
		remaining--
		if remaining == 0 {
			break
		}
	}
}

// GridView visits cards in display order. On completion, let the next frame
// fill free slots from the current viewport instead of keeping a stale queue.
func (p *discoveryPosters) image(c *ui.Context, raw string, visible bool) ui.ImageSource {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.requestLocked(c, raw, visible); e != nil {
		return e.src
	}
	return nil
}

// Keep a pending grid request alive when its card opens in the detail view.
func (p *discoveryPosters) reuse(raw string) (ui.ImageSource, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.entries[raw]
	if e == nil || !e.retryAt.IsZero() {
		return nil, false
	}
	e.frame = p.frame
	return e.src, true
}

func (p *discoveryPosters) requestLocked(c *ui.Context, raw string, wanted bool) *discoveryPoster {
	if raw == "" {
		return nil
	}
	if e := p.entries[raw]; e != nil {
		if wanted {
			e.frame = p.frame
		}
		if e.retryAt.IsZero() || time.Now().Before(e.retryAt) {
			return e
		}
	}

	if !wanted || p.pending >= discoveryDownloads {
		return nil
	}

	if p.entries == nil {
		p.entries = make(map[string]*discoveryPoster)
		p.decodeSlots = make(chan struct{}, discoveryDecodes)
	}

	ctx, cancel := context.WithCancel(context.Background())
	p.entries[raw] = &discoveryPoster{frame: p.frame, cancel: cancel}
	p.pending++
	go p.load(ctx, c.Services(), raw)
	return p.entries[raw]
}

// A fast tab switch should not spend all 12 slots waiting on the previous tab.
func (p *discoveryPosters) endFrame() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending > 0 {
		for _, e := range p.entries {
			if e.cancel != nil && e.frame != p.frame {
				e.cancel()
			}
		}
	}
	p.frame++
}

func (p *discoveryPosters) load(ctx context.Context, window ui.Services, raw string) {
	src := p.fetch(ctx, raw)

	p.mu.Lock()
	e := p.entries[raw]
	p.pending--
	e.src = src
	switch {
	case src == nil && ctx.Err() != nil:
		delete(p.entries, raw)
	case src == nil:
		e.retryAt = time.Now().Add(10 * time.Second)
	}

	e.cancel()
	e.cancel = nil
	p.evict()
	p.mu.Unlock()
	window.Invalidate()
}

// Keep a few recent grids warm. The current viewport may exceed that budget.
func (p *discoveryPosters) evict() {
	for len(p.entries) > discoveryWarmPosters {
		oldest := ""
		frame := max(p.frame, 1) - 1
		for raw, e := range p.entries {
			if e.cancel == nil && e.frame < frame {
				oldest, frame = raw, e.frame
			}
		}
		if oldest == "" {
			return
		}
		delete(p.entries, oldest)
	}
}

func (p *discoveryPosters) decode(ctx context.Context, data []byte) (src ui.ImageSource) {
	if len(data) == 0 {
		return nil
	}

	select {
	case p.decodeSlots <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	defer func() {
		<-p.decodeSlots
		// A malformed poster must not take down the application.
		if recover() != nil {
			src = nil
		}
	}()

	if ctx.Err() != nil {
		return nil
	}
	src, _ = decodePoster(data)
	return src
}

// Share the disk format of MyGo v0.11.1 ui/netimage so old installs and
// non-grid views can reuse the same files, including HTTP revalidation.
type posterMetadata struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"lastModified,omitempty"`
	FreshUntil   time.Time `json:"freshUntil"`
}

func cachedDiscoveryPoster(raw string) (string, []byte, posterMetadata) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", nil, posterMetadata{}
	}

	path := filepath.Join(dir, "mygo-netimage", fmt.Sprintf("%x", sha256.Sum256([]byte(raw))))
	data, err := os.ReadFile(path)
	if err != nil {
		return path, nil, posterMetadata{}
	}
	if validatePosterBytes(data) != nil {
		removeDiscoveryPoster(path)
		return path, nil, posterMetadata{}
	}

	var meta posterMetadata
	b, _ := os.ReadFile(path + ".json")
	_ = json.Unmarshal(b, &meta)
	return path, data, meta
}

func removeDiscoveryPoster(path string) {
	os.Remove(path + ".json")
	os.Remove(path)
}

func (p *discoveryPosters) fetch(ctx context.Context, raw string) ui.ImageSource {
	if ctx.Err() != nil {
		return nil
	}
	path, cached, meta := cachedDiscoveryPoster(raw)
	decodeCached := func() ui.ImageSource {
		src := p.decode(ctx, cached)
		if src == nil && len(cached) > 0 && ctx.Err() == nil {
			removeDiscoveryPoster(path)
		}
		return src
	}

	if time.Now().Before(meta.FreshUntil) {
		if src := decodeCached(); src != nil || ctx.Err() != nil {
			return src
		}
		cached, meta = nil, posterMetadata{}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil
	}

	if meta.ETag != "" {
		req.Header.Set("If-None-Match", meta.ETag)
	}
	if meta.LastModified != "" {
		req.Header.Set("If-Modified-Since", meta.LastModified)
	}

	resp, data, err := downloadPoster(req)
	if err == nil && resp.StatusCode == http.StatusNotModified {
		src := decodeCached()
		if src != nil {
			meta.save(path, resp.Header, nil)
			return src
		}
		if ctx.Err() != nil || len(cached) == 0 {
			return nil
		}

		// A 304 confirms the server's version, not the integrity of our file.
		cached = nil
		req.Header.Del("If-None-Match")
		req.Header.Del("If-Modified-Since")
		resp, data, err = downloadPoster(req)
	}
	if err != nil {
		return decodeCached()
	}
	src := p.decode(ctx, data)
	if src == nil {
		return decodeCached()
	}

	if (posterMetadata{}).save(path, resp.Header, data) {
		p.pruneOnce.Do(func() { go pruneDiscoveryPosters(filepath.Dir(path)) })
	}
	return src
}

// A 304 refreshes only metadata. Report a new image write for disk pruning.
func (m posterMetadata) save(path string, h http.Header, data []byte) bool {
	control := strings.ToLower(strings.Join(h.Values("Cache-Control"), ","))
	if path == "" || strings.Contains(control, "no-store") {
		return false
	}
	if data != nil && writeFileAtomic(path, data) != nil {
		return false
	}

	m.ETag = cmp.Or(h.Get("ETag"), m.ETag)
	m.LastModified = cmp.Or(h.Get("Last-Modified"), m.LastModified)
	now := time.Now()
	m.FreshUntil = now.Add(7 * 24 * time.Hour)
	if raw := h.Get("Expires"); raw != "" {
		m.FreshUntil, _ = http.ParseTime(raw)
	}

	for part := range strings.SplitSeq(control, ",") {
		part = strings.TrimSpace(part)
		if part == "no-cache" {
			m.FreshUntil = now
			break
		}

		if age, ok := strings.CutPrefix(part, "max-age="); ok {
			if seconds, err := strconv.Atoi(age); err == nil {
				m.FreshUntil = now.Add(time.Duration(seconds) * time.Second)
			}
		}
	}
	_ = writeJSONFile(path+".json", m)
	return data != nil
}

func pruneDiscoveryPosters(dir string) {
	entries, _ := os.ReadDir(dir)
	files := []os.FileInfo{}
	var total int64
	for _, entry := range entries {
		if !entry.Type().IsRegular() || len(entry.Name()) != sha256.Size*2 {
			continue
		}

		if info, err := entry.Info(); err == nil {
			files = append(files, info)
			total += info.Size()
		}
	}

	if total <= discoveryDiskLimit {
		return
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for _, f := range files {
		path := filepath.Join(dir, f.Name())
		if os.Remove(path) == nil {
			os.Remove(path + ".json")
			total -= f.Size()
		}
		if total <= discoveryDiskLimit {
			break
		}
	}
}
