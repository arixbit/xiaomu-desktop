// Package proxy is a loopback HTTP proxy that injects request headers.
//
// MyGo's video.OpenURL cannot set headers. Playback therefore opens a URL
// on 127.0.0.1, and this proxy fetches the real address with the Referer
// and User-Agent the user typed. HLS playlists are rewritten so segments
// and keys take the same path.
package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
	"github.com/arixbit/xiaomu-desktop/internal/urljoin"
)

const (
	playlistLimit       = 8 << 20
	upstreamIdleTimeout = 30 * time.Second
	previewIdleTimeout  = 6 * time.Second
	playlistCacheTTL    = 2 * time.Minute
	playlistCacheCap    = 16
)

type cachedPlaylist struct {
	body    string
	expires time.Time
}

var errUpstreamTimeout = errors.New("媒体服务器超过 30 秒未响应")

var uriAttr = regexp.MustCompile(`URI="([^"]*)"`)

// Proxy serves one local port.
type Proxy struct {
	base string
	srv  *http.Server

	mu          sync.RWMutex
	headers     map[string]string
	boundOrigin string
	sessions    map[string]*proxySession
	playlists   map[string]cachedPlaylist
	smbTokens   map[string]smbBinding
	smbOpener      SMBOpener
	davTokens      map[string]webDAVBinding
	davOpener      WebDAVOpener
	client         *http.Client
	prefetchClient *http.Client
	hlsPrefetch    *hlsPrefetcher
	readTimeout    time.Duration

	// served counts the media bytes written to players. The proxy
	// only ever serves playback, so this is the video's throughput;
	// counting costs nothing in the video path.
	served atomic.Int64
}

// countingWriter passes every body byte through to the player and
// counts it. Headers are written by the server, not through here,
// so only media bytes count.
type countingWriter struct {
	http.ResponseWriter
	served *atomic.Int64
}

func (w countingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.served.Add(int64(n))
	return n, err
}

func (w countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// BytesServed is how many media bytes this proxy has handed to players.
func (p *Proxy) BytesServed() int64 { return p.served.Load() }

// Start listens on 127.0.0.1 and a free port.
func Start(headers map[string]string) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		base:           "http://" + ln.Addr().String(),
		headers:        clone(headers),
		sessions:       map[string]*proxySession{},
		playlists:      map[string]cachedPlaylist{},
		client:         httpx.NewStreamClient(0, true),
		prefetchClient: newPrefetchHTTPClient(),
		hlsPrefetch:    newHLSPrefetcher(),
	}
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("proxy: too many redirects")
		}
		if hdr, ok := req.Context().Value(sessionHeadersKey{}).(boundHeaders); ok {
			applyMap(req, hdr)
		} else {
			p.apply(req)
		}
		// The injected headers belong to the original target. When a
		// redirect leaves that origin, credential headers must not follow
		// (a media server stream can redirect to an unrelated address);
		// Referer/User-Agent stay, as plain playback sources rely on them.
		if len(via) > 0 && via[0].URL != nil && !sameOrigin(via[0].URL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("X-Emby-Authorization")
			req.Header.Del("X-Emby-Token")
			req.Header.Del("Cookie")
		}
		return nil
	}
	p.client.CheckRedirect = checkRedirect
	p.prefetchClient.CheckRedirect = checkRedirect
	p.srv = &http.Server{Handler: p}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

// newPrefetchHTTPClient builds an HTTP/1.1-only streaming client with larger
// socket buffers so concurrent range workers open independent TCP connections
// instead of multiplexing onto a single HTTP/2 connection (which many cloud
// drives and CDNs throttle per TCP connection).
func newPrefetchHTTPClient() *http.Client {
	t := httpx.NewTransport()
	t.DisableCompression = true
	t.ForceAttemptHTTP2 = false
	t.TLSNextProto = make(map[string]func(authority string, c *tls.Conn) http.RoundTripper)
	t.ReadBufferSize = 128 << 10
	t.WriteBufferSize = 128 << 10
	return &http.Client{
		Transport: httpx.WrapRoundTripper(t, httpx.TracingOptions{
			Threshold:      httpx.DefaultSlowThreshold,
			AllowCloseIdle: true,
		}),
	}
}

