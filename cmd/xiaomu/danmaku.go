package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/danmaku"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo/ui"
)

type danmakuPreferences struct {
	Enabled         bool    `json:"enabled"`
	API             string  `json:"api,omitempty"`
	Size            float64 `json:"size"`
	Opacity         float64 `json:"opacity"`
	Speed           float64 `json:"speed"`
	Area            float64 `json:"area"`
	Density         string  `json:"density,omitempty"`
	HideTop         bool    `json:"hide_top,omitempty"`
	HideBottom      bool    `json:"hide_bottom,omitempty"`
	HideColor       bool    `json:"hide_color,omitempty"`
	MergeRepeat     bool    `json:"merge_repeat"`
	ProtectSubtitle bool    `json:"protect_subtitle"`
	Blocked         string  `json:"blocked,omitempty"`
}

func defaultDanmakuPreferences() danmakuPreferences {
	return danmakuPreferences{Size: 22, Opacity: 0.85, Speed: 0.5, Area: 0.5, MergeRepeat: true, ProtectSubtitle: true}
}

func (p danmakuPreferences) normalized() danmakuPreferences {
	p.API = strings.TrimSpace(p.API)
	if math.IsNaN(p.Size) || p.Size < 14 || p.Size > 36 {
		p.Size = 22
	}
	if math.IsNaN(p.Opacity) || p.Opacity < 0.1 || p.Opacity > 1 {
		p.Opacity = 0.85
	}
	if math.IsNaN(p.Speed) || p.Speed < 0.25 || p.Speed > 1.5 {
		p.Speed = 0.5
	}
	if math.IsNaN(p.Area) || p.Area < 0.25 || p.Area > 1 {
		p.Area = 0.5
	}
	switch p.Density {
	case "", "low", "high":
	default:
		p.Density = ""
	}
	p.Blocked = strings.TrimSpace(p.Blocked)
	return p
}

func danmakuDensityParams(density string) (maxRows int, minGap float32) {
	switch density {
	case "low":
		return 4, 48
	case "high":
		return 18, 8
	default:
		return 12, 12
	}
}

type danmakuLayoutEntry struct {
	layout         *ui.TextLayout
	frame          uint64
	bitmap         *ui.Bitmap
	color, outline ui.Color
	scale          float32
}

type danmakuState struct {
	open, advanced          bool
	failed, empty           bool
	address, query, title   string
	sourceURL               string
	episodeQuery            string
	message, preferredAnime string
	offset                  time.Duration
	episodes                []danmaku.Episode
	selected                *danmaku.Episode
	comments                []danmaku.Comment
	episodeCounts           map[string]int
	countCtx                context.Context
	countCancel             context.CancelFunc
	countGen                uint64
	counting                int
	platformFilter          string
	blockedInput            string
	hover                   hoverTrayState
	profile                 []float32
	profileDuration         time.Duration
	curveProfilePtr         *float32
	curveProfileLen         int
	curveRect               ui.Rect
	curvePoints             [][2]float32
	curvePath               ui.Path
	layoutSize              float32
	layoutFrame             uint64
	cachedPixels            int
	newBitmaps              int
	layouts                 map[string]*danmakuLayoutEntry
	list                    ui.ListState
	screen                  danmaku.Screen
	clock                   danmakuClock
}

func (s *danmakuState) clearLayouts() {
	s.cachedPixels = 0
	s.layouts = nil
	s.layoutSize = 0
	s.layoutFrame = 0
}

func (s *danmakuState) layoutFor(text string, size float32) *ui.TextLayout {
	return s.layoutEntry(text, size).layout
}

func (s *danmakuState) layoutEntry(text string, size float32) *danmakuLayoutEntry {
	if s.layoutSize != size {
		s.cachedPixels = 0
		s.layouts = nil
		s.layoutSize = size
	}
	if s.layouts == nil {
		s.layouts = make(map[string]*danmakuLayoutEntry)
	}
	if entry, ok := s.layouts[text]; ok {
		entry.frame = s.layoutFrame
		return entry
	}
	layout := ui.ShapeText(text, ui.Font{Size: size}, 0)
	entry := &danmakuLayoutEntry{layout: layout, frame: s.layoutFrame}
	s.layouts[text] = entry
	return entry
}

func (s *danmakuState) pruneLayouts(activeCount int) {
	if len(s.layouts) <= activeCount+32 && s.cachedPixels < danmakuPixelBudget*3/4 {
		return
	}
	for text, entry := range s.layouts {
		if entry.frame < s.layoutFrame {
			if entry.bitmap != nil {
				w, h := entry.bitmap.Size()
				s.cachedPixels -= w * h
			}
			delete(s.layouts, text)
		}
	}
}

func (a *app) cancelDanmakuJob() {
	a.cancelJob(jobDanmaku)
}

func (a *app) stopDanmaku() {
	a.cancelDanmakuJob()
	s := &a.danmaku
	s.open, s.advanced, s.failed, s.empty = false, false, false, false
	s.message, s.sourceURL, s.offset = "", "", 0
	s.episodes, s.selected, s.comments = nil, nil, nil
	s.resetEpisodeCounts()
	s.platformFilter, s.blockedInput = "", ""
	s.hover.close()
	s.profile, s.profileDuration, s.curveProfilePtr, s.curveProfileLen = nil, 0, nil, 0
	s.curvePoints = nil
	s.clearLayouts()
	s.clock = danmakuClock{}
	s.screen.Reset(nil)
}

func (a *app) refreshDanmakuTrack() {
	s := &a.danmaku
	s.clearLayouts()
	p := a.preferences.Danmaku.normalized()
	filtered := danmaku.Filter(s.comments, danmaku.FilterOptions{
		HideTop:     p.HideTop,
		HideBottom:  p.HideBottom,
		HideColor:   p.HideColor,
		MergeRepeat: p.MergeRepeat,
		Blocked:     danmaku.ParseBlockedTerms(p.Blocked),
	})
	s.screen.Reset(filtered)
	maxRows, minGap := danmakuDensityParams(p.Density)
	s.screen.SetDensity(maxRows, minGap)
}

