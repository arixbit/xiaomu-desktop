package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/egoist/mygo/ui"
)

const (
	liveChannelTwoColumnsAt   = 440
	liveChannelThreeColumnsAt = 660
	liveChannelFourColumnsAt  = 920
	liveListTwoColumnsAt      = 660
	liveCoreGroupLimit        = 4
)

type liveFilterCache struct {
	ptr        *iptv.Channel
	length     int
	group      string
	query      string
	favVersion uint64
	indices    []int
	valid      bool
}

type liveBrowser struct {
	webFallbackInput         bool
	videoCheck               liveVideoCheck
	url, input, query, group string
	importOpen, restore      bool
	importWasOpen            bool
	importBackup             bool
	importName               string
	importErr                string
	importJobGen             uint64
	sources                  []iptv.Source
	cachedChannels           map[string][]iptv.Channel
	cachedEPG                map[string]string
	staleChannels            map[string]bool
	selectedSource           int
	channels                 []iptv.Channel
	epgURL                   string
	epgChannel               iptv.Channel
	backupEPGs               []string
	resolvedEPG              string
	epgSettingsOpen          bool
	epgInput, epgInputErr    string
	xmltvCache               map[string]*iptv.EPG
	diypCache                map[string][]iptv.Program
	diypLoadingKey           string
	epgErr                   string
	epgClient                *http.Client
	nowFn                    func() time.Time
	state                    liveStateStore
	panelTab                 int // 0=频道, 1=节目单
	catchupProgram           *iptv.Program
	groupsCache              []string
	groupCountsCache         map[string]int
	groupsCachePtr           *iptv.Channel
	groupsCacheLen           int
	groupsCacheValid         bool
	favCountCache            int
	favCountCachePtr         *iptv.Channel
	favCountCacheLen         int
	favCountCacheVer         uint64
	favCountCacheValid       bool
	filteredAllCache         liveFilterCache
	filteredQueryCache       liveFilterCache
	channelList              ui.ListState
	channelListCols          int
	channelListMode          bool // false = 影院磁贴墙, true = 紧凑导视列表
	regionOpen               bool
	regionFilter             string
	spotlightChannel         int
	spotlightCustom          bool
	spotlightStream          int
	spotlightStreamSet       bool
	epgPreviewOpen           bool
	panelChannelList         ui.ListState
	resetLists               bool
	playingChannel           int
	playingStream            int
	attempts                 int
	pageURL                  string // original playlist address for resolved HTTP streams
	canRefresh               bool
	started                  time.Time
	skeletonSince            time.Time
}

func channelsPtr(channels []iptv.Channel) *iptv.Channel {
	if len(channels) == 0 {
		return nil
	}
	return &channels[0]
}

func (l *liveBrowser) groups() []string {
	ptr, n := channelsPtr(l.channels), len(l.channels)
	if l.groupsCacheValid && l.groupsCachePtr == ptr && l.groupsCacheLen == n {
		return l.groupsCache
	}
	counts := make(map[string]int, 16)
	groups := make([]string, 0, 16)
	for _, channel := range l.channels {
		if channel.Group == "" {
			continue
		}
		if counts[channel.Group] == 0 {
			groups = append(groups, channel.Group)
		}
		counts[channel.Group]++
	}
	l.groupsCache = groups
	l.groupCountsCache = counts
	l.groupsCachePtr = ptr
	l.groupsCacheLen = n
	l.groupsCacheValid = true
	return groups
}

func (l *liveBrowser) groupCount(group string) int {
	l.groups()
	return l.groupCountsCache[group]
}

func (l *liveBrowser) favoriteCount() int {
	ptr, n, ver := channelsPtr(l.channels), len(l.channels), l.state.version
	if l.favCountCacheValid && l.favCountCachePtr == ptr && l.favCountCacheLen == n && l.favCountCacheVer == ver {
		return l.favCountCache
	}
	count := 0
	if len(l.state.favSet) > 0 {
		for _, ch := range l.channels {
			if l.state.isFavorite(ch.Name) {
				count++
			}
		}
	}
	l.favCountCache = count
	l.favCountCachePtr = ptr
	l.favCountCacheLen = n
	l.favCountCacheVer = ver
	l.favCountCacheValid = true
	return count
}

func (l *liveBrowser) filteredChannels(withQuery bool) []int {
	query := ""
	cache := &l.filteredAllCache
	if withQuery {
		query = strings.ToLower(strings.TrimSpace(l.query))
		cache = &l.filteredQueryCache
	}
	ptr, n := channelsPtr(l.channels), len(l.channels)
	favVer := l.state.version
	if cache.valid && cache.ptr == ptr && cache.length == n && cache.group == l.group && cache.query == query && cache.favVersion == favVer {
		return cache.indices
	}
	var metaGroups map[string]bool
	if query == "" && l.group == "" {
		_, _, meta := l.partitionGroups()
		if len(meta) > 0 {
			metaGroups = make(map[string]bool, len(meta))
			for _, mg := range meta {
				metaGroups[mg] = true
			}
		}
	}
	indices := make([]int, 0, n)
	for i, channel := range l.channels {
		if query != "" {
			if !strings.Contains(strings.ToLower(channel.Name), query) &&
				!strings.Contains(strings.ToLower(cleanLiveGroupName(channel.Group)), query) {
				continue
			}
		} else if l.group == liveGroupFavorites {
			if !l.state.isFavorite(channel.Name) {
				continue
			}
		} else if l.group != "" {
			if channel.Group != l.group {
				continue
			}
		} else if metaGroups[channel.Group] {
			continue
		}
		indices = append(indices, i)
	}
	// If skipping metadata groups emptied the list, fall back to showing all channels.
	if len(indices) == 0 && len(metaGroups) > 0 && query == "" && l.group == "" {
		for i := range l.channels {
			indices = append(indices, i)
		}
	}
	// Float favorited/pinned channels to the top while preserving relative order.
	if len(l.state.favSet) > 0 && len(indices) > 1 {
		sort.SliceStable(indices, func(a, b int) bool {
			ra, oka := l.state.favoriteRank(l.channels[indices[a]].Name)
			rb, okb := l.state.favoriteRank(l.channels[indices[b]].Name)
			if oka != okb {
				return oka
			}
			if oka && okb {
				return ra < rb
			}
			return false
		})
	}
	*cache = liveFilterCache{
		ptr:        ptr,
		length:     n,
		group:      l.group,
		query:      query,
		favVersion: favVer,
		indices:    indices,
		valid:      true,
	}
	return indices
}

// cleanLiveGroupName strips leading decorative emojis and punctuation often
// prepended in raw IPTV lists (e.g. "☘️广东频道", "📺央视频道", "🕒更新时间").
func cleanLiveGroupName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	rest := s
	for len(rest) > 0 {
		r, size := utf8.DecodeRuneInString(rest)
		if unicode.IsSpace(r) || unicode.IsSymbol(r) || r == '\uFE0F' || r == '\uFE0E' || r == '\u200D' ||
			r == '·' || r == '•' || r == '-' || r == '|' || r == ':' || r == '：' {
			rest = rest[size:]
			continue
		}
		break
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return s
	}
	return rest
}

func (l *liveBrowser) isMetadataGroup(group string) bool {
	clean := cleanLiveGroupName(group)
	for _, kw := range []string{"更新时间", "更新日期", "维护说明", "频道说明", "源公告"} {
		if strings.Contains(clean, kw) {
			return true
		}
	}
	cnt := l.groupCount(group)
	if cnt <= 0 || cnt > 2 {
		return false
	}
	for _, ch := range l.channels {
		if ch.Group != group {
			continue
		}
		if liveChannelDisplayName(ch.Name) != "未命名频道" {
			return false
		}
	}
	return true
}