// Base is the http://127.0.0.1:port origin.
func (p *Proxy) Base() string { return p.base }

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// Wrap returns the local URL that plays target with the current headers.
func (p *Proxy) Wrap(target string) string {
	return p.base + "/u?url=" + url.QueryEscape(target)
}

func (p *Proxy) wrapWithSID(sid, target string) string {
	if sid == "" {
		return p.Wrap(target)
	}
	return p.base + "/u?sid=" + url.QueryEscape(sid) + "&url=" + url.QueryEscape(target)
}

// RegisterWrapSession mounts an isolated header set for /u?sid=<id>&url=...
// so replacing an active playback stream can reuse the same Proxy and upstream
// connection pool without mutating the current player's headers prematurely.
func (p *Proxy) RegisterWrapSession(target string, headers map[string]string) (id, localURL string) {
	return p.RegisterWrapSessionWithConfig(SessionConfig{
		URL:     target,
		Headers: headers,
	})
}

// RegisterWrapSessionWithConfig mounts an isolated /u?sid=<id>&url=... session
// with playback kind and immutable smart ad-filter policy snapshot.
func (p *Proxy) RegisterWrapSessionWithConfig(cfg SessionConfig) (id, localURL string) {
	id, s := p.newSession(cfg, true)
	return id, p.wrapWithSID(id, s.targetURL)
}

// SetHeaders replaces the headers injected on later requests. The set is
// unbound: credential headers in it are withheld until SetHeadersFor
// ties the set to a target origin.
func (p *Proxy) SetHeaders(h map[string]string) {
	p.mu.Lock()
	p.headers = clone(h)
	p.boundOrigin = ""
	p.invalidatePlaylistsLocked("u:|")
	p.mu.Unlock()
	if p.hlsPrefetch != nil {
		p.hlsPrefetch.invalidateScope("u:")
	}
}

// SetHeadersFor replaces the injected headers and binds them to target's
// origin: credential headers are only sent to that origin, on every
// request including rewritten HLS segments and keys.
func (p *Proxy) SetHeadersFor(target string, h map[string]string) {
	p.mu.Lock()
	p.headers = clone(h)
	p.boundOrigin = originOf(target)
	p.invalidatePlaylistsLocked("u:|")
	p.mu.Unlock()
	if p.hlsPrefetch != nil {
		p.hlsPrefetch.invalidateScope("u:")
	}
}

