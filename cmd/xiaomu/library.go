package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/douban"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

type libraryDocument struct {
	doc  *config.Config
	line string
	open bool // expanded on the sources page
}

// titleGroup is one title with every site that has it.
type titleGroup struct {
	name  string
	items []library.Item
}

// itemID identifies one video within one configured site without copying the
// site's full Entry.Key() string for every video in the same page.
type itemID struct {
	entryKey string
	videoID  catalog.ID
}

// libraryScan is one pass over the library: the home feed, a search, or a
// saved title's source lookup.
// A scan owns its sessions; a generation rejects replies of an older pass.
type libraryScan struct {
	items            []library.Item
	groups           []titleGroup
	groupIndex       map[string]int
	groupIndexLen    int
	groupIndexHead   *library.Item
	groupQuery       string
	incremental      *searchGroups
	seen             map[itemID]struct{}
	sortBuf          []library.Item
	keysBuf          []string
	keysOutBuf       []string
	ranksBuf         []uint8
	hot              map[string]bool // Douban hot titles, for feed ranking
	more             []library.Target
	query            string
	exactTitle       string // normalized title to retain for a playback lookup
	selected         int
	grid             ui.GridState
	scroll           ui.ScrollState
	lastScrollY      float32
	feedMoreFailed   bool
	appendingFeed    bool
	retryingSearch   bool
	cancel           context.CancelFunc
	generation       uint64
	running, stopped bool
	skeletonSince    time.Time
	progress         library.Event
}

const docFailTTL = 10 * time.Minute

// UI state is updated only through dispatch. The feed and the search run
// side by side, so going back from a search never reloads the home page.
type libraryBrowser struct {
	root           *config.Config
	cached         map[string]*config.Config
	failedDocs     map[string]time.Time
	liveChannels   map[string][]iptv.Channel
	liveEPG        map[string]string
	searchCache    *library.SearchCache
	documents      []libraryDocument
	stoppedResults []library.Item // candidates awaiting validation against refreshed documents
	feed, search   libraryScan
	ctx            context.Context
	cancel         context.CancelFunc
}

// libraryContext returns a shared parent context for every background and
// search task bound to the current library (feed scan, search scan, following
// refresh, and source speed test). Canceling it tears down all four atomically
// so a slot released by one cannot be grabbed by another targeting the old config.
func (a *app) libraryContext() context.Context {
	if a.library.ctx == nil {
		a.library.ctx, a.library.cancel = source.WithCancelScope(context.Background())
	}
	return a.library.ctx
}

func (a *app) cancelLibraryWork() {
	if a.library.cancel != nil {
		a.library.cancel()
		a.library.cancel = nil
	}
	a.library.ctx = nil
}

func (a *app) stopScan(s *libraryScan) {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.generation++
	s.running = false
	s.retryingSearch = false
	s.skeletonSince = time.Time{}
}

// resetLibrary replaces the imported configuration; nil removes it.
func (a *app) resetLibrary(doc *config.Config) {
	a.resetLibraryWithCache(doc, nil, nil, nil)
}

// The startup reader transfers ownership of the decoded channel cache.
// loadLiveSourceThen copies the selected playlist before it becomes active.
func (a *app) resetLibraryWithCache(doc *config.Config, cached map[string]*config.Config, liveChannels map[string][]iptv.Channel, liveEPG map[string]string) {
	a.cancelLibraryWork()
	a.cancelSourceSpeedTest()
	a.cancelFollowingRefresh()
	l := &a.library
	a.stopScan(&l.feed)
	a.stopScan(&l.search)
	search := libraryScan{generation: l.search.generation, selected: -1}
	var stoppedResults []library.Item
	if a.inStack(routeSearch) {
		search.query, search.stopped = l.search.query, l.search.stopped
		if search.stopped && doc != nil {
			search.grid, search.selected = l.search.grid, l.search.selected
			stoppedResults = l.stoppedResults
			if stoppedResults == nil {
				stoppedResults = l.search.items
			}
		}
	}
	previousDocs := l.cached
	docs := maps.Clone(cached)
	if docs == nil {
		docs = map[string]*config.Config{}
	}
	*l = libraryBrowser{
		root:           doc,
		cached:         docs,
		liveChannels:   liveChannels,
		liveEPG:        cloneStringMap(liveEPG),
		feed:           libraryScan{generation: l.feed.generation, selected: -1},
		search:         search,
		stoppedResults: stoppedResults,
	}
	a.restoreStoppedSearchResults()
	if doc != nil && len(doc.Lines) == 0 {
		l.stoppedResults = nil
	}
	a.refreshTitleSearch(previousDocs)
	if doc != nil {
		if l.search.query != "" && !l.search.stopped {
			a.startScan(&l.search, l.search.query, false)
		}
		a.startScan(&l.feed, "", false)
		a.loadDiscoveryTab(false)
		a.refreshFollowing()
	}
}