// partitionGroups splits raw playlist groups into inline core tabs, overflow
// regional/extra groups (shown in the expandable matrix tray), and demoted
// source-metadata groups (like "更新时间").
func (l *liveBrowser) partitionGroups() (core, overflow, meta []string) {
	all := l.groups()
	if len(all) == 0 {
		return nil, nil, nil
	}
	normal := make([]string, 0, len(all))
	for _, g := range all {
		if l.isMetadataGroup(g) {
			meta = append(meta, g)
		} else {
			normal = append(normal, g)
		}
	}
	if len(normal) == 0 {
		return meta, nil, nil
	}
	// Only fold into the overflow tray when there are at least 2 extra groups,
	// avoiding an awkward "更多 (1)" dropdown on compact playlists.
	if len(normal) <= liveCoreGroupLimit+1 {
		return normal, nil, meta
	}
	return normal[:liveCoreGroupLimit], normal[liveCoreGroupLimit:], meta
}

func (l *liveBrowser) visibleChannelTotal() int {
	_, _, meta := l.partitionGroups()
	if len(meta) == 0 {
		return len(l.channels)
	}
	metaCount := 0
	for _, mg := range meta {
		metaCount += l.groupCount(mg)
	}
	if metaCount >= len(l.channels) {
		return len(l.channels)
	}
	return len(l.channels) - metaCount
}

func liveSourceCacheKey(source iptv.Source) string {
	if source.URL == "" {
		return ""
	}
	if len(source.Headers) == 0 {
		return source.URL
	}
	keys := make([]string, 0, len(source.Headers))
	for k := range source.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(source.URL)
	for _, k := range keys {
		b.WriteByte('\x00')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(source.Headers[k])
	}
	return b.String()
}

func cloneLiveChannels(channels []iptv.Channel) []iptv.Channel {
	if len(channels) == 0 {
		return nil
	}
	out := make([]iptv.Channel, len(channels))
	for i, ch := range channels {
		ch.Streams = make([]iptv.Stream, len(ch.Streams))
		for j, st := range channels[i].Streams {
			ch.Streams[j] = iptv.Stream{URL: st.URL, Headers: maps.Clone(st.Headers)}
		}
		out[i] = ch
	}
	return out
}

func cloneLiveChannelsMap(m map[string][]iptv.Channel) map[string][]iptv.Channel {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string][]iptv.Channel, len(m))
	for k, v := range m {
		if len(v) > 0 {
			out[k] = cloneLiveChannels(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v = strings.TrimSpace(v); v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *app) activeLiveChannelCache() map[string][]iptv.Channel {
	if a.live.url != "" {
		return a.live.cachedChannels
	}
	return a.library.liveChannels
}

func (a *app) setActiveLiveChannelCache(key string, channels []iptv.Channel) {
	copied := cloneLiveChannels(channels)
	if a.live.url != "" {
		if a.live.cachedChannels == nil {
			a.live.cachedChannels = map[string][]iptv.Channel{}
		}
		a.live.cachedChannels[key] = copied
		return
	}
	if a.library.liveChannels == nil {
		a.library.liveChannels = map[string][]iptv.Channel{}
	}
	a.library.liveChannels[key] = copied
}

func (a *app) activeLiveEPGCache() map[string]string {
	if a.live.url != "" {
		return a.live.cachedEPG
	}
	return a.library.liveEPG
}

func (a *app) setActiveLiveEPGCache(key, epgURL string) {
	epgURL = strings.TrimSpace(epgURL)
	if a.live.url != "" {
		if epgURL == "" {
			delete(a.live.cachedEPG, key)
			return
		}
		if a.live.cachedEPG == nil {
			a.live.cachedEPG = map[string]string{}
		}
		a.live.cachedEPG[key] = epgURL
		return
	}
	if epgURL == "" {
		delete(a.library.liveEPG, key)
		return
	}
	if a.library.liveEPG == nil {
		a.library.liveEPG = map[string]string{}
	}
	a.library.liveEPG[key] = epgURL
}

func (a *app) applyLivePlaylist(index int, channels []iptv.Channel, epgURL string) {
	a.live.channels, a.live.selectedSource = channels, index
	a.live.group, a.live.query = "", ""
	a.live.regionOpen, a.live.regionFilter = false, ""
	a.live.spotlightCustom, a.live.spotlightStreamSet, a.live.epgPreviewOpen = false, false, false
	a.live.skeletonSince = time.Time{}
	a.live.channelList, a.live.panelChannelList = ui.ListState{}, ui.ListState{}
	if epgURL == "" && index >= 0 && index < len(a.live.sources) {
		epgURL = a.live.sources[index].EPG
	}
	a.live.epgURL = strings.TrimSpace(epgURL)
	a.live.epgChannel = iptv.Channel{}
	a.live.resolvedEPG = ""
	a.live.epgErr = ""
	a.live.diypLoadingKey = ""
	a.cancelJob(jobEPG)
	a.ensureEPGLoaded()
}

func (a *app) setLiveSources(sources []iptv.Source) {
	a.cancelJob(jobEPG)
	a.live.sources = sources
	a.live.channels = nil
	a.live.selectedSource = -1
	a.live.epgURL = ""
	a.live.epgChannel = iptv.Channel{}
	a.live.resolvedEPG = ""
	a.live.epgErr = ""
	a.live.diypLoadingKey = ""
	a.live.group, a.live.query = "", ""
	a.live.regionOpen, a.live.regionFilter = false, ""
	a.live.spotlightCustom, a.live.spotlightStreamSet, a.live.epgPreviewOpen = false, false, false
	a.live.channelList, a.live.panelChannelList = ui.ListState{}, ui.ListState{}
}

// showLive loads what the live tab needs when it comes on show.
func (a *app) showLive() {
	if a.live.restore {
		a.importLive(a.live.url)
	} else if a.live.selectedSource < 0 && len(a.live.sources) > 0 {
		a.loadLiveSource(0)
	}
}

func (a *app) importLive(raw string) {
	a.loadLiveImport(raw, true)
}

func (a *app) refreshLive(raw string) {
	a.loadLiveImport(raw, false)
}

func (a *app) openLiveDialog() {
	a.live.importBackup = false
	a.live.input = a.live.url
	a.live.importName = a.profileNameForURL(true, a.live.url)
	a.live.importErr = ""
	a.live.importJobGen = 0
	a.live.importOpen = true
}

func (a *app) loadLiveImport(raw string, switchToLive bool) {
	a.loadLiveImportMode(raw, switchToLive, false)
}

func (a *app) loadLiveImportFromDialog(raw string) {
	name := strings.TrimSpace(a.live.importName)
	if a.live.importBackup {
		if err := a.saveSourceProfile(true, sourceProfile{Name: name, URL: raw}); err != nil {
			a.live.importErr = err.Error()
			return
		}
		a.live.importOpen = false
		a.setNotice("已保存备用直播源")
		return
	}
	a.loadLiveImportMode(raw, true, true)
}

func (a *app) loadLiveImportMode(raw string, switchToLive, fromDialog bool) {
	raw = cleanUserURL(raw)
	if raw == "" {
		msg := "请先粘贴直播频道表地址"
		if a.live.importOpen {
			a.live.importErr = msg
		} else {
			a.setNotice(msg)
		}
		return
	}
	a.live.importErr = ""
	a.run(jobLive, "导入直播", func(ctx context.Context) (jobResult, error) {
		doc, err := config.Load(ctx, raw, "", nil)
		if err != nil {
			return jobResult{}, err
		}
		if len(doc.Lives) == 0 {
			return jobResult{}, fmt.Errorf("这个地址里没有直播频道，请粘贴 M3U、TXT 频道表或含直播的影视配置")
		}
		return jobResult{apply: func() {
			if fromDialog {
				a.live.importJobGen = 0
			}
			savedName := ""
			if fromDialog {
				savedName = a.live.importName
			}
			a.applyLiveImportWithName(raw, savedName, doc.Lives, switchToLive)
		}}, nil
	}, func(err error) {
		if fromDialog {
			a.live.importJobGen = 0
		}
		msg := jobError("导入直播", err)
		if a.live.importOpen {
			a.live.importErr = msg
		} else if !switchToLive {
			a.setBackgroundError(msg)
		} else {
			a.status = msg
		}
	})
	if fromDialog {
		a.live.importJobGen = a.jobGen(jobLive)
	}
}

// applyLiveImport makes a channel list the live source. A list imported on its
// own takes priority over the lives of the film library.
func (a *app) applyLiveImport(raw string, sources []iptv.Source, switchToLive bool) {
	a.applyLiveImportWithName(raw, "", sources, switchToLive)
}

func (a *app) applyLiveImportWithName(raw, name string, sources []iptv.Source, switchToLive bool) {
	a.setLiveImport(raw, sources)
	if switchToLive {
		a.switchTab(routeLive)
	} else {
		a.setNotice("直播源已刷新")
	}
	if a.persist {
		if err := a.saveLiveSourceWithName(raw, name); err != nil {
			msg := "保存直播地址失败：" + err.Error()
			if !switchToLive {
				a.setBackgroundError(msg)
			} else {
				a.status = msg
			}
		}
	}
}

func (a *app) setLiveImport(raw string, sources []iptv.Source) {
	prevURL := a.live.url
	if prevURL != raw {
		a.live.cachedChannels = nil
		a.live.cachedEPG = nil
		a.live.staleChannels = nil
	} else if len(a.live.cachedChannels) > 0 {
		a.live.staleChannels = make(map[string]bool, len(a.live.cachedChannels))
		for k := range a.live.cachedChannels {
			a.live.staleChannels[k] = true
		}
	}
	a.setLiveSources(sources)
	a.live.url, a.live.input, a.live.restore, a.live.importOpen, a.live.importErr = raw, raw, false, false, ""
}

// removeLive forgets the separately imported list; the lives of the film
// library, if any, show again.
func (a *app) removeLive() {
	a.cancelJob(jobLive)
	a.live.url, a.live.input, a.live.restore = "", "", false
	a.live.cachedChannels = nil
	a.live.cachedEPG = nil
	a.live.staleChannels = nil
	var lives []iptv.Source
	if root := a.library.root; root != nil {
		lives = append(lives, root.Lives...)
	}
	for _, document := range a.library.documents {
		if document.doc != a.library.root {
			lives = append(lives, document.doc.Lives...)
		}
	}
	a.setLiveSources(lives)
	a.setNotice("已移除直播源")
	if a.persist {
		if err := a.saveLiveSource(""); err != nil {
			a.status = "移除直播源失败：" + err.Error()
		}
	}
}

func (a *app) loadLiveSource(index int) {
	a.loadLiveSourceThen(index, nil)
}

func (a *app) loadLiveSourceThen(index int, after func()) {
	if index < 0 || index >= len(a.live.sources) {
		return
	}
	apply := func(channels []iptv.Channel, epg string) {
		a.applyLivePlaylist(index, channels, epg)
		if after != nil {
			after()
		}
	}
	source := a.live.sources[index]
	key := liveSourceCacheKey(source)
	var cached []iptv.Channel
	stale := false
	if key != "" {
		cached = a.activeLiveChannelCache()[key]
		if a.live.url != "" && a.live.staleChannels[key] {
			stale = true
		}
	}
	if !stale && len(cached) > 0 {
		a.cancelJob(jobLive)
		cachedEPG := source.EPG
		if cachedEPG == "" {
			cachedEPG = a.activeLiveEPGCache()[key]
		}
		apply(cloneLiveChannels(cached), cachedEPG)
		return
	}
	expectedLiveURL := a.live.url
	expectedConfigURL := a.browser.configURL
	var fail func(error)
	if stale && len(cached) > 0 {
		fallback := cloneLiveChannels(cached)
		fallbackEPG := source.EPG
		if fallbackEPG == "" {
			fallbackEPG = a.activeLiveEPGCache()[key]
		}
		fail = func(err error) {
			if a.live.url == expectedLiveURL && a.browser.configURL == expectedConfigURL &&
				index < len(a.live.sources) && liveSourceCacheKey(a.live.sources[index]) == key {
				delete(a.live.staleChannels, key)
				apply(fallback, fallbackEPG)
			}
			a.status = jobError("加载频道", err)
		}
	}
	a.run(jobLive, "加载频道", func(ctx context.Context) (jobResult, error) {
		pl, err := config.LivePlaylist(ctx, source, nil)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.live.url != expectedLiveURL || a.browser.configURL != expectedConfigURL ||
				index >= len(a.live.sources) || liveSourceCacheKey(a.live.sources[index]) != key {
				return
			}
			apply(pl.Channels, pl.EPG)
			if key != "" {
				delete(a.live.staleChannels, key)
				a.setActiveLiveChannelCache(key, pl.Channels)
				a.setActiveLiveEPGCache(key, pl.EPG)
				if a.persist {
					if a.live.url != "" {
						_ = a.saveLiveCache()
					} else if a.library.root != nil && a.browser.configURL != "" {
						_ = a.saveConfigCache()
					}
				}
			}
		}}, nil
	}, fail)
}