func (a *app) canUseDanmaku() bool {
	return a.hasEpisodes() || a.playingFile || a.playingMedia || a.playingSMB
}

func (a *app) danmakuTargetMeta() (title, year string, episode int) {
	if a.playingSMB {
		meta := smb.ParseName(a.playingSMBFile)
		title = meta.Title
		if title == "" {
			title = a.playingSMBName
		}
		return title, meta.Year, meta.Episode
	}
	if a.playingFile {
		return parseLocalDanmakuMeta(a.playingName)
	}
	if a.playingMedia {
		it := a.mediaPlayback.item
		year = danmakuExtractYear(it.Year)
		if it.Type != "Episode" {
			title = it.Name
			if title == "" {
				title = a.playingMediaName
			}
			return title, year, 0
		}
		title = it.SeriesName
		if title == "" {
			title = a.playingMediaName
		}
		if it.ParentIndexNumber > 1 && mediaDanmakuSeason(title) == 0 {
			title = fmt.Sprintf("%s 第%d季", title, it.ParentIndexNumber)
		}
		return title, year, it.IndexNumber
	}
	if a.title != nil {
		title = a.title.name
		if a.title.detail != nil {
			year = danmakuExtractYear(a.title.detail.Year)
		}
	}
	episode = danmakuNumber(a.playingEpisode)
	return title, year, episode
}

func (a *app) toggleDanmaku() {
	if !a.canUseDanmaku() {
		return
	}
	a.ensurePreferences()
	a.preferences.Danmaku.Enabled = !a.preferences.Danmaku.Enabled
	a.applyDanmakuEnabled()
	a.savePreferences()
}

func (a *app) applyDanmakuEnabled() {
	s := &a.danmaku
	if !a.preferences.Danmaku.Enabled {
		a.cancelDanmakuJob()
		s.failed, s.empty = false, false
		s.message = "弹幕已关闭"
		s.clearLayouts()
		s.clock = danmakuClock{}
		return
	}
	if len(s.comments) == 0 {
		if s.title == "" {
			title, _, number := a.danmakuTargetMeta()
			s.title, s.query = title, title
			if number > 0 {
				s.episodeQuery = strconv.Itoa(number)
			}
		}
		a.loadCurrentDanmaku()
	}
}

// Each episode or local file gets its own cancellable job; the existing job
// generation rejects results from an older player, a disabled overlay or a
// closed window.
func (a *app) startDanmaku() {
	if !a.canUseDanmaku() {
		return
	}
	title, _, number := a.danmakuTargetMeta()
	if title == "" {
		return
	}
	s := &a.danmaku
	if s.title != title {
		s.title, s.query, s.preferredAnime = title, title, ""
	}
	s.episodeQuery = ""
	if number > 0 {
		s.episodeQuery = strconv.Itoa(number)
	}
	if a.preferences.Danmaku.Enabled {
		a.loadCurrentDanmaku()
	}
}

func (a *app) loadCurrentDanmaku() {
	s := &a.danmaku
	if a.preferences.Danmaku.API != "" || s.sourceURL == "" {
		a.searchDanmaku(true)
		return
	}
	address := s.sourceURL
	query, episode, number, ok := a.danmakuSearchQuery()
	year, name, index, singleEpisode := a.danmakuPlaybackMeta(episode)
	preferred := s.preferredAnime
	client, _ := a.danmakuClient()
	s.failed, s.empty = false, false
	s.message = "正在加载片源弹幕…"
	a.run(jobDanmaku, "", func(ctx context.Context) (jobResult, error) {
		comments, sourceErr := danmaku.Load(ctx, address)
		if sourceErr == nil && len(comments) > 0 {
			return jobResult{apply: func() {
				s.episodes, s.list = nil, ui.ListState{}
				s.selected, s.comments = nil, comments
				s.profile, s.profileDuration = nil, 0
				s.failed, s.empty = false, false
				a.refreshDanmakuTrack()
				s.message = fmt.Sprintf("已加载 %d 条片源弹幕", len(comments))
			}}, nil
		}
		// If the source-provided track failed or was empty, fall back to the built-in service.
		if ok && client != nil && query != "" && ctx.Err() == nil {
			episodes, searchErr := client.Search(ctx, query, episode)
			if searchErr == nil {
				fellBack := false
				if episode != "" {
					episodes, fellBack = filterDanmakuEpisodes(episodes, number)
				}
				selected, matched := matchDanmakuEpisodeWithMeta(episodes, query, year, name, index, singleEpisode, preferred)
				var fallbackComments []danmaku.Comment
				var commentErr error
				if matched {
					fallbackComments, commentErr = client.Comments(ctx, selected.ID)
				}
				if len(episodes) > 0 {
					return jobResult{apply: func() {
						s.episodes, s.list = episodes, ui.ListState{}
						if commentErr != nil {
							a.failDanmaku(commentErr)
							return
						}
						if matched {
							a.applyDanmaku(selected, fallbackComments)
							return
						}
						s.failed, s.empty = false, false
						if fellBack {
							s.message = fmt.Sprintf("未按第 %d 集筛选到分期，已列出全部候选，请手动选择", number)
						} else {
							s.message = "片源弹幕不可用，请选择对应的影片和分集"
						}
					}}, nil
				}
			}
		}
		if sourceErr != nil {
			return jobResult{}, sourceErr
		}
		return jobResult{apply: func() {
			s.episodes, s.list = nil, ui.ListState{}
			s.selected, s.comments = nil, nil
			s.profile, s.profileDuration = nil, 0
			s.failed, s.empty = false, true
			a.refreshDanmakuTrack()
			s.message = "这一集暂无弹幕"
		}}, nil
	}, a.failDanmaku)
}