func (l *libraryBrowser) reachableDocuments(previous map[string]*config.Config) map[string]libraryDocument {
	docs := map[string]libraryDocument{l.root.URL: {doc: l.root, line: l.root.Line}}
	for remaining := slices.Clone(l.root.Lines); len(remaining) > 0; remaining = remaining[1:] {
		line := remaining[0]
		doc := l.cached[line.URL]
		if doc == nil {
			doc = previous[line.URL]
		}
		if doc != nil && docs[doc.URL].doc == nil {
			docs[doc.URL] = libraryDocument{doc: doc, line: line.Name}
			remaining = append(remaining, doc.Lines...)
		}
	}
	return docs
}

func (a *app) restoreStoppedSearchResults() {
	l := &a.library
	if len(l.stoppedResults) == 0 {
		return
	}
	entries := make(map[string]library.Entry)
	for _, document := range l.reachableDocuments(nil) {
		for _, site := range document.doc.Sites {
			if site.Kind.Unsupported() || !site.SearchEnabled() {
				continue
			}
			entry := library.Entry{Config: document.doc, Site: site, Line: document.line}
			entries[entry.Key()] = entry
		}
	}
	s := &l.search
	clear(s.items)
	s.items = s.items[:0]
	for _, item := range l.stoppedResults {
		entry, ok := entries[entryKey(item.Entry)]
		if ok && entry.Site.Type == item.Entry.Site.Type && entry.Site.Kind == item.Entry.Site.Kind {
			item.Entry = entry
			s.items = append(s.items, item)
		}
	}
	s.rebuildGroups(nil)
	if s.selected >= len(a.privateSearch.results) {
		s.selected = -1
	}
}

func (a *app) activeFailedDocs() map[string]bool {
	l := &a.library
	if len(l.failedDocs) == 0 {
		return nil
	}
	now := time.Now()
	var skipDocs map[string]bool
	for docURL, failedAt := range l.failedDocs {
		if now.Sub(failedAt) < docFailTTL {
			if skipDocs == nil {
				skipDocs = make(map[string]bool, len(l.failedDocs))
			}
			skipDocs[docURL] = true
		} else {
			delete(l.failedDocs, docURL)
		}
	}
	return skipDocs
}

func (a *app) recordLibraryDocOutcome(docURL string, doc *config.Config, err error) {
	l := &a.library
	if doc != nil {
		delete(l.failedDocs, docURL)
		delete(l.failedDocs, doc.URL)
		if l.cached == nil {
			l.cached = map[string]*config.Config{}
		}
		if docURL != "" {
			l.cached[docURL] = doc
		}
		if doc.URL != "" {
			l.cached[doc.URL] = doc
		}
		return
	}
	if docURL != "" && err != nil && !errors.Is(err, context.Canceled) {
		if l.failedDocs == nil {
			l.failedDocs = map[string]time.Time{}
		}
		l.failedDocs[docURL] = time.Now()
	}
}

// searchLibrary shows the results for the toolbar's text above the tab.
func (a *app) searchLibrary() {
	a.searchLibraryWithPrivate(true)
}

func (a *app) searchLibraryWithPrivate(includePrivate bool) {
	hasSources, hasPrivate := a.library.root != nil, includePrivate && a.hasPrivateLibrary()
	if !hasSources && !hasPrivate {
		a.setNotice("请先添加片源，再搜索片名")
		return
	}
	query := strings.TrimSpace(a.browser.query)
	if query == "" {
		a.setNotice("请输入片名")
		return
	}
	a.pendingLibrary = nil
	if hasSources {
		if err := a.searchHistory.record(query); err != nil {
			a.status = "搜索记录保存失败：" + err.Error()
		}
	}
	a.focusSearchGrid = true
	a.cancelJob(jobTitle)
	for len(a.nav) > 1 {
		a.pop()
	}
	a.push(routeSearch)
	a.browser.query = query
	if hasSources {
		a.startScan(&a.library.search, query, false)
	} else {
		a.library.search.query = query
		a.library.search.stopped = false
		a.library.search.selected = -1
		a.library.search.grid.ScrollTo(0, ui.Start)
	}
	if hasPrivate {
		a.startPrivateSearch(query)
	}
}

func (a *app) startScan(s *libraryScan, query string, more bool) {
	mode := scanFresh
	if more {
		mode = scanMore
	}
	a.runLibraryScan(s, query, mode)
}

type scanMode uint8

const (
	scanFresh scanMode = iota
	scanMore
	scanReload
	scanRetry
)