func (a *app) playLiveChannel(index, streamIndex int) {
	if index < 0 || index >= len(a.live.channels) || streamIndex < 0 || streamIndex >= len(a.live.channels[index].Streams) {
		return
	}
	a.prepareExternalPlayback()
	// A pending playlist switch would make the player's channel index point
	// to a different list after playback starts.
	a.cancelJob(jobLive)
	a.startLiveChannel(index, streamIndex, 0)
}

func (a *app) startLiveChannel(index, streamIndex, attempts int) bool {
	channel := a.live.channels[index]
	wasLive := a.playingLive && a.player != nil
	open, touched := a.panelOpen, a.panelTouched
	for attempts < len(channel.Streams) {
		stream := channel.Streams[streamIndex]
		attempts++
		u, err := url.Parse(strings.TrimSpace(stream.URL))
		scheme := ""
		if err == nil {
			scheme = strings.ToLower(u.Scheme)
		}
		started := time.Now()
		var opened bool
		target, needsResolve, httpOK := liveHTTPTarget(stream.URL)
		switch {
		case httpOK && needsResolve:
			a.resolveLivePage(index, streamIndex, attempts, stream.URL, target, stream.Headers, wasLive, open, touched)
			return true
		case httpOK:
			opened = a.openPlaybackURL(target, stream.Headers, wasLive && a.live.videoCheck.failed)
		case err == nil && u.Host != "" && (scheme == "rtsp" || scheme == "rtmp") && (mpvBackendSupported() || a.openMPV != nil):
			opened = a.playDirectMPVURL(stream.URL, stream.Headers)
		default:
			if mpvBackendSupported() {
				a.status = "该频道使用暂不支持的直播协议（当前支持 HTTP/HTTPS、RTSP、RTMP）"
			} else {
				a.status = "该频道使用非 HTTP 直播协议，桌面端暂不支持直接播放"
			}
		}
		// Keep a still-playing channel's identity if a switch failed before
		// reaching the player backend.
		if opened || a.player == nil {
			a.live.playingChannel, a.live.playingStream = index, streamIndex
			a.live.started, a.live.attempts = started, attempts
		}
		if opened {
			a.finishLiveOpen(index, streamIndex, "", wasLive, open, touched)
			return true
		}
		streamIndex = (streamIndex + 1) % len(channel.Streams)
	}
	return false
}

