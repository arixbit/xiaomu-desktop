package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/egoist/mygo/ui"
)

const liveGroupFavorites = "\x00favorites"

type liveLastChannel struct {
	SourceName  string    `json:"source_name,omitempty"`
	SourceURL   string    `json:"source_url,omitempty"`
	ChannelName string    `json:"channel_name"`
	Group       string    `json:"group,omitempty"`
	Logo        string    `json:"logo,omitempty"`
	StreamIndex int       `json:"stream_index,omitempty"`
	Updated     time.Time `json:"updated"`
}

type livePersistedState struct {
	DisableWeb bool             `json:"disable_web_fallback,omitempty"`
	CustomEPG  string           `json:"custom_epg,omitempty"`
	Favorites  []string         `json:"favorites,omitempty"`
	Last       *liveLastChannel `json:"last,omitempty"`
}

type liveStateStore struct {
	disableWeb bool
	customEPG  string
	path       string
	favorites  []string
	favSet     map[string]int // key -> order index for stable pinned sorting
	version    uint64
	last       *liveLastChannel
}

func liveFavoriteKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (s *liveStateStore) rebuildIndex() {
	if len(s.favorites) == 0 {
		s.favSet = nil
		return
	}
	s.favSet = make(map[string]int, len(s.favorites))
	clean := s.favorites[:0]
	for _, raw := range s.favorites {
		k := liveFavoriteKey(raw)
		if k == "" {
			continue
		}
		if _, dup := s.favSet[k]; dup {
			continue
		}
		s.favSet[k] = len(clean)
		clean = append(clean, k)
	}
	s.favorites = clean
}

func (s *liveStateStore) isFavorite(name string) bool {
	if len(s.favSet) == 0 {
		return false
	}
	_, ok := s.favSet[liveFavoriteKey(name)]
	return ok
}

func (s *liveStateStore) favoriteRank(name string) (int, bool) {
	if len(s.favSet) == 0 {
		return 0, false
	}
	rank, ok := s.favSet[liveFavoriteKey(name)]
	return rank, ok
}

func (s *liveStateStore) toggleFavorite(name string) bool {
	k := liveFavoriteKey(name)
	if k == "" {
		return false
	}
	s.version++
	if _, exists := s.favSet[k]; exists {
		s.favorites = slices.DeleteFunc(s.favorites, func(v string) bool { return liveFavoriteKey(v) == k })
		s.rebuildIndex()
		return false
	}
	s.favorites = append([]string{k}, s.favorites...)
	s.rebuildIndex()
	return true
}

func readLiveState(path string) (livePersistedState, error) {
	return readJSONFile[livePersistedState](path, "读取直播收藏与历史")
}

func (a *app) restoreLiveState() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	path := filepath.Join(filepath.Dir(sourcePath), "live_state.json")
	a.live.state.path = path
	st, err := readLiveState(path)
	if err != nil {
		a.status = err.Error()
		return
	}
	a.live.state.disableWeb = st.DisableWeb
	a.live.state.customEPG = st.CustomEPG
	a.live.state.favorites = st.Favorites
	a.live.state.last = st.Last
	a.live.state.rebuildIndex()
	a.live.state.version++
}

func (a *app) saveLiveState() bool {
	s := &a.live.state
	if s.path == "" {
		return !a.persist
	}
	payload := livePersistedState{
		DisableWeb: s.disableWeb,
		CustomEPG:  s.customEPG,
		Favorites:  s.favorites,
		Last:       s.last,
	}
	if err := writeJSONFile(s.path, payload); err != nil {
		a.status = "保存直播状态失败：" + err.Error()
		return false
	}
	return true
}

func (a *app) toggleLiveChannelFavorite(ch iptv.Channel) {
	added := a.live.state.toggleFavorite(ch.Name)
	a.saveLiveState()
	if added {
		a.setNotice("已收藏并置顶频道：" + ch.Name)
		if a.playingLive {
			a.showPlayerOSD("已收藏频道")
		}
	} else {
		if len(a.live.state.favorites) == 0 && a.live.group == liveGroupFavorites {
			a.live.group = ""
			a.live.resetLists = true
		}
		a.setNotice("已取消收藏：" + ch.Name)
		if a.playingLive {
			a.showPlayerOSD("已取消收藏")
		}
	}
}

func (a *app) recordLastLiveChannel(index, streamIndex int) {
	if index < 0 || index >= len(a.live.channels) {
		return
	}
	ch := a.live.channels[index]
	var srcName, srcURL string
	if a.live.selectedSource >= 0 && a.live.selectedSource < len(a.live.sources) {
		srcName = a.live.sources[a.live.selectedSource].Name
		srcURL = a.live.sources[a.live.selectedSource].URL
	}
	a.live.state.last = &liveLastChannel{
		SourceName:  srcName,
		SourceURL:   srcURL,
		ChannelName: ch.Name,
		Group:       ch.Group,
		Logo:        ch.Logo,
		StreamIndex: streamIndex,
		Updated:     a.liveNow(),
	}
	a.live.spotlightCustom = false
	a.live.spotlightStreamSet = false
	a.saveLiveState()
}

func (a *app) findLiveChannelByName(name string) int {
	key := liveFavoriteKey(name)
	if key == "" {
		return -1
	}
	for i, ch := range a.live.channels {
		if liveFavoriteKey(ch.Name) == key {
			return i
		}
	}
	return -1
}

func liveSourceMatches(src iptv.Source, last *liveLastChannel) bool {
	if last == nil {
		return false
	}
	if last.SourceURL != "" {
		return src.URL == last.SourceURL
	}
	return src.URL == "" && last.SourceName != "" && src.Name == last.SourceName
}

// lastLiveChannelTarget returns either an already loaded channel or a source
// to load first. Only older records without a source can match by name alone.
func (a *app) lastLiveChannelTarget(last *liveLastChannel) (source, channel int) {
	if last == nil || strings.TrimSpace(last.ChannelName) == "" {
		return -1, -1
	}
	if last.SourceURL == "" && last.SourceName == "" {
		return -1, a.findLiveChannelByName(last.ChannelName)
	}
	for i, src := range a.live.sources {
		if !liveSourceMatches(src, last) {
			continue
		}
		if i == a.live.selectedSource && len(a.live.channels) > 0 {
			return -1, a.findLiveChannelByName(last.ChannelName)
		}
		return i, -1
	}
	return -1, -1
}

