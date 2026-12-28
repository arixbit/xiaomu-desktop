package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

// ErrRestoreSnapshotMissing is returned when a session has no retained raw
// VOD playlist snapshot available to rebuild an unfiltered playback session.
var ErrRestoreSnapshotMissing = errors.New("ad restore snapshot missing")

// SessionConfig configures an isolated loopback stream endpoint (/s/<id>/<filename>)
// with its own headers, optional range-prefetch acceleration and URL refresh callback.
type SessionConfig struct {
	URL          string
	Headers      map[string]string
	Filename     string
	Prefetch     bool
	Refresh      func(ctx context.Context) (string, map[string]string, error)
	PlaybackKind PlaybackKind
	AdPolicy     AdPolicy
	OnAdPlan     func(AdPlan)
}

type adPlaylistSnapshot struct {
	targetURL   string
	baseURL     string
	rawBody     []byte
	wrappedBody string
	plan        AdPlan
}

type adMasterSnapshot struct {
	targetURL   string
	wrappedBody string
}

type adPlanFlight struct {
	targetURL string
	done      chan struct{}
}

type sessionHeadersKey struct{}

// boundHeaders is a header set tied to the origin it was registered for.
// Credential headers in the set are only sent to that origin; other
// headers (Referer, User-Agent) travel with every proxied request.
type boundHeaders struct {
	headers map[string]string
	origin  string // scheme://host, lowercased; "" means unbound
}

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func requestOrigin(u *url.URL) string {
	if u == nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func isCredentialHeader(name string) bool {
	switch {
	case strings.EqualFold(name, "Authorization"),
		strings.EqualFold(name, "X-Emby-Authorization"),
		strings.EqualFold(name, "X-Emby-Token"),
		strings.EqualFold(name, "Cookie"):
		return true
	}
	return false
}

type proxySession struct {
	mu              sync.RWMutex
	id              string
	isWrapSession   bool
	targetURL       string
	headers         map[string]string
	boundOrigin     string
	filename        string
	prefetch        bool
	refresh         func(ctx context.Context) (string, map[string]string, error)
	lastRefreshed   time.Time
	refreshing      *refreshFlight
	playbackKind    PlaybackKind
	adPolicy        AdPolicy
	onAdPlan        func(AdPlan)
	closed          bool
	adMasterSeen    bool
	adSingleVariant string
	adMasterFrozen  *adMasterSnapshot
	adFrozen        *adPlaylistSnapshot
	adPlan          *AdPlan
	adFlight        *adPlanFlight
}

type refreshFlight struct {
	done  chan struct{}
	ok    bool
	retry bool
}

// RegisterSession mounts a dedicated local route that keeps its own headers and
// preserves the filename extension.
func (p *Proxy) RegisterSession(cfg SessionConfig) (id, localURL string) {
	id, s := p.newSession(cfg, false)
	return id, p.base + "/s/" + id + "/" + url.PathEscape(s.filename)
}

func (p *Proxy) newSession(cfg SessionConfig, isWrap bool) (string, *proxySession) {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])

	name := sanitizeFilename(cfg.Filename, cfg.URL)
	s := &proxySession{
		id:            id,
		isWrapSession: isWrap,
		targetURL:     strings.TrimSpace(cfg.URL),
		headers:       clone(cfg.Headers),
		boundOrigin:   originOf(cfg.URL),
		filename:      name,
		prefetch:      cfg.Prefetch,
		refresh:       cfg.Refresh,
		playbackKind:  cfg.PlaybackKind,
		adPolicy:      cfg.AdPolicy,
		onAdPlan:      cfg.OnAdPlan,
	}
	if cfg.PlaybackKind == PlaybackKindEpisode && !cfg.AdPolicy.Enabled {
		reason := BypassDisabled
		if strings.TrimSpace(cfg.AdPolicy.SiteID) == "" {
			reason = BypassUnknownSite
		}
		plan := AdPlan{
			PlaybackID:    id,
			Status:        AdStatusDisabled,
			BypassReason:  reason,
			PolicyVersion: cfg.AdPolicy.Version,
		}
		s.adPlan = &plan
	}
	p.mu.Lock()
	if p.sessions == nil {
		p.sessions = map[string]*proxySession{}
	}
	p.sessions[id] = s
	p.mu.Unlock()
	return id, s
}