// liveIndexTab renders a borderless editorial underline tab with a subtle
// numeric count and spring-gliding coral indicator.
func liveIndexTab(c *ui.Context, key, label, a11yLabel string, count int, selected bool, icon *ui.SVG, iconColor ui.Color) ui.Element {
	p := paletteFor(c)
	if a11yLabel == "" {
		a11yLabel = label
	}
	btn := ui.ButtonBase(c.Key(key)).Padding(4, 2, 0, 2).Cursor(ui.CursorPointer).Label(a11yLabel)
	fgTarget := p.textMuted
	cntTarget := p.textFaint
	if selected {
		fgTarget = p.text
		cntTarget = p.accentLightText
	} else if btn.Hovered() {
		fgTarget = p.text
		cntTarget = p.textMuted
	}
	fg := btn.AnimateColor("lit-fg", fgTarget, animColor)
	animCnt := btn.AnimateColor("lit-cnt", cntTarget, animColor)
	btn.Children(func() {
		ui.Column(c).Gap(7).AlignItems(ui.Center).PassThrough().Children(func() {
			ui.Row(c).Gap(5).AlignItems(ui.Center).PassThrough().Children(func() {
				if icon != nil {
					ui.Icon(c, icon).Size(12, 12).TextColor(iconColor).PassThrough()
				}
				t := ui.Text(c, label).FontSize(13.5).TextColor(fg).SingleLine().PassThrough()
				if selected {
					t.Bold()
				}
				if count >= 0 {
					ui.Text(c, fmt.Sprintf("%d", count)).FontSize(10.5).FontFeatures("tnum").
						TextColor(animCnt).SingleLine().ContentTransition(ctNumeric).PassThrough()
				}
			})
			ui.Box(c).FillWidth().Height(2.5).PassThrough().Children(func() {
				if selected {
					ui.Box(c.Key("lit-bar-" + key)).Fill().Radius(1.5).Background(p.accent).
						Transition(transMatchIndicator(liveGroupIndicatorMatch{}, false)).PassThrough()
				}
			})
		})
	})
	return applyPressPose(btn)
}

func liveChannelMeta(channel iptv.Channel, selectedGroup string) string {
	group := cleanLiveGroupName(channel.Group)
	if group != "" && (group == cleanLiveGroupName(selectedGroup) || strings.TrimSpace(channel.Group) == strings.TrimSpace(selectedGroup)) {
		group = ""
	}
	streamCount := len(channel.Streams)
	switch {
	case group != "" && streamCount > 0:
		return fmt.Sprintf("%s · %d 条线路", group, streamCount)
	case group != "":
		return group
	case streamCount > 0:
		return fmt.Sprintf("%d 条线路", streamCount)
	default:
		return ""
	}
}

func liveChannelDisplayName(name string) string {
	trimmed := strings.TrimSpace(name)
	if _, err := time.Parse("2006-01-02 15:04:05", trimmed); err == nil {
		return "未命名频道"
	}
	return name
}

func liveChannelColumns(listWidth float32, listMode bool) int {
	if listMode {
		if listWidth >= liveListTwoColumnsAt {
			return 2
		}
		return 1
	}
	switch {
	case listWidth >= liveChannelFourColumnsAt:
		return 4
	case listWidth >= liveChannelThreeColumnsAt:
		return 3
	case listWidth >= liveChannelTwoColumnsAt:
		return 2
	default:
		return 1
	}
}

// liveChannelFavoriteButton renders a low-noise borderless star toggle.
func (a *app) liveChannelFavoriteButton(c *ui.Context, index int, channel iptv.Channel, displayName string, parentHovered bool) {
	p := paletteFor(c)
	fav := a.live.state.isFavorite(channel.Name)
	starIcon := iconStarOutline
	starLabel := "收藏 " + displayName
	starBg := ui.Transparent
	starFg := ui.RGBA(168, 176, 198, 0.36)
	if parentHovered {
		starFg = p.textMuted
	}
	if fav {
		starIcon = iconStarFilled
		starLabel = "取消收藏 " + channel.Name
		starFg = p.gold
	}
	starBtn := ui.ButtonBase(c.Key(fmt.Sprintf("live-fav-%d", index))).Size(28, 28).Radius(14).Center().
		Cursor(ui.CursorPointer).Label(starLabel).Tooltip(starLabel)
	if starBtn.Hovered() {
		if fav {
			starBg = p.goldSoft
		} else {
			starBg = p.surfaceHover
			starFg = p.text
		}
	}
	animStarFg := animateButtonChrome(starBtn, "lfav", starBg, ui.Transparent, starFg)
	applyPressPose(starBtn)
	starBtn.Children(func() {
		ui.Icon(c, starIcon).Size(14, 14).TextColor(animStarFg).ContentTransition(ctIcon).PassThrough()
	})
	if starBtn.Clicked() {
		a.toggleLiveChannelFavorite(channel)
	}
}

// liveChannelTile renders a luminous broadcast monitor tile with per-channel
// ambient tinting, real station logo (or studio monogram), and borderless star.
func (a *app) liveChannelTile(c *ui.Context, index int, isLast bool) {
	live := &a.live
	channel := live.channels[index]
	displayName := liveChannelDisplayName(channel.Name)
	p := paletteFor(c)
	tone := liveChannelTone(channel.Name)
	curEPG, _ := a.channelEPGCurrent(channel)

	tileH := float32(104)
	if curEPG != nil {
		tileH = 110
	}
	card := ui.Box(c).Key(fmt.Sprintf("live-channel-%d", index)).Grow(1).MinWidth(0).Height(tileH).Radius(14).Clip()
	hovered := card.Hovered()
	glowAlpha := float32(0.20)
	borderTarget := p.border
	shadow := ui.RGBA(0, 0, 0, 0.22)
	if hovered {
		glowAlpha = 0.28
		borderTarget = ui.RGBA(255, 255, 255, 0.20)
		shadow = ui.RGBA(0, 0, 0, 0.34)
	}
	if isLast {
		borderTarget = p.accentBorder
	}
	card.LinearGradient(liveCardAmbientGradient(tone, glowAlpha, p.reduceTransparency)).
		Border(1, card.AnimateColor("ltile-bd", borderTarget, animColor)).
		Shadow(0, 8, 22, 0, shadow)

	card.Children(func() {
		if isLast {
			ui.Box(c).Absolute().Left(14).Right(14).Bottom(0).Height(2).Radius(1).
				Background(p.accent).PassThrough()
		}
		mainArea := ui.Column(c).Fill().Padding(12, 13, 11, 13).Justify(ui.SpaceBetween).
			Cursor(ui.CursorPointer).Label("播放 " + displayName)
		applyPressPose(mainArea)
		mainArea.Children(func() {
			// Top row: station logo/emblem on left (right corner reserved for star button).
			ui.Row(c).FillWidth().Padding(0, 34, 0, 0).Gap(8).AlignItems(ui.Center).PassThrough().Children(func() {
				a.renderChannelEmblem(c, channel, 40, 30, 8)
				ui.Spacer(c)
				if curEPG != nil && len(channel.Streams) > 0 {
					ui.Text(c, fmt.Sprintf("%d 源", len(channel.Streams))).Padding(2, 6).Radius(6).
						FontSize(10).FontFeatures("tnum").TextColor(p.textFaint).
						Background(ui.RGBA(255, 255, 255, 0.05)).SingleLine().PassThrough()
				}
			})

			// Bottom row: channel title + EPG/meta + hover coral play cue.
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.End).PassThrough().Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).PassThrough().Children(func() {
					ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).PassThrough().Children(func() {
						nameText := ui.Text(c, displayName).FontSize(14).Bold().TextColor(p.text).SingleLine().PassThrough()
						if displayName != channel.Name {
							nameText.Tooltip(channel.Name)
						}
						if isLast {
							ui.Box(c).Size(6, 6).Radius(3).Background(p.accent).PassThrough()
						}
					})
					if curEPG != nil {
						dotColor := p.success
						if isLast {
							dotColor = p.accent
						}
						ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).PassThrough().Children(func() {
							ui.Box(c).Size(5, 5).Radius(3).Background(dotColor).PassThrough()
							ui.Text(c, "正在播出："+curEPG.Title).FontSize(11.5).TextColor(p.textMuted).SingleLine().Grow(1).MinWidth(0).PassThrough()
						})
					} else if meta := liveChannelMeta(channel, live.group); meta != "" {
						ui.Text(c, meta).FontSize(11).TextColor(p.textFaint).SingleLine().PassThrough()
					}
				})
				if hovered {
					ui.Box(c).Size(26, 26).Radius(13).Background(p.accent).Center().
						Shadow(0, 4, 12, 0, ui.RGBA(255, 90, 64, 0.42)).PassThrough().Children(func() {
						ui.Icon(c, iconPlay).Size(10, 10).TextColor(p.accentText).PassThrough()
					})
				}
			})
		})
		if mainArea.Clicked() {
			a.playLiveChannel(index, 0)
		}

		// Floating top-right borderless favorite star button.
		ui.Box(c).Absolute().Top(10).Right(10).Children(func() {
			a.liveChannelFavoriteButton(c, index, channel, displayName, hovered)
		})
	})
}

