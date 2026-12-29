package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo/ui"
)

const privateSearchWorkers = 4

type privateSearchSource struct {
	smbID, mediaID, serverKey, userID string
	baseURL, label                    string
}

type privateSearchTarget struct {
	source  privateSearchSource
	files   []smb.FileRef
	indexed bool
	session mediaserver.Session
}

type privateSearchResult struct {
	source privateSearchSource
	work   smb.Work
	item   mediaserver.Item
}

type privateSearchIssue struct {
	source privateSearchSource
	text   string
}

type privateSearchUI struct {
	term       string
	cancel     context.CancelFunc
	pending    int
	issues     []privateSearchIssue
	showIssues bool
	results    []privateSearchResult
	series     privateSearchResult
	episodes   []mediaserver.Item
	seriesErr  string
}

func (a *app) stopPrivateSearch() {
	s := &a.privateSearch
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.pending = 0
}

func (a *app) privateSearchTargets() []privateSearchTarget {
	var targets []privateSearchTarget
	shares := a.smbServers()
	labels := smbSearchLabels(shares)
	for _, srv := range shares {
		targets = append(targets, privateSearchTarget{
			source:  privateSearchSource{smbID: srv.ID, label: labels[srv.ID]},
			files:   a.smb.indexes[srv.ID], // Index updates replace the slice.
			indexed: a.smb.haveIndex[srv.ID],
		})
	}
	for _, srv := range a.media.servers {
		label := srv.origin()
		if srv.Username != "" {
			label += " · " + srv.Username
		}
		targets = append(targets, privateSearchTarget{
			source: privateSearchSource{
				mediaID: srv.ID, serverKey: srv.historyKey(), userID: srv.UserID, baseURL: srv.BaseURL, label: label,
			},
			session: srv.session(),
		})
	}
	return targets
}

func (a *app) startPrivateSearch(term string) {
	if a.closed {
		return
	}
	s := &a.privateSearch
	term = strings.TrimSpace(term)
	if term == "" {
		return
	}
	a.pendingLibrary = nil
	a.cancelJob(jobPlay)
	s.term = term
	s.results, s.showIssues = nil, false
	a.runPrivateSearch(term, a.privateSearchTargets())
}

func (a *app) retryPrivateSearch() {
	s := &a.privateSearch
	targets := slices.DeleteFunc(a.privateSearchTargets(), func(target privateSearchTarget) bool {
		return !slices.ContainsFunc(s.issues, func(issue privateSearchIssue) bool {
			return target.source.mediaID == issue.source.mediaID && target.source.smbID == issue.source.smbID
		})
	})
	a.runPrivateSearch(s.term, targets)
}