func (a *app) resumeLastLiveChannel() {
	last := a.live.state.last
	if last == nil || strings.TrimSpace(last.ChannelName) == "" {
		return
	}
	play := func(idx int) {
		streamIdx := last.StreamIndex
		if streamIdx < 0 || streamIdx >= len(a.live.channels[idx].Streams) {
			streamIdx = 0
		}
		a.playLiveChannel(idx, streamIdx)
	}
	source, channel := a.lastLiveChannelTarget(last)
	if channel >= 0 {
		play(channel)
		return
	}
	// If the channel lives in another source, load that source and resume on arrival.
	if source >= 0 {
		a.prepareExternalPlayback()
		playGen := a.jobGen(jobPlay)
		a.loadLiveSourceThen(source, func() {
			if playGen != a.jobGen(jobPlay) {
				return
			}
			idx := a.findLiveChannelByName(last.ChannelName)
			if idx < 0 {
				a.setNotice("该直播源中已找不到频道：" + last.ChannelName)
				return
			}
			play(idx)
		})
		return
	}
	a.setNotice("当前直播源中未找到上次观看的频道：" + last.ChannelName)
}

// --- Channel Logo & Studio Tone Rendering ---

type liveRGB struct{ r, g, b uint8 }

var liveStudioTones = [...]liveRGB{
	{45, 118, 255}, // cobalt blue
	{220, 56, 68},  // broadcast crimson
	{240, 146, 36}, // warm amber
	{22, 174, 112}, // emerald green
	{16, 162, 196}, // studio cyan
	{144, 78, 244}, // cinema violet
	{232, 54, 108}, // coral rose
	{234, 102, 36}, // sunset orange
	{88, 92, 238},  // indigo
	{20, 168, 154}, // teal
}

func liveChannelTone(name string) liveRGB {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(lower, "体育") || strings.Contains(lower, "cctv5") || strings.Contains(lower, "cctv-5") || strings.Contains(lower, "翡翠"):
		return liveStudioTones[3]
	case strings.Contains(lower, "电影") || strings.Contains(lower, "影迷") || strings.Contains(lower, "chc") || strings.Contains(lower, "cctv6") || strings.Contains(lower, "cctv-6"):
		return liveStudioTones[5]
	case strings.Contains(lower, "湖南") || strings.Contains(lower, "财经") || strings.Contains(lower, "凤凰中文"):
		return liveStudioTones[2]
	case strings.Contains(lower, "浙江") || strings.Contains(lower, "湖北") || strings.Contains(lower, "山东") || strings.Contains(lower, "东南"):
		return liveStudioTones[0]
	case strings.Contains(lower, "河南") || strings.Contains(lower, "纪录") || strings.Contains(lower, "深圳"):
		return liveStudioTones[4]
	case strings.Contains(lower, "东方") || strings.Contains(lower, "综艺"):
		return liveStudioTones[6]
	case strings.Contains(lower, "cctv1") || strings.Contains(lower, "cctv-1") || strings.Contains(lower, "新闻") || strings.Contains(lower, "北京") || strings.Contains(lower, "广东") || strings.Contains(lower, "江苏"):
		return liveStudioTones[1]
	}
	var h uint32 = 2166136261
	for i := 0; i < len(lower); i++ {
		h ^= uint32(lower[i])
		h *= 16777619
	}
	return liveStudioTones[int(h)%len(liveStudioTones)]
}

func liveToneColor(t liveRGB, alpha float32) ui.Color {
	return ui.RGBA(t.r, t.g, t.b, alpha)
}

func liveCardAmbientGradient(t liveRGB, alpha float32, reduceTransparency bool) ui.LinearGradient {
	if reduceTransparency {
		return ui.LinearGradient{
			Angle: 135,
			Stops: []ui.GradientStop{
				{Color: ui.RGBA(t.r, t.g, t.b, alpha*0.45), At: 0},
				{Color: ui.Hex("#141824"), At: 0.65},
			},
		}
	}
	return ui.LinearGradient{
		Angle: 135,
		Stops: []ui.GradientStop{
			{Color: ui.RGBA(t.r, t.g, t.b, alpha), At: 0},
			{Color: ui.RGBA(11, 15, 28, 0.56), At: 0.68},
			{Color: ui.RGBA(10, 14, 26, 0.64), At: 1},
		},
	}
}

func channelMonogram(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "TV"
	}
	// Keep short ASCII prefixes like "CCTV", "BTV", or first 2 CJK runes.
	var ascii []byte
	for i := 0; i < len(s) && len(ascii) < 4; i++ {
		ch := s[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			ascii = append(ascii, ch)
		} else if len(ascii) > 0 {
			break
		} else {
			break
		}
	}
	if len(ascii) >= 2 {
		return strings.ToUpper(string(ascii))
	}
	var b strings.Builder
	count := 0
	for len(s) > 0 && count < 2 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == ' ' || r == '-' || r == '_' {
			continue
		}
		b.WriteRune(r)
		count++
	}
	if b.Len() == 0 {
		return "TV"
	}
	return b.String()
}

func (a *app) renderChannelLogo(c *ui.Context, ch iptv.Channel, size float32) {
	a.renderChannelEmblem(c, ch, size, size, 9)
}

func (a *app) renderChannelEmblem(c *ui.Context, ch iptv.Channel, width, height, radius float32) {
	tone := liveChannelTone(ch.Name)
	box := ui.Box(c).Size(width, height).Radius(radius).Clip().Center().PassThrough()
	if src := a.poster(c, ch.Logo); src != nil {
		box.Background(ui.RGBA(255, 255, 255, 0.13)).Border(1, ui.RGBA(255, 255, 255, 0.16))
		box.Children(func() {
			ui.Image(c, src).Fill().Fit(ui.Contain).Padding(3)
		})
		return
	}
	box.LinearGradient(ui.LinearGradient{
		Angle: 135,
		Stops: []ui.GradientStop{
			{Color: liveToneColor(tone, 0.86), At: 0},
			{Color: liveToneColor(tone, 0.34), At: 1},
		},
	}).Border(1, ui.RGBA(255, 255, 255, 0.18))
	box.Children(func() {
		fontSize := float32(11)
		if height >= 46 {
			fontSize = 14
		} else if height < 28 {
			fontSize = 9.5
		}
		ui.Text(c, channelMonogram(ch.Name)).FontSize(fontSize).Bold().TextColor(ui.RGBA(255, 255, 255, 0.96)).SingleLine().PassThrough()
	})
}

// --- EPG & Catchup ---

// isLiveStream reports whether playback is a real-time live broadcast
// rather than a seekable catchup replay or on-demand video.
func (a *app) isLiveStream() bool {
	if a.playingLive {
		return a.live.catchupProgram == nil
	}
	return a.playingDirectLive
}