func (a *app) runLibraryScan(s *libraryScan, query string, mode scanMode) {
	l := &a.library
	if l.root == nil || a.closed {
		return
	}
	a.stopScan(s)
	if s == &l.search {
		l.stoppedResults = nil
	}
	if l.searchCache == nil {
		l.searchCache = &library.SearchCache{}
	}
	more := mode == scanMore
	skipFailed := mode == scanFresh || more
	var skip map[string]bool
	if skipFailed && strings.TrimSpace(query) != "" {
		skip = a.siteHealth.snapshotKeys()
	}
	var skipDocs map[string]bool
	if skipFailed {
		skipDocs = a.activeFailedDocs()
	}
	var preferred map[string]bool
	if key := titleKey(query); key != "" {
		if entryKey := a.sourceMemory.entries[key].Preferred.EntryKey; entryKey != "" {
			preferred = map[string]bool{entryKey: true}
		}
	}
	options := library.Options{
		Assets:        strings.TrimSpace(a.browser.assets),
		Query:         query,
		Cached:        maps.Clone(l.cached),
		SearchCache:   l.searchCache,
		Skip:          skip,
		SkipDocs:      skipDocs,
		Interactive:   s == &a.library.search,
		Latency:       a.latency.snapshot(),
		PreferredKeys: preferred,
	}
	if t := a.title; t != nil && s == t.sourceScan {
		// Refresh the other sites, even when a previous search cached a miss.
		options.SearchCache = nil
		if options.Skip == nil {
			options.Skip = make(map[string]bool)
		}
		options.Skip[entryKey(t.item.Entry)] = true
	}
	if more {
		options.More = append([]library.Target(nil), s.more...)
		if len(options.More) == 0 {
			return
		}
	} else if mode == scanRetry {
		// A stopped search restored after a config refresh only has its items.
		if s.seen == nil && len(s.items) > 0 {
			s.seen = make(map[itemID]struct{}, len(s.items))
			for _, item := range s.items {
				s.seen[itemID{entryKey: item.Entry.Key(), videoID: item.Video.ID}] = struct{}{}
			}
		}
	} else {
		// A refresh owns this buffer; group/detail snapshots own their copies.
		// Clear references before reuse, and release capacity on a new query.
		if query == s.query {
			clear(s.items)
			s.items = s.items[:0]
			clear(s.seen)
			clear(s.sortBuf)
			s.sortBuf = s.sortBuf[:0]
			clear(s.keysBuf)
			s.keysBuf = s.keysBuf[:0]
			clear(s.keysOutBuf)
			s.keysOutBuf = s.keysOutBuf[:0]
			s.ranksBuf = s.ranksBuf[:0]
		} else {
			s.items, s.seen = nil, nil
			s.sortBuf, s.keysBuf, s.keysOutBuf, s.ranksBuf = nil, nil, nil, nil
		}
		s.groups, s.groupIndex, s.groupIndexLen, s.groupIndexHead = nil, nil, 0, nil
		s.groupQuery, s.incremental = "", nil
		if s.seen == nil {
			s.seen = make(map[itemID]struct{})
		}
		s.selected = -1
		s.scroll.Y, s.lastScrollY = 0, 0
		s.hot = nil
		if query == "" {
			s.hot = a.hotTitles()
		}
	}
	if mode != scanRetry {
		s.more = nil
	}
	s.progress = library.Event{}
	s.feedMoreFailed = false
	s.appendingFeed = more && s == &l.feed
	s.retryingSearch = mode == scanRetry
	s.query, s.running, s.stopped = query, true, false
	ctx, cancel := context.WithCancel(a.libraryContext())
	s.cancel = cancel
	generation, root, dispatch := s.generation, l.root, a.dispatch
	update := func(fn func()) {
		guarded := func() {
			if !a.closed && s.generation == generation {
				fn()
			}
		}
		if dispatch == nil {
			guarded()
		} else {
			dispatch(guarded)
		}
	}
	work := func() {
		// At most one update is queued per scan. Keep arrivals together until
		// the UI takes them, so a burst cannot fill the main queue with sorts.
		var mu sync.Mutex
		var pending []library.Event
		var scheduled, finished bool
		var scanErr error
		publish := func() {
			update(func() {
				mu.Lock()
				events, done, err := pending, finished, scanErr
				pending, scheduled = nil, false
				mu.Unlock()
				a.applyLibraryEvents(s, events)
				if done {
					s.running, s.cancel, s.stopped = false, nil, err != nil
					s.retryingSearch = false
					if s == &l.feed {
						l.stoppedResults = nil
					}
					a.autoOpenTitle()
				}
			})
		}
		enqueue := func(event *library.Event, done bool, err error) {
			mu.Lock()
			if event != nil {
				pending = append(pending, *event)
			}
			if done {
				finished, scanErr = true, err
			}
			schedule := !scheduled
			scheduled = true
			mu.Unlock()
			if schedule {
				if dispatch == nil {
					publish()
				} else {
					time.AfterFunc(16*time.Millisecond, publish)
				}
			}
		}
		err := library.Scan(ctx, root, options, func(event library.Event) { enqueue(&event, false, nil) })
		cancel()
		enqueue(nil, true, err)
	}
	if dispatch == nil {
		work()
	} else {
		go work()
	}
}

