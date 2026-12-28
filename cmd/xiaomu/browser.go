package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

// browser holds the import dialog, the toolbar's search text and the one
// site opened from the sources page.
type browser struct {
	configURL, assets, query string
	importOpen               bool
	importWasOpen            bool
	importAdvanced           bool
	importBackup                        bool
	importURL, importAssets, importName string
	importErr                string
	importJobGen             uint64

	site          library.Entry
	session       source.Session
	categories    []catalog.Category
	category      string
	page          int
	results       catalog.Page
	siteErr       string
	skeletonSince time.Time
	selected      int
	grid          ui.GridState
}

// jobSlot names a kind of foreground work. A new job replaces the one in its
// slot; jobs in different slots run side by side, so loading a configuration
// never blocks browsing or playback.
type jobSlot int

const (
	jobConfig            jobSlot = iota // importing or refreshing a configuration
	jobLive                             // importing a live list or reading its channels
	jobSite                             // browsing one site
	jobTitle                            // reading a title from one of its sources
	jobPlay                             // resolving an episode into media
	jobDanmaku                          // searching or loading this episode's comments
	jobSubtitle                         // searching or downloading online external subtitles
	jobEPG                              // loading IPTV EPG program guides
	jobPan                              // verifying cloud-drive credentials or cleaning temp files
	jobLocalPoster                      // finding artwork for the local video just opened
	jobLocalPosterRead                  // reading visible artwork from the local cache
	jobResumeFile                       // checking the home shortcut's local file
	jobLocalPosterSearch                // searching or saving a manual artwork match
	jobSourceProfile                    // enabling a saved source in source management
	jobMediaEpisodes                    // listing a private media series while its video plays
	jobSMB                              // listing one SMB share
	jobPrivateSeries                    // loading episodes for a private search result
	jobMediaBrowse                      // listing folders or videos on a private media server
	jobMediaConnect                     // validating a connection from the add-server dialog
	jobWebDAV                           // listing WebDAV directories
	jobWebDAVScan                       // scanning a WebDAV server for videos
	jobOpenList                         // browsing or searching an OpenList server
	jobShareCard                        // rendering a shareable poster card in the detail dialog
	jobLiveFrame                        // sample decoded webpage live video in memory
	jobSlots
)

type job struct {
	cancel context.CancelFunc
	gen    uint64
	label  string
}

// A job returns an update to apply on the UI thread and optional cleanup for
// a result that arrives after the job was replaced, canceled or failed.
type jobResult struct {
	apply   func()
	discard func()
}

func (a *app) running(slot jobSlot) bool {
	a.jobsMu.Lock()
	defer a.jobsMu.Unlock()
	return a.jobs[slot].cancel != nil
}

func (a *app) busy() bool {
	a.jobsMu.Lock()
	defer a.jobsMu.Unlock()
	for i := range a.jobs {
		switch jobSlot(i) {
		case jobMediaEpisodes, jobSMB, jobPrivateSeries, jobLocalPoster, jobLocalPosterRead, jobResumeFile, jobLocalPosterSearch, jobWebDAV, jobWebDAVScan, jobOpenList, jobShareCard, jobLiveFrame:
			continue
		}
		if a.jobs[i].cancel != nil {
			return true
		}
	}
	return false
}

// cancelJob abandons the slot's job; its result is discarded when it returns.
func (a *app) cancelJob(slot jobSlot) {
	a.jobsMu.Lock()
	j := &a.jobs[slot]
	label := j.label
	if j.cancel != nil {
		j.cancel()
		j.cancel = nil
	}
	j.label = ""
	j.gen++
	a.jobsMu.Unlock()
	if label != "" && a.status == label+"…" {
		a.status = ""
	}
}

func (a *app) jobGen(slot jobSlot) uint64 {
	a.jobsMu.Lock()
	defer a.jobsMu.Unlock()
	return a.jobs[slot].gen
}

func (a *app) cancelJobIfGen(slot jobSlot, gen uint64) {
	if gen == 0 {
		return
	}
	a.jobsMu.Lock()
	j := &a.jobs[slot]
	if j.gen != gen {
		a.jobsMu.Unlock()
		return
	}
	label := j.label
	if j.cancel != nil {
		j.cancel()
		j.cancel = nil
	}
	j.label = ""
	j.gen++
	a.jobsMu.Unlock()
	if label != "" && a.status == label+"…" {
		a.status = ""
	}
}

func (a *app) cancelJobs() {
	a.pendingLibrary = nil
	if a.running(jobPlay) {
		a.stopRouteWalk()
	}
	for slot := range a.jobs {
		a.cancelJob(jobSlot(slot))
	}
	a.setNotice("已取消，可以重试或选择其他站点")
}