func (a *app) liveNow() time.Time {
	if a.live.nowFn != nil {
		return a.live.nowFn()
	}
	return time.Now()
}

func (a *app) sourceEPGURL() string {
	if a.live.epgURL != "" {
		return a.live.epgURL
	}
	if a.live.selectedSource >= 0 && a.live.selectedSource < len(a.live.sources) {
		return strings.TrimSpace(a.live.sources[a.live.selectedSource].EPG)
	}
	return ""
}

func defaultEPGFeeds() []string {
	return []string{
		"https://epg.112114.xyz/pp.xml.gz",
		"https://raw.githubusercontent.com/taksssss/tv/main/epg/51zmt.xml.gz",
		"https://gitee.com/taksssss/tv/raw/main/epg/epgpw_cn.xml.gz",
		"https://raw.githubusercontent.com/taksssss/tv/main/epg/erw.xml.gz",
	}
}

func (a *app) activeEPGURL() string {
	for _, raw := range [...]string{a.live.resolvedEPG, a.live.state.customEPG, a.sourceEPGURL()} {
		if raw != "" {
			return raw
		}
	}
	if len(a.live.backupEPGs) > 0 {
		return a.live.backupEPGs[0]
	}
	return ""
}

func (a *app) ensureEPGLoaded() {
	// Populate the CCTV-1 card even before playback when the main XMLTV
	// feed omits it. Never send a speculative channel to a DIYP service.
	if a.live.epgChannel.Name == "" && !iptv.IsTemplateEPG(a.activeEPGURL()) && !iptv.IsTemplateEPG(a.sourceEPGURL()) {
		for _, ch := range a.live.channels {
			if iptv.IsCCTVOne(ch.Name) {
				a.live.epgChannel = ch
				break
			}
		}
	}
	a.loadGuide(iptv.Channel{}, 0, false)
}

func (a *app) ensureChannelEPG(ch iptv.Channel) {
	a.live.epgChannel = ch
	if iptv.IsTemplateEPG(a.live.state.customEPG) {
		a.loadGuide(ch, 0, false)
	} else if iptv.IsTemplateEPG(a.sourceEPGURL()) && (a.live.state.customEPG == "" || a.activeEPGURL() != a.live.state.customEPG) {
		a.loadGuide(ch, 1, false)
	} else if !a.running(jobEPG) {
		a.fillMissingGuide(2)
	}
}

// Keep the primary guide active. Only fetch another XMLTV file when a
// requested channel is missing, and reuse it across channels.
func (a *app) fillMissingGuide(start int) {
	ch := a.live.epgChannel
	if ch.Name != "" && len(a.channelEPGPrograms(ch)) == 0 {
		a.loadGuide(ch, start, true)
	}
}

// Each provider gets its own cancellable job. Only the subscription's
// own provider may receive its request headers.
func (a *app) loadGuide(ch iptv.Channel, start int, supplement bool) {
	l := &a.live
	urls := append([]string{l.state.customEPG, a.sourceEPGURL()}, l.backupEPGs...)
	for i := start; i < len(urls); i++ {
		raw := urls[i]
		if raw == "" || slices.Contains(urls[:i], raw) {
			continue
		}
		if supplement {
			if raw == a.activeEPGURL() {
				continue
			}
		} else {
			l.resolvedEPG, l.epgErr = raw, ""
		}
		now := a.liveNow()
		template := iptv.IsTemplateEPG(raw)
		key := ""
		if template {
			if ch.Name == "" {
				ch = l.epgChannel
				if ch.Name == "" {
					return
				}
			}
			key = diypCacheKey(raw, ch, now)
			if l.diypLoadingKey == key && a.running(jobEPG) {
				return
			}
			if _, ok := l.diypCache[key]; ok {
				a.cancelJob(jobEPG)
				l.diypLoadingKey = ""
				return
			}
		} else if guide := l.xmltvCache[raw]; guide != nil && guide.HasProgramsOn(now) {
			if supplement {
				continue
			}
			a.fillMissingGuide(2)
			return
		}
		l.diypLoadingKey = key
		client := l.epgClient
		var headers map[string]string
		if i == 1 && l.selectedSource >= 0 && l.selectedSource < len(l.sources) {
			headers = l.sources[l.selectedSource].Headers
		}
		a.run(jobEPG, "", func(ctx context.Context) (jobResult, error) {
			if template {
				progs, err := iptv.FetchDIYPChannel(ctx, client, raw, ch, now, headers)
				if err != nil {
					return jobResult{}, err
				}
				if len(progs) == 0 {
					return jobResult{}, fmt.Errorf("该频道暂无节目")
				}
				return jobResult{apply: func() {
					l.diypLoadingKey = ""
					if l.diypCache == nil {
						l.diypCache = map[string][]iptv.Program{}
					}
					l.diypCache[key] = progs
				}}, nil
			}
			guide, err := iptv.FetchXMLTV(ctx, client, raw, headers)
			if err != nil {
				return jobResult{}, err
			}
			if !guide.HasProgramsOn(now) {
				return jobResult{}, fmt.Errorf("节目单缺少今日数据")
			}
			return jobResult{apply: func() {
				if l.xmltvCache == nil {
					l.xmltvCache = map[string]*iptv.EPG{}
				}
				l.xmltvCache[raw] = guide
				a.fillMissingGuide(max(2, i+1))
			}}, nil
		}, func(err error) {
			l.diypLoadingKey = ""
			if supplement {
				a.fillMissingGuide(i + 1)
				return
			}
			l.epgErr = err.Error()
			a.loadGuide(ch, i+1, false)
		})
		return
	}
}

func diypCacheKey(epgURL string, ch iptv.Channel, day time.Time) string {
	return epgURL + "\x00" + liveFavoriteKey(ch.Name) + "\x00" + day.Local().Format("2006-01-02")
}

// Numeric TVG IDs belong to the playlist provider, not third-party feeds.
func (a *app) guideForChannel(ch iptv.Channel, now time.Time) (*iptv.EPG, iptv.Channel) {
	l := &a.live
	active := a.activeEPGURL()
	if !slices.Contains(l.backupEPGs, active) {
		if g := l.xmltvCache[active]; g != nil && g.HasChannelOn(ch, now) {
			return g, ch
		}
	}
	if strings.Trim(ch.TVGID, "0123456789") == "" {
		ch.TVGID = ""
	}
	for _, raw := range l.backupEPGs {
		if g := l.xmltvCache[raw]; g != nil && g.HasChannelOn(ch, now) {
			return g, ch
		}
	}
	return nil, ch
}