// reloadScan repeats a pass, asking again the sites that failed before.
func (a *app) reloadScan(s *libraryScan) {
	a.library.searchCache = &library.SearchCache{}
	a.runLibraryScan(s, s.query, scanReload)
}

func (a *app) retrySearchSites() {
	a.library.searchCache = &library.SearchCache{}
	s := &a.library.search
	a.runLibraryScan(s, s.query, scanRetry)
}

func (a *app) resumeLibrarySearch() {
	a.library.search.stopped = false
	if a.library.root != nil {
		a.retrySearchSites()
	}
	if term := a.privateSearch.term; term != "" {
		a.runPrivateSearch(term, a.privateSearchTargets())
	}
}

func (a *app) applyLibraryEvents(s *libraryScan, events []library.Event) {
	// Reserve once, when the first new item in the batch is accepted.
	// Empty and duplicate-only replies leave the result buffers untouched.
	additional := 0
	for _, event := range events {
		if event.Result != nil && event.Err == nil {
			additional += len(event.Result.Page.Videos)
		}
	}
	itemCount := len(s.items)
	canAppendSearch := s.groupQuery != "" && itemCount > 0 && s.groupIndexLen == itemCount && s.groupIndexHead == &s.items[0]
	docsChanged := false
	for _, event := range events {
		if a.appendLibraryEvent(s, event, additional) {
			docsChanged = true
		}
		if len(s.items) > itemCount {
			additional = 0
		}
	}
	changed := len(s.items) > itemCount
	if docsChanged {
		a.restoreStoppedSearchResults()
		if a.persist && a.library.root != nil && a.browser.configURL != "" {
			_ = a.saveConfigCache()
		}
	}
	if changed {
		privateCount := len(a.privateSearch.results)
		var selectedTitle string
		if s == &a.library.search && s.selected >= privateCount && s.selected < privateCount+len(s.groups) {
			selectedTitle = titleKey(s.groups[s.selected-privateCount].name)
		}
		query := titleKey(s.query)
		if !canAppendSearch || len(s.items) <= itemCount || docsChanged || s.appendingFeed || query != s.groupQuery || !s.appendSearchGroups(itemCount, query) {
			keys := a.rankLibraryItems(s)
			s.rebuildGroups(keys)
			if !s.appendingFeed {
				s.groupQuery = query
			}
		}
		if selectedTitle != "" {
			if i, ok := s.groupIndex[selectedTitle]; ok {
				s.selected = privateCount + i
			}
		}
		// Release scratch string references while retaining slice capacity.
		clear(s.keysBuf)
		s.keysBuf = s.keysBuf[:0]
		clear(s.keysOutBuf)
		s.keysOutBuf = s.keysOutBuf[:0]
		if s == a.titleSearch() {
			a.autoOpenTitle()
		}
	}
}

func (s *libraryScan) rebuildGroups(keys []string) {
	s.groupQuery, s.incremental = "", nil
	s.groups, s.groupIndex = groupTitlesWithKeys(s.items, keys)
	s.markGroupIndexCurrent()
}

func (s *libraryScan) markGroupIndexCurrent() {
	s.groupIndexLen = len(s.items)
	s.groupIndexHead = nil
	if len(s.items) > 0 {
		s.groupIndexHead = &s.items[0]
	}
}