func (a *app) danmakuSearchQuery() (query, episode string, number int, ok bool) {
	s := &a.danmaku
	query = strings.TrimSpace(s.query)
	if query == "" {
		return "", "", 0, false
	}
	episode = strings.TrimSpace(s.episodeQuery)
	if episode != "" {
		var err error
		number, err = strconv.Atoi(episode)
		if err != nil || number <= 0 {
			return query, "", 0, false
		}
		episode = strconv.Itoa(number)
	}
	return query, episode, number, true
}

func (a *app) danmakuPlaybackMeta(episode string) (year, name string, index int, singleEpisode bool) {
	if a.playingSMB {
		meta := smb.ParseName(a.playingSMBFile)
		year = meta.Year
		index = -1
		if episode != "" {
			name = episode
		} else if meta.Episode > 0 {
			name = strconv.Itoa(meta.Episode)
		} else {
			singleEpisode = true
		}
		return year, name, index, singleEpisode
	}
	if a.playingFile {
		_, fileYear, fileEp := parseLocalDanmakuMeta(a.playingName)
		year = fileYear
		index = -1
		if episode != "" {
			name = episode
		} else if fileEp > 0 {
			name = strconv.Itoa(fileEp)
		} else {
			singleEpisode = true
		}
		return year, name, index, singleEpisode
	}
	if a.playingMedia {
		it := a.mediaPlayback.item
		name = "正片"
		if it.Type == "Episode" {
			name = it.Name
			if it.IndexNumber > 0 {
				name = fmt.Sprintf("第%d集 %s", it.IndexNumber, name)
			}
		}
		if episode != "" && episode != strconv.Itoa(it.IndexNumber) {
			name = episode
		}
		return danmakuExtractYear(it.Year), name, -1, it.Type != "Episode"
	}
	source, idx, ok := a.currentEpisode()
	if !ok {
		index = -1
	} else {
		index = idx
		singleEpisode = len(a.title.detail.Sources[source].Episodes) == 1
	}
	if a.title != nil && a.title.detail != nil {
		year = danmakuExtractYear(a.title.detail.Year)
	}
	name = a.playingEpisode
	if episode != "" {
		if epNum, err := strconv.Atoi(episode); err != nil || epNum <= 0 || danmakuNumber(a.playingEpisode) != epNum {
			name = episode
		}
	}
	return year, name, index, singleEpisode
}

func (a *app) danmakuClient() (*danmaku.Client, error) {
	if a.newDanmakuClient != nil {
		return a.newDanmakuClient(a.preferences.Danmaku.API)
	}
	return danmaku.NewClient(a.preferences.Danmaku.API)
}

func (a *app) searchDanmaku(automatic bool) {
	if !a.canUseDanmaku() {
		return
	}
	s := &a.danmaku
	a.cancelDanmakuJob()
	s.episodes, s.list = nil, ui.ListState{}
	s.resetEpisodeCounts()
	s.failed, s.empty = false, false
	query := strings.TrimSpace(s.query)
	if query == "" {
		s.message = "请输入要查找弹幕的片名"
		return
	}
	episode := strings.TrimSpace(s.episodeQuery)
	number := 0
	if episode != "" {
		var err error
		number, err = strconv.Atoi(episode)
		if err != nil || number <= 0 {
			// Accept natural episode forms like "第3集" or "EP3" when positive.
			if parsed := danmakuNumber(episode); parsed > 0 && !strings.HasPrefix(episode, "-") {
				number = parsed
			} else {
				s.message = "集数请输入正整数，留空可查看全部分集"
				return
			}
		}
		episode = strconv.Itoa(number)
	}
	client, err := a.danmakuClient()
	if err != nil {
		s.failed = true
		s.message = err.Error()
		return
	}
	year, name, index, singleEpisode := a.danmakuPlaybackMeta(episode)
	preferred := s.preferredAnime
	season := 0
	if a.playingMedia && a.mediaPlayback.item.Type == "Episode" {
		season = a.mediaPlayback.item.ParentIndexNumber
	}
	s.message = "正在匹配弹幕…"
	a.run(jobDanmaku, "", func(ctx context.Context) (jobResult, error) {
		episodes, err := client.Search(ctx, query, episode)
		if err != nil {
			return jobResult{}, err
		}
		fellBack := false
		if episode != "" {
			// Compatible services may ignore the episode query parameter.
			episodes, fellBack = filterDanmakuEpisodes(episodes, number)
		}
		var selected danmaku.Episode
		var matched bool
		var comments []danmaku.Comment
		var commentErr error
		if automatic {
			candidates := episodes
			if season > 0 {
				candidates = slices.DeleteFunc(slices.Clone(episodes), func(ep danmaku.Episode) bool {
					animeSeason, episodeSeason := mediaDanmakuSeason(ep.Anime), mediaDanmakuSeason(ep.Name)
					return (animeSeason > 0 && animeSeason != season) || (episodeSeason > 0 && episodeSeason != season)
				})
			}
			selected, matched = matchDanmakuEpisodeWithMeta(candidates, query, year, name, index, singleEpisode, preferred)
			if matched {
				comments, commentErr = client.Comments(ctx, selected.ID)
			}
		}
		return jobResult{apply: func() {
			s.episodes, s.list = episodes, ui.ListState{}
			if commentErr != nil {
				a.failDanmaku(commentErr)
				return
			}
			s.failed, s.empty = false, false
			s.message = "请选择对应的影片和分集"
			if fellBack {
				s.message = fmt.Sprintf("未按第 %d 集筛选到分期，已列出全部候选，请手动选择", number)
			}
			if len(episodes) == 0 {
				s.empty = true
				s.message = "没有找到弹幕，试试修改片名"
				if episode != "" {
					s.message = fmt.Sprintf("没有找到第 %d 集的弹幕，试试修改片名或集数", number)
				}
			}
			if automatic && matched {
				a.applyDanmaku(selected, comments)
			}
		}}, nil
	}, a.failDanmaku)
}