// liveChannelListRow renders a compact, borderless editorial channel guide row.
func (a *app) liveChannelListRow(c *ui.Context, pos, index int, isLast bool) {
	live := &a.live
	channel := live.channels[index]
	displayName := liveChannelDisplayName(channel.Name)
	p := paletteFor(c)
	curEPG, _ := a.channelEPGCurrent(channel)

	row := ui.Row(c).Key(fmt.Sprintf("live-channel-%d", index)).Grow(1).MinWidth(0).Height(54).
		Padding(0, 10).Gap(10).Radius(11).AlignItems(ui.Center)
	hovered := row.Hovered()
	bgTarget := ui.Transparent
	bdTarget := ui.RGBA(255, 255, 255, 0.05)
	if isLast {
		bgTarget = ui.RGBA(255, 90, 64, 0.09)
		bdTarget = p.accentBorder
	} else if hovered {
		bgTarget = p.surfaceHover
		bdTarget = p.border
	}
	row.Background(row.AnimateColor("lrow-bg", bgTarget, animColor)).
		Border(1, row.AnimateColor("lrow-bd", bdTarget, animColor))

	row.Children(func() {
		mainArea := ui.Row(c).Grow(1).MinWidth(0).FillHeight().Gap(10).AlignItems(ui.Center).
			Cursor(ui.CursorPointer).Label("播放 " + displayName)
		applyPressPose(mainArea)
		mainArea.Children(func() {
			ui.Text(c, fmt.Sprintf("%02d", pos+1)).Width(22).FontSize(11).FontFeatures("tnum").
				TextColor(p.textFaint).SingleLine().PassThrough()
			a.renderChannelEmblem(c, channel, 34, 24, 6)
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).PassThrough().Children(func() {
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).PassThrough().Children(func() {
					nameText := ui.Text(c, displayName).FontSize(13.5).Bold().TextColor(p.text).SingleLine().PassThrough()
					if displayName != channel.Name {
						nameText.Tooltip(channel.Name)
					}
					if isLast {
						ui.Box(c).Size(6, 6).Radius(3).Background(p.accent).PassThrough()
					}
				})
				if curEPG != nil {
					ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).PassThrough().Children(func() {
						ui.Box(c).Size(5, 5).Radius(3).Background(p.success).PassThrough()
						ui.Text(c, "正在播出："+curEPG.Title).FontSize(11).TextColor(p.textMuted).SingleLine().Grow(1).MinWidth(0).PassThrough()
					})
				} else if meta := liveChannelMeta(channel, live.group); meta != "" {
					ui.Text(c, meta).FontSize(11).TextColor(p.textFaint).SingleLine().PassThrough()
				}
			})
			if curEPG != nil && len(channel.Streams) > 0 {
				ui.Text(c, fmt.Sprintf("%d 源", len(channel.Streams))).FontSize(11).FontFeatures("tnum").
					TextColor(p.textFaint).SingleLine().PassThrough()
			}
		})
		if mainArea.Clicked() {
			a.playLiveChannel(index, 0)
		}
		a.liveChannelFavoriteButton(c, index, channel, displayName, hovered)
	})
}

func (a *app) liveLoadingPlaceholder(c *ui.Context) {
	if skeletonReady(c, &a.live.skeletonSince, true, skeletonShowDelay) {
		liveChannelListSkeleton(c, "live-skeleton", "正在加载频道…")
	} else {
		ui.Box(c.Key("live-wait")).Grow(1).FillWidth().Label("正在加载频道…").PassThrough()
	}
}

func (a *app) liveHeader(c *ui.Context, showSources, showSearch, showCount, showLoading bool) {
	live := &a.live
	p := paletteFor(c)
	ui.Row(c.Key("live-header")).FillWidth().Height(36).Padding(0, scrollGutter, 0, 0).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "电视直播").FontSize(20).Bold().TextColor(p.text).SingleLine()

		if showSources {
			ui.ScrollHorizontal(c).Grow(1).MinWidth(0).Gap(16).Scrollbars(false).Children(func() {
				for i, source := range live.sources {
					if underlineTab(c, "live-source", fmt.Sprintf("live-source-%d", i), source.Name, i == live.selectedSource).Clicked() {
						a.loadLiveSource(i)
					}
				}
			})
		} else {
			if len(live.sources) == 1 && len(live.channels) > 0 {
				srcName := strings.TrimSpace(live.sources[0].Name)
				if srcName == "" {
					srcName = "默认频道表"
				}
				chip := ui.ButtonBase(c.Key("live-source-pill")).Height(26).Padding(0, 10).Gap(6).Radius(13).
					AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("管理当前直播源").Tooltip("点击更换直播源")
				bg, bd, fg := p.surfaceSubtle, p.border, p.textMuted
				if chip.Hovered() {
					bg, bd, fg = p.surfaceHover, p.borderControl, p.text
				}
				animFg := animateButtonChrome(chip, "lsrcp", bg, bd, fg)
				applyPressPose(chip)
				chip.Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(p.success).PassThrough()
					ui.Text(c, fmt.Sprintf("%s · %d 台", srcName, live.visibleChannelTotal())).FontSize(11.5).FontFeatures("tnum").
						TextColor(animFg).SingleLine().ContentTransition(ctNumeric).PassThrough()
				})
				if chip.Clicked() {
					a.openLiveDialog()
				}
			}
			ui.Spacer(c)
		}

		if showSearch {
			sf := ui.SearchField(c, &live.query).Label("频道搜索").Placeholder("搜索频道或分组…").Width(174).Radius(17)
			sfBorder := p.borderControl
			if sf.Hovered() {
				sfBorder = ui.RGBA(255, 255, 255, 0.22)
			}
			sf.Border(1, sf.AnimateColor("live-sf-bd", sfBorder, animColor))
			if p.reduceTransparency {
				sf.Background(p.surface)
			} else {
				sf.Material(p.searchMat).Shadow(0, 6, 16, 0, ui.RGBA(0, 0, 0, 0.20))
			}
			if sf.Changed() {
				live.regionOpen = false
				live.epgPreviewOpen = false
				live.channelList = ui.ListState{}
			}
		} else if showCount {
			countText := fmt.Sprintf("共 %d 个频道", len(live.channels))
			if len(live.sources) > 1 {
				countText = fmt.Sprintf("共 %d 个频道 · %d 个直播来源", len(live.channels), len(live.sources))
			}
			ui.Text(c, countText).FontSize(listSummaryFontSize).FontFeatures("tnum").TextColor(p.textFaint).SingleLine().ContentTransition(ctNumeric)
		} else if showLoading {
			ui.Text(c, "正在读取频道…").FontSize(listSummaryFontSize).TextColor(p.textFaint).SingleLine()
		}

		if glassButton(c, "直播设置").Padding(6, 10).Clicked() {
			live.epgInput, live.epgInputErr = live.state.customEPG, ""
			live.webFallbackInput = !live.state.disableWeb
			live.epgSettingsOpen = true
		}
		if len(live.channels) > 0 {
			refreshBtn := ui.ButtonBase(c.Key("live-hdr-refresh")).Size(32, 32).Radius(16).Center().
				Cursor(ui.CursorPointer).Label("刷新频道表").Tooltip("刷新频道表").Disabled(a.running(jobLive))
			rBg, rBd, rFg := p.surfaceSubtle, p.border, p.textMuted
			if refreshBtn.Hovered() {
				rBg, rBd, rFg = p.surfaceHover, p.borderControl, p.text
			}
			animRFg := animateButtonChrome(refreshBtn, "lref", rBg, rBd, rFg)
			applyPressPose(refreshBtn)
			refreshBtn.Children(func() {
				ui.Icon(c, iconRefresh).Size(14, 14).TextColor(animRFg).PassThrough()
			})
			if refreshBtn.Clicked() {
				if live.url != "" {
					a.refreshLive(live.url)
				} else if live.selectedSource >= 0 && live.selectedSource < len(live.sources) {
					key := liveSourceCacheKey(live.sources[live.selectedSource])
					if key != "" && a.library.liveChannels != nil {
						delete(a.library.liveChannels, key)
					}
					a.loadLiveSource(live.selectedSource)
				}
			}
		}

		addBtn := ui.ButtonBase(c.Key("live-hdr-add")).Size(32, 32).Radius(16).Center().
			Cursor(ui.CursorPointer).Label("更换直播源").Tooltip("更换或导入直播源")
		aBg, aBd, aFg := p.surfaceSubtle, p.border, p.textMuted
		if addBtn.Hovered() {
			aBg, aBd, aFg = p.surfaceHover, p.borderControl, p.text
		}
		animAFg := animateButtonChrome(addBtn, "ladd", aBg, aBd, aFg)
		applyPressPose(addBtn)
		addBtn.Children(func() {
			ui.Icon(c, iconPlus).Size(14, 14).TextColor(animAFg).PassThrough()
		})
		if addBtn.Clicked() {
			a.openLiveDialog()
		}
	})
}