// rankLibraryItems stably partitions s.items into the three ranking buckets
// (0, 1, 2) in O(N) time and returns each ranked item's normalized titleKey
// so groupTitlesWithKeys does not recompute it.
func (a *app) rankLibraryItems(s *libraryScan) []string {
	n := len(s.items)
	if n == 0 {
		return nil
	}
	if cap(s.keysBuf) < n {
		s.keysBuf = make([]string, n)
	} else {
		s.keysBuf = s.keysBuf[:n]
	}
	if s.appendingFeed {
		// Keep the already visible feed entries in place when appending pages.
		for i, item := range s.items {
			s.keysBuf[i] = titleKey(item.Video.Name)
		}
		return s.keysBuf
	}
	if cap(s.ranksBuf) < n {
		s.ranksBuf = make([]uint8, n)
	} else {
		s.ranksBuf = s.ranksBuf[:n]
	}
	queryKey := ""
	if s.query != "" {
		queryKey = titleKey(s.query)
	}
	var counts [3]int
	ordered := true
	var prevRank uint8
	for i := range n {
		key := titleKey(s.items[i].Video.Name)
		s.keysBuf[i] = key
		r := uint8(libraryItemRankWithKey(s.items[i], key, queryKey, s.hot))
		s.ranksBuf[i] = r
		counts[r]++
		if r < prevRank {
			ordered = false
		}
		prevRank = r
	}
	if ordered {
		return s.keysBuf
	}
	if cap(s.sortBuf) < n {
		s.sortBuf = make([]library.Item, n)
	} else {
		s.sortBuf = s.sortBuf[:n]
	}
	if cap(s.keysOutBuf) < n {
		s.keysOutBuf = make([]string, n)
	} else {
		s.keysOutBuf = s.keysOutBuf[:n]
	}
	pos := [3]int{0, counts[0], counts[0] + counts[1]}
	for i := range n {
		b := s.ranksBuf[i]
		dst := pos[b]
		pos[b] = dst + 1
		s.sortBuf[dst] = s.items[i]
		s.keysOutBuf[dst] = s.keysBuf[i]
	}
	copy(s.items, s.sortBuf)
	clear(s.sortBuf)
	s.sortBuf = s.sortBuf[:0]
	return s.keysOutBuf
}

func (a *app) appendLibraryEvent(s *libraryScan, event library.Event, reserve int) bool {
	l := &a.library
	s.progress = event
	docAdded := false
	if doc := event.Document; doc != nil {
		delete(l.failedDocs, event.URL)
		delete(l.failedDocs, doc.URL)
		if l.cached[event.URL] != doc || l.cached[doc.URL] != doc {
			l.cached[event.URL], l.cached[doc.URL] = doc, doc
			if doc != l.root {
				docAdded = true
			}
		}
		known := false
		for _, existing := range l.documents {
			if existing.doc.URL == doc.URL {
				known = true
				break
			}
		}
		if !known && len(doc.Lines) == 0 {
			l.documents = append(l.documents, libraryDocument{doc: doc, line: event.Line, open: len(l.documents) == 0})
			// A separately imported IPTV list retains priority over depot lives.
			if a.live.url == "" && doc != l.root {
				a.live.sources = append(a.live.sources, doc.Lives...)
			}
		}
	} else if event.Result == nil && event.URL != "" && event.Err != nil && !errors.Is(event.Err, context.Canceled) {
		if l.failedDocs == nil {
			l.failedDocs = map[string]time.Time{}
		}
		l.failedDocs[event.URL] = time.Now()
	}
	result := event.Result
	if result == nil {
		return docAdded
	}
	entryKey := result.Target.Entry.Key()
	// A site just answered: record latency on success, and update live health
	// from home scans (or heal a site that returns search results).
	if event.Duration > 0 && event.Err == nil {
		// The store is best-effort: a failed save must not disturb
		// the scan, and the next measurement overwrites it anyway.
		a.recordLatency(entryKey, event.Duration)
	}
	if s.query == "" {
		if event.Duration > 0 {
			if event.Err != nil || result.Target.Page <= 1 && len(result.Page.Videos) == 0 {
				a.markSiteFailedWithReason(entryKey, siteHealthReasonHome)
			} else if len(result.Page.Videos) > 0 {
				a.markSiteHealthy(entryKey)
			}
		}
	} else if event.Err == nil && len(result.Page.Videos) > 0 {
		a.markSiteHealthy(entryKey)
	}
	if event.Err != nil {
		// A failed later page can be retried without repeating successful pages.
		if result.Target.Page > 1 {
			s.more = append(s.more, result.Target)
			s.feedMoreFailed = s == &l.feed
		}
		return docAdded
	}
	if s.seen == nil {
		s.seen = make(map[itemID]struct{})
	}
	for _, video := range result.Page.Videos {
		if video.ID == "" || s.exactTitle != "" && titleKey(video.Name) != s.exactTitle {
			continue
		}
		id := itemID{entryKey: entryKey, videoID: video.ID}
		if _, dup := s.seen[id]; dup {
			continue
		}
		if reserve > 0 {
			s.items = slices.Grow(s.items, reserve)
			reserve = 0
		}
		s.seen[id] = struct{}{}
		s.items = append(s.items, library.Item{Entry: result.Target.Entry, Video: video})
	}
	if result.Next != nil && s == &l.feed {
		s.more = append(s.more, *result.Next)
	} else if s.query != "" && result.Page.HasNext {
		next := library.Target{Entry: result.Target.Entry, Page: result.Target.Page + 1}
		if s.retryingSearch {
			for i, target := range s.more {
				if target.Entry.Key() == entryKey {
					if target.Page < next.Page {
						s.more[i] = next
					}
					return docAdded
				}
			}
		}
		s.more = append(s.more, next)
	}
	return docAdded
}