// AdPlan returns a defensive copy of the immutable AdPlan recorded for sessionID.
func (p *Proxy) AdPlan(sessionID string) (AdPlan, bool) {
	if p == nil || sessionID == "" {
		return AdPlan{}, false
	}
	sess, ok := p.session(sessionID)
	if !ok {
		return AdPlan{}, false
	}
	sess.mu.RLock()
	defer sess.mu.RUnlock()
	if sess.closed || sess.adPlan == nil {
		return AdPlan{}, false
	}
	return sess.adPlan.Clone(), true
}

// RegisterRestoredSession builds a brand-new isolated playback session from an
// existing filtered session's retained rawBody and redirected baseURL without
// touching the old session or calling the upstream playlist again.
func (p *Proxy) RegisterRestoredSession(oldSessionID string, policyVersion uint64, onPlan func(AdPlan)) (newID, localURL string, err error) {
	if p == nil || oldSessionID == "" {
		return "", "", ErrRestoreSnapshotMissing
	}
	oldSess, found := p.session(oldSessionID)
	if !found {
		return "", "", ErrRestoreSnapshotMissing
	}
	oldSess.mu.RLock()
	if oldSess.closed || oldSess.adFrozen == nil || len(oldSess.adFrozen.rawBody) == 0 {
		oldSess.mu.RUnlock()
		return "", "", ErrRestoreSnapshotMissing
	}
	targetURL := oldSess.adFrozen.targetURL
	if targetURL == "" {
		targetURL = oldSess.targetURL
	}
	baseURL := oldSess.adFrozen.baseURL
	if baseURL == "" {
		baseURL = targetURL
	}
	rawBody := append([]byte(nil), oldSess.adFrozen.rawBody...)
	origDur := oldSess.adFrozen.plan.OrigDuration
	origSegs := oldSess.adFrozen.plan.SegmentCountOrig
	headers := clone(oldSess.headers)
	boundOrigin := oldSess.boundOrigin
	filename := oldSess.filename
	isWrap := oldSess.isWrapSession
	kind := oldSess.playbackKind
	siteID := oldSess.adPolicy.SiteID
	refresh := oldSess.refresh
	oldSess.mu.RUnlock()

	var rawID [8]byte
	_, _ = rand.Read(rawID[:])
	newID = hex.EncodeToString(rawID[:])

	wrapNew := func(raw string) string {
		return p.base + "/s/" + newID + "/sub?url=" + url.QueryEscape(raw)
	}
	if isWrap {
		wrapNew = func(raw string) string { return p.wrapWithSID(newID, raw) }
	}
	rewritten, segments := rewriteM3U8WithSegments(string(rawBody), baseURL, wrapNew)
	tm := NewTimelineMap(origDur, nil)
	plan := AdPlan{
		PlaybackID:       newID,
		Status:           AdStatusRestored,
		BypassReason:     BypassRestored,
		PolicyVersion:    policyVersion,
		OrigDuration:     origDur,
		PlaybackDuration: origDur,
		Timeline:         tm,
		SegmentCountOrig: origSegs,
		SegmentCountKept: origSegs,
	}
	planCopy := plan.Clone()
	newSess := &proxySession{
		id:            newID,
		isWrapSession: isWrap,
		targetURL:     targetURL,
		headers:       headers,
		boundOrigin:   boundOrigin,
		filename:      filename,
		refresh:       refresh,
		playbackKind:  kind,
		adPolicy:      AdPolicy{Enabled: false, SiteID: siteID, Version: policyVersion},
		onAdPlan:      onPlan,
		adPlan:        &planCopy,
		adFrozen: &adPlaylistSnapshot{
			targetURL:   targetURL,
			baseURL:     baseURL,
			wrappedBody: rewritten,
			plan:        planCopy,
		},
	}

	p.mu.Lock()
	if p.sessions == nil {
		p.sessions = map[string]*proxySession{}
	}
	p.sessions[newID] = newSess
	p.mu.Unlock()

	scopePrefix := "s:"
	if isWrap {
		scopePrefix = "u:"
	}
	scope := scopePrefix + newID
	cacheKey := sessionPlaylistCacheKey(scope, policyVersion, targetURL)
	p.storePlaylist(cacheKey, rewritten, rawBody)
	if p.hlsPrefetch != nil && isVODMediaPlaylist(rawBody) && len(segments) > 1 {
		p.hlsPrefetch.registerPlaylist(scope, segments)
	}
	if onPlan != nil {
		onPlan(plan.Clone())
	}
	if isWrap {
		return newID, p.wrapWithSID(newID, targetURL), nil
	}
	return newID, p.base + "/s/" + newID + "/" + url.PathEscape(filename), nil
}