func (a *app) channelEPGPrograms(ch iptv.Channel) []iptv.Program {
	now := a.liveNow()
	if raw := a.activeEPGURL(); iptv.IsTemplateEPG(raw) {
		return a.live.diypCache[diypCacheKey(raw, ch, now)]
	}
	g, ch := a.guideForChannel(ch, now)
	return g.ProgramsForDay(ch, now)
}

func (a *app) channelEPGCurrent(ch iptv.Channel) (current, next *iptv.Program) {
	now := a.liveNow()
	if raw := a.activeEPGURL(); iptv.IsTemplateEPG(raw) {
		return iptv.CurrentAndNextPrograms(a.live.diypCache[diypCacheKey(raw, ch, now)], now)
	}
	g, ch := a.guideForChannel(ch, now)
	return g.CurrentAndNext(ch, now)
}

func (a *app) playCatchupProgram(channelIndex, streamIndex int, prog iptv.Program) bool {
	if channelIndex < 0 || channelIndex >= len(a.live.channels) {
		return false
	}
	ch := a.live.channels[channelIndex]
	if streamIndex < 0 || streamIndex >= len(ch.Streams) {
		streamIndex = 0
	}
	replayURL, ok := iptv.CatchupURL(ch, streamIndex, prog, a.liveNow())
	if !ok {
		a.setNotice("该频道暂不支持回看或节目已超出回看天数")
		return false
	}
	a.prepareExternalPlayback()
	a.cancelJob(jobLive)
	headers := ch.Streams[streamIndex].Headers
	started := time.Now()
	var opened bool
	lower := strings.ToLower(replayURL)
	if (strings.HasPrefix(lower, "rtsp://") || strings.HasPrefix(lower, "rtmp://")) && (mpvBackendSupported() || a.openMPV != nil) {
		opened = a.playDirectMPVURL(replayURL, headers)
	} else {
		opened = a.playURL(replayURL, headers)
	}
	if !opened {
		return false
	}
	a.playingLive = true
	a.live.playingChannel, a.live.playingStream = channelIndex, streamIndex
	a.live.started = started
	cp := prog
	a.live.catchupProgram = &cp
	a.syncNowPlaying()
	a.showPlayerOSD("开始回看：" + prog.Title)
	return true
}

// panelChannelEPG renders the current channel's daily program schedule and
// clickable catchup replay buttons for past broadcasts.
func (a *app) panelChannelEPG(c *ui.Context, pad float32) {
	live := &a.live
	if live.playingChannel < 0 || live.playingChannel >= len(live.channels) {
		return
	}
	ch := live.channels[live.playingChannel]
	epgURL := a.activeEPGURL()
	if epgURL == "" {
		ui.Box(c).FillWidth().Padding(0, pad).Children(func() {
			ui.Text(c, "当前直播源未提供 EPG 节目单地址。").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.72))
		})
		return
	}
	progs := a.channelEPGPrograms(ch)
	if len(progs) == 0 {
		ui.Box(c).FillWidth().Padding(0, pad).Children(func() {
			if a.running(jobEPG) {
				ui.Text(c, "正在加载节目单…").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.75))
			} else if live.epgErr != "" {
				ui.Text(c, "节目单加载失败："+live.epgErr).FontSize(12).TextColor(ui.RGB(255, 166, 130))
			} else {
				ui.Text(c, "暂无该频道今日节目单").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.72))
			}
		})
		return
	}
	now := a.liveNow()
	scrollOuterRight, scrollContentRight := panelScrollInsets(pad)
	ui.Box(c).FillWidth().Grow(1).MinHeight(0).Padding(0, scrollOuterRight, 0, 0).Children(func() {
		ui.Scroll(c).FillWidth().FillHeight().Padding(0, scrollContentRight, 0, pad).Gap(6).ScrollbarStyle(panelScrollbar).KeepScrollbars(true).Children(func() {
			for i, prog := range progs {
				isLive := prog.LiveAt(now)
				isCatchup := live.catchupProgram != nil && live.catchupProgram.Start.Equal(prog.Start) && live.catchupProgram.Title == prog.Title
				canReplay := prog.EndedAt(now) && iptv.SupportsCatchup(ch)
				if canReplay {
					_, canReplay = iptv.CatchupURL(ch, live.playingStream, prog, now)
				}
				bg := ui.RGBA(255, 255, 255, 0.05)
				border := ui.RGBA(255, 255, 255, 0.08)
				if isLive || isCatchup {
					bg = playerCoralSoft
					border = playerCoralBorder
				}
				ui.Row(c.Key(fmt.Sprintf("epg-%d", i))).FillWidth().Padding(8, 10).Gap(8).Radius(11).
					AlignItems(ui.Center).
					Background(bg).Border(1, border).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, prog.TimeRange()).FontSize(11).TextColor(playerMutedText).SingleLine()
							if isCatchup {
								ui.Text(c, "回看中").FontSize(10).Bold().TextColor(ui.RGB(255, 198, 130)).SingleLine()
							} else if isLive {
								ui.Text(c, "播出中").FontSize(10).Bold().TextColor(ui.RGB(142, 230, 178)).SingleLine()
							}
						})
						title := ui.Text(c, prog.Title).FontSize(12.5).SingleLine()
						if isLive || isCatchup {
							title.Bold()
						}
					})
					if canReplay {
						if playerPopoverSmallChip(c, "回看", "回看 "+prog.Title, "回看 "+prog.Title).Clicked() {
							a.playCatchupProgram(live.playingChannel, live.playingStream, prog)
						}
					}
				})
			}
		})
	})
}