// run starts work in slot, replacing the job already there. fail, when not
// nil, receives the error on the UI thread instead of the status line, for
// pages that show it in place.
func (a *app) run(slot jobSlot, label string, work func(context.Context) (jobResult, error), fail func(error)) {
	a.runUntil(slot, label, time.Time{}, work, fail)
}

// runUntil also observes an optional deadline shared with later jobs.
func (a *app) runUntil(slot jobSlot, label string, deadline time.Time, work func(context.Context) (jobResult, error), fail func(error)) {
	if a.closed {
		return
	}
	// Replacing the old job and recording the new one happen under one
	// lock, so a cancel landing at the same moment cannot leave the
	// slot with the new job's cancel and the old job's generation.
	a.jobsMu.Lock()
	j := &a.jobs[slot]
	if j.cancel != nil {
		j.cancel()
		j.cancel = nil
	}
	j.gen++
	now := time.Now()
	expired := !deadline.IsZero() && !now.Before(deadline)
	if limit := now.Add(jobTimeout(slot)); deadline.IsZero() || deadline.After(limit) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	j.cancel = cancel
	j.label = label
	gen := j.gen
	a.jobsMu.Unlock()
	if label != "" && !a.hasActiveUndo() {
		a.status = label + "…"
	}
	dispatch := a.dispatch
	execute := func() {
		var result jobResult
		var err error
		if expired {
			err = context.DeadlineExceeded
		} else {
			result, err = work(ctx)
		}
		finish := func() {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			cancel()
			// Only the generation check needs the lock: the apply
			// and fail callbacks below can start other jobs, so
			// they must run without it.
			a.jobsMu.Lock()
			current := j.gen == gen
			if current {
				j.cancel = nil
				j.label = ""
			}
			a.jobsMu.Unlock()
			if current && !a.closed && label != "" && a.status == label+"…" {
				a.status = ""
			}
			if !current || a.closed || err != nil {
				if result.discard != nil {
					result.discard()
				}
				if current && !a.closed {
					if fail != nil {
						fail(err)
					} else {
						a.status = jobError(label, err)
					}
				}
				return
			}
			if result.apply != nil {
				result.apply()
			}
		}
		if dispatch == nil {
			finish()
		} else {
			dispatch(finish)
		}
	}
	if dispatch == nil {
		execute()
	} else {
		go execute()
	}
}

func jobTimeout(slot jobSlot) time.Duration {
	switch slot {
	case jobDanmaku:
		return 90 * time.Second
	case jobWebDAVScan:
		return 10 * time.Minute
	default:
		return 30 * time.Second
	}
}

func jobError(label string, err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "已取消，可以重试或选择其他站点"
	case errors.Is(err, context.DeadlineExceeded):
		return "请求超时，请重试或换一个站点"
	}
	return label + "失败：" + err.Error()
}

// closeSession releases a site's runtime. Close waits for a call in flight,
// so it stays off the UI thread.
func (a *app) closeSession(s source.Session) {
	if s == nil {
		return
	}
	if a.dispatch == nil {
		s.Close()
	} else {
		go s.Close()
	}
}

func (a *app) close() {
	a.closed = true
	a.stopPrivateSearch()
	a.cancelSMBPosters("")
	a.cancelLibraryWork()
	a.cancelSourceSpeedTest()
	a.pending, a.pendingLibrary = nil, nil
	a.cancelFollowingRefresh()
	a.stopScan(&a.library.feed)
	a.stopScan(&a.library.search)
	a.stopDiscovery()
	a.stopDoubanCategory()
	a.jobsMu.Lock()
	for i := range a.jobs {
		if cancel := a.jobs[i].cancel; cancel != nil {
			cancel()
		}
	}
	a.jobsMu.Unlock()
	a.flushHistory()
	if err := a.latency.flush(); err != nil {
		a.status = "测速记录保存失败：" + err.Error()
	}
	_ = a.siteHealth.flush()
	a.closeSite()
	a.closeOpenList()
	a.cancelPendingAdRestore()
	a.clearTitle()
	a.closeCurrentPlayer()
	a.syncNowPlaying()
	if a.proxy != nil {
		_ = a.proxy.Close()
		a.proxy = nil
		a.proxySession = ""
	}
	a.closePanLoginWindow()
	a.closeSMBClients()
}

func (a *app) openImportDialog() {
	b := &a.browser
	b.importBackup = false
	b.importURL = b.configURL
	b.importAssets = b.assets
	b.importName = a.profileNameForURL(false, b.configURL)
	b.importErr = ""
	b.importJobGen = 0
	b.importOpen = true
}

func (a *app) profileNameForURL(live bool, raw string) string {
	if raw == "" {
		return ""
	}
	list := a.sourceProfiles.VODProfiles
	if live {
		list = a.sourceProfiles.LiveProfiles
	}
	for _, p := range list {
		if p.URL == raw {
			return p.Name
		}
	}
	return ""
}