func (a *app) loadDanmakuEpisode(episode danmaku.Episode) {
	client, err := a.danmakuClient()
	if err != nil {
		a.danmaku.failed = true
		a.danmaku.message = err.Error()
		return
	}
	a.danmaku.failed, a.danmaku.empty = false, false
	a.danmaku.message = "正在加载弹幕…"
	a.run(jobDanmaku, "", func(ctx context.Context) (jobResult, error) {
		comments, err := client.Comments(ctx, episode.ID)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if !a.preferences.Danmaku.Enabled {
				a.preferences.Danmaku.Enabled = true
				a.savePreferences()
			}
			a.applyDanmaku(episode, comments)
		}}, nil
	}, a.failDanmaku)
}

func (a *app) failDanmaku(err error) {
	s := &a.danmaku
	s.empty = false
	switch {
	case errors.Is(err, context.Canceled):
		s.failed = false
		s.message = "已取消弹幕请求"
	case errors.Is(err, context.DeadlineExceeded):
		s.failed = true
		s.message = "弹幕请求超时，请重试或更换弹幕服务"
	default:
		s.failed = true
		s.message = "获取弹幕失败：" + err.Error()
	}
}

func (a *app) applyDanmaku(episode danmaku.Episode, comments []danmaku.Comment) {
	s := &a.danmaku
	s.clock = danmakuClock{}
	s.selected, s.comments, s.preferredAnime = &episode, comments, episode.AnimeID
	if episode.ID != "" {
		if s.episodeCounts == nil {
			s.episodeCounts = make(map[string]int)
		}
		s.episodeCounts[episode.ID] = len(comments)
	}
	s.profile, s.profileDuration = nil, 0
	s.failed, s.empty = false, len(comments) == 0
	a.refreshDanmakuTrack()
	s.message = fmt.Sprintf("已加载 %d 条弹幕 · %s · %s", len(comments), episode.Anime, episode.Name)
	if len(comments) == 0 {
		s.message = "这一集暂无弹幕"
	}
}

func (a *app) danmakuButtonLabel() string {
	if !a.preferences.Danmaku.Enabled {
		return "弹幕"
	}
	switch {
	case a.running(jobDanmaku):
		return "弹幕 · 加载中"
	case len(a.danmaku.comments) > 0:
		return "弹幕 · 开"
	case a.danmaku.failed:
		return "弹幕 · 失败"
	case len(a.danmaku.episodes) > 0 && a.danmaku.selected == nil:
		return "弹幕 · 待选"
	case a.danmaku.empty:
		return "弹幕 · 无弹幕"
	default:
		return "弹幕"
	}
}

func (a *app) prepareDanmakuState() {
	a.ensurePreferences()
	s := &a.danmaku
	s.address = a.preferences.Danmaku.API
	title, _, number := a.danmakuTargetMeta()
	if s.title == "" {
		s.title = title
		if number > 0 {
			s.episodeQuery = strconv.Itoa(number)
		}
	}
	if s.query == "" {
		s.query = title
	}
}

func (a *app) openDanmakuDialog() {
	a.closePlayerPopovers()
	a.prepareDanmakuState()
	a.playerExtra.subOnline.open = false
	a.danmaku.open = true
}

func (a *app) danmakuPopoverStatus() (text string, color ui.Color) {
	if !a.preferences.Danmaku.Enabled {
		return "已关闭", playerMutedText
	}
	switch {
	case a.running(jobDanmaku):
		return "加载中…", playerMutedText
	case len(a.danmaku.comments) > 0:
		return fmt.Sprintf("已加载 %s 条", formatGroupedInt(len(a.danmaku.comments))), ui.RGB(142, 230, 178)
	case a.danmaku.failed:
		return "获取失败", ui.RGB(255, 166, 130)
	case len(a.danmaku.episodes) > 0 && a.danmaku.selected == nil:
		return "待选分集", ui.RGB(255, 198, 130)
	case a.danmaku.empty:
		return "暂无弹幕", playerMutedText
	default:
		return "已开启", playerMutedText
	}
}