func (a *app) livePresetChannels(limit int) []int {
	if len(a.live.state.favorites) == 0 || len(a.live.channels) == 0 || limit <= 0 {
		return nil
	}
	out := make([]int, 0, min(limit, len(a.live.state.favorites)))
	seen := make(map[int]bool, limit)
	for _, favKey := range a.live.state.favorites {
		idx := a.findLiveChannelByName(favKey)
		if idx >= 0 && !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

func (a *app) liveEPGProgress(prog *iptv.Program) float64 {
	if prog == nil || prog.Start.IsZero() || !prog.End.After(prog.Start) {
		return 0
	}
	total := prog.End.Sub(prog.Start).Seconds()
	if total <= 0 {
		return 0
	}
	elapsed := a.liveNow().Sub(prog.Start).Seconds()
	frac := elapsed / total
	if frac < 0 {
		return 0
	}
	if frac > 1 {
		return 1
	}
	return frac
}

// liveBroadcastStage renders the v2 Cinema Broadcast Bento Stage:
//   - Left (~58%): On-Air Spotlight for the last-watched (or zapped) channel,
//     with per-channel studio ambient lighting, inline stream route pills,
//     EPG progress bar, and instant resume/favorite/zap actions.
//   - Right (~42%): 2x2 Favorite Preset Monitor Bank for 1-click tune-in.
func (a *app) liveBroadcastStage(c *ui.Context, contentWidth float32, resumeSource, resumeChannel int) {
	if strings.TrimSpace(a.live.query) != "" {
		return
	}
	hasResume := resumeSource >= 0 || resumeChannel >= 0
	presets := a.livePresetChannels(4)
	if !hasResume && len(presets) == 0 {
		return
	}

	// Only favorites exist (no valid last-watched channel yet): render a sleek
	// single-row preset strip so starred channels remain 1 click away.
	if !hasResume {
		a.liveFavoriteStrip(c, presets)
		return
	}

	showBento := len(presets) > 0 && contentWidth >= 760
	ui.Column(c.Key("live-stage-stack")).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).Children(func() {
		row := ui.Row(c.Key("live-stage")).FillWidth().Gap(12).AlignItems(ui.Stretch).
			Transition(transInlineReveal)
		row.Children(func() {
			spotBox := ui.Box(c.Key("live-spot-wrap")).MinWidth(0)
			if showBento {
				spotBox.Grow(1.36)
			} else {
				spotBox.Grow(1)
			}
			spotBox.Children(func() {
				a.liveSpotlightCard(c, resumeSource, resumeChannel)
			})
			if showBento {
				ui.Box(c.Key("live-preset-wrap")).Grow(1).MinWidth(0).Children(func() {
					a.livePresetBank(c, presets)
				})
			}
		})
		if a.live.epgPreviewOpen && a.activeEPGURL() != "" {
			a.liveSpotlightEPGDrawer(c, resumeChannel)
		}
	})
}

func (a *app) spotlightTarget(resumeChannel int) (chIdx int, ch iptv.Channel, hasFullCh, zapped bool) {
	live := &a.live
	zapped = live.spotlightCustom && live.spotlightChannel >= 0 && live.spotlightChannel < len(live.channels)
	chIdx = resumeChannel
	if zapped {
		chIdx = live.spotlightChannel
	}
	if chIdx >= 0 && chIdx < len(live.channels) {
		return chIdx, live.channels[chIdx], true, zapped
	}
	if live.state.last != nil {
		last := live.state.last
		return -1, iptv.Channel{Name: last.ChannelName, Group: last.Group, Logo: last.Logo}, false, false
	}
	return -1, iptv.Channel{}, false, false
}

func (a *app) spotlightActiveRoute(ch iptv.Channel, hasFullCh, zapped bool) int {
	if !hasFullCh || len(ch.Streams) == 0 {
		return 0
	}
	live := &a.live
	activeRoute := 0
	if live.spotlightStreamSet {
		activeRoute = live.spotlightStream
	} else if !zapped && live.state.last != nil {
		activeRoute = live.state.last.StreamIndex
	}
	if activeRoute < 0 || activeRoute >= len(ch.Streams) {
		return 0
	}
	return activeRoute
}

func (a *app) liveSpotlightCard(c *ui.Context, resumeSource, resumeChannel int) {
	live := &a.live
	p := paletteFor(c)

	chIdx, ch, hasFullCh, zapped := a.spotlightTarget(resumeChannel)
	if !hasFullCh && ch.Name == "" {
		return
	}
	displayName := liveChannelDisplayName(ch.Name)
	cleanGroup := cleanLiveGroupName(ch.Group)
	streamCount := len(ch.Streams)
	var curEPG, nextEPG *iptv.Program
	if hasFullCh {
		curEPG, nextEPG = a.channelEPGCurrent(ch)
	}
	activeRoute := a.spotlightActiveRoute(ch, hasFullCh, zapped)

	tone := liveChannelTone(ch.Name)
	fav := live.state.isFavorite(ch.Name)
	badgeText := "上次观看 · " + displayName
	if zapped {
		badgeText = "调谐预览 · " + displayName
	}

	card := ui.Column(c.Key("live-last-resume")).FillWidth().MinHeight(196).Padding(18, 20, 16, 20).Gap(14).
		Radius(18).Clip().
		LinearGradient(liveCardAmbientGradient(tone, 0.28, p.reduceTransparency)).
		Border(1, ui.RGBA(255, 255, 255, 0.12)).
		Shadow(0, 16, 36, 0, ui.RGBA(0, 0, 0, 0.34))

	card.Children(func() {
		// Decorative subtle monogram watermark on the right side.
		ui.Text(c, channelMonogram(ch.Name)).Absolute().Right(26).Top(48).
			FontSize(64).Bold().TextColor(ui.RGBA(255, 255, 255, 0.045)).SingleLine().PassThrough()

		// Row 1: On-Air badge + inline route selector pills.
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			badge := ui.Row(c.Key("live-resume-badge")).Height(24).Padding(0, 10, 0, 8).Gap(6).Radius(12).
				AlignItems(ui.Center).Background(p.accentSoft).Border(1, p.accentBorder)
			badge.Children(func() {
				ui.Icon(c, iconAudioWave).Size(12, 12).TextColor(p.accent).PassThrough()
				ui.Text(c, badgeText).FontSize(11).Bold().TextColor(p.accentLightText).SingleLine().PassThrough()
			})
			ui.Spacer(c)
			if hasFullCh && streamCount > 1 {
				shown := min(streamCount, 4)
				pills := ui.Row(c.Key("live-spot-routes")).Padding(2).Gap(2).Radius(12).
					Background(ui.RGBA(0, 0, 0, 0.24)).Border(1, ui.RGBA(255, 255, 255, 0.08)).AlignItems(ui.Center)
				pills.Children(func() {
					for i := 0; i < shown; i++ {
						selected := i == activeRoute
						rBtn := ui.ButtonBase(c.Key(fmt.Sprintf("spot-rt-%d", i))).Height(20).Padding(0, 8).Radius(10).
							Center().Cursor(ui.CursorPointer).Label(fmt.Sprintf("选择线路 %d", i+1))
						bg := ui.Transparent
						fg := p.textFaint
						if selected {
							bg = ui.RGBA(255, 255, 255, 0.15)
							fg = p.text
						} else if rBtn.Hovered() {
							bg = ui.RGBA(255, 255, 255, 0.08)
							fg = p.text
						}
						rBtn.Background(rBtn.AnimateColor("srt-bg", bg, animColor))
						animFg := rBtn.AnimateColor("srt-fg", fg, animColor)
						rBtn.Children(func() {
							t := ui.Text(c, fmt.Sprintf("线路%d", i+1)).FontSize(10.5).FontFeatures("tnum").TextColor(animFg).SingleLine().PassThrough()
							if selected {
								t.Bold()
							}
						})
						if rBtn.Clicked() {
							live.spotlightStream = i
							live.spotlightStreamSet = true
						}
					}
					if streamCount > shown {
						ui.Text(c, fmt.Sprintf("+%d", streamCount-shown)).Padding(0, 6).FontSize(10).FontFeatures("tnum").
							TextColor(p.textFaint).SingleLine().PassThrough()
					}
				})
			}
		})

		// Row 2: Large Logo + Channel Title + Live Program / Signal Info.
		ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Center).Children(func() {
			a.renderChannelEmblem(c, ch, 52, 52, 14)
			ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
				ui.Text(c, displayName).FontSize(22).Bold().TextColor(p.text).SingleLine()
				if curEPG != nil {
					ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Box(c).Size(6, 6).Radius(3).Background(p.success).PassThrough()
						ui.Text(c, "正在播出："+curEPG.Title).FontSize(12.5).TextColor(p.textMuted).SingleLine().Grow(1).MinWidth(0)
					})
					if frac := a.liveEPGProgress(curEPG); frac > 0 {
						ui.Row(c).FillWidth().MaxWidth(420).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Progress(c, frac).Width(132).Height(3).Label("节目播出进度").PassThrough()
							metaLine := curEPG.TimeRange()
							if nextEPG != nil && strings.TrimSpace(nextEPG.Title) != "" {
								metaLine += "  ·  随后 " + nextEPG.Title
							}
							ui.Text(c, metaLine).FontSize(10.5).FontFeatures("tnum").TextColor(p.textFaint).SingleLine().Grow(1).MinWidth(0)
						})
					} else if nextEPG != nil && strings.TrimSpace(nextEPG.Title) != "" {
						ui.Text(c, "随后播出："+nextEPG.Title).FontSize(11).TextColor(p.textFaint).SingleLine()
					}
				} else {
					sub := "支持故障自动切源"
					switch {
					case cleanGroup != "" && streamCount > 0:
						sub = fmt.Sprintf("%s · %d 条可用线路 · 自动切源", cleanGroup, streamCount)
					case streamCount > 0:
						sub = fmt.Sprintf("%d 条可用线路 · 支持故障自动切源", streamCount)
					case cleanGroup != "":
						sub = cleanGroup
					}
					ui.Text(c, sub).FontSize(12.5).TextColor(p.textMuted).SingleLine()
				}
			})
		})

		// Row 3: Primary Resume CTA + Favorite Toggle + Quick Channel Zap (< >).
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			resumeLabel := "恢复上次频道"
			btnText := "继续观看"
			if zapped {
				resumeLabel = "播放焦点频道 " + displayName
				btnText = "立即播放"
			}
			resumeBtn := ui.ButtonBase(c.Key("live-last-resume-btn")).Height(34).Padding(0, 16).Gap(7).Radius(17).
				AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(resumeLabel)
			bg := p.accent
			if resumeBtn.Hovered() {
				bg = p.accentHover
			}
			resumeBtn.Background(resumeBtn.AnimateColor("lres-bg", bg, animColor)).
				Shadow(0, 6, 18, 0, ui.RGBA(255, 90, 64, 0.30))
			applyPressPose(resumeBtn)
			resumeBtn.Children(func() {
				ui.Icon(c, iconPlay).Size(11, 11).TextColor(p.accentText).PassThrough()
				ui.Text(c, btnText).FontSize(12.5).Bold().TextColor(p.accentText).SingleLine().PassThrough()
			})
			if resumeBtn.Clicked() {
				if hasFullCh {
					a.playLiveChannel(chIdx, activeRoute)
				} else if resumeSource >= 0 {
					a.resumeLastLiveChannel()
				}
			}

			if hasFullCh {
				favBtn := ui.ButtonBase(c.Key("live-spot-fav")).Height(34).Padding(0, 13).Gap(6).Radius(17).
					AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("焦点频道收藏切换")
				fBg, fBd, fFg := p.controlBg, p.borderControl, p.textMuted
				fIcon := iconStarOutline
				fText := "加入常看"
				if fav {
					fBg, fBd, fFg = p.goldSoft, p.goldBorder, p.gold
					fIcon = iconStarFilled
					fText = "已收藏"
				} else if favBtn.Hovered() {
					fBg, fFg = p.controlHover, p.text
				}
				animFg := animateButtonChrome(favBtn, "sfav", fBg, fBd, fFg)
				applyPressPose(favBtn)
				favBtn.Children(func() {
					ui.Icon(c, fIcon).Size(13, 13).TextColor(animFg).ContentTransition(ctIcon).PassThrough()
					ui.Text(c, fText).FontSize(12).TextColor(animFg).SingleLine().PassThrough()
				})
				if favBtn.Clicked() {
					a.toggleLiveChannelFavorite(ch)
				}
			}

			if hasFullCh && a.activeEPGURL() != "" {
				epgBtn := ui.ButtonBase(c.Key("live-spot-epg")).Height(34).Padding(0, 12).Gap(5).Radius(17).
					AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("今日节目单")
				eBg, eBd, eFg := p.controlBg, p.borderControl, p.textMuted
				if live.epgPreviewOpen {
					eBg, eBd, eFg = p.accentSoft, p.accentBorder, p.accentLightText
				} else if epgBtn.Hovered() {
					eBg, eFg = p.controlHover, p.text
				}
				animEFg := animateButtonChrome(epgBtn, "sepg", eBg, eBd, eFg)
				applyPressPose(epgBtn)
				epgBtn.Children(func() {
					ui.Text(c, "节目单").FontSize(12).TextColor(animEFg).SingleLine().PassThrough()
					chev := ui.Icon(c.Key("sepg-chev"), iconChevronDown).Size(12, 12).TextColor(animEFg).PassThrough()
					if live.epgPreviewOpen {
						chev.AnimatePose(ui.Pose{Rotate: 180}, animSnap)
					} else {
						chev.AnimatePose(ui.Pose{}, animSnap)
					}
				})
				if epgBtn.Clicked() {
					live.epgPreviewOpen = !live.epgPreviewOpen
					if live.epgPreviewOpen {
						a.ensureChannelEPG(ch)
					}
				}
			}

			ui.Spacer(c)

			if len(live.channels) > 1 {
				zapStep := func(delta int) {
					base := chIdx
					if base < 0 {
						base = 0
					}
					next := (base + delta + len(live.channels)) % len(live.channels)
					live.spotlightChannel = next
					live.spotlightCustom = true
					live.spotlightStream = 0
					live.spotlightStreamSet = false
					a.ensureChannelEPG(live.channels[next])
				}
				for _, z := range []struct {
					key   string
					label string
					icon  *ui.SVG
					delta int
				}{
					{"live-zap-prev", "预览上一频道", iconChevronLeft, -1},
					{"live-zap-next", "预览下一频道", iconChevronRight, 1},
				} {
					zb := ui.ButtonBase(c.Key(z.key)).Size(30, 30).Radius(15).Center().
						Cursor(ui.CursorPointer).Label(z.label).Tooltip(z.label)
					zBg, zBd, zFg := p.surfaceSubtle, p.border, p.textMuted
					if zb.Hovered() {
						zBg, zBd, zFg = p.controlHover, p.borderControl, p.text
					}
					animFg := animateButtonChrome(zb, z.key, zBg, zBd, zFg)
					applyPressPose(zb)
					zb.Children(func() {
						ui.Icon(c, z.icon).Size(13, 13).TextColor(animFg).PassThrough()
					})
					if zb.Clicked() {
						zapStep(z.delta)
					}
				}
			}
		})
	})
}