func (a *app) loadConfig(raw string) {
	a.readConfigMode(raw, false, false, false, "")
}

func (a *app) loadConfigFromDialog(raw, assets string) {
	name := strings.TrimSpace(a.browser.importName)
	if a.browser.importBackup {
		if err := a.saveSourceProfile(false, sourceProfile{Name: name, URL: raw, Assets: strings.TrimSpace(assets)}); err != nil {
			a.browser.importErr = err.Error()
			return
		}
		a.browser.importOpen = false
		a.setNotice("已保存备用影视配置")
		return
	}
	a.readConfigMode(raw, false, false, true, assets)
}

func (a *app) refreshConfig(raw string) {
	a.readConfigMode(raw, false, true, false, "")
}

func (a *app) readConfig(raw string, restoring bool) {
	a.readConfigMode(raw, restoring, false, false, "")
}

func (a *app) readConfigMode(raw string, restoring, refreshing, fromDialog bool, draftAssets string) {
	raw = cleanUserURL(raw)
	if raw == "" {
		msg := "请先粘贴配置地址"
		if a.browser.importOpen {
			a.browser.importErr = msg
		} else {
			a.setNotice(msg)
		}
		return
	}
	if fromDialog {
		a.browser.importErr = ""
	}
	a.run(jobConfig, "加载配置", func(ctx context.Context) (jobResult, error) {
		doc, err := config.Read(ctx, raw, nil)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if fromDialog {
				a.browser.importJobGen = 0
			}
			a.applyConfigFull(raw, doc, restoring, refreshing, fromDialog, draftAssets)
			a.finishLibraryEvent()
		}}, nil
	}, func(err error) {
		a.pendingLibrary = nil
		if fromDialog {
			a.browser.importJobGen = 0
		}
		msg := jobError("加载配置", err)
		if fromDialog && a.browser.importOpen {
			a.browser.importErr = msg
		} else if refreshing {
			a.setBackgroundError(msg)
		} else {
			a.status = msg
		}
	})
	if fromDialog {
		a.browser.importJobGen = a.jobGen(jobConfig)
	}
}

func (a *app) applyConfigFull(raw string, doc *config.Config, restoring, refreshing, fromDialog bool, draftAssets string) {
	b := &a.browser
	keepRoute := restoring || refreshing
	if len(doc.Sites) == 0 && len(doc.Lines) == 0 {
		if len(doc.Lives) == 0 {
			msg := "这个地址里没有影视站点，也没有直播频道"
			if fromDialog && b.importOpen {
				b.importErr = msg
			} else if refreshing {
				a.setBackgroundError(msg)
			} else {
				a.status = msg
			}
			return
		}
		if !keepRoute {
			b.importOpen = false
			b.importErr = ""
		}
		// A plain channel list is a live source; the film library and its script directory stay untouched.
		if !restoring || a.live.url == "" {
			switchToLive := !refreshing && (!restoring || a.route() == routeHome && !b.importOpen)
			a.applyLiveImport(raw, doc.Lives, switchToLive)
		}
		return
	}
	if !keepRoute {
		b.importOpen = false
		b.importErr = ""
	}
	if fromDialog {
		b.assets = draftAssets
	}
	if !restoring {
		a.clearSiteHealth()
	}
	a.applyLibraryConfigMode(raw, doc, nil, nil, nil, keepRoute)
	if !restoring {
		if refreshing {
			a.setNotice("影视配置已刷新")
		}
	}
	if a.persist {
		savedName := ""
		if fromDialog {
			savedName = b.importName
		}
		if err := a.saveImportedSourceWithName(raw, savedName); err != nil {
			msg := "保存片源地址失败：" + err.Error()
			if refreshing {
				a.setBackgroundError(msg)
			} else {
				a.status = msg
			}
		}
	}
}

func (a *app) applyLibraryConfig(raw string, doc *config.Config, cached map[string]*config.Config, liveChannels map[string][]iptv.Channel, liveEPG map[string]string) {
	a.applyLibraryConfigMode(raw, doc, cached, liveChannels, liveEPG, false)
}

func (a *app) applyLibraryConfigMode(raw string, doc *config.Config, cached map[string]*config.Config, liveChannels map[string][]iptv.Channel, liveEPG map[string]string, keepRoute bool) {
	if !keepRoute {
		a.cancelJob(jobSite)
		a.closeMediaBrowse()
		a.closeSMBBrowse()
		a.closeWebDAVBrowse()
		a.closeOpenList()
		a.cancelJob(jobPrivateSeries)
		a.stopPrivateSearch()
		a.privateSearch = privateSearchUI{}
		a.closeSite()
		a.clearTitle()
		a.nav = nil
	} else {
		// Background refresh must not dismantle an active playback session,
		// open title detail, or site browsing screen that the user entered
		// while the refresh request was still in flight.
		if !a.inStack(routeSite) {
			a.cancelJob(jobSite)
			a.closeSite()
		}
		if a.player == nil && a.route() != routeDetail && !a.running(jobPlay) && !a.running(jobTitle) {
			a.clearTitle()
		}
	}
	a.browser.configURL = raw
	if a.live.url == "" {
		a.cancelJob(jobLive)
		a.setLiveSources(doc.Lives)
	}
	a.resetLibraryWithCache(doc, cached, liveChannels, liveEPG)
}