// RemoveSession unmounts a registered session and releases its retained ad snapshot.
func (p *Proxy) RemoveSession(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	sess := p.sessions[id]
	delete(p.sessions, id)
	p.invalidatePlaylistsLocked("s:" + id + "|")
	p.invalidatePlaylistsLocked("u:" + id + "|")
	p.mu.Unlock()
	if sess != nil {
		sess.closeAndRelease()
	}
	if p.hlsPrefetch != nil {
		p.hlsPrefetch.invalidateScope("s:" + id)
		p.hlsPrefetch.invalidateScope("u:" + id)
	}
}

func (s *proxySession) closeAndRelease() {
	s.mu.Lock()
	s.closed = true
	s.adSingleVariant = ""
	s.adMasterFrozen = nil
	s.adFrozen = nil
	s.adPlan = nil
	flight := s.adFlight
	s.adFlight = nil
	s.mu.Unlock()
	if flight != nil {
		close(flight.done)
	}
}

func (s *proxySession) policyVersion() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.adPolicy.Version
}

func (s *proxySession) adFilterActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && s.playbackKind == PlaybackKindEpisode && s.adPolicy.Enabled
}

func (s *proxySession) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}

func (s *proxySession) isAllowedSingleVariant(target string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && s.adSingleVariant != "" && s.adSingleVariant == target && s.adPlan == nil && !s.adMasterSeen
}

func (s *proxySession) frozenBodyFor(target string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return "", false
	}
	if s.adFrozen != nil && s.adFrozen.targetURL == target {
		return s.adFrozen.wrappedBody, true
	}
	if s.adMasterFrozen != nil && s.adMasterFrozen.targetURL == target {
		return s.adMasterFrozen.wrappedBody, true
	}
	return "", false
}

func (s *proxySession) publishNonHLSBypass() (AdPlan, func(AdPlan), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.playbackKind != PlaybackKindEpisode || !s.adPolicy.Enabled || s.adPlan != nil || s.adFrozen != nil || s.adMasterSeen {
		return AdPlan{}, nil, false
	}
	s.adSingleVariant = ""
	plan := bypassPlan(s.id, s.adPolicy.Version, BypassNotMediaPlaylist, 0, 0)
	planCopy := plan.Clone()
	s.adPlan = &planCopy
	return plan.Clone(), s.onAdPlan, true
}

// acquireAdFlight deduplicates concurrent initial playlist GETs for the same
// target URL on an ad-filter-enabled session.
func (s *proxySession) acquireAdFlight(ctx context.Context, target string) (frozen string, hit bool, release func(), aborted bool) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return "", false, func() {}, true
		}
		if s.adFrozen != nil && s.adFrozen.targetURL == target {
			body := s.adFrozen.wrappedBody
			s.mu.Unlock()
			return body, true, func() {}, false
		}
		if s.adMasterFrozen != nil && s.adMasterFrozen.targetURL == target {
			body := s.adMasterFrozen.wrappedBody
			s.mu.Unlock()
			return body, true, func() {}, false
		}
		if s.adMasterSeen || s.adPlan != nil || s.playbackKind != PlaybackKindEpisode || !s.adPolicy.Enabled {
			s.mu.Unlock()
			return "", false, func() {}, false
		}
		if f := s.adFlight; f != nil && f.targetURL == target {
			done := f.done
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", false, func() {}, true
			case <-done:
				continue
			}
		}
		flight := &adPlanFlight{targetURL: target, done: make(chan struct{})}
		s.adFlight = flight
		s.mu.Unlock()
		var once sync.Once
		return "", false, func() {
			once.Do(func() {
				s.mu.Lock()
				if s.adFlight == flight {
					s.adFlight = nil
					close(flight.done)
				}
				s.mu.Unlock()
			})
		}, false
	}
}