func (a *app) runPrivateSearch(term string, targets []privateSearchTarget) {
	if a.closed || term == "" {
		return
	}
	a.stopPrivateSearch()
	s := &a.privateSearch
	s.pending, s.issues = len(targets), nil
	retained := a.retainPrivateSearchResults()
	if len(targets) == 0 {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	dispatch := a.dispatch
	search := func(target privateSearchTarget) {
		publish := func(results []privateSearchResult, issue string, done bool) {
			if ctx.Err() != nil {
				return
			}
			apply := func() {
				if ctx.Err() != nil || a.closed {
					return
				}
				if target.source.current(a) {
					// Keep a keyboard selection on its site card as private results arrive.
					previous := len(s.results)
					for _, result := range results {
						if at, ok := retained[result.key()]; ok {
							s.results[at] = result
							continue
						}
						s.results = append(s.results, result)
					}
					if a.inStack(routeSearch) && a.library.search.selected >= previous {
						a.library.search.selected += len(s.results) - previous
					}
					if issue != "" {
						s.issues = append(s.issues, privateSearchIssue{source: target.source, text: target.source.label + "：" + issue})
					}
				}
				if done {
					s.pending--
					if s.pending == 0 {
						a.stopPrivateSearch()
					}
				}
			}
			if dispatch == nil {
				apply()
			} else {
				dispatch(apply)
			}
		}
		issue := target.search(ctx, term, func(results []privateSearchResult) {
			publish(results, "", false)
		})
		publish(nil, issue, true)
	}
	if dispatch == nil {
		for _, target := range targets {
			search(target)
		}
		return
	}
	queue := make(chan privateSearchTarget, len(targets))
	for _, target := range targets {
		queue <- target
	}
	close(queue)
	for range min(len(targets), privateSearchWorkers) {
		go func() {
			for target := range queue {
				if ctx.Err() != nil {
					return
				}
				search(target)
			}
		}()
	}
}

// A retry can replay successful pages. Keep those cards only while their
// original share or media account is still current.
func (a *app) retainPrivateSearchResults() map[[4]string]int {
	s := &a.privateSearch
	if len(s.results) == 0 {
		return nil
	}
	retained := make(map[[4]string]int, len(s.results))
	kept := s.results[:0]
	selected := a.library.search.selected
	for i, result := range s.results {
		if !result.source.current(a) {
			if i == selected {
				a.library.search.selected = -1
			} else if i < selected {
				a.library.search.selected--
			}
			continue
		}
		retained[result.key()] = len(kept)
		kept = append(kept, result)
	}
	clear(s.results[len(kept):])
	s.results = kept
	return retained
}

func (t privateSearchTarget) search(ctx context.Context, term string, publish func([]privateSearchResult)) string {
	if t.source.smbID != "" {
		if !t.indexed {
			return "尚未建立索引，请在共享中刷新"
		}
		works := smb.SearchWorks(smb.Group(t.files), term)
		if len(works) != 0 {
			results := make([]privateSearchResult, 0, len(works))
			for _, work := range works {
				results = append(results, privateSearchResult{source: t.source, work: work})
			}
			publish(results)
		}
		return ""
	}

	// Each server has its own deadline for all of its pages.
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	for start := 0; ; {
		page, err := mediaserver.Search(ctx, t.session, "", term, start, mediaPageSize)
		if err != nil {
			return privateMediaSearchError(err, "搜索失败，请检查服务器连接")
		}
		results := make([]privateSearchResult, 0, len(page.Items))
		for _, item := range page.Items {
			if seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			results = append(results, privateSearchResult{source: t.source, item: item})
		}
		// Stop if a server ignores StartIndex and returns a page we already saw.
		// A fully filtered page can still advance to a later page of matches.
		if len(page.Items) > 0 && len(results) == 0 {
			return ""
		}
		if len(results) != 0 {
			publish(results)
		}
		if page.Next <= start {
			return ""
		}
		start = page.Next
	}
}

func privateMediaSearchError(err error, fallback string) string {
	switch {
	case errors.Is(err, mediaserver.ErrUnauthorized):
		return "登录已失效，请重新登录"
	case errors.Is(err, context.DeadlineExceeded):
		return "服务器响应超时"
	default:
		return fallback
	}
}

func (s privateSearchSource) mediaAccount(a *app) (savedMediaServer, bool) {
	srv, ok := a.mediaServer(s.mediaID)
	return srv, ok && srv.historyKey() == s.serverKey && srv.UserID == s.userID && srv.BaseURL == s.baseURL
}

func (s privateSearchSource) current(a *app) bool {
	if s.smbID != "" {
		_, ok := a.smbServer(s.smbID)
		return ok
	}
	_, ok := s.mediaAccount(a)
	return ok
}

func (r privateSearchResult) title() string {
	if r.source.smbID != "" {
		return r.work.Title
	}
	if r.item.Name != "" {
		return r.item.Name
	}
	return r.item.ID
}

func (r privateSearchResult) origin() string {
	if r.source.smbID != "" {
		return "SMB · " + r.source.label
	}
	return r.source.label
}

func (r privateSearchResult) label() string {
	return r.title() + " · " + r.origin()
}

func (r privateSearchResult) key() [4]string {
	return [4]string{r.source.smbID, r.work.Key, r.source.mediaID, r.item.ID}
}

func (a *app) privateSearchCard(c *ui.Context, r privateSearchResult) ui.Element {
	video := mediaItemVideo(r.item, r.source.mediaID)
	if r.source.smbID != "" {
		video = a.smbWorkVideo(r.source.smbID, r.work)
	}
	return a.videoCard(c, video, r.origin(), false).Label(r.label()).Tooltip(r.label()).Role(ui.RoleButton)
}

func (a *app) openPrivateSearchResult(r privateSearchResult) {
	if r.source.smbID != "" {
		srv, ok := a.smbServer(r.source.smbID)
		if !ok {
			a.status = "这个 SMB 共享已移除"
			return
		}
		if r.work.Kind == smb.KindSeries {
			a.cancelJob(jobPlay)
			a.privateSearch.series = r
			a.push(routePrivateSeries)
			return
		}
		work := r.work
		a.playSMBFile(srv, work.Path, work.Title, "正片", work.Name, a.smbPoster(srv.ID, work.Key), a.smbResumeAt(srv.ID, work.Path))
		return
	}
	srv, ok := r.source.mediaAccount(a)
	if !ok {
		a.status = "这台服务器或账号已变更，请重新搜索"
		return
	}
	if r.item.Type == "Series" {
		a.cancelJob(jobPlay)
		a.privateSearch.series = r
		a.push(routePrivateSeries)
		a.loadPrivateSeries()
		return
	}
	a.playMediaItem(srv, r.item)
}

func (a *app) loadPrivateSeries() {
	s := &a.privateSearch
	r := s.series
	srv, ok := r.source.mediaAccount(a)
	if !ok {
		s.seriesErr = "这台服务器或账号已变更，请重新搜索"
		return
	}
	s.episodes, s.seriesErr = nil, ""
	a.run(jobPrivateSeries, "", func(ctx context.Context) (jobResult, error) {
		episodes, err := mediaserver.SeriesEpisodes(ctx, srv.session(), r.item.ID)
		return jobResult{apply: func() { s.episodes = episodes }}, err
	}, func(err error) {
		s.seriesErr = privateMediaSearchError(err, "读取分集失败，请检查服务器连接")
	})
}

func (a *app) privateSearchProgress(c *ui.Context, showPending bool) {
	s, p := &a.privateSearch, paletteFor(c)
	if showPending && s.pending > 0 {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			loadingIndicator(c, 14, p.textMuted)
			ui.Text(c, "正在搜索私人库…").FontSize(12.5).TextColor(p.textMuted)
		})
	}
	if len(s.issues) == 0 {
		return
	}
	ui.Row(c).FillWidth().Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
		ui.Text(c, fmt.Sprintf("%d 个私人库未能完整搜索", len(s.issues))).FontSize(12.5).TextColor(p.textMuted)
		if !a.library.search.stopped && glassButton(c, "重试私人库").Disabled(s.pending > 0).Clicked() {
			a.retryPrivateSearch()
		}
		label, description := "查看详情", "查看私人库错误详情"
		if s.showIssues {
			label, description = "收起详情", "收起私人库错误详情"
		}
		if ghostButton(c, label).Label(description).Clicked() {
			s.showIssues = !s.showIssues
		}
	})
	if s.showIssues && len(s.issues) != 0 {
		ui.Scroll(c.Key("private-search-issues")).FillWidth().Height(float32(min(3, len(s.issues)) * 23)).
			ScrollbarStyle(appScrollbar).Children(func() {
			for i, issue := range s.issues {
				ui.Text(c.Key(i), issue.text).Height(23).FontSize(12.5).TextColor(p.textMuted).SingleLine().Tooltip(issue.text)
			}
		})
	}
}