// removeConfig forgets the imported configuration. Play history stays, shown
// as unavailable until its source is imported again.
func (a *app) removeConfig() {
	a.pendingLibrary = nil
	a.cancelJob(jobConfig)
	a.cancelJob(jobSite)
	a.closeSite()
	a.clearTitle()
	a.clearSiteHealth()
	a.resetLibrary(nil)
	a.browser.configURL = ""
	if a.live.url == "" {
		a.cancelJob(jobLive)
		a.setLiveSources(nil)
	}
	a.setNotice("已移除片源")
	if a.persist {
		if err := a.saveImportedSource(""); err != nil {
			a.status = "移除片源失败：" + err.Error()
		}
	}
}

func (a *app) openSite(entry library.Entry) {
	if entry.Site.Kind.Unsupported() {
		a.status = unsupported(entry.Site.Kind)
		return
	}
	a.closeSite()
	b := &a.browser
	b.site = entry
	a.push(routeSite)
	assets := strings.TrimSpace(b.assets)
	a.run(jobSite, "打开站点", func(ctx context.Context) (jobResult, error) {
		session, categories, err := source.Open(ctx, entry.Site, assets)
		if err != nil {
			return jobResult{}, err
		}
		var first catalog.Page
		var firstErr error
		if len(categories) > 0 {
			first, firstErr = session.Category(ctx, string(categories[0].ID), 1)
		}
		return jobResult{discard: session.Close, apply: func() {
			a.markSiteHealthy(entry.Key())
			b.session, b.categories = session, categories
			b.results = first
			if len(categories) > 0 {
				b.category = string(categories[0].ID)
				if firstErr == nil {
					b.page = 1
				} else {
					b.siteErr = firstErr.Error()
				}
			}
			if firstErr != nil {
				a.status = "站点已打开，读取首个分类失败：" + firstErr.Error()
			}
		}}, nil
	}, func(err error) {
		a.markSiteFailedWithReason(entry.Key(), siteHealthReasonOpen)
		msg := jobError("打开站点", err)
		b.siteErr = msg
		a.status = msg
	})
}

// closeSite releases the site opened from the sources page.
func (a *app) closeSite() {
	b := &a.browser
	a.closeSession(b.session)
	b.session, b.categories, b.site = nil, nil, library.Entry{}
	b.category, b.page, b.results, b.selected = "", 0, catalog.Page{}, -1
	b.siteErr = ""
	b.skeletonSince = time.Time{}
}

func (a *app) loadPage(category string, page int) {
	b := &a.browser
	session := b.session
	if session == nil {
		return
	}
	b.siteErr = ""
	b.skeletonSince = time.Time{}
	if category != b.category {
		b.category, b.page, b.results, b.selected = category, 0, catalog.Page{}, -1
	}
	a.run(jobSite, "读取影片", func(ctx context.Context) (jobResult, error) {
		result, err := session.Category(ctx, category, page)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			b.category, b.page, b.results, b.selected = category, page, result, -1
			b.skeletonSince = time.Time{}
			if len(result.Videos) == 0 {
				a.setNotice(fmt.Sprintf("第 %d 页 · 0 部影片，可换分类或换站点", page))
			}
		}}, nil
	}, func(err error) {
		msg := jobError("读取影片", err)
		if b.page == 0 {
			b.siteErr = msg
		}
		a.status = msg
	})
}

func unsupported(kind config.Kind) string {
	if kind == config.KindCSP {
		return "该站点依赖安卓专属插件，桌面端暂不支持"
	}
	return fmt.Sprintf("当前版本暂不支持 %s 站点，请选择其他站点", kind)
}

// underlineTab renders a clean Apple TV style borderless text tab with a
// spring-gliding coral underline shared across tabs in the same group.
func underlineTab(c *ui.Context, group, key, label string, selected bool) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key(key)).Padding(4, 2, 0, 2).Cursor(ui.CursorPointer).Label(label)
	fgTarget := p.textMuted
	if selected || btn.Hovered() {
		fgTarget = p.text
	}
	fg := btn.AnimateColor("utab-fg", fgTarget, animColor)
	btn.Children(func() {
		ui.Column(c).Gap(6).AlignItems(ui.Center).PassThrough().Children(func() {
			t := ui.Text(c, label).FontSize(13).TextColor(fg).SingleLine().PassThrough()
			if selected {
				t.Bold()
			}
			ui.Box(c).FillWidth().Height(2.5).PassThrough().Children(func() {
				if selected {
					ui.Box(c.Key("utab-bar-" + group + "-" + key)).Fill().Radius(1.5).Background(p.accent).
						Transition(transMatchIndicator(tabUnderlineMatch{group: group}, false)).PassThrough()
				}
			})
		})
	})
	return applyPressPose(btn)
}