func (a *app) danmakuButton(c *ui.Context) {
	if !a.canUseDanmaku() {
		return
	}
	enabled := a.preferences.Danmaku.Enabled
	wbOpen := a.danmaku.open
	needsAttention := enabled && !a.running(jobDanmaku) && (a.danmaku.failed || (len(a.danmaku.episodes) > 0 && a.danmaku.selected == nil))
	btn := ui.ButtonBase(c.Key("player-danmaku-btn")).Size(34, 34).Radius(10).Center().
		Cursor(ui.CursorPointer).Label("弹幕").Description(a.danmakuButtonLabel() + " · 单击开关，悬停或右键打开弹幕工作台")
	bg := ui.Transparent
	if wbOpen || a.danmaku.hover.open {
		bg = ui.RGBA(255, 255, 255, 0.14)
	} else if btn.Hovered() {
		bg = ui.RGBA(255, 255, 255, 0.12)
	}
	btn.Background(btn.AnimateColor("dm-btn-bg", bg, animColor))
	applyPressPose(btn)
	btn.Children(func() {
		fill := playerCoral
		if a.danmaku.failed {
			fill = ui.RGBA(245, 158, 11, 0.88)
		}
		badgeBg := ui.Transparent
		badgeBd := ui.RGBA(248, 249, 255, 0.52)
		txtFg := ui.RGBA(248, 249, 255, 0.62)
		if enabled {
			badgeBg = fill
			badgeBd = fill
			txtFg = ui.RGB(255, 255, 255)
		}
		badge := ui.Box(c.Key("dm-badge")).Size(22, 17).Radius(4.5).Center().PassThrough()
		badge.Background(badge.AnimateColor("dm-b-bg", badgeBg, animColor)).
			Border(1.4, badge.AnimateColor("dm-b-bd", badgeBd, animColor))
		animTxt := badge.AnimateColor("dm-b-fg", txtFg, animColor)
		badge.Children(func() {
			// Render 弹 as a vector glyph like CC so Windows Microsoft YaHei
			// ascent metrics cannot push the character down inside the badge.
			ui.Icon(c, iconDanmakuChar).Size(12, 12).TextColor(animTxt).PassThrough()
			if !enabled {
				ui.Icon(c.Key("dm-slash"), iconDanmakuSlash).Absolute().Fill().
					TextColor(ui.RGBA(248, 249, 255, 0.72)).Transition(transMicroBadge).PassThrough()
			}
		})
		if needsAttention {
			ui.Box(c.Key("dm-alert-dot")).Size(6, 6).Radius(3).Absolute().Top(4).Right(4).
				Background(ui.RGB(245, 185, 91)).Border(1, ui.RGBA(11, 15, 28, 0.90)).
				Transition(transMicroBadge).PassThrough()
		}
	})
	if btn.RightClicked() {
		a.danmaku.hover.close()
		a.openDanmakuDialog()
	} else if btn.Clicked() {
		a.danmaku.hover.close()
		a.toggleDanmaku()
		if a.preferences.Danmaku.Enabled {
			a.showPlayerOSD("弹幕已开")
		} else {
			a.showPlayerOSD("弹幕已关")
		}
	}
	a.danmakuHoverTray(c, btn)
}

var danmakuScrollbar = ui.ScrollbarStyle{
	TrackWidth: 10,
	ThumbWidth: 5,
	Radius:     3,
	MinLength:  24,
	Thumb:      ui.RGBA(255, 255, 255, 0.28),
	Hover:      ui.RGBA(255, 255, 255, 0.48),
	Active:     ui.RGBA(255, 255, 255, 0.68),
}

const maxDanmakuOffset = 10 * time.Minute

func clampDanmakuOffset(d time.Duration) time.Duration {
	return min(max(d, -maxDanmakuOffset), maxDanmakuOffset)
}

func formatDanmakuOffset(d time.Duration) string {
	seconds := int(d / time.Second)
	switch {
	case seconds > 0:
		return fmt.Sprintf("提前 %ds", seconds)
	case seconds < 0:
		return fmt.Sprintf("推迟 %ds", -seconds)
	default:
		return "0s"
	}
}

var (
	danmakuCurveBaseGradient = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: ui.RGBA(255, 178, 130, 0.36), At: 0},
		{Color: ui.RGBA(255, 178, 130, 0.04), At: 1},
	}}
	danmakuCurveActiveGradient = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: ui.RGBA(255, 115, 78, 0.48), At: 0},
		{Color: ui.RGBA(255, 115, 78, 0.08), At: 1},
	}}
)

func (a *app) danmakuHighlightCurve(c *ui.Context, player mediaPlayer, duration time.Duration) {
	if !a.canUseDanmaku() || !a.preferences.Danmaku.Enabled || len(a.danmaku.comments) == 0 || duration <= 0 {
		return
	}
	s := &a.danmaku
	if s.profile == nil || s.profileDuration != duration {
		s.profile = danmaku.DensityProfile(s.comments, duration, 80)
		s.profileDuration = duration
		s.curveProfilePtr = nil
	}
	if len(s.profile) < 2 {
		return
	}
	profile := s.profile
	ratio := float32(min(max(player.Position().Seconds()/duration.Seconds(), 0), 1))
	ui.Box(c).FillWidth().Height(18).PassThrough().Label("弹幕高能曲线").Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 4 || r.H <= 2 {
			return
		}
		if s.curveProfilePtr != &profile[0] || s.curveProfileLen != len(profile) || s.curveRect != r {
			n := len(profile)
			if cap(s.curvePoints) < n {
				s.curvePoints = make([][2]float32, n)
			} else {
				s.curvePoints = s.curvePoints[:n]
			}
			for i, v := range profile {
				x := r.X + r.W*float32(i)/float32(n-1)
				y := r.Y + r.H - max(float32(1.5), v*(r.H-2))
				s.curvePoints[i] = [2]float32{x, y}
			}
			var path ui.Path
			path.MoveTo(r.X, r.Y+r.H)
			path.LineTo(s.curvePoints[0][0], s.curvePoints[0][1])
			for i := 1; i < n; i++ {
				midX := (s.curvePoints[i-1][0] + s.curvePoints[i][0]) / 2
				midY := (s.curvePoints[i-1][1] + s.curvePoints[i][1]) / 2
				path.QuadTo(s.curvePoints[i-1][0], s.curvePoints[i-1][1], midX, midY)
			}
			path.LineTo(s.curvePoints[n-1][0], s.curvePoints[n-1][1])
			path.LineTo(r.X+r.W, r.Y+r.H)
			path.Close()
			s.curvePath = path
			s.curveProfilePtr = &profile[0]
			s.curveProfileLen = n
			s.curveRect = r
		}
		p.FillPathGradient(&s.curvePath, danmakuCurveBaseGradient)
		p.StrokePolyline(s.curvePoints, 1.1, ui.RGBA(255, 200, 165, 0.62))
		if ratio > 0 {
			p.Clip(ui.Rect{X: r.X, Y: r.Y, W: r.W * ratio, H: r.H}, 0, func() {
				p.FillPathGradient(&s.curvePath, danmakuCurveActiveGradient)
				p.StrokePolyline(s.curvePoints, 1.3, ui.RGBA(255, 145, 110, 0.9))
			})
		}
	})
}