func (a *app) liveIndexRail(c *ui.Context, contentWidth float32, coreGroups, overflowGroups, metaGroups []string, hasFavs bool, visibleCount int) {
	live := &a.live
	p := paletteFor(c)
	searching := strings.TrimSpace(live.query) != ""

	// Check if the currently active group lives in overflow/meta so we pin it inline.
	var pinnedExtra string
	if live.group != "" && live.group != liveGroupFavorites {
		inCore := false
		for _, cg := range coreGroups {
			if cg == live.group {
				inCore = true
				break
			}
		}
		if !inCore {
			pinnedExtra = live.group
		}
	}

	ui.Column(c.Key("live-index-rail")).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).Children(func() {
		ui.Column(c).FillWidth().Gap(0).Children(func() {
			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
				ui.ScrollHorizontal(c).Grow(1).MinWidth(0).Gap(18).Scrollbars(false).Children(func() {
					if liveIndexTab(c, "grp-all", "全部", "全部频道", live.visibleChannelTotal(), !searching && live.group == "", nil, ui.Transparent).Clicked() {
						live.group = ""
						live.query = ""
						live.regionOpen = false
						live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
					}
					if hasFavs {
						if liveIndexTab(c, "grp-fav", "收藏", "收藏频道", live.favoriteCount(), !searching && live.group == liveGroupFavorites, iconStarFilled, p.gold).Clicked() {
							live.group = liveGroupFavorites
							live.query = ""
							live.regionOpen = false
							live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
						}
					}
					for _, group := range coreGroups {
						clean := cleanLiveGroupName(group)
						if liveIndexTab(c, "grp-"+group, clean, clean, live.groupCount(group), !searching && live.group == group, nil, ui.Transparent).Clicked() {
							live.group = group
							live.query = ""
							live.regionOpen = false
							live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
						}
					}
					if pinnedExtra != "" {
						clean := cleanLiveGroupName(pinnedExtra)
						if liveIndexTab(c, "grp-pin-"+pinnedExtra, clean, clean, live.groupCount(pinnedExtra), !searching && live.group == pinnedExtra, nil, ui.Transparent).Clicked() {
							live.regionOpen = false
						}
					}
					if len(overflowGroups) > 0 {
						moreBtn := ui.ButtonBase(c.Key("grp-more")).Padding(4, 2, 0, 2).Cursor(ui.CursorPointer).Label("地方与更多分组")
						mFg := p.textMuted
						if live.regionOpen || moreBtn.Hovered() {
							mFg = p.text
						}
						animMFg := moreBtn.AnimateColor("lmore-fg", mFg, animColor)
						moreBtn.Children(func() {
							ui.Column(c).Gap(7).AlignItems(ui.Center).PassThrough().Children(func() {
								ui.Row(c).Gap(4).AlignItems(ui.Center).PassThrough().Children(func() {
									ui.Text(c, "地方与更多").FontSize(13.5).TextColor(animMFg).SingleLine().PassThrough()
									ui.Text(c, fmt.Sprintf("%d", len(overflowGroups))).FontSize(10.5).FontFeatures("tnum").
										TextColor(p.textFaint).SingleLine().PassThrough()
									chev := ui.Icon(c.Key("lmore-chev"), iconChevronDown).Size(12, 12).TextColor(animMFg).PassThrough()
									if live.regionOpen {
										chev.AnimatePose(ui.Pose{Rotate: 180}, animSnap)
									} else {
										chev.AnimatePose(ui.Pose{}, animSnap)
									}
								})
								ui.Box(c).FillWidth().Height(2.5).PassThrough()
							})
						})
						applyPressPose(moreBtn)
						if moreBtn.Clicked() {
							live.regionOpen = !live.regionOpen
							if live.regionOpen {
								live.regionFilter = ""
							}
						}
					}
				})

				// Right side: concise context caption + Tile/List view mode toggle.
				ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(0, 0, 5, 0).Children(func() {
					if contentWidth >= 560 {
						caption := "收藏自动置顶"
						switch {
						case searching:
							caption = fmt.Sprintf("匹配 %d 个频道", visibleCount)
						case live.group == liveGroupFavorites:
							caption = fmt.Sprintf("%d 个收藏频道", visibleCount)
						case live.group != "":
							caption = fmt.Sprintf("%s · %d 台", cleanLiveGroupName(live.group), visibleCount)
						}
						ui.Text(c, caption).FontSize(11.5).FontFeatures("tnum").TextColor(p.textFaint).SingleLine()
					}

					toggle := ui.Row(c.Key("live-view-toggle")).Padding(2).Gap(2).Radius(8).
						Background(p.surfaceSubtle).Border(1, p.border).AlignItems(ui.Center)
					toggle.Children(func() {
						for _, mode := range []struct {
							key      string
							label    string
							icon     *ui.SVG
							listMode bool
						}{
							{"live-mode-tiles", "影院磁贴视图", iconViewGrid, false},
							{"live-mode-list", "紧凑导视列表", iconViewList, true},
						} {
							active := live.channelListMode == mode.listMode
							vb := ui.ButtonBase(c.Key(mode.key)).Size(26, 22).Radius(6).Center().
								Cursor(ui.CursorPointer).Label(mode.label).Tooltip(mode.label)
							vBg, vFg := ui.Transparent, p.textFaint
							if active {
								vBg, vFg = p.surfaceSelected, p.text
							} else if vb.Hovered() {
								vFg = p.text
							}
							vb.Background(vb.AnimateColor("lvm-bg", vBg, animColor))
							animVFg := vb.AnimateColor("lvm-fg", vFg, animColor)
							vb.Children(func() {
								ui.Icon(c, mode.icon).Size(12, 12).TextColor(animVFg).PassThrough()
							})
							if vb.Clicked() && live.channelListMode != mode.listMode {
								live.channelListMode = mode.listMode
								live.channelList = ui.ListState{}
							}
						}
					})
				})
			})
			ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
		})

		if live.regionOpen && len(overflowGroups) > 0 {
			a.liveRegionTray(c, contentWidth, overflowGroups, metaGroups)
		}
	})
}