func (p *Proxy) session(id string) (*proxySession, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	s, ok := p.sessions[id]
	return s, ok
}

func (s *proxySession) snapshot() (target string, bh boundHeaders) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.targetURL, boundHeaders{headers: clone(s.headers), origin: s.boundOrigin}
}

func (s *proxySession) tryRefresh(ctx context.Context) (string, boundHeaders, bool) {
	if s.refresh == nil {
		return "", boundHeaders{}, false
	}
	for ctx.Err() == nil {
		s.mu.Lock()
		if time.Since(s.lastRefreshed) < 5*time.Second {
			t, bh := s.targetURL, boundHeaders{headers: clone(s.headers), origin: s.boundOrigin}
			s.mu.Unlock()
			return t, bh, true
		}
		if flight := s.refreshing; flight != nil {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", boundHeaders{}, false
			case <-flight.done:
				if flight.ok {
					t, bh := s.snapshot()
					return t, bh, true
				}
				// A cancelled owner must not prevent a live waiter from refreshing.
				if flight.retry {
					continue
				}
				return "", boundHeaders{}, false
			}
		}
		flight := &refreshFlight{done: make(chan struct{})}
		s.refreshing = flight
		s.mu.Unlock()

		newURL, newHeaders, err := s.refresh(ctx)
		newURL = strings.TrimSpace(newURL)
		s.mu.Lock()
		flight.ok = err == nil && newURL != ""
		flight.retry = ctx.Err() != nil
		if flight.ok {
			s.targetURL = newURL
			s.boundOrigin = originOf(newURL)
			if newHeaders != nil {
				s.headers = clone(newHeaders)
			}
			s.lastRefreshed = time.Now()
		}
		s.refreshing = nil
		close(flight.done)
		s.mu.Unlock()
		if flight.ok {
			t, bh := s.snapshot()
			return t, bh, true
		}
		return "", boundHeaders{}, false
	}
	return "", boundHeaders{}, false
}