func itemKey(item library.Item) string {
	return item.Entry.Key() + "\x00" + string(item.Video.ID)
}

// titleKey is what makes two sites' videos the same title: the name without
// case, surrounding space or title marks.
func titleKey(name string) string {
	s := strings.Trim(strings.TrimSpace(name), "《》")
	if isLowerNoAlloc(s) {
		return s
	}
	return strings.ToLower(s)
}

// isLowerNoAlloc reports whether s is guaranteed unchanged by strings.ToLower.
// CJK Unified Ideographs and CJK symbols have no case folding in Unicode, so
// Chinese titles take the zero-allocation fast path instead of falling through
// strings.ToLower's non-ASCII builder allocation.
func isLowerNoAlloc(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 'A' && b <= 'Z' {
				return false
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !((r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3000 && r <= 0x303F)) {
			return false
		}
		i += size
	}
	return true
}

// groupTitles merges videos of the same title, in the order they first show.
// A video without a name stays on its own.
func groupTitles(items []library.Item) []titleGroup {
	groups, _ := groupTitlesWithKeys(items, nil)
	return groups
}

func groupTitlesWithKeys(items []library.Item, precomputedKeys []string) ([]titleGroup, map[string]int) {
	groups := make([]titleGroup, 0, len(items))
	index := make(map[string]int, len(items))
	counts := make([]int, 0, len(items))
	membership := make([]int, len(items))
	for n, item := range items {
		var key string
		if n < len(precomputedKeys) {
			key = precomputedKeys[n]
		} else {
			key = titleKey(item.Video.Name)
		}
		if key == "" {
			key = "\x00" + itemKey(item)
		}
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, titleGroup{name: videoTitle(item.Video)})
			counts = append(counts, 0)
		}
		counts[i]++
		membership[n] = i
	}
	// One independent snapshot avoids thousands of small allocations and
	// remains valid when a later page sorts or refreshes the scan's items.
	storage := make([]library.Item, len(items))
	offset := 0
	for i, count := range counts {
		groups[i].items = storage[offset : offset : offset+count]
		offset += count
	}
	for n, item := range items {
		i := membership[n]
		groups[i].items = append(groups[i].items, item)
	}
	return groups, index
}

// origin says where a title comes from: its site, or how many have it.
func (g titleGroup) origin() string {
	if len(g.items) == 1 {
		return g.items[0].Entry.Label()
	}
	return fmt.Sprintf("%d 个来源", len(g.items))
}

func libraryItemRank(item library.Item, query string, hot map[string]bool) int {
	queryKey := ""
	if query != "" {
		queryKey = titleKey(query)
	}
	return libraryItemRankWithKey(item, titleKey(item.Video.Name), queryKey, hot)
}

func libraryItemRankWithKey(item library.Item, name, query string, hot map[string]bool) int {
	if query == "" {
		// The feed is the sites' latest updates. A title the Douban lists
		// already call hot comes first, so the feed surfaces what is
		// popular now instead of whichever site answered first; CMS sites
		// follow, then the rest.
		if hot[name] {
			return 0
		}
		if item.Entry.Site.Kind == config.KindJSON || item.Entry.Site.Kind == config.KindXML {
			return 1
		}
		return 2
	}
	if name == query {
		return 0
	}
	if strings.Contains(name, query) {
		return 1
	}
	return 2
}

func (s *libraryScan) unavailableSites() int {
	return s.progress.Failed + s.progress.Cooling + s.progress.SkippedHealth
}

func (s *libraryScan) summary() string {
	verb := "推荐"
	subject := ""
	if s.query != "" {
		verb = "搜索"
		subject = "“" + s.query + "”"
	}
	var state string
	switch {
	case s.running:
		if s.progress.Total > 0 {
			state = fmt.Sprintf("正在%s%s · %d/%d 个站点", verb, subject, s.progress.Completed, s.progress.Total)
		} else {
			state = fmt.Sprintf("正在%s%s", verb, subject)
		}
	case s.stopped:
		state = fmt.Sprintf("已停止%s%s，保留已找到的影片", verb, subject)
	case s.query != "" && s.unavailableSites() > 0:
		state = fmt.Sprintf("%s%s结果不完整", verb, subject)
	default:
		state = fmt.Sprintf("%s%s完成", verb, subject)
	}
	countLabel := fmt.Sprintf("已找到 %d 部影片", len(s.groups))
	if s.query == "" {
		countLabel = fmt.Sprintf("%d 部影片", len(s.groups))
	}
	text := state + " · " + countLabel
	if unavailable := s.unavailableSites(); unavailable > 0 {
		text += fmt.Sprintf(" · %d 个站点暂不可用", unavailable)
	}
	return text
}