func (a *app) liveRegionTray(c *ui.Context, contentWidth float32, overflowGroups, metaGroups []string) {
	live := &a.live
	p := paletteFor(c)
	tray := ui.Column(c.Key("live-region-tray")).FillWidth().Padding(12, 14).Gap(10).Radius(14).
		Background(ui.RGBA(11, 15, 28, 0.78)).Border(1, p.borderControl).
		Shadow(0, 14, 34, 0, ui.RGBA(0, 0, 0, 0.42)).Transition(transInlineReveal)

	q := strings.ToLower(strings.TrimSpace(live.regionFilter))
	filtered := make([]string, 0, len(overflowGroups))
	for _, g := range overflowGroups {
		if q == "" || strings.Contains(strings.ToLower(cleanLiveGroupName(g)), q) || strings.Contains(strings.ToLower(g), q) {
			filtered = append(filtered, g)
		}
	}

	cols := 4
	switch {
	case contentWidth >= 880:
		cols = 5
	case contentWidth >= 660:
		cols = 4
	case contentWidth >= 460:
		cols = 3
	default:
		cols = 2
	}

	tray.Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "地方频道与更多分组").FontSize(12).Bold().TextColor(p.textMuted).SingleLine()
			ui.Spacer(c)
			if len(overflowGroups) > 8 {
				rf := ui.SearchField(c, &live.regionFilter).Label("筛选分组").Placeholder("筛选地区或分组…").Width(176).Height(28).Radius(14)
				rf.Border(1, p.border).Background(p.surfaceSubtle)
			}
		})

		if len(filtered) == 0 {
			ui.Text(c, "没有匹配的地区分组").FontSize(12).TextColor(p.textFaint).Padding(8, 0)
		} else {
			ui.Scroll(c).FillWidth().MaxHeight(196).Gap(6).ScrollbarStyle(appScrollbar).Children(func() {
				for start := 0; start < len(filtered); start += cols {
					ui.Row(c).FillWidth().Gap(6).Children(func() {
						for col := 0; col < cols; col++ {
							pos := start + col
							if pos >= len(filtered) {
								ui.Box(c).Grow(1).MinWidth(0)
								continue
							}
							g := filtered[pos]
							clean := cleanLiveGroupName(g)
							selected := live.group == g
							cell := ui.ButtonBase(c.Key("reg-"+g)).Grow(1).MinWidth(0).Height(32).Padding(0, 10).Gap(6).Radius(8).
								AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(clean)
							cBg, cBd, cFg := ui.RGBA(255, 255, 255, 0.04), ui.Transparent, p.textMuted
							cntFg := p.textFaint
							if selected {
								cBg, cBd, cFg = p.accentSoft, p.accentBorder, p.text
								cntFg = p.accentLightText
							} else if cell.Hovered() {
								cBg, cFg = p.surfaceHover, p.text
							}
							animFg := animateButtonChrome(cell, "lreg", cBg, cBd, cFg)
							animCnt := cell.AnimateColor("lreg-cnt", cntFg, animColor)
							applyPressPose(cell)
							cell.Children(func() {
								ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).PassThrough().Children(func() {
									t := ui.Text(c, clean).FontSize(12.5).TextColor(animFg).SingleLine().Grow(1).MinWidth(0).PassThrough()
									if selected {
										t.Bold()
									}
									ui.Text(c, fmt.Sprintf("%d", live.groupCount(g))).FontSize(11).FontFeatures("tnum").
										TextColor(animCnt).SingleLine().PassThrough()
								})
							})
							if cell.Clicked() {
								live.group = g
								live.query = ""
								live.regionOpen = false
								live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
							}
						}
					})
				}
			})
		}

		if len(metaGroups) > 0 {
			ui.Row(c).FillWidth().Padding(8, 0, 0, 0).Gap(8).AlignItems(ui.Center).Children(func() {
				names := make([]string, len(metaGroups))
				for i, mg := range metaGroups {
					names[i] = cleanLiveGroupName(mg)
				}
				ui.Text(c, "已自动折叠源信息分组："+strings.Join(names, "、")).FontSize(11).TextColor(p.textFaint).SingleLine().Grow(1).MinWidth(0)
				viewMeta := ui.ButtonBase(c.Key("reg-view-meta")).Padding(2, 8).Radius(6).Cursor(ui.CursorPointer).Label("查看源信息分组")
				mFg := p.accentLightText
				viewMeta.Children(func() {
					ui.Text(c, "查看").FontSize(11).TextColor(mFg).SingleLine().PassThrough()
				})
				if viewMeta.Clicked() {
					live.group = metaGroups[0]
					live.query = ""
					live.regionOpen = false
					live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
				}
			})
		}
	})
}

func (a *app) liveView(c *ui.Context) {
	live := &a.live
	restoring := len(live.sources) == 0 && a.running(jobLive) && live.url != "" && !live.importOpen
	if len(live.sources) == 0 && !restoring {
		live.skeletonSince = time.Time{}
		emptyStateWithAction(c, "添加直播源，开始看电视", "支持 M3U、TXT 频道表，以及影视配置中附带的直播。", "添加直播源", func() {
			a.openLiveDialog()
		})
		return
	}
	winW, winH := c.Size()
	sideW, _ := a.sidebarLayout(winW)
	contentWidth := max(0, winW-20-sideW-10-16)

	ui.Column(c).Fill().Gap(12).Children(func() {
		showSources := len(live.sources) > 1
		showSearch := len(live.channels) > 20 || live.query != ""
		showCount := len(live.channels) > 0 && !showSearch && showSources
		showLoading := !showSources && len(live.channels) == 0 && a.running(jobLive)
		a.liveHeader(c, showSources, showSearch, showCount, showLoading)

		if len(live.channels) == 0 {
			if a.running(jobLive) {
				a.liveLoadingPlaceholder(c)
			} else {
				live.skeletonSince = time.Time{}
				emptyStateWithAction(c, "这个直播来源没有频道", "可切换上方其他直播来源，或更换直播源地址。", "更换直播源", func() {
					a.openLiveDialog()
				})
			}
			return
		}
		live.skeletonSince = time.Time{}
		resumeSource, resumeChannel := a.lastLiveChannelTarget(live.state.last)
		if winH == 0 || winH >= 480 {
			a.liveBroadcastStage(c, contentWidth, resumeSource, resumeChannel)
		}

		coreGroups, overflowGroups, metaGroups := live.partitionGroups()
		hasFavs := len(live.state.favorites) > 0
		if !hasFavs && live.group == liveGroupFavorites {
			live.group = ""
			live.resetLists = true
		}
		if live.resetLists {
			live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
			live.resetLists = false
		}

		indices := live.filteredChannels(true)
		a.liveIndexRail(c, contentWidth, coreGroups, overflowGroups, metaGroups, hasFavs, len(indices))

		if len(indices) == 0 {
			emptyStateWithAction(c, "没有找到匹配的频道", "可以清空当前筛选条件，查看全部频道。", "清空筛选", func() {
				live.query = ""
				live.group = ""
				live.regionOpen = false
				live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
			})
			return
		}

		cols := liveChannelColumns(contentWidth, live.channelListMode)
		if live.channelListCols != cols {
			live.channelListCols = cols
			live.channelList = ui.ListState{}
		}
		rowCount := (len(indices) + cols - 1) / cols
		live.channelList.Key = func(row int) any {
			start := row * cols
			if start >= len(indices) {
				return row
			}
			key := [4]int{-1, -1, -1, -1}
			for col := 0; col < cols && start+col < len(indices); col++ {
				key[col] = indices[start+col]
			}
			return key
		}
		live.channelList.Label = func(row int) string {
			start := row * cols
			if start >= len(indices) {
				return ""
			}
			if cols == 1 || start+1 >= len(indices) {
				return live.channels[indices[start]].Name
			}
			var b strings.Builder
			for col := 0; col < cols && start+col < len(indices); col++ {
				if col > 0 {
					b.WriteString(" / ")
				}
				b.WriteString(live.channels[indices[start+col]].Name)
			}
			return b.String()
		}

		rowGap := float32(10)
		colGap := float32(10)
		if live.channelListMode {
			rowGap = 4
			colGap = 16
		}
		list := ui.List(c, &live.channelList, rowCount, func(rowIndex int) {
			start := rowIndex * cols
			ui.Row(c).FillWidth().Gap(colGap).Children(func() {
				for col := 0; col < cols; col++ {
					pos := start + col
					if pos >= len(indices) {
						ui.Box(c).Grow(1).MinWidth(0)
						continue
					}
					idx := indices[pos]
					if live.channelListMode {
						a.liveChannelListRow(c, pos, idx, idx == resumeChannel)
					} else {
						a.liveChannelTile(c, idx, idx == resumeChannel)
					}
				}
			})
		}).Grow(1).MinWidth(0).FillHeight().Padding(0, scrollGutter, 0, 0).Gap(rowGap).ScrollbarStyle(appScrollbar)
		_ = list
	})
}