// liveSpotlightEPGDrawer renders a sleek collapsible horizontal today's program
// timeline directly below the Broadcast Bento Stage, supporting instant live
// tune-in and direct catchup replay for ended broadcasts.
func (a *app) liveSpotlightEPGDrawer(c *ui.Context, resumeChannel int) {
	live := &a.live
	chIdx, ch, hasFullCh, zapped := a.spotlightTarget(resumeChannel)
	if !hasFullCh {
		return
	}
	p := paletteFor(c)
	displayName := liveChannelDisplayName(ch.Name)
	activeRoute := a.spotlightActiveRoute(ch, hasFullCh, zapped)
	progs := a.channelEPGPrograms(ch)
	now := a.liveNow()

	drawer := ui.Column(c.Key("live-epg-drawer")).FillWidth().Padding(13, 16, 14, 16).Gap(10).Radius(16).
		Background(ui.RGBA(10, 14, 26, 0.62)).Border(1, p.borderControl).
		Shadow(0, 12, 30, 0, ui.RGBA(0, 0, 0, 0.30)).Transition(transInlineReveal)
	drawer.Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(6, 6).Radius(3).Background(p.accent).PassThrough()
				ui.Text(c, "今日节目单 · "+displayName).FontSize(12.5).Bold().TextColor(p.text).SingleLine()
			})
			if len(progs) > 0 {
				ui.Text(c, fmt.Sprintf("%d 档节目", len(progs))).FontSize(11).FontFeatures("tnum").
					TextColor(p.textFaint).SingleLine()
			}
			ui.Spacer(c)
			closeBtn := ui.ButtonBase(c.Key("live-epg-close")).Size(24, 24).Radius(12).Center().
				Cursor(ui.CursorPointer).Label("收起节目单").Tooltip("收起节目单")
			cBg, cFg := ui.Transparent, p.textFaint
			if closeBtn.Hovered() {
				cBg, cFg = p.surfaceHover, p.text
			}
			animCFg := animateButtonChrome(closeBtn, "lepgx", cBg, ui.Transparent, cFg)
			closeBtn.Children(func() {
				ui.Icon(c, iconClose).Size(12, 12).TextColor(animCFg).PassThrough()
			})
			if closeBtn.Clicked() {
				live.epgPreviewOpen = false
			}
		})

		if len(progs) == 0 {
			msg := "暂无该频道今日节目单"
			msgColor := p.textMuted
			if a.running(jobEPG) {
				msg = "正在加载今日节目单…"
			} else if live.epgErr != "" {
				msg = "节目单加载失败：" + live.epgErr
				msgColor = p.warning
			}
			ui.Text(c, msg).FontSize(12).TextColor(msgColor).Padding(4, 0)
			return
		}

		// Identify the first upcoming program so it gets a subtle "即将播出" cue.
		nextIdx := -1
		for i, prog := range progs {
			if !prog.LiveAt(now) && !prog.EndedAt(now) && prog.Start.After(now) {
				nextIdx = i
				break
			}
		}

		ui.ScrollHorizontal(c.Key("live-epg-strip")).FillWidth().Gap(8).Scrollbars(false).Children(func() {
			for i, prog := range progs {
				isLive := prog.LiveAt(now)
				isEnded := prog.EndedAt(now)
				canReplay := isEnded && iptv.SupportsCatchup(ch)
				if canReplay {
					_, canReplay = iptv.CatchupURL(ch, activeRoute, prog, now)
				}

				cardBg := ui.RGBA(255, 255, 255, 0.04)
				cardBd := p.border
				if isLive {
					cardBg = p.accentSoft
					cardBd = p.accentBorder
				} else if isEnded {
					cardBg = ui.RGBA(255, 255, 255, 0.025)
				}

				card := ui.Column(c.Key(fmt.Sprintf("lepg-item-%d", i))).Width(182).Height(74).
					Padding(10, 12, 9, 12).Justify(ui.SpaceBetween).Radius(12).Clip().
					Background(cardBg).Border(1, cardBd)
				if isLive {
					card.Cursor(ui.CursorPointer).Label("立即观看 " + prog.Title)
				}
				card.Children(func() {
					ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						timeColor := p.textFaint
						if isLive {
							timeColor = p.accentLightText
						}
						ui.Text(c, prog.TimeRange()).FontSize(10.5).FontFeatures("tnum").TextColor(timeColor).SingleLine()
						ui.Spacer(c)
						switch {
						case isLive:
							ui.Row(c).Gap(4).AlignItems(ui.Center).PassThrough().Children(func() {
								ui.Box(c).Size(5, 5).Radius(3).Background(p.success).PassThrough()
								ui.Text(c, "播出中").FontSize(10).Bold().TextColor(p.successText).SingleLine().PassThrough()
							})
						case canReplay:
							rBtn := ui.ButtonBase(c.Key(fmt.Sprintf("lepg-replay-%d", i))).Height(20).Padding(0, 8).Radius(10).
								Center().Cursor(ui.CursorPointer).Label("回看 " + prog.Title)
							rBg, rBd, rFg := p.accentSoft, p.accentBorder, p.accentLightText
							if rBtn.Hovered() {
								rBg, rBd, rFg = p.accent, p.accent, p.accentText
							}
							animRFg := animateButtonChrome(rBtn, "lepg-rp", rBg, rBd, rFg)
							applyPressPose(rBtn)
							rBtn.Children(func() {
								ui.Text(c, "回看").FontSize(10).Bold().TextColor(animRFg).SingleLine().PassThrough()
							})
							if rBtn.Clicked() {
								a.playCatchupProgram(chIdx, activeRoute, prog)
							}
						case i == nextIdx:
							ui.Text(c, "即将播出").FontSize(10).TextColor(p.textFaint).SingleLine()
						}
					})

					titleColor := p.text
					if isEnded {
						titleColor = p.textMuted
					}
					t := ui.Text(c, prog.Title).FontSize(12.5).TextColor(titleColor).SingleLine()
					if isLive {
						t.Bold()
					}

					if isLive {
						if frac := a.liveEPGProgress(&prog); frac > 0 {
							ui.Progress(c, frac).FillWidth().Height(2.5).Label("当前节目进度").PassThrough()
						}
					}
				})
				if isLive && card.Clicked() {
					a.playLiveChannel(chIdx, activeRoute)
				}
			}
		})
	})
}