// scanBar is a single-line compact matte status strip showing scan progress
// and stop/reload actions without crowding the poster grid below.
func (a *app) scanBar(c *ui.Context, s *libraryScan) {
	isSearch := s == &a.library.search
	privateOnly := isSearch && a.library.root == nil
	private := &a.privateSearch
	working := s.running || isSearch && private.pending > 0
	p := paletteFor(c)
	bar := ui.Row(c).Key("scan-bar").FillWidth().Height(40).Padding(0, 12).Gap(10).AlignItems(ui.Center)
	applySurface(bar, p, 9).Children(func() {
		if s.running || privateOnly && working {
			loadingIndicator(c.Key("scan-spinner"), 13, p.accent)
		}
		summary := s.summary()
		switch {
		case isSearch && s.stopped:
			summary = "已停止搜索"
			if len(s.groups)+len(private.results) > 0 {
				summary += "，保留已找到的影片"
			}
		case privateOnly && working:
			summary = "正在搜索私人库…"
		case privateOnly && len(private.issues) > 0:
			summary = fmt.Sprintf("私人库 · 结果不完整 · 已找到 %d 部影片", len(private.results))
		case privateOnly:
			summary = fmt.Sprintf("私人库 · 搜索完成 · 已找到 %d 部影片", len(private.results))
		case isSearch && !s.running && s.progress.Total == 0 && s.unavailableSites() == 0:
			summary = "片源中暂无可搜索的站点"
		case isSearch && private.term != "":
			summary = "片源 · " + summary
		}
		ui.Text(c, summary).FontSize(listSummaryFontSize).FontFeatures("tnum").TextColor(p.textMuted).
			SingleLine().Grow(1).MinWidth(0).ContentTransition(ctNumeric)
		if s.running {
			value := -1.0
			if s.progress.Total > 0 {
				value = float64(s.progress.Completed) / float64(s.progress.Total)
			}
			ui.Progress(c, value).Width(120).Height(3.5).Shrink(0).Label("进度")
		}
		if working {
			if glassButton(c.Key("stop-scan"), "停止").Height(26).Padding(0, 12).Radius(6).FontSize(12.5).Shrink(0).Clicked() {
				a.stopScan(s)
				if isSearch {
					a.stopPrivateSearch()
				}
				s.stopped = true
			}
		}
		var action string
		var run func()
		switch {
		case isSearch && s.stopped:
			action, run = "继续搜索", a.resumeLibrarySearch
		case isSearch && !privateOnly && !s.running && s.unavailableSites() > 0:
			action, run = "重试全部站点", a.retrySearchSites
		case !working && !privateOnly && (!isSearch || s.progress.Total > 0):
			action, run = "重新加载", func() { a.reloadScan(s) }
		}
		if action != "" && glassButton(c, action).Height(26).Padding(0, 12).Radius(6).FontSize(12.5).Shrink(0).Clicked() {
			run()
		}
	})
}

// hotTitles are the Douban hot titles already cached for the home page, by
// normalized title: the disk cache from the last run plus the lists loaded
// in this run. The feed scan ranks them first; search keeps its own
// relevance order and ignores them.
func (a *app) hotTitles() map[string]bool {
	hot := map[string]bool{}
	add := func(feed douban.Feed) {
		for _, subject := range feed.Subjects {
			if key := titleKey(subject.Title); key != "" {
				hot[key] = true
			}
		}
	}
	if a.discovery.client != nil {
		for _, kind := range douban.HotKinds() {
			add(a.discovery.client.Cached(kind))
		}
	}
	for _, kind := range douban.HotKinds() {
		add(a.discovery.listFor(kind).feed)
	}
	return hot
}