func (a *app) liveDialog(c *ui.Context) {
	a.epgSettingsDialog(c)
	live := &a.live
	if live.importOpen && !live.importWasOpen {
		if !live.importBackup && live.input == "" && live.url != "" {
			live.input = live.url
		}
		live.importWasOpen = true
	}
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-live", &live.importOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(520).MaxWidth(520).MaxHeight(max(float32(240), winH-32)).Padding(24).Gap(12).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		title := "添加直播源"
		hint := "粘贴直播频道表地址（支持 M3U、TXT 或含直播的影视配置）。"
		if live.url != "" {
			title = "更换直播源"
			hint = "导入成功后启用新地址。原地址保留在片源管理，你的频道收藏都会保留。"
		}
		if live.importBackup {
			title = "添加备用直播源"
			hint = "保存频道表地址后，可在「片源管理」中手动启用。"
		}
		ui.Text(c, title).FontSize(dialogTitleFontSize).Bold()
		ui.Scroll(c).FillWidth().MaxHeight(max(float32(120), winH-176)).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
			ui.Text(c, hint).TextColor(p.textMuted)
			if ui.TextInput(c, &live.input).Label("直播地址").Placeholder("https://example.com/channels.m3u").FillWidth().AutoFocus().Submitted() {
				if !a.running(jobLive) {
					a.loadLiveImportFromDialog(live.input)
				}
			}
			if ui.TextInput(c, &live.importName).Label("备注名称（可选）").Placeholder("留空自动从地址提取，方便多源区分").FillWidth().Submitted() {
				if !a.running(jobLive) {
					a.loadLiveImportFromDialog(live.input)
				}
			}
			if live.importErr != "" {
				ui.Text(c.Key("live-import-err"), live.importErr).FontSize(13).TextColor(p.warning).Transition(transInlineBanner)
			}
		})
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "取消").Clicked() {
				live.importOpen = false
			}
			submitLabel := "导入"
			if live.importBackup {
				submitLabel = "保存备用"
			} else if a.running(jobLive) {
				submitLabel = "导入中…"
			}
			if primaryButton(c, submitLabel).Disabled(a.running(jobLive)).Clicked() {
				a.loadLiveImportFromDialog(live.input)
			}
		})
	})
	if !live.importOpen && live.importWasOpen {
		live.importWasOpen = false
		live.importErr = ""
		if live.importJobGen != 0 {
			a.cancelJobIfGen(jobLive, live.importJobGen)
			live.importJobGen = 0
		}
	}
}

// advanceLive tries each alternative once when the player fails or never starts.
func (a *app) advanceLive(p mediaPlayer) {
	if !a.playingLive || a.live.catchupProgram != nil || p == nil || a.running(jobPlay) || a.live.playingChannel < 0 || a.live.playingChannel >= len(a.live.channels) {
		return
	}
	if a.live.videoCheck.failed {
		return
	}
	elapsed := time.Since(a.live.started)
	if p.Err() == nil && (a.live.pageURL == "" || !p.Ended()) {
		if p.Ready() {
			// Only rearm after sustained playback, never on a failed open.
			if a.live.pageURL != "" && elapsed >= 15*time.Second && p.Playing() && !p.Buffering() {
				a.live.canRefresh = true
			}
			if a.live.pageURL != "" {
				a.checkLiveVideo(p)
			}
			return
		}
		if elapsed < 15*time.Second {
			return
		}
	}
	if a.live.canRefresh {
		a.live.canRefresh = false
		index, line := a.live.playingChannel, a.live.playingStream
		if a.liveResolveCurrent(index, line, a.live.pageURL) {
			// Renew the same line without consuming a backup attempt.
			a.startLiveChannel(index, line, a.live.attempts-1)
			return
		}
	}
	count := len(a.live.channels[a.live.playingChannel].Streams)
	if a.live.attempts >= count {
		a.status = fmt.Sprintf("该频道的 %d 条线路均未能启动，请稍后重试", count)
		return
	}
	if !a.startLiveChannel(a.live.playingChannel, (a.live.playingStream+1)%count, a.live.attempts) {
		a.live.attempts = count
	}
}

func (a *app) epgSettingsDialog(c *ui.Context) {
	l := &a.live
	keyedDialog(c, "dlg-epg-settings", &l.epgSettingsOpen, func(backdrop, panel ui.Element) {
		p := paletteFor(c)
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(500).Padding(24).Gap(14).Radius(24).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "直播设置").FontSize(dialogTitleFontSize).Bold()
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, "灰屏时在小幕内播放原网页").Grow(1).FontSize(14).Bold()
			ui.Switch(c, &l.webFallbackInput).Label("网页直播兼容播放")
		})
		ui.Text(c, "仅在网页直播画面异常且没有可用备用线路时启用。").FontSize(12).TextColor(p.textMuted)
		ui.Text(c, "节目单设置").FontSize(14).Bold()
		ui.Text(c, "所有直播源共用。优先使用自定义地址，留空时使用直播源自带的节目单。").FontSize(13).TextColor(p.textMuted)
		submitted := ui.TextInput(c, &l.epgInput).Label("自定义节目单地址").Placeholder("XMLTV 地址或 DIYP 模板（可选）").FillWidth().AutoFocus().Submitted()
		ui.Text(c, "支持 XML、XML.GZ，或带 {name}、{date} 的 DIYP 地址。").FontSize(12).TextColor(p.textMuted)
		ui.Text(c, "加载失败或频道缺少今日节目时，自动尝试备用节目单。").FontSize(12).TextColor(p.textMuted)
		current := a.activeEPGURL()
		var label string
		switch current {
		case "":
			label = "未配置"
		case l.state.customEPG:
			label = "自定义"
		case a.sourceEPGURL():
			label = "直播源自带"
		default:
			label = "默认备用"
		}
		if l.epgInputErr != "" {
			ui.Text(c, l.epgInputErr).TextColor(p.warning).FontSize(13)
		} else if l.epgErr != "" {
			ui.Text(c, "节目单加载失败，请检查地址或稍后刷新").TextColor(p.warning).FontSize(13)
		} else {
			if a.running(jobEPG) {
				label += " · 正在加载"
			}
			ui.Text(c, "当前节目单来源 · "+label).FontSize(13).TextColor(p.accent)
		}
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "恢复自动").Clicked() {
				l.epgInput, l.epgInputErr = "", ""
			}
			ui.Spacer(c)
			if glassButton(c, "取消").Clicked() {
				l.epgSettingsOpen = false
				return
			}
			if primaryButton(c, "保存并刷新").Clicked() || submitted {
				a.saveEPGSettings()
			}
		})
	})
}

func (a *app) saveEPGSettings() {
	l := &a.live
	raw := strings.TrimSpace(l.epgInput)
	if raw != "" {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(raw, " \r\n\t") {
			l.epgInputErr = "请输入有效的 HTTP 或 HTTPS 节目单地址"
			return
		}
	}
	old, oldDisable := l.state.customEPG, l.state.disableWeb
	l.state.disableWeb = !l.webFallbackInput
	l.state.customEPG = raw
	if !a.saveLiveState() {
		l.state.disableWeb = oldDisable
		l.state.customEPG = old
		l.epgInputErr = "保存地址失败，请检查本地存储权限"
		return
	}
	a.cancelJob(jobEPG)
	l.epgSettingsOpen = false
	l.xmltvCache, l.diypCache = nil, nil
	l.resolvedEPG, l.epgErr, l.diypLoadingKey = "", "", ""
	_, idx := a.lastLiveChannelTarget(l.state.last)
	if _, ch, ok, _ := a.spotlightTarget(idx); ok {
		l.epgChannel = ch
	}
	a.ensureEPGLoaded()
}