// Header returns one injected header, for tests.
func (p *Proxy) Header(name string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for k, v := range p.headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// Close stops the listener and releases upstream connections from this playback.
func (p *Proxy) Close() error {
	p.RevokeSMBServerAll()
	p.revokeWebDAVAll()
	if p.hlsPrefetch != nil {
		p.hlsPrefetch.close()
	}
	p.mu.Lock()
	sessions := make([]*proxySession, 0, len(p.sessions))
	for _, s := range p.sessions {
		sessions = append(sessions, s)
	}
	p.sessions = nil
	p.playlists = nil
	p.mu.Unlock()
	for _, s := range sessions {
		s.closeAndRelease()
	}
	if p.srv == nil {
		return nil
	}
	err := p.srv.Close()
	p.client.CloseIdleConnections()
	if p.prefetchClient != nil {
		p.prefetchClient.CloseIdleConnections()
	}
	return err
}

func isPreviewRequest(r *http.Request) bool {
	return r != nil && r.URL != nil && r.URL.Query().Get("preview") == "1"
}

func isCacheablePlaylist(raw []byte) bool {
	return bytes.Contains(raw, []byte("#EXT-X-ENDLIST")) || bytes.Contains(raw, []byte("#EXT-X-STREAM-INF:"))
}

func sessionPlaylistCacheKey(scope string, policyVersion uint64, target string) string {
	return scope + "|v" + strconv.FormatUint(policyVersion, 10) + "|" + target
}

func writePlaylistBody(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

func (p *Proxy) serveCachedPlaylist(w http.ResponseWriter, method, key string) bool {
	if method != http.MethodGet || key == "" {
		return false
	}
	now := time.Now()
	p.mu.RLock()
	entry, ok := p.playlists[key]
	p.mu.RUnlock()
	if !ok || now.After(entry.expires) {
		return false
	}
	writePlaylistBody(w, entry.body)
	return true
}

func (p *Proxy) storePlaylist(key, rewritten string, raw []byte) {
	if key == "" || !isCacheablePlaylist(raw) {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.playlists == nil {
		p.playlists = map[string]cachedPlaylist{}
	}
	for k, v := range p.playlists {
		if now.After(v.expires) {
			delete(p.playlists, k)
		}
	}
	if _, exists := p.playlists[key]; !exists && len(p.playlists) >= playlistCacheCap {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range p.playlists {
			if oldestKey == "" || v.expires.Before(oldestExp) {
				oldestKey, oldestExp = k, v.expires
			}
		}
		if oldestKey != "" {
			delete(p.playlists, oldestKey)
		}
	}
	p.playlists[key] = cachedPlaylist{
		body:    rewritten,
		expires: now.Add(playlistCacheTTL),
	}
}

func (p *Proxy) invalidatePlaylistsLocked(prefix string) {
	for k := range p.playlists {
		if strings.HasPrefix(k, prefix) {
			delete(p.playlists, k)
		}
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w = countingWriter{ResponseWriter: w, served: &p.served}
	if strings.HasPrefix(r.URL.Path, "/s/") {
		p.serveSession(w, r)
		return
	}
	if r.URL.Path == "/smb" {
		p.serveSMB(w, r)
		return
	}
	if r.URL.Path == "/webdav" {
		p.serveWebDAV(w, r)
		return
	}
	if r.URL.Path != "/u" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	target := r.URL.Query().Get("url")
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		http.Error(w, "url must be http or https", http.StatusBadRequest)
		return
	}
	reqCtx := r.Context()
	sid := r.URL.Query().Get("sid")
	var sess *proxySession
	var rootTarget string
	var sessHeaders boundHeaders
	var policyVer uint64
	if sid != "" {
		var found bool
		sess, found = p.session(sid)
		if !found {
			http.NotFound(w, r)
			return
		}
		rootTarget, sessHeaders = sess.snapshot()
		policyVer = sess.policyVersion()
		reqCtx = context.WithValue(reqCtx, sessionHeadersKey{}, sessHeaders)
	}
	isRoot := sess != nil && target == rootTarget
	isSingleVariant := sess != nil && !isRoot && sess.isAllowedSingleVariant(target)
	eligibleForAdPlan := isRoot || isSingleVariant
	isPreview := isPreviewRequest(r)
	if sess != nil && r.Method == http.MethodGet {
		if frozen, ok := sess.frozenBodyFor(target); ok {
			writePlaylistBody(w, frozen)
			return
		}
	}
	noPlanMutation := isPreview && sess != nil && sess.adFilterActive()
	var releaseFlight func()
	if sess != nil && eligibleForAdPlan && r.Method == http.MethodGet && !noPlanMutation && sess.adFilterActive() {
		if frozen, hit, rel, aborted := sess.acquireAdFlight(reqCtx, target); aborted {
			return
		} else if hit {
			writePlaylistBody(w, frozen)
			return
		} else {
			releaseFlight = rel
			defer releaseFlight()
		}
	}
	cacheKey := sessionPlaylistCacheKey("u:"+sid, policyVer, target)
	if p.serveCachedPlaylist(w, r.Method, cacheKey) {
		return
	}
	if !isSingleVariant && r.Method == http.MethodGet && r.Header.Get("Range") == "" && !isPreview && !playlist("", u.Path) {
		var bh boundHeaders
		if sid != "" {
			bh = sessHeaders
		} else {
			p.mu.RLock()
			bh = boundHeaders{headers: clone(p.headers), origin: p.boundOrigin}
			p.mu.RUnlock()
		}
		if p.serveOrPrefetchHLSSegment(w, r, "u:"+sid, target, bh) {
			return
		}
	}
	reqLimit := time.Duration(0)
	if isPreview {
		reqLimit = previewIdleTimeout
	}
	req, err := http.NewRequestWithContext(reqCtx, r.Method, u.String(), nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if sid != "" {
		applyMap(req, sessHeaders)
	} else {
		p.apply(req)
	}
	// A rewritten playlist has different byte offsets from its upstream.
	// Fetch it whole; segment and MP4 byte ranges still pass through.
	if rg := r.Header.Get("Range"); rg != "" && !playlist("", u.Path) {
		req.Header.Set("Range", rg)
	}
	resp, err := p.doWithTimeout(req, reqLimit)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	wrap := p.Wrap
	if sid != "" {
		wrap = func(raw string) string { return p.wrapWithSID(sid, raw) }
	}
	p.writeMediaResponseWithSession(w, r, resp, u, target, cacheKey, sess, sessHeaders, sid != "", eligibleForAdPlan, isSingleVariant, wrap, reqLimit, noPlanMutation, releaseFlight)
}

func (p *Proxy) writeMediaResponseWithSession(w http.ResponseWriter, r *http.Request, resp *http.Response, base *url.URL, reqTarget, cacheKey string, sess *proxySession, sessHeaders boundHeaders, hasSession, eligibleForAdPlan, isSingleVariant bool, wrap func(string) string, timeoutLimit time.Duration, noPlanMutation bool, releaseFlight func()) {
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL
	}

	if r.Method == http.MethodHead {
		if releaseFlight != nil {
			releaseFlight()
		}
		copyMediaHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if releaseFlight != nil {
			releaseFlight()
		}
		copyMediaHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	if playlist(resp.Header.Get("Content-Type"), base.Path) {
		p.writePlaylistWithSession(w, resp, base.String(), reqTarget, cacheKey, r.Context(), sess, sessHeaders, hasSession, eligibleForAdPlan, isSingleVariant, wrap, timeoutLimit, noPlanMutation, releaseFlight)
		return
	}
	// Sniff a short prefix so a playlist without a useful content type
	// still has its segment URLs rewritten.
	buf := make([]byte, 64)
	n, readErr := io.ReadFull(resp.Body, buf)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		if releaseFlight != nil {
			releaseFlight()
		}
		http.Error(w, readErr.Error(), http.StatusBadGateway)
		return
	}
	if hasEXTM3UPrefix(buf[:n]) {
		if resp.StatusCode == http.StatusPartialContent {
			p.writePlaylistWithSession(w, resp, base.String(), reqTarget, cacheKey, r.Context(), sess, sessHeaders, hasSession, eligibleForAdPlan, isSingleVariant, wrap, timeoutLimit, noPlanMutation, releaseFlight)
			return
		}
		p.writeRewrittenPlaylistWithSession(w, base.String(), reqTarget, cacheKey, io.MultiReader(bytes.NewReader(buf[:n]), resp.Body), resp.ContentLength, sess, eligibleForAdPlan, isSingleVariant, wrap, noPlanMutation, releaseFlight)
		return
	}
	if eligibleForAdPlan && !noPlanMutation && sess != nil && sess.adFilterActive() {
		startsAtZero, truncated := responseStartsAtZero(resp, n, len(buf))
		if isDefiniteNonHLSContentType(resp.Header.Get("Content-Type")) || (startsAtZero && !couldBeM3U8Prefix(buf[:n], truncated)) {
			plan, onPlan, published := sess.publishNonHLSBypass()
			if releaseFlight != nil {
				releaseFlight()
			}
			if published && onPlan != nil {
				onPlan(plan)
			}
		} else if releaseFlight != nil {
			releaseFlight()
		}
	} else if releaseFlight != nil {
		releaseFlight()
	}
	copyMediaHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if n > 0 {
		_, _ = w.Write(buf[:n])
	}
	// w is a countingWriter; ResponseController reaches the server's
	// flusher through Unwrap. A response without a length is a live
	// stream (chunked HTTP-FLV and the like) and must reach the player
	// chunk by chunk, not sit in the server's write buffer.
	rc := http.NewResponseController(w)
	if resp.Header.Get("Content-Length") == "" && rc.Flush() == nil {
		copyFlushing(w, resp.Body, rc)
		return
	}
	_, _ = io.Copy(w, resp.Body)
}

func copyFlushing(dst io.Writer, src io.Reader, rc *http.ResponseController) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *Proxy) writePlaylistWithSession(w http.ResponseWriter, resp *http.Response, playlistURL, reqTarget, cacheKey string, ctx context.Context, sess *proxySession, sessHeaders boundHeaders, hasSession, eligibleForAdPlan, isSingleVariant bool, wrap func(string) string, timeoutLimit time.Duration, noPlanMutation bool, releaseFlight func()) {
	if resp.StatusCode == http.StatusPartialContent {
		// Extensionless playlist endpoints can only be identified after the
		// response. Retry without the player's range before rewriting.
		if hasSession {
			ctx = context.WithValue(ctx, sessionHeadersKey{}, sessHeaders)
		}
		req := resp.Request.Clone(ctx)
		req.Header.Del("Range")
		applyMap(req, sessHeaders)
		_ = resp.Body.Close()
		full, err := p.doWithTimeout(req, timeoutLimit)
		if err != nil {
			if releaseFlight != nil {
				releaseFlight()
			}
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer full.Body.Close()
		if full.StatusCode != http.StatusOK {
			if releaseFlight != nil {
				releaseFlight()
			}
			http.Error(w, "upstream did not return a complete playlist", http.StatusBadGateway)
			return
		}
		resp = full
		playlistURL = full.Request.URL.String()
	}
	p.writeRewrittenPlaylistWithSession(w, playlistURL, reqTarget, cacheKey, resp.Body, resp.ContentLength, sess, eligibleForAdPlan, isSingleVariant, wrap, noPlanMutation, releaseFlight)
}

func (p *Proxy) writeRewrittenPlaylistWithSession(w http.ResponseWriter, playlistURL, reqTarget, cacheKey string, reader io.Reader, contentLength int64, sess *proxySession, eligibleForAdPlan, isSingleVariant bool, wrap func(string) string, noPlanMutation bool, releaseFlight func()) {
	body, exceeded, err := httpx.ReadLimit(reader, contentLength, playlistLimit)
	if err != nil {
		if releaseFlight != nil {
			releaseFlight()
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if exceeded {
		if releaseFlight != nil {
			releaseFlight()
		}
		http.Error(w, "upstream HLS playlist exceeds size limit", http.StatusBadGateway)
		return
	}
	if !hasEXTM3UPrefix(body) {
		if releaseFlight != nil {
			releaseFlight()
		}
		http.Error(w, "upstream returned a page instead of an HLS playlist", http.StatusBadGateway)
		return
	}

	// Preview requests arriving before the main playback publishes its plan
	// must not create/overwrite plans, cache entries, or prefetch registrations.
	if noPlanMutation {
		if releaseFlight != nil {
			releaseFlight()
		}
		out, _ := rewriteM3U8WithSegments(string(body), playlistURL, wrap)
		writePlaylistBody(w, out)
		return
	}

	if sess != nil && sess.isClosed() {
		if releaseFlight != nil {
			releaseFlight()
		}
		http.Error(w, "session closed", http.StatusNotFound)
		return
	}

	if sess == nil || !sess.adFilterActive() || !eligibleForAdPlan {
		if releaseFlight != nil {
			releaseFlight()
		}
		out, segments := rewriteM3U8WithSegments(string(body), playlistURL, wrap)
		p.storePlaylist(cacheKey, out, body)
		if p.hlsPrefetch != nil && isVODMediaPlaylist(body) && len(segments) > 1 {
			scope, _, _ := strings.Cut(cacheKey, "|")
			p.hlsPrefetch.registerPlaylist(scope, segments)
		}
		writePlaylistBody(w, out)
		return
	}

	sess.mu.RLock()
	masterSeen := sess.adMasterSeen
	policy := sess.adPolicy
	playbackID := sess.id
	onPlan := sess.onAdPlan
	sessClosed := sess.closed
	sess.mu.RUnlock()

	if sessClosed {
		if releaseFlight != nil {
			releaseFlight()
		}
		http.Error(w, "session closed", http.StatusNotFound)
		return
	}

	if !masterSeen {
		mi := inspectMasterPlaylist(body, playlistURL)
		if mi.kind == masterSafeSingleVariant && !isSingleVariant && mi.variantURL != reqTarget && mi.variantURL != playlistURL {
			out, _ := rewriteM3U8WithSegments(string(body), playlistURL, wrap)
			sess.mu.Lock()
			if !sess.closed && sess.adPlan == nil && sess.adFrozen == nil && !sess.adMasterSeen && sess.adSingleVariant == "" {
				sess.adSingleVariant = mi.variantURL
				sess.adMasterFrozen = &adMasterSnapshot{
					targetURL:   reqTarget,
					wrappedBody: out,
				}
			}
			stillOpen := !sess.closed
			sess.mu.Unlock()
			if releaseFlight != nil {
				releaseFlight()
			}
			if stillOpen {
				p.storePlaylist(cacheKey, out, body)
			}
			writePlaylistBody(w, out)
			return
		}
		if mi.kind != masterNone {
			reason := mi.bypassReason
			if reason == "" || (mi.kind == masterSafeSingleVariant && (isSingleVariant || mi.variantURL == reqTarget || mi.variantURL == playlistURL)) {
				reason = BypassMasterPlaylist
			}
			out, _ := rewriteM3U8WithSegments(string(body), playlistURL, wrap)
			plan := bypassPlan(playbackID, policy.Version, reason, 0, 0)
			var notify *AdPlan
			sess.mu.Lock()
			if !sess.closed {
				sess.adMasterSeen = true
				sess.adSingleVariant = ""
				if sess.adPlan == nil && sess.adFrozen == nil {
					planCopy := plan.Clone()
					sess.adPlan = &planCopy
					notifyCopy := plan.Clone()
					notify = &notifyCopy
				}
			}
			stillOpen := !sess.closed
			sess.mu.Unlock()
			if releaseFlight != nil {
				releaseFlight()
			}
			if notify != nil && onPlan != nil {
				onPlan(*notify)
			}
			if stillOpen {
				p.storePlaylist(cacheKey, out, body)
			}
			writePlaylistBody(w, out)
			return
		}
	}

	var (
		filteredBody string
		plan         AdPlan
	)
	if masterSeen {
		filteredBody = string(body)
		plan = bypassPlan(playbackID, policy.Version, BypassMasterVariant, 0, 0)
	} else {
		filteredBody, plan = FilterVODPlaylist(body, playlistURL, playbackID, policy)
	}

	out, segments := rewriteM3U8WithSegments(filteredBody, playlistURL, wrap)

	// Publish immutable snapshot and plan before returning the playlist body.
	var notify *AdPlan
	sess.mu.Lock()
	if !sess.closed {
		if plan.Status == AdStatusBypassed && plan.BypassReason == BypassMasterPlaylist {
			sess.adMasterSeen = true
		}
		canFreeze := !masterSeen && (plan.Status == AdStatusFiltered || plan.Status == AdStatusNoAds)
		if sess.adPlan == nil && sess.adFrozen == nil && !masterSeen {
			sess.adSingleVariant = ""
			planCopy := plan.Clone()
			sess.adPlan = &planCopy
			if canFreeze {
				sess.adFrozen = &adPlaylistSnapshot{
					targetURL:   reqTarget,
					baseURL:     playlistURL,
					rawBody:     append([]byte(nil), body...),
					wrappedBody: out,
					plan:        planCopy,
				}
			}
			notifyCopy := plan.Clone()
			notify = &notifyCopy
		}
	}
	sess.mu.Unlock()

	if releaseFlight != nil {
		releaseFlight()
	}

	if notify != nil && onPlan != nil {
		onPlan(*notify)
	}

	sess.mu.RLock()
	stillOpen := !sess.closed
	sess.mu.RUnlock()
	if stillOpen {
		p.storePlaylist(cacheKey, out, body)
		if p.hlsPrefetch != nil && isVODMediaPlaylist(body) && len(segments) > 1 {
			scope, _, _ := strings.Cut(cacheKey, "|")
			p.hlsPrefetch.registerPlaylist(scope, segments)
		}
	}
	writePlaylistBody(w, out)
}

func (p *Proxy) apply(req *http.Request) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	applyMap(req, boundHeaders{headers: p.headers, origin: p.boundOrigin})
}

var (
	utf8BOM   = []byte{0xEF, 0xBB, 0xBF}
	extM3UTag = []byte("#EXTM3U")
)

func trimPlaylistPrefix(b []byte) []byte {
	b = bytes.TrimPrefix(b, utf8BOM)
	return bytes.TrimSpace(b)
}

func hasEXTM3UPrefix(b []byte) bool {
	return len(b) > 0 && bytes.HasPrefix(trimPlaylistPrefix(b), extM3UTag)
}

func couldBeM3U8Prefix(b []byte, truncated bool) bool {
	if truncated && len(b) > 0 && len(b) < len(utf8BOM) && bytes.HasPrefix(utf8BOM, b) {
		return true
	}
	b = bytes.TrimPrefix(b, utf8BOM)
	b = bytes.TrimLeft(b, " \t\r\n")
	if len(b) == 0 {
		return truncated
	}
	if bytes.HasPrefix(b, extM3UTag) {
		return true
	}
	if truncated && len(b) < len(extM3UTag) && bytes.HasPrefix(extM3UTag, b) {
		return true
	}
	return false
}

func isDefiniteNonHLSContentType(ct string) bool {
	if playlist(ct, "") {
		return false
	}
	mt, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(ct)), ";")
	mt = strings.TrimSpace(mt)
	return strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "audio/") || mt == "application/mp4"
}

func responseStartsAtZero(resp *http.Response, sniffed, bufLen int) (startsAtZero, truncated bool) {
	switch resp.StatusCode {
	case http.StatusOK:
		return true, sniffed == bufLen
	case http.StatusPartialContent:
		start, end, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok {
			return false, true
		}
		return start == 0, end < total-1 || sniffed == bufLen
	default:
		return false, true
	}
}

func playlist(ct, pth string) bool {
	lct := strings.ToLower(ct)
	lp := strings.ToLower(pth)
	return strings.Contains(lct, "mpegurl") || strings.Contains(lct, "m3u8") || strings.HasSuffix(lp, ".m3u8")
}

func copyMediaHeaders(dst, src http.Header) {
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := src.Get(k); v != "" {
			dst.Set(k, v)
		}
	}
}

func rewriteM3U8(body, playlistURL string, wrap func(string) string) string {
	out, _ := rewriteM3U8WithSegments(body, playlistURL, wrap)
	return out
}

func rewriteM3U8WithSegments(body, playlistURL string, wrap func(string) string) (string, []string) {
	lines := strings.Split(body, "\n")
	var segments []string
	for i, line := range lines {
		trim := strings.TrimRight(line, "\r")
		raw := strings.TrimSpace(trim)
		if raw == "" {
			lines[i] = trim
			continue
		}
		if strings.HasPrefix(raw, "#") {
			lines[i] = uriAttr.ReplaceAllStringFunc(trim, func(m string) string {
				sub := uriAttr.FindStringSubmatch(m)
				if len(sub) < 2 || sub[1] == "" {
					return m
				}
				return `URI="` + wrap(urljoin.Join(playlistURL, sub[1])) + `"`
			})
			continue
		}
		joined := urljoin.Join(playlistURL, raw)
		segments = append(segments, joined)
		lines[i] = wrap(joined)
	}
	return strings.Join(lines, "\n"), segments
}

func clone(h map[string]string) map[string]string {
	if len(h) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = v
	}
	return out
}