func (a *app) livePresetBank(c *ui.Context, presets []int) {
	p := paletteFor(c)
	deck := ui.Column(c.Key("live-preset-bank")).Fill().Padding(13, 14).Gap(9).Radius(18).
		Background(ui.RGBA(10, 14, 26, 0.44)).Border(1, p.border).
		Shadow(0, 12, 28, 0, ui.RGBA(0, 0, 0, 0.24))
	deck.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, iconStarFilled).Size(12, 12).TextColor(p.gold).PassThrough()
				ui.Text(c, "常看快捷台").FontSize(12).Bold().TextColor(p.textMuted).SingleLine()
			})
			ui.Spacer(c)
			allBtn := ui.ButtonBase(c.Key("live-preset-all")).Padding(2, 6).Radius(6).
				Cursor(ui.CursorPointer).Label("查看全部收藏")
			fg := p.textFaint
			if allBtn.Hovered() {
				fg = p.accentLightText
			}
			animFg := allBtn.AnimateColor("lpall-fg", fg, animColor)
			allBtn.Children(func() {
				ui.Text(c, fmt.Sprintf("全部收藏 (%d)", a.live.favoriteCount())).FontSize(11).FontFeatures("tnum").
					TextColor(animFg).SingleLine().PassThrough()
			})
			if allBtn.Clicked() {
				a.live.group = liveGroupFavorites
				a.live.regionOpen = false
				a.live.channelList, a.live.panelChannelList = ui.ListState{}, ui.ListState{}
			}
		})
		ui.Column(c).Grow(1).FillWidth().Gap(8).Children(func() {
			for rowIdx := 0; rowIdx < 2; rowIdx++ {
				ui.Row(c).Grow(1).FillWidth().Gap(8).Children(func() {
					for colIdx := 0; colIdx < 2; colIdx++ {
						slot := rowIdx*2 + colIdx
						if slot < len(presets) {
							a.livePresetTile(c, presets[slot])
						} else {
							ui.Column(c.Key(fmt.Sprintf("live-preset-empty-%d", slot))).Grow(1).MinWidth(0).FillHeight().
								Radius(12).Center().Gap(3).
								Background(ui.RGBA(255, 255, 255, 0.02)).Border(1, ui.RGBA(255, 255, 255, 0.06)).Children(func() {
								ui.Icon(c, iconStarOutline).Size(12, 12).TextColor(p.textFaint).PassThrough()
								ui.Text(c, "点星加入快捷台").FontSize(10.5).TextColor(p.textFaint).SingleLine()
							})
						}
					}
				})
			}
		})
	})
}