func danmakuArea(picture, bounds ui.Rect, fraction, topInset float32, protectSubtitle bool) ui.Rect {
	// Use the upper letterbox, but keep the bottom edge anchored to the video.
	top := bounds.Y + max(float32(12), topInset)
	limit := picture.Y + picture.H - 12
	if protectSubtitle {
		subtitleBand := max(float32(48), picture.H*0.14)
		limit = min(limit, picture.Y+picture.H-subtitleBand)
	}
	usable := max(float32(0), limit-top)
	return ui.Rect{X: picture.X, Y: top, W: picture.W, H: usable * fraction}
}

func (a *app) danmakuOverlay(c *ui.Context, player mediaPlayer) {
	if !a.preferences.Danmaku.Enabled || len(a.danmaku.comments) == 0 || !a.canUseDanmaku() {
		return
	}
	overlay := ui.Box(c).Absolute().Left(0).Right(0).Top(0).Bottom(0).PassThrough().Label("弹幕画面")
	titleBottom := c.TitleBar().Bottom
	if a.fullScreen {
		titleBottom = 0
	}
	overlay.Draw(func(p *ui.Painter, r ui.Rect) {
		if player != a.player {
			return
		}
		w, h, report, moving, ready := danmakuPlayback(player)
		if !ready {
			a.danmaku.clock = danmakuClock{}
			return
		}
		picture := r
		if a.playerExtra.aspect != aspectFill {
			w, h = effectiveVideoDimensions(w, h, a.playerExtra.aspect, a.playerExtra.rotation)
			picture = playerPictureRect(r, w, h)
		}
		settings := a.preferences.Danmaku.normalized()
		// Controls float above the track and never change its origin or height.
		area := danmakuArea(picture, r, float32(settings.Area), titleBottom, settings.ProtectSubtitle)
		size := float32(settings.Size)
		if area.W <= 0 || area.H < size*1.4 {
			return
		}
		rate := max(player.Rate(), 0.1)
		position := a.danmaku.clock.sample(p.Now(), report, moving, rate) + a.danmaku.offset
		a.danmaku.layoutFrame++
		a.danmaku.newBitmaps = 0
		sprites := a.danmaku.screen.Frame(position, area.W, area.H, size, float32(settings.Speed), func(text string) float32 {
			width, _ := a.danmaku.layoutFor(text, size).Size()
			return width
		})
		outline := ui.RGBA(0, 0, 0, float32(settings.Opacity)*0.85)
		accelerated := p.Accelerated()
		p.Clip(area, 0, func() {
			for _, sprite := range sprites {
				color := ui.RGBA(uint8(sprite.Color>>16), uint8(sprite.Color>>8), uint8(sprite.Color), float32(settings.Opacity))
				a.danmaku.paintComment(p, sprite.Text, area.X+sprite.X, area.Y+sprite.Y, size, outline, color, accelerated && sprite.Mode == 1)
			}
		})
		a.danmaku.pruneLayouts(len(sprites))
		if moving {
			if len(sprites) > 0 {
				p.AnimationFrame()
			} else if next, ok := a.danmaku.screen.Next(); ok && next > position {
				p.After(min(time.Second, time.Duration(float64(next-position)/rate)))
			}
		}
	})
}