// specMicroBadge renders a crisp player-HUD-style 5px hairline metadata badge (e.g. 网盘).
func specMicroBadge(c *ui.Context, label string, accent bool) {
	p := paletteFor(c)
	bg := ui.RGBA(255, 255, 255, 0.05)
	border := ui.RGBA(255, 255, 255, 0.22)
	fg := ui.RGBA(236, 240, 248, 0.90)
	if accent {
		bg = p.accentSoft
		border = p.accentBorder
		fg = p.accentLightText
	}
	ui.Text(c, label).Padding(2, 6).Radius(5).FontSize(10.5).Bold().
		Background(bg).Border(1, border).TextColor(fg).SingleLine().PassThrough()
}

type sourceChipState int

const (
	sourceChipNormal sourceChipState = iota
	sourceChipSelected
	sourceChipFailed
	sourceChipSelectedFailed
)

// latencyTier classifies a measured source latency into visual tiers:
// 1 = fast (<300ms), 2 = medium (<1200ms), 3 = slow (>=1200ms).
func latencyTier(d int64) int {
	switch {
	case d <= 0:
		return 0
	case d < 300:
		return 1
	case d < 1200:
		return 2
	default:
		return 3
	}
}

// sourceStatusChip renders the unified player-matched source latency chip shared
// by the Detail page source strip and the Sources S2 site browser.
func sourceStatusChip(c *ui.Context, key, name string, isPan bool, latencyText string, tier int, state sourceChipState) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key(key)).Height(32).Padding(0, 10).Gap(6).Radius(9).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(name)
	bg := p.controlBg
	border := p.border
	dot := p.success
	nameColor := p.text
	boldName := false
	switch state {
	case sourceChipSelected:
		bg = p.accentSoft
		border = p.accentBorder
		dot = p.accent
		nameColor = p.text
		boldName = true
	case sourceChipFailed:
		bg = p.dangerSoft
		border = p.dangerBorder
		dot = p.danger
		nameColor = p.dangerLightText
	case sourceChipSelectedFailed:
		bg = p.dangerSoft
		border = p.danger
		dot = p.danger
		nameColor = p.dangerLightText
		boldName = true
	default:
		if btn.Hovered() {
			bg = p.controlHover
			border = p.borderControl
		}
	}
	animName := animateButtonChrome(btn, "src-chip", bg, border, nameColor)
	animDot := btn.AnimateColor("src-chip-dot", dot, animColor)
	btn.Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(animDot).PassThrough()
		nt := ui.Text(c, name).FontSize(12).TextColor(animName).SingleLine().PassThrough()
		if boldName {
			nt.Bold()
		}
		if isPan {
			ui.Text(c, "网盘").FontSize(9.5).Bold().TextColor(p.accentLightText).SingleLine().PassThrough()
		}
		if latencyText != "" {
			lc := p.textMuted
			switch {
			case state == sourceChipFailed || state == sourceChipSelectedFailed:
				lc = p.dangerLightText
			case tier == 1:
				lc = p.successText
			case tier == 3:
				lc = p.warning
			}
			ui.Text(c, latencyText).FontSize(11).FontFeatures("tnum").
				TextColor(btn.AnimateColor("src-chip-lat", lc, animColor)).
				SingleLine().ContentTransition(ctNumeric).PassThrough()
		}
	})
	return applyPressPose(btn)
}