func (a *app) liveFavoriteStrip(c *ui.Context, presets []int) {
	p := paletteFor(c)
	wrap := ui.Column(c.Key("live-fav-strip")).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(8).
		Transition(transInlineReveal)
	wrap.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, iconStarFilled).Size(12, 12).TextColor(p.gold).PassThrough()
				ui.Text(c, "常看快捷台").FontSize(12).Bold().TextColor(p.textMuted).SingleLine()
			})
			ui.Spacer(c)
		})
		ui.Row(c).FillWidth().Height(74).Gap(10).Children(func() {
			for slot := 0; slot < 4; slot++ {
				if slot < len(presets) {
					a.livePresetTile(c, presets[slot])
				} else {
					ui.Box(c).Grow(1).MinWidth(0)
				}
			}
		})
	})
}

func (a *app) livePresetTile(c *ui.Context, index int) {
	ch := a.live.channels[index]
	displayName := liveChannelDisplayName(ch.Name)
	p := paletteFor(c)
	tone := liveChannelTone(ch.Name)
	sub := liveChannelMeta(ch, "")
	if cur, _ := a.channelEPGCurrent(ch); cur != nil {
		sub = cur.Title
	}

	tile := ui.ButtonBase(c.Key(fmt.Sprintf("live-preset-%d", index))).Grow(1).MinWidth(0).FillHeight().
		Padding(7, 10, 8, 10).Radius(12).Clip().Cursor(ui.CursorPointer).Label("快捷播放 " + displayName)
	bdTarget := p.border
	glowAlpha := float32(0.22)
	if tile.Hovered() {
		bdTarget = ui.RGBA(255, 255, 255, 0.22)
		glowAlpha = 0.30
	}
	tile.LinearGradient(liveCardAmbientGradient(tone, glowAlpha, p.reduceTransparency)).
		Border(1, tile.AnimateColor("lpt-bd", bdTarget, animColor))
	applyPressPose(tile)
	tile.Children(func() {
		ui.Column(c).Fill().Justify(ui.SpaceBetween).Gap(2).PassThrough().Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).PassThrough().Children(func() {
				a.renderChannelEmblem(c, ch, 38, 22, 6)
				ui.Spacer(c)
				if tile.Hovered() {
					ui.Box(c).Size(18, 18).Radius(9).Background(p.accent).Center().PassThrough().Children(func() {
						ui.Icon(c, iconPlay).Size(8, 8).TextColor(p.accentText).PassThrough()
					})
				}
			})
			ui.Column(c).FillWidth().Gap(1).PassThrough().Children(func() {
				ui.Text(c, displayName).FontSize(12.5).Bold().TextColor(p.text).SingleLine().PassThrough()
				if sub != "" {
					ui.Text(c, sub).FontSize(10.5).TextColor(p.textMuted).SingleLine().PassThrough()
				}
			})
		})
	})
	if tile.Clicked() {
		a.playLiveChannel(index, 0)
	}
}