var danmakuEpisodeNumber = regexp.MustCompile(`(?i)^(?:第\s*|ep(?:isode)?\s*|e\s*)?0*([0-9]+)(?:\s*[集话話期]|\s*[:：._-]|\s|$)`)
var danmakuNamedEpisode = regexp.MustCompile(`第\s*0*([0-9]+)\s*[集话話期]`)
var danmakuChineseEpisode = regexp.MustCompile(`第\s*([一二三四五六七八九十两百零〇]+)\s*[集话話期]`)
var danmakuTaggedEpisode = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:s[0-9]+[\s._-]*)?(?:ep(?:isode)?[\s._-]*|e\s*)0*([0-9]+)(?:[^a-z0-9]|$)`)
var danmakuLeadingTag = regexp.MustCompile(`^(?:\s*【[^】]+】\s*)+`)
var danmakuDatePattern = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)[0-9]{2})[-./]?([01][0-9])[-./]?([0-3][0-9])(?:$|[^0-9])`)
var danmakuLeadingDate = regexp.MustCompile(`^(?:19|20)[0-9]{2}[-./]?[01][0-9][-./]?[0-3][0-9](?:$|[^0-9])`)
var danmakuPartAfterMarker = regexp.MustCompile(`(?:第\s*(?:[0-9]+|[一二三四五六七八九十两百零〇]+)\s*[集话話期]|(?:19|20)[0-9]{2}[-./]?[01][0-9][-./]?[0-3][0-9]\s*期?)\s*[（(\[]?\s*([上中下])\s*[)）\]]?(?:$|[\s：:·._\-（(【\[纯加特花会先])`)
var danmakuPartStandalone = regexp.MustCompile(`(?:^|[\s（(\[])([上中下])(?:期|集|篇|部|半部)?(?:[)）\]]|$)`)
var danmakuYearSuffix = regexp.MustCompile(`\s*[（(]([0-9]{4})[)）]\s*$`)
var danmakuYearPattern = regexp.MustCompile(`\b(19[0-9]{2}|20[0-9]{2})\b`)
var danmakuProviderSuffix = regexp.MustCompile(`(?i)\s*【[^】]+】\s*from\s+[a-z0-9_-]+\s*$`)
var localLeadingBracketTag = regexp.MustCompile(`^(?:\s*(?:\[[^\]]+\]|【[^】]+】)\s*)+`)
var localDashEpisode = regexp.MustCompile(`(?:\s*[-–—]\s*)0*([0-9]{1,3})(?:\s*[\[\(【（]|$)`)
var localTitleCutoff = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（])(?:s[0-9]{1,2}[\s._-]*e[0-9]{1,3}|ep(?:isode)?[\s._-]*[0-9]{1,3}|e[0-9]{2,3}|第\s*[0-9]+\s*[集话話期]|(?:19|20)[0-9]{2}|2160p|1080p|720p|480p|4k|uhd|hdr10\+?|hdr|dovi|dv|web-?dl|webrip|bluray|blu-ray|bdrip|remux|h\.?26[45]|x26[45]|hevc|avc|av1|aac|ac3|eac3|ddp\d*|dts(?:-?hd)?|truehd|atmos|flac|10bit|60fps)(?:$|[\s._\-\]\)】）])`)
var localTrailingTags = regexp.MustCompile(`(?:\s*(?:\[[^\]]+\]|【[^】]+】|\([^)]+\)|（[^）]+）)\s*)+$`)

// parseLocalDanmakuMeta extracts a clean title, optional release year and
// optional episode number from a local video filename so danmaku matching works
// cleanly for downloaded movies, series and anime files.
func parseLocalDanmakuMeta(filename string) (title, year string, episode int) {
	base := strings.TrimSpace(filepath.Base(filename))
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	if base == "" {
		return "", "", 0
	}
	year = danmakuExtractYear(base)
	if m := danmakuNamedEpisode.FindStringSubmatch(base); len(m) == 2 {
		episode, _ = strconv.Atoi(m[1])
	} else if m := danmakuTaggedEpisode.FindStringSubmatch(base); len(m) == 2 {
		episode, _ = strconv.Atoi(m[1])
	} else if m := localDashEpisode.FindStringSubmatch(base); len(m) == 2 {
		episode, _ = strconv.Atoi(m[1])
	}

	cleaned := strings.TrimSpace(localLeadingBracketTag.ReplaceAllString(base, ""))
	cut := len(cleaned)
	if loc := localTitleCutoff.FindStringIndex(cleaned); loc != nil && loc[0] > 0 && loc[0] < cut {
		cut = loc[0]
	}
	if loc := localDashEpisode.FindStringIndex(cleaned); loc != nil && loc[0] > 0 && loc[0] < cut {
		cut = loc[0]
	}
	cleaned = strings.TrimSpace(cleaned[:cut])
	cleaned = strings.TrimSpace(localTrailingTags.ReplaceAllString(cleaned, ""))
	cleaned = strings.NewReplacer(".", " ", "_", " ").Replace(cleaned)
	cleaned = strings.TrimRight(cleaned, " -–—")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		cleaned = strings.Join(strings.Fields(strings.NewReplacer(".", " ", "_", " ").Replace(base)), " ")
	}
	return cleaned, year, episode
}

var mediaDanmakuSeasonPattern = regexp.MustCompile(`(?i)第\s*0*([0-9]+)\s*季|(?:^|[^a-z0-9])s(?:eason[\s._-]*)?0*([0-9]+)(?:e[0-9]+)?(?:[^a-z0-9]|$)`)

func mediaDanmakuSeason(name string) int {
	if parts := mediaDanmakuSeasonPattern.FindStringSubmatch(danmaku.NormalizeSeasonTitle(name)); len(parts) == 3 {
		season, _ := strconv.Atoi(parts[1] + parts[2])
		return season
	}
	return 0
}

func danmakuNumber(name string) int {
	if parts := danmakuNamedEpisode.FindStringSubmatch(name); len(parts) == 2 {
		number, _ := strconv.Atoi(parts[1])
		return number
	}
	if parts := danmakuChineseEpisode.FindStringSubmatch(name); len(parts) == 2 {
		if number, ok := danmaku.ParseChineseInt(parts[1]); ok {
			return number
		}
	}
	if parts := danmakuTaggedEpisode.FindStringSubmatch(name); len(parts) == 2 {
		number, _ := strconv.Atoi(parts[1])
		return number
	}
	stripped := strings.TrimSpace(danmakuLeadingTag.ReplaceAllString(name, ""))
	if danmakuLeadingDate.MatchString(stripped) {
		return 0
	}
	if parts := danmakuEpisodeNumber.FindStringSubmatch(stripped); len(parts) == 2 {
		number, _ := strconv.Atoi(parts[1])
		return number
	}
	return 0
}

func danmakuDateKey(name string) string {
	m := danmakuDatePattern.FindStringSubmatch(name)
	if len(m) != 4 {
		return ""
	}
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return ""
	}
	return m[1] + m[2] + m[3]
}

func danmakuPartTag(name string) string {
	stripped := strings.TrimSpace(danmakuLeadingTag.ReplaceAllString(name, ""))
	if m := danmakuPartAfterMarker.FindStringSubmatch(stripped); len(m) == 2 {
		return m[1]
	}
	if m := danmakuPartStandalone.FindStringSubmatch(stripped); len(m) == 2 {
		return m[1]
	}
	return ""
}

func danmakuCutTag(name string) string {
	lower := strings.ToLower(strings.TrimSpace(danmakuLeadingTag.ReplaceAllString(name, "")))
	for _, rule := range []struct {
		tag      string
		keywords []string
	}{
		{"预告", []string{"预告", "片花", "抢先看"}},
		{"纯享", []string{"纯享", "直拍"}},
		{"加更", []string{"加更"}},
		{"会员版", []string{"会员版", "plus"}},
		{"先导", []string{"先导", "超前"}},
		{"花絮", []string{"花絮", "幕后", "未播", "彩蛋", "vlog"}},
		{"特辑", []string{"特辑", "企划", "衍生", "专访", "回顾", "番外", "特别篇"}},
	} {
		for _, kw := range rule.keywords {
			if strings.Contains(lower, kw) {
				return rule.tag
			}
		}
	}
	return ""
}

func filterDanmakuEpisodes(episodes []danmaku.Episode, number int) (filtered []danmaku.Episode, fellBack bool) {
	if number <= 0 || len(episodes) == 0 {
		return episodes, false
	}
	matched := make([]danmaku.Episode, 0, len(episodes))
	hasUnnumberedVariety := false
	for _, candidate := range episodes {
		epNum := danmakuNumber(candidate.Name)
		if epNum == number {
			matched = append(matched, candidate)
		} else if epNum == 0 && (strings.Contains(candidate.Anime, "【综艺】") || danmakuDateKey(candidate.Name) != "") {
			hasUnnumberedVariety = true
		}
	}
	if len(matched) > 0 {
		return matched, false
	}
	if hasUnnumberedVariety {
		return episodes, true
	}
	return nil, false
}

func danmakuTitleKey(name string) string {
	return strings.Join(strings.Fields(titleKey(danmaku.NormalizeSeasonTitle(name))), "")
}

func danmakuExtractYear(raw string) string {
	if m := danmakuYearSuffix.FindStringSubmatch(raw); len(m) == 2 {
		return m[1]
	}
	if m := danmakuYearPattern.FindStringSubmatch(raw); len(m) == 2 {
		return m[1]
	}
	return ""
}

func isFeatureEpisodeName(candidateName, title string) bool {
	stripped := strings.TrimSpace(danmakuLeadingTag.ReplaceAllString(candidateName, ""))
	if stripped == "" {
		return false
	}
	if strings.Contains(stripped, "正片") {
		return true
	}
	base := danmakuTitleKey(danmakuYearSuffix.ReplaceAllString(stripped, ""))
	return base != "" && base == danmakuTitleKey(danmakuYearSuffix.ReplaceAllString(title, ""))
}

// A title and episode must match before automatic loading. When a compatible
// service lists the same edition on multiple platforms, use its first result.
// A manual selection remembers its series ID for subsequent episodes.
func matchDanmakuEpisode(episodes []danmaku.Episode, title, name string, index int, preferred string) (danmaku.Episode, bool) {
	return matchDanmakuEpisodeWithMeta(episodes, title, "", name, index, false, preferred)
}

func matchDanmakuEpisodeWithMeta(episodes []danmaku.Episode, title, detailYear, name string, index int, singleEpisode bool, preferred string) (danmaku.Episode, bool) {
	key := danmakuTitleKey(danmakuYearSuffix.ReplaceAllString(title, ""))
	number := danmakuNumber(name)
	dateKey := danmakuDateKey(name)
	partTag := danmakuPartTag(name)
	cutTag := danmakuCutTag(name)
	type matchedCandidate struct {
		episode danmaku.Episode
		series  string
		year    string
	}
	var matches []matchedCandidate
	for _, episode := range episodes {
		series := danmakuProviderSuffix.ReplaceAllString(episode.Anime, "")
		if preferred != "" {
			if episode.AnimeID != preferred {
				continue
			}
		} else if danmakuTitleKey(danmakuYearSuffix.ReplaceAllString(series, "")) != key {
			continue
		}
		candidateNumber := danmakuNumber(episode.Name)
		candidateDate := danmakuDateKey(episode.Name)
		same := strings.TrimSpace(episode.Name) == strings.TrimSpace(name)
		if number > 0 {
			same = candidateNumber == number
		} else if dateKey != "" {
			same = candidateDate == dateKey
		} else if !same {
			if singleEpisode && (candidateNumber == 1 || isFeatureEpisodeName(episode.Name, title)) {
				same = true
			} else if index >= 0 && candidateNumber > 0 {
				same = candidateNumber == index+1
			}
		}
		if !same {
			continue
		}
		seriesKey := danmakuTitleKey(series)
		duplicatePlatform := false
		if preferred == "" && danmakuProviderSuffix.MatchString(episode.Anime) {
			for _, prev := range matches {
				if prev.series == seriesKey && prev.episode.Anime != episode.Anime && danmakuProviderSuffix.MatchString(prev.episode.Anime) &&
					danmakuCutTag(prev.episode.Name) == danmakuCutTag(episode.Name) &&
					danmakuPartTag(prev.episode.Name) == danmakuPartTag(episode.Name) {
					duplicatePlatform = true
					break
				}
			}
		}
		if duplicatePlatform {
			continue
		}
		matches = append(matches, matchedCandidate{
			episode: episode,
			series:  seriesKey,
			year:    danmakuExtractYear(series),
		})
	}
	if len(matches) == 1 {
		return matches[0].episode, true
	}
	if len(matches) > 1 && preferred == "" && detailYear != "" {
		var narrowed []matchedCandidate
		for _, m := range matches {
			if m.year == detailYear {
				narrowed = append(narrowed, m)
			}
		}
		if len(narrowed) > 0 {
			matches = narrowed
		}
	}
	if len(matches) == 1 {
		return matches[0].episode, true
	}
	// Narrow variety sub-cuts (main episode vs 加更/纯享/花絮) and upper/lower parts
	// when multiple installments share the same episode number or air date.
	if len(matches) > 1 {
		var cutNarrowed []matchedCandidate
		for _, m := range matches {
			if danmakuCutTag(m.episode.Name) == cutTag {
				cutNarrowed = append(cutNarrowed, m)
			}
		}
		if len(cutNarrowed) > 0 {
			matches = cutNarrowed
		}
	}
	if len(matches) == 1 {
		return matches[0].episode, true
	}
	if len(matches) > 1 && partTag != "" {
		var partNarrowed []matchedCandidate
		for _, m := range matches {
			if danmakuPartTag(m.episode.Name) == partTag {
				partNarrowed = append(partNarrowed, m)
			}
		}
		if len(partNarrowed) == 1 {
			return partNarrowed[0].episode, true
		}
	}
	return danmaku.Episode{}, false
}