// siteView browses the categories of one site.
func (a *app) siteView(c *ui.Context) {
	b := &a.browser
	p := paletteFor(c)
	ui.Column(c).Fill().Gap(12).Children(func() {
		if len(b.categories) > 0 {
			ui.ScrollHorizontal(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(18).Scrollbars(false).Children(func() {
				for i, category := range b.categories {
					if underlineTab(c, "site-cat", fmt.Sprintf("category-%d", i), category.Name, b.category == string(category.ID)).Clicked() {
						a.loadPage(string(category.ID), 1)
					}
				}
			})
		} else if a.running(jobSite) {
			horizontalTabsSkeleton(c, "site-cat-skel", []float32{42, 54, 48, 60, 48})
		}
		loading := a.running(jobSite)
		ui.Row(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(10).AlignItems(ui.Center).Children(func() {
			state := "选择分类，浏览这个站点的影片。"
			switch {
			case loading && b.session == nil:
				state = "正在打开站点…"
			case loading:
				state = "正在读取…"
			case b.page > 0:
				state = fmt.Sprintf("第 %d 页", b.page)
			}
			ui.Text(c, state).FontSize(12.5).FontFeatures("tnum").TextColor(p.textMuted).Grow(1).ContentTransition(ctNumeric)
			if b.page > 0 {
				if glassButton(c, "上一页").Padding(5, 12).Disabled(b.page <= 1 || loading).Clicked() {
					a.loadPage(b.category, b.page-1)
				}
				if glassButton(c, "下一页").Padding(5, 12).Disabled(!b.results.HasNext || loading).Clicked() {
					a.loadPage(b.category, b.page+1)
				}
			}
		})
		loading = a.running(jobSite)
		if len(b.results.Videos) == 0 {
			if loading {
				if b.session == nil {
					posterGridSkeleton(c, "site-skeleton", "正在读取站点影片…", false)
				} else if skeletonReady(c, &b.skeletonSince, true, skeletonShowDelay) {
					posterGridSkeleton(c, "site-skeleton", "正在读取影片…", false)
				} else {
					ui.Box(c.Key("site-wait")).Grow(1).FillWidth().Label("正在读取影片…").PassThrough()
				}
				return
			}
			b.skeletonSince = time.Time{}
			retry := func() {
				if b.session == nil {
					a.openSite(b.site)
					return
				}
				a.loadPage(b.category, 1)
			}
			switch {
			case b.siteErr != "":
				emptyStateWithAction(c, "站点暂时无法读取", b.siteErr, "重试", retry)
			case b.session == nil:
				emptyStateWithAction(c, "未打开站点", "可重试打开这个站点，或返回片源选择其他站点。", "重试", retry)
			case b.page == 0 && len(b.categories) > 0:
				emptyStateWithAction(c, "影片尚未加载", "可重试读取当前分类，或选择其他分类。", "重试", retry)
			default:
				emptyState(c, "这里还没有影片", "可以选择其他分类，或回到片源换一个站点。")
			}
			return
		}
		b.skeletonSince = time.Time{}
		b.grid.Selected = &b.selected
		b.grid.Label = func(i int) string { return videoTitle(b.results.Videos[i]) }
		b.grid.Key = func(i int) any { return string(b.results.Videos[i].ID) }
		grid := ui.GridView(c, &b.grid, len(b.results.Videos), 152, 252, func(i int) {
			card := a.videoCard(c, b.results.Videos[i], "", false)
			if card.Clicked() {
				video := b.results.Videos[i]
				a.openTitle(videoTitle(video), video.Pic, []library.Item{{Entry: b.site, Video: video}})
			}
		}).Gap(14).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Grow(1).FillWidth()
		// Arrows move the choice without opening it; a click or Enter opens it.
		if grid.Submitted() && b.selected >= 0 && b.selected < len(b.results.Videos) {
			video := b.results.Videos[b.selected]
			b.selected = -1
			a.openTitle(videoTitle(video), video.Pic, []library.Item{{Entry: b.site, Video: video}})
		}
	})
}

func emptyState(c *ui.Context, title, hint string) {
	p := paletteFor(c)
	ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Children(func() {
		ui.Text(c, title).FontSize(22).Bold()
		ui.Text(c, hint).TextColor(p.textMuted)
	})
}

func emptyStateWithAction(c *ui.Context, title, hint, actionLabel string, onAction func()) {
	p := paletteFor(c)
	ui.Column(c).Grow(1).FillWidth().Center().Gap(12).Children(func() {
		ui.Text(c, title).FontSize(22).Bold()
		ui.Text(c, hint).TextColor(p.textMuted)
		if actionLabel != "" && onAction != nil && primaryButton(c, actionLabel).Clicked() {
			onAction()
		}
	})
}

// welcomeView is the home page before any source was imported.
func (a *app) welcomeView(c *ui.Context) {
	p := paletteFor(c)
	winW, winH := c.Size()
	compact := winW < sidebarCompactAt || winH < 540
	padding, gap, titleSize := float32(23), float32(12), float32(28)
	if compact {
		padding, gap, titleSize = 15, 8, 23
	}

	zone := ui.Box(c.Key("welcome-drop")).Fill()
	dragging := zone.FileDragOver()
	if files := zone.DroppedFiles(); len(files) > 0 {
		a.handleDroppedFiles(files)
	}
	zone.Children(func() {
		ui.Column(c).Fill().Padding(8, 12).Center().Children(func() {
			box := ui.Column(c).FillWidth().MaxWidth(560).Padding(padding).Gap(gap).Radius(padding)
			applyPane(box, p, p.paneMat)
			box.Children(func() {
				ui.Column(c).Gap(3).FillWidth().Children(func() {
					ui.Text(c, "开始播放").FontSize(titleSize).Bold()
					ui.Text(c, "本地视频、视频链接和媒体服务器都无需导入片源。").FontSize(13).TextColor(p.textMuted)
				})
				ui.Column(c).FillWidth().Gap(5).Children(func() {
					if welcomeAction(c, p, navIconFile, "打开本地视频", "选择文件，或拖入视频", compact, true).Clicked() {
						a.openLocalFileDialog()
					}
					if welcomeAction(c, p, navIconSources, "导入片源", "添加自备的影视配置或 IPTV 列表", compact, false).Clicked() {
						a.openImportDialog()
					}
					if welcomeAction(c, p, navIconLive, "连接 Emby / Jellyfin", "登录你自己的媒体服务器", compact, false).Clicked() {
						a.openAddMediaServer("")
					}
					if welcomeAction(c, p, navIconLink, "打开视频链接", "粘贴视频直链或网盘分享链接", compact, false).Clicked() {
						a.openLinkDialog()
					}
				})
			})
		})
		if dragging {
			ui.Column(c).Absolute().Top(6).Right(6).Bottom(6).Left(6).Center().Gap(10).
				Radius(16).Background(p.dialogScrim).Border(2, p.accentBorder).PassThrough().Children(func() {
				ui.Icon(c, navIconFile).Size(28, 28).TextColor(p.accentLightText).PassThrough()
				ui.Text(c, "松开以打开本地视频").FontSize(22).Bold().TextColor(p.text).PassThrough()
			})
		}
	})
}

func welcomeAction(c *ui.Context, p appPalette, icon *ui.SVG, title, detail string, compact, primary bool) ui.Element {
	height := float32(58)
	if compact {
		height = 49
	}
	btn := ui.ButtonBase(c.Key("welcome-"+title)).FillWidth().MinHeight(height).Padding(5, 10).Gap(10).
		Justify(ui.Start).Radius(10).Cursor(ui.CursorPointer).Label(title).Description(detail).
		FocusRingColor(p.accent).FocusRingOffset(0)
	bg, border, iconBg, iconFg := p.surfaceSubtle, ui.Transparent, p.controlBg, p.textMuted
	if btn.Hovered() {
		bg, border = p.surfaceHover, p.borderControl
	}
	if primary {
		bg, border, iconBg, iconFg = p.accentSoft, p.accentBorder, p.accentBorder, p.accentText
		if btn.Hovered() {
			border = p.accentHover
		}
	}
	btn.Background(btn.AnimateColor("welcome-bg", bg, animColor)).
		Border(1, btn.AnimateColor("welcome-border", border, animColor))
	applyPressPose(btn)
	btn.Children(func() {
		ui.Column(c).Size(32, 32).Shrink(0).Center().Radius(8).Background(iconBg).PassThrough().Children(func() {
			ui.Icon(c, icon).Size(17, 17).TextColor(iconFg).PassThrough()
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).PassThrough().Children(func() {
			ui.Text(c, title).FontSize(15).Bold().TextColor(p.text).PassThrough()
			ui.Text(c, detail).FontSize(12).TextColor(p.textMuted).PassThrough()
		})
		if primary && !compact {
			ui.Text(c, openFileShortcutHint()).FontSize(11).TextColor(p.accentLightText).
				Padding(2, 5).Radius(4).Border(1, p.accentBorder).SingleLine().PassThrough()
		}
		ui.Icon(c, iconChevronRight).Size(15, 15).TextColor(p.textMuted).PassThrough()
	})
	return btn
}

func (a *app) importDialog(c *ui.Context) {
	b := &a.browser
	if b.importOpen && !b.importWasOpen {
		if !b.importBackup && b.importURL == "" && b.configURL != "" {
			b.importURL = b.configURL
		}
		if !b.importBackup && b.importAssets == "" && b.assets != "" {
			b.importAssets = b.assets
		}
		b.importWasOpen = true
	}
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-import", &b.importOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(520).MaxWidth(520).MaxHeight(max(float32(260), winH-32)).Padding(24).Gap(12).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		title := "添加片源"
		hint := "粘贴影视配置或直播频道表地址。小幕会自动识别类型，地址只保存在本机。"
		if a.library.root != nil {
			title = "更换片源"
			hint = "导入成功后启用新配置。原配置保留在片源管理，你的观看历史与追剧都会保留。"
		}
		if b.importBackup {
			title = "添加备用影视配置"
			hint = "保存地址后，可在「片源管理」中手动启用。"
		}
		ui.Text(c, title).FontSize(dialogTitleFontSize).Bold()
		ui.Scroll(c).FillWidth().MaxHeight(max(float32(120), winH-176)).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
			ui.Text(c, hint).TextColor(p.textMuted)
			if ui.TextInput(c, &b.importURL).Label("配置地址").Placeholder("https://example.com/config.json").FillWidth().AutoFocus().Submitted() {
				if !a.running(jobConfig) {
					a.loadConfigFromDialog(b.importURL, b.importAssets)
				}
			}
			if ui.TextInput(c, &b.importName).Label("备注名称（可选）").Placeholder("留空自动从地址提取，方便多源区分").FillWidth().Submitted() {
				if !a.running(jobConfig) {
					a.loadConfigFromDialog(b.importURL, b.importAssets)
				}
			}
			ui.Collapsible(c.Key("import-advanced"), "高级选项", &b.importAdvanced, func() {
				ui.Column(c).FillWidth().Padding(6, 0, 2, 0).Gap(6).Children(func() {
					ui.TextInput(c, &b.importAssets).Label("脚本依赖目录（可选）").Placeholder("仅个别脚本源需要，通常留空即可").FillWidth()
				})
			})
			if b.importErr != "" {
				ui.Text(c.Key("import-err"), b.importErr).FontSize(13).TextColor(p.warning).Transition(transInlineBanner)
			}
		})
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "取消").Clicked() {
				b.importOpen = false
			}
			submitLabel := "导入"
			if b.importBackup {
				submitLabel = "保存备用"
			} else if a.running(jobConfig) {
				submitLabel = "导入中…"
			}
			if primaryButton(c, submitLabel).Disabled(a.running(jobConfig)).Clicked() {
				a.loadConfigFromDialog(b.importURL, b.importAssets)
			}
		})
	})
	if !b.importOpen && b.importWasOpen {
		b.importWasOpen = false
		b.importErr = ""
		if b.importJobGen != 0 {
			a.cancelJobIfGen(jobConfig, b.importJobGen)
			b.importJobGen = 0
		}
	}
}