func (a *app) privateSeriesView(c *ui.Context) {
	s, p := &a.privateSearch, paletteFor(c)
	r := s.series
	ui.Column(c).Fill().Gap(12).Children(func() {
		ui.Text(c, r.source.label).FontSize(12.5).TextColor(p.textMuted).SingleLine()
		if r.source.smbID != "" {
			srv, ok := a.smbServer(r.source.smbID)
			if !ok {
				emptyState(c, "这个 SMB 共享已移除", "返回后可以重新搜索。")
				return
			}
			a.smbEpisodeList(c, srv, r.work)
			return
		}
		srv, ok := r.source.mediaAccount(a)
		if !ok {
			emptyState(c, "这台服务器或账号已变更", "返回后可以重新搜索。")
			return
		}
		if a.running(jobPrivateSeries) {
			ui.Text(c, "正在读取分集…").FontSize(12.5).TextColor(p.textMuted)
			return
		}
		if s.seriesErr != "" {
			emptyStateWithAction(c, "没有读到分集", s.seriesErr, "重试", a.loadPrivateSeries)
			return
		}
		if len(s.episodes) == 0 {
			emptyState(c, "没有可播放的分集", "")
			return
		}
		ui.Scroll(c.Key("private-series-episodes")).FillWidth().Grow(1).MinHeight(0).Gap(8).
			Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Children(func() {
			for _, item := range s.episodes {
				name, episode := mediaHistoryTitle(item)
				if item.SeriesName == "" {
					name = r.title()
				}
				if glassButton(c.Key(item.ID), episode).FillWidth().Label("播放 " + episode).Clicked() {
					a.playMediaServerItem(srv, item.ID, name, episode, stampMediaPosterURL(item.ImageURL, srv.ID), srv.origin(), 0)
				}
			}
		})
	})
}