func (p *Proxy) serveSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	// Path format: /s/<id>/<filename> or /s/<id>/sub?url=<encoded>
	rest := strings.TrimPrefix(r.URL.Path, "/s/")
	id, tail, ok := strings.Cut(rest, "/")
	if !ok || id == "" {
		http.NotFound(w, r)
		return
	}
	sess, found := p.session(id)
	if !found {
		http.NotFound(w, r)
		return
	}

	target, headers := sess.snapshot()
	isSub := tail == "sub"
	isRoot := !isSub
	if isSub {
		target = r.URL.Query().Get("url")
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		http.Error(w, "url must be http or https", http.StatusBadRequest)
		return
	}

	isPreview := isPreviewRequest(r)
	reqLimit := time.Duration(0)
	if isPreview {
		reqLimit = previewIdleTimeout
	}
	if r.Method == http.MethodGet {
		if frozen, ok := sess.frozenBodyFor(target); ok {
			writePlaylistBody(w, frozen)
			return
		}
	}
	noPlanMutation := isPreview && sess.adFilterActive()
	isSingleVariant := isSub && sess.isAllowedSingleVariant(target)
	eligibleForAdPlan := isRoot || isSingleVariant
	var releaseFlight func()
	if r.Method == http.MethodGet && eligibleForAdPlan && !noPlanMutation && sess.adFilterActive() {
		if frozen, hit, rel, aborted := sess.acquireAdFlight(r.Context(), target); aborted {
			return
		} else if hit {
			writePlaylistBody(w, frozen)
			return
		} else {
			releaseFlight = rel
			defer releaseFlight()
		}
	}
	cacheKey := sessionPlaylistCacheKey("s:"+id, sess.policyVersion(), target)
	if p.serveCachedPlaylist(w, r.Method, cacheKey) {
		return
	}

	isHLSPath := playlist("", u.Path) || (!isSub && playlist("", sess.filename))
	if isSub && !isSingleVariant && r.Method == http.MethodGet && r.Header.Get("Range") == "" && !isPreview && !playlist("", u.Path) {
		if p.serveOrPrefetchHLSSegment(w, r, "s:"+id, target, headers) {
			return
		}
	}
	if r.Method == http.MethodGet && sess.prefetch && isRoot && !isHLSPath && !isPreview {
		if p.servePrefetch(w, r, sess, target, headers, releaseFlight) {
			return
		}
	}

	resp, err := p.doSessionRequestWithTimeout(r.Context(), r.Method, target, headers, r.Header.Get("Range"), isHLSPath, reqLimit)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !isSub && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		if newURL, newHdr, refreshed := sess.tryRefresh(r.Context()); refreshed {
			p.mu.Lock()
			p.invalidatePlaylistsLocked("s:" + id + "|")
			p.mu.Unlock()
			httpx.DrainAndClose(resp.Body)
			resp, err = p.doSessionRequestWithTimeout(r.Context(), r.Method, newURL, newHdr, r.Header.Get("Range"), isHLSPath, reqLimit)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			headers = newHdr
			target = newURL
			cacheKey = sessionPlaylistCacheKey("s:"+id, sess.policyVersion(), newURL)
		}
	}
	wrapSub := func(raw string) string {
		return p.base + "/s/" + id + "/sub?url=" + url.QueryEscape(raw)
	}
	p.writeMediaResponseWithSession(w, r, resp, u, target, cacheKey, sess, headers, true, eligibleForAdPlan, isSingleVariant, wrapSub, reqLimit, noPlanMutation, releaseFlight)
}

func (p *Proxy) doSessionRequest(ctx context.Context, method, target string, bh boundHeaders, rangeHdr string, isHLS bool) (*http.Response, error) {
	return p.doSessionRequestWithTimeout(ctx, method, target, bh, rangeHdr, isHLS, 0)
}

func (p *Proxy) doPrefetchRequest(ctx context.Context, target string, bh boundHeaders, rangeHdr string) (*http.Response, error) {
	reqCtx := context.WithValue(ctx, sessionHeadersKey{}, bh)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	applyMap(req, bh)
	if rangeHdr != "" {
		req.Header.Set("Range", rangeHdr)
	}
	return p.doWithTimeoutOn(p.prefetchClient, req, 0)
}

func (p *Proxy) doSessionRequestWithTimeout(ctx context.Context, method, target string, bh boundHeaders, rangeHdr string, isHLS bool, timeoutLimit time.Duration) (*http.Response, error) {
	reqCtx := context.WithValue(ctx, sessionHeadersKey{}, bh)
	req, err := http.NewRequestWithContext(reqCtx, method, target, nil)
	if err != nil {
		return nil, err
	}
	applyMap(req, bh)
	if rangeHdr != "" && !isHLS {
		req.Header.Set("Range", rangeHdr)
	}
	return p.doWithTimeout(req, timeoutLimit)
}

func applyMap(req *http.Request, bh boundHeaders) {
	for k, v := range bh.headers {
		if v == "" || strings.EqualFold(k, "Host") {
			continue
		}
		if isCredentialHeader(k) && requestOrigin(req.URL) != bh.origin {
			continue
		}
		req.Header.Set(k, v)
	}
}

func sanitizeFilename(filename, rawURL string) string {
	name := strings.TrimSpace(filename)
	if name == "" {
		if u, err := url.Parse(rawURL); err == nil {
			name = path.Base(u.Path)
		}
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		return "stream.mp4"
	}
	return name
}