// titleGrid shows a pass's titles; choosing one opens it with its sources.
func (a *app) titleGrid(c *ui.Context, s *libraryScan) {
	groups := s.groups
	var private []privateSearchResult
	if s == &a.library.search {
		private = a.privateSearch.results
	}
	count := len(private) + len(groups)
	query := titleKey(s.query)
	s.grid.Selected = &s.selected
	s.grid.Label = func(i int) string {
		if i < len(private) {
			return private[i].label()
		}
		group := groups[i-len(private)]
		return group.name + " · " + group.origin()
	}
	s.grid.Key = func(i int) any {
		if i < len(private) {
			return private[i].key()
		}
		return itemKey(groups[i-len(private)].items[0])
	}
	open := func(i int) {
		if i < len(private) {
			a.openPrivateSearchResult(private[i])
			return
		}
		group := groups[i-len(private)]
		a.openTitle(group.name, group.items[0].Video.Pic, group.items)
	}
	// A search just ran from the toolbar: ask for the focus on its results,
	// so the arrows move through them and Enter opens one without a click.
	// The request is applied after the build, which is what keeps it.
	if a.focusSearchGrid && s == &a.library.search {
		s.grid.Handle.Focus()
		a.focusSearchGrid = false
	}
	grid := ui.GridView(c.Key("title-grid"), &s.grid, count, 152, 252, func(i int) {
		var card ui.Element
		if i < len(private) {
			card = a.privateSearchCard(c, private[i])
		} else {
			group := groups[i-len(private)]
			card = a.videoCard(c, group.items[0].Video, group.origin(), query != "" && titleKey(group.name) == query)
		}
		if card.Clicked() {
			open(i)
		}
	}).Gap(14).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Grow(1).FillWidth()
	if s == &a.library.feed {
		grid.TrackScroll(&s.scroll).HandleInput(func(event ui.InputEvent) bool {
			if a.discovery.tab != "sites" || !scrollPastHomeListEnd(event, &s.scroll) || !s.canAutoLoadMoreFeed() {
				return false
			}
			a.startScan(s, "", true)
			return true
		})
	}
	// Arrows move the choice without opening it; a click or Enter opens it.
	if grid.Submitted() && s.selected >= 0 && s.selected < count {
		i := s.selected
		s.selected = -1
		open(i)
	}
}

// feedView is the home page's latest updates, gathered from every site.
func (a *app) feedView(c *ui.Context) {
	s := &a.library.feed
	ui.Box(c).FillWidth().Padding(0, scrollGutter, 0, 0).Children(func() {
		a.scanBar(c, s)
	})
	if len(s.groups) == 0 {
		if s.running {
			if skeletonReady(c, &s.skeletonSince, true, skeletonShowDelay) {
				posterGridSkeleton(c, "feed-skeleton", "正在汇集影片…", true)
			} else {
				ui.Box(c.Key("feed-wait")).Grow(1).FillWidth().Label("正在汇集影片…").PassThrough()
			}
		} else {
			s.skeletonSince = time.Time{}
			emptyStateWithAction(c, "暂时没有影片", "试试直接搜索片名，或重新加载片库。", "重新加载", func() {
				a.reloadScan(s)
			})
		}
		return
	}
	s.skeletonSince = time.Time{}
	a.titleGrid(c, s)
	if scrolledNearHomeListEnd(&s.scroll, &s.lastScrollY) && s.canAutoLoadMoreFeed() {
		a.startScan(s, "", true)
	}
	if !s.running && len(s.more) > 0 && (s.feedMoreFailed || s.stopped || s.scroll.MaxY <= 0) {
		label := "加载更多"
		if s.feedMoreFailed {
			label = "重试加载更多"
		}
		if glassButton(c, label).Clicked() {
			a.startScan(s, "", true)
		}
	}
}

func (s *libraryScan) canAutoLoadMoreFeed() bool {
	return !s.running && !s.stopped && !s.feedMoreFailed && len(s.more) > 0
}

func (a *app) searchView(c *ui.Context) {
	s, private := &a.library.search, &a.privateSearch
	ui.Column(c).Fill().Gap(12).Children(func() {
		hasSources := a.library.root != nil
		if hasSources || private.term != "" || s.stopped {
			ui.Box(c).FillWidth().Padding(0, scrollGutter, 0, 0).Children(func() {
				a.scanBar(c, s)
			})
		}
		a.privateSearchProgress(c, hasSources)
		if len(s.groups)+len(private.results) == 0 {
			if s.running || private.pending > 0 {
				if skeletonReady(c, &s.skeletonSince, true, skeletonShowDelay) {
					posterGridSkeleton(c, "search-skeleton", "正在搜索影片…", true)
				} else {
					ui.Box(c.Key("search-wait")).Grow(1).FillWidth().Label("正在搜索影片…").PassThrough()
				}
			} else {
				s.skeletonSince = time.Time{}
				switch {
				case s.stopped:
					emptyState(c, "停止前未找到影片", "可继续搜索，或更换关键词。")
				case s.unavailableSites() > 0 || len(private.issues) > 0:
					emptyState(c, "暂未找到匹配的影片", "有来源未能完成搜索，可重试或换个关键词。")
				case s.progress.Total == 0 && (private.term == "" || !a.hasPrivateLibrary()):
					emptyState(c, "没有可搜索的来源", "可在片源管理添加支持搜索的影视站点或私人库。")
				default:
					emptyState(c, "没有找到匹配的影片", "试试缩短或更换关键词再搜索。")
				}
			}
			return
		}
		s.skeletonSince = time.Time{}
		a.titleGrid(c, s)
		if len(s.more) > 0 && !s.running {
			if glassButton(c, "加载更多结果").Clicked() {
				a.startScan(s, s.query, true)
			}
		}
	})
}