// videoCard is a poster with its title over it. badge, when set, says where
// the video comes from; a strong badge marks an exact match.
func (a *app) videoCard(c *ui.Context, video catalog.Video, badge string, strong bool) ui.Element {
	return drawVideoCard(
		c,
		ui.Box(c),
		video,
		badge,
		strong,
		a.poster(c, video.Pic),
	)
}

func drawVideoCard(
	c *ui.Context,
	card ui.Element,
	video catalog.Video,
	badge string,
	strong bool,
	poster ui.ImageSource,
) ui.Element {
	p := paletteFor(c)
	card.Fill().Radius(11).Clip().Background(p.cardPlaceholder).Border(1, p.border).Cursor(ui.CursorPointer)
	card.Children(func() {
		applyPosterImage(c, card, poster)
		if badge != "" {
			if strong {
				ui.Text(c, badge).Absolute().Left(7).Top(7).Padding(2, 7).Radius(6).
					FontSize(11).Bold().Background(p.accent).TextColor(p.accentText).SingleLine().PassThrough()
			} else if strings.Contains(badge, "豆瓣 ") {
				score := strings.Replace(badge, "豆瓣 ", "", 1)
				ui.Row(c).Absolute().Left(7).Top(7).Padding(2, 7).Gap(4).Radius(6).AlignItems(ui.Center).
					Label(badge).Background(ui.RGBA(12, 15, 24, 0.86)).Border(1, p.border).PassThrough().Children(func() {
					ui.Icon(c, iconStarFilled).Size(10, 10).TextColor(p.gold).PassThrough()
					ui.Text(c, score).FontSize(11).Bold().TextColor(p.gold).SingleLine().PassThrough()
				})
			} else {
				ui.Text(c, badge).Absolute().Left(7).Top(7).Padding(2, 7).Radius(6).
					FontSize(11).Background(ui.RGBA(12, 15, 24, 0.86)).Border(1, p.border).
					TextColor(p.text).SingleLine().PassThrough()
			}
		}
		ui.Column(c).Absolute().Left(0).Right(0).Bottom(0).Padding(28, 10, 10, 10).Gap(3).
			Gradient(ui.RGBA(10, 12, 20, 0), ui.RGBA(10, 12, 20, 0.93), 180).PassThrough().Children(func() {
			ui.Text(c, videoTitle(video)).FontSize(13).Bold().TextColor(p.text).SingleLine().PassThrough()
			if meta := videoMeta(video.Year, video.Type, video.Remarks); meta != "" {
				ui.Text(c, meta).FontSize(11).TextColor(p.textMuted).SingleLine().PassThrough()
			}
		})
	})
	return applyCardPose(card)
}

func videoTitle(video catalog.Video) string {
	if video.Name != "" {
		return video.Name
	}
	return string(video.ID)
}

func videoMeta(parts ...string) string {
	var shown []string
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			shown = append(shown, part)
		}
	}
	return strings.Join(shown, " · ")
}
