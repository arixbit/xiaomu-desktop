package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const mediaPageSize = 40

// savedMediaServer is one user-added Emby or Jellyfin login. It lives only in
// the app's user-data directory. The password is never stored; the access
// token is.
type savedMediaServer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	BaseURL     string `json:"base_url"`
	Product     string `json:"product"`
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	AccessToken string `json:"access_token"`
	ServerID    string `json:"server_id,omitempty"`
	DeviceID    string `json:"device_id"`
}

// historyKey is the stable identity history entries are filed under: the
// server's own id when known, else its address. Unlike the local record
// id, it survives deleting and re-adding the same server.
func (s savedMediaServer) historyKey() string {
	if id := strings.TrimSpace(s.ServerID); id != "" {
		return id
	}
	return s.BaseURL
}

func (s savedMediaServer) session() mediaserver.Session {
	return mediaserver.Session{
		BaseURL:     s.BaseURL,
		Product:     mediaserver.Product(s.Product),
		ServerName:  s.Name,
		UserID:      s.UserID,
		Username:    s.Username,
		AccessToken: s.AccessToken,
		ServerID:    s.ServerID,
		DeviceID:    s.DeviceID,
	}
}

func (s savedMediaServer) displayName() string {
	if name := strings.TrimSpace(s.Name); name != "" {
		return name
	}
	return "媒体服务器"
}

func (s savedMediaServer) origin() string {
	name := s.displayName()
	switch mediaserver.Product(s.Product) {
	case mediaserver.ProductJellyfin:
		return name + " · Jellyfin"
	case mediaserver.ProductEmby:
		return name + " · Emby"
	default:
		return name
	}
}

func (s savedMediaServer) productLabel() string {
	switch mediaserver.Product(s.Product) {
	case mediaserver.ProductJellyfin:
		return "Jellyfin"
	case mediaserver.ProductEmby:
		return "Emby"
	default:
		return "Emby / Jellyfin"
	}
}

type mediaCrumb struct {
	ID    string
	Title string
	Sort  string
}

type mediaPlaybackState struct {
	serverID string
	item     mediaserver.Item
	episodes []mediaserver.Item
	listErr  string
	list     *ui.ListState
}

type mediaServerUI struct {
	path       string
	servers    []savedMediaServer
	gen        uint64 // bumped whenever servers change; history display caches key on it
	addOpen    bool
	addWasOpen bool
	addURL     string
	addUser    string
	addPass    string
	addShare   string
	addName    string
	addDomain  string
	addKind    string
	addErr     string
	replaceID  string

	activeID      string
	stack         []mediaCrumb
	items         []mediaserver.Item
	next          int
	requested     bool
	err           string
	skeletonSince time.Time
	selected      int
	grid          ui.GridState
	scroll        ui.ScrollState
	layoutItems   int
}

func mediaServersPath() (string, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "media_servers.json"), nil
}

func (a *app) restoreMediaServers() {
	path := a.media.path
	if path == "" {
		var err error
		path, err = mediaServersPath()
		if err != nil {
			return
		}
		a.media.path = path
	}
	servers, err := readMediaServers(path)
	if err != nil {
		a.status = err.Error()
		return
	}
	a.media.servers = servers
	a.syncMediaPosterAuth()
}

func (a *app) commitMediaServers(servers []savedMediaServer) error {
	if a.media.path != "" || a.persist {
		path := a.media.path
		if path == "" {
			var err error
			path, err = mediaServersPath()
			if err != nil {
				return err
			}
		}
		if err := writeMediaServers(path, servers); err != nil {
			return err
		}
		a.media.path = path
	}
	a.media.servers = servers
	a.media.gen++
	a.syncMediaPosterAuth()
	return nil
}

func readMediaServers(path string) ([]savedMediaServer, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Servers []savedMediaServer `json:"servers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("读取媒体服务器失败：%w", err)
	}
	out := make([]savedMediaServer, 0, len(file.Servers))
	for _, s := range file.Servers {
		s.BaseURL = strings.TrimSpace(s.BaseURL)
		s.AccessToken = strings.TrimSpace(s.AccessToken)
		s.UserID = strings.TrimSpace(s.UserID)
		if s.ID == "" || s.BaseURL == "" || s.AccessToken == "" || s.UserID == "" {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func writeMediaServers(path string, servers []savedMediaServer) error {
	data, err := json.MarshalIndent(struct {
		Servers []savedMediaServer `json:"servers"`
	}{Servers: servers}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".media-servers-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (a *app) mediaServer(id string) (savedMediaServer, bool) {
	for _, s := range a.media.servers {
		if s.ID == id {
			return s, true
		}
	}
	return savedMediaServer{}, false
}

// mediaServerByHistoryKey finds the saved server a media history entry
// belongs to, by stable history key, falling back to the local record id
// for entries written before stable keys existed.
func (a *app) mediaServerByHistoryKey(key string) (savedMediaServer, bool) {
	for _, s := range a.media.servers {
		if s.historyKey() == key {
			return s, true
		}
	}
	return a.mediaServer(key)
}

// Two saved logins can share the server's stable key. Match the account too.
func (a *app) mediaServerForHistory(e historyEntry) (savedMediaServer, bool) {
	srv, ok := a.mediaServerByHistoryKey(e.SiteKey)
	if !ok || srv.UserID == e.MediaUser {
		return srv, ok
	}
	for _, srv := range a.media.servers {
		if srv.historyKey() == e.SiteKey && srv.UserID == e.MediaUser {
			return srv, true
		}
	}
	return savedMediaServer{}, false
}

// mediaEntryCurrent reports whether a history entry belongs to a currently
// saved server account. Non-media entries are always current. Media
// entries from another account (or a removed server) stay stored but are
// not displayed.
func (a *app) mediaEntryCurrent(e historyEntry) bool {
	if !e.isMedia() {
		return true
	}
	_, ok := a.mediaServerForHistory(e)
	return ok
}

func (a *app) upsertMediaServer(s savedMediaServer) error {
	if s.ID == "" {
		s.ID = newLocalID()
	}
	for i := range a.media.servers {
		same := a.media.servers[i].ID == s.ID || (a.media.servers[i].BaseURL == s.BaseURL && a.media.servers[i].UserID == s.UserID)
		if !same {
			continue
		}
		s.ID = a.media.servers[i].ID
		if s.DeviceID == "" {
			s.DeviceID = a.media.servers[i].DeviceID
		}
		servers := slices.Clone(a.media.servers)
		servers[i] = s
		return a.commitMediaServers(servers)
	}
	return a.commitMediaServers(append(slices.Clone(a.media.servers), s))
}

func (a *app) removeMediaServer(id string) {
	i := slices.IndexFunc(a.media.servers, func(s savedMediaServer) bool { return s.ID == id })
	if i < 0 {
		return
	}
	removed := a.media.servers[i]
	servers := slices.Delete(slices.Clone(a.media.servers), i, i+1)
	if err := a.commitMediaServers(servers); err != nil {
		a.status = "移除服务器失败：" + err.Error()
		return
	}
	if removed.AccessToken != "" {
		srv := removed
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = mediaserver.Logout(ctx, srv.session())
		}()
	}
	name := removed.Name
	if name == "" {
		name = "媒体服务器"
	}
	a.setNotice("已移除「" + name + "」")
}

func (a *app) openAddMediaServer(id string) {
	a.cancelJob(jobMediaConnect)
	a.media.addErr = ""
	a.media.addPass = ""
	a.media.replaceID = ""
	a.media.addURL = ""
	a.media.addUser = ""
	a.media.addShare = ""
	a.media.addName = ""
	a.media.addDomain = ""
	a.media.addKind = ""
	if srv, ok := a.mediaServer(id); ok {
		a.media.replaceID = srv.ID
		a.media.addURL = srv.BaseURL
		a.media.addUser = srv.Username
	}
	a.media.addOpen = true
}

func (a *app) submitMediaServer() {
	if !a.media.addOpen || a.running(jobMediaConnect) {
		return
	}
	user := strings.TrimSpace(a.media.addUser)
	pass := a.media.addPass
	// Validate for the error message, but pass the address as typed to
	// Connect: it uses a missing scheme to decide whether an http→https
	// redirect may be confirmed before the password is sent, and a
	// pre-normalized http:// address would hide that.
	raw := strings.TrimSpace(a.media.addURL)
	if _, err := mediaserver.NormalizeBaseURL(raw); err != nil {
		a.media.addErr = err.Error()
		return
	}
	if user == "" {
		a.media.addErr = "请填写用户名"
		return
	}
	deviceID := ""
	replaceID := a.media.replaceID
	if prev, ok := a.mediaServer(replaceID); ok {
		deviceID = prev.DeviceID
	}
	a.media.addErr = ""
	a.run(jobMediaConnect, "连接媒体服务器", func(ctx context.Context) (jobResult, error) {
		sess, err := mediaserver.Connect(ctx, raw, user, pass, deviceID)
		if err != nil {
			return jobResult{}, err
		}
		saved := savedMediaServer{
			ID:          replaceID,
			Name:        sess.ServerName,
			BaseURL:     sess.BaseURL,
			Product:     string(sess.Product),
			UserID:      sess.UserID,
			Username:    sess.Username,
			AccessToken: sess.AccessToken,
			ServerID:    sess.ServerID,
			DeviceID:    sess.DeviceID,
		}
		return jobResult{apply: func() {
			if !a.media.addOpen {
				return
			}
			if err := a.upsertMediaServer(saved); err != nil {
				a.media.addErr = "保存媒体服务器失败：" + err.Error()
				return
			}
			if a.route() == routeHome {
				a.switchTab(routeSources)
			}
			a.media.addOpen = false
			a.media.addPass = ""
			a.media.addErr = ""
			a.sourcesTab = 2
			a.setNotice("已连接「" + saved.Name + "」")
		}}, nil
	}, func(err error) {
		a.media.addErr = strings.TrimPrefix(jobError("连接", err), "连接失败：")
		if a.media.addErr == "" {
			a.media.addErr = "连接失败"
		}
	})
}

func (a *app) openMediaServer(id string) {
	srv, ok := a.mediaServer(id)
	if !ok {
		return
	}
	a.media.activeID = id
	a.media.stack = []mediaCrumb{{Title: srv.displayName(), Sort: mediaserver.SortName}}
	if a.route() != routeMedia {
		a.push(routeMedia)
	}
	a.loadMediaBrowse()
}

func (a *app) closeMediaBrowse() {
	a.cancelJob(jobMediaBrowse)
	a.media.activeID = ""
	a.media.stack = nil
	a.media.items = nil
	a.media.next = 0
	a.media.requested = false
	a.media.err = ""
	a.media.skeletonSince = time.Time{}
}

func (a *app) mediaBackTo(index int) bool {
	if index < 0 || index >= len(a.media.stack)-1 {
		return false
	}
	a.media.stack = a.media.stack[:index+1]
	a.clearArmed()
	a.loadMediaBrowse()
	return true
}

func (a *app) loadMediaBrowse() {
	m := &a.media
	m.items, m.next, m.layoutItems, m.selected = nil, 0, 0, -1
	m.skeletonSince = time.Time{}
	m.scroll.Y = 0
	m.grid.ScrollTo(0, ui.Start)
	a.readMediaPage()
}

func (a *app) readMediaPage() {
	m := &a.media
	srv, ok := a.mediaServer(a.media.activeID)
	if !ok || len(m.stack) == 0 {
		a.cancelJob(jobMediaBrowse)
		m.requested, m.err = false, "这台服务器已移除"
		return
	}
	crumb := m.stack[len(m.stack)-1]
	start := m.next
	label := "读取媒体库"
	if start > 0 {
		label = "加载更多"
	}
	m.requested, m.err = true, ""
	a.run(jobMediaBrowse, label, func(ctx context.Context) (jobResult, error) {
		var page mediaserver.Page
		var err error
		if crumb.ID == "" {
			page.Items, err = mediaserver.Libraries(ctx, srv.session())
		} else {
			page, err = mediaserver.Children(ctx, srv.session(), crumb.ID, crumb.Sort, start, mediaPageSize)
		}
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			m.items = append(m.items, page.Items...)
			m.next, m.requested = page.Next, false
		}}, nil
	}, func(err error) {
		m.requested, m.err = false, jobError(label, err)
	})
}

func (a *app) openMediaItem(it mediaserver.Item) {
	if it.Folder {
		sort := mediaserver.SortName
		if it.Type == "Series" || it.Type == "Season" {
			sort = mediaserver.SortIndex
		}
		title := it.Name
		if title == "" {
			title = "文件夹"
		}
		a.media.stack = append(a.media.stack, mediaCrumb{ID: it.ID, Title: title, Sort: sort})
		a.loadMediaBrowse()
		return
	}
	srv, ok := a.mediaServer(a.media.activeID)
	if !ok {
		a.status = "这台服务器已移除"
		return
	}
	a.playMediaItem(srv, it)
}

func (a *app) playMediaItem(srv savedMediaServer, it mediaserver.Item) {
	if !it.Playable {
		return
	}
	name, episode := mediaHistoryTitle(it)
	a.playMediaServerItem(srv, it.ID, name, episode, stampMediaPosterURL(it.ImageURL, srv.ID), srv.origin(), 0)
}

func (a *app) playMediaServerItem(srv savedMediaServer, itemID, name, episode, pic, origin string, at time.Duration) {
	stopAutoNext := func() {
		if a.autoNextPending {
			a.autoNextPending, a.autoNextCanceled = false, true
		}
	}
	a.run(jobPlay, "准备播放", func(ctx context.Context) (jobResult, error) {
		play, err := mediaserver.DirectPlay(ctx, srv.session(), itemID)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			replacing := a.player != nil && a.playingMedia
			previous := a.mediaPlayback
			sameSeries := replacing && previous.serverID == srv.ID && a.playingMediaServer == srv.historyKey() &&
				a.playingMediaUser == srv.UserID && play.Item.Type == "Episode" && play.Item.SeriesID != "" && previous.item.SeriesID == play.Item.SeriesID
			panelOpen, panelTouched := a.panelOpen, a.panelTouched
			if replacing {
				if !a.autoNextPending && a.player.Ready() && a.player.Err() == nil && a.resumeAt == 0 {
					a.history.noted = time.Time{}
					a.recordHistory(a.player, time.Now())
				}
				a.flushHistory()
			}
			if !a.openPlaybackURL(play.URL, play.Headers, replacing) {
				stopAutoNext()
				return
			}
			a.history.noted = time.Time{}
			a.mediaPlayback = mediaPlaybackState{serverID: srv.ID, item: play.Item}
			if sameSeries {
				a.mediaPlayback.episodes, a.mediaPlayback.list = previous.episodes, previous.list
				a.panelOpen, a.panelTouched = panelOpen, panelTouched
			} else {
				a.danmaku.title, a.danmaku.query, a.danmaku.preferredAnime = "", "", ""
			}
			a.playingMedia = true
			a.playingMediaServer = srv.historyKey()
			a.playingMediaUser = srv.UserID
			a.playingMediaItem = itemID
			a.playingMediaName = name
			a.playingMediaEpisode = episode
			a.playingMediaPic = pic
			if a.playingMediaPic == "" {
				a.playingMediaPic = stampMediaPosterURL(play.Item.ImageURL, srv.ID)
			}
			a.playingMediaOrigin = origin
			a.playingName = name
			if episode != "" && episode != "正片" {
				a.playingName = strings.TrimSpace(name + " · " + episode)
			}
			a.resumeAt = at
			a.revealContinueWatchingKey(mediaHistoryKey(srv.historyKey(), srv.UserID, itemID))
			a.syncNowPlaying()
			a.startDanmaku()
			if a.hasMediaSeries() && a.mediaPlayback.episodes == nil {
				a.loadMediaEpisodes()
			}
		}}, nil
	}, func(err error) {
		stopAutoNext()
		a.status = jobError("播放", err)
	})
}

func (a *app) resumeMedia(e historyEntry) {
	srv, ok := a.mediaServerForHistory(e)
	if !ok {
		if _, exists := a.mediaServerByHistoryKey(e.SiteKey); exists {
			a.status = "这条记录是另一个账号的，换回原账号后可继续播放"
		} else {
			a.status = "这台媒体服务器已移除，重新添加后可继续播放"
		}
		return
	}
	var at time.Duration
	if !e.finished() && e.Position > 0 {
		at = time.Duration(e.Position * float64(time.Second))
	}
	a.playMediaServerItem(srv, e.VideoID, e.Name, e.Episode, stampMediaPosterURL(e.Pic, srv.ID), e.Origin, at)
}

func (a *app) hasMediaSeries() bool {
	return a.playingMedia && a.mediaPlayback.item.Type == "Episode" && a.mediaPlayback.item.SeriesID != ""
}

func (a *app) currentMediaEpisodeIndex() int {
	return slices.IndexFunc(a.mediaPlayback.episodes, func(it mediaserver.Item) bool {
		return it.ID == a.playingMediaItem
	})
}

func (a *app) adjacentMediaEpisodeIndex(offset int) (int, bool) {
	if _, ok := a.playingMediaAccount(); !ok {
		return -1, false
	}
	current := a.currentMediaEpisodeIndex()
	next := current + offset
	return next, current >= 0 && next >= 0 && next < len(a.mediaPlayback.episodes)
}

func (a *app) playingMediaAccount() (savedMediaServer, bool) {
	srv, ok := a.mediaServer(a.mediaPlayback.serverID)
	return srv, ok && srv.historyKey() == a.playingMediaServer && srv.UserID == a.playingMediaUser
}

func (a *app) loadMediaEpisodes() {
	if !a.hasMediaSeries() || a.running(jobMediaEpisodes) {
		return
	}
	m := &a.mediaPlayback
	srv, ok := a.playingMediaAccount()
	if !ok {
		m.listErr = "当前服务器账号已变更"
		return
	}
	seriesID := m.item.SeriesID
	m.listErr = ""
	a.run(jobMediaEpisodes, "", func(ctx context.Context) (jobResult, error) {
		episodes, err := mediaserver.SeriesEpisodes(ctx, srv.session(), seriesID)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			m.episodes = episodes
			m.list = &ui.ListState{}
		}}, nil
	}, func(err error) {
		m.listErr = jobError("读取分集", err)
	})
}

func (a *app) playMediaEpisode(index int, automatic bool) {
	episodes := a.mediaPlayback.episodes
	if !a.hasMediaSeries() || index < 0 || index >= len(episodes) || a.running(jobPlay) {
		return
	}
	it := episodes[index]
	if it.ID == a.playingMediaItem {
		return
	}
	srv, ok := a.playingMediaAccount()
	if !ok {
		a.status = "当前服务器账号已变更"
		return
	}
	name, episode := mediaHistoryTitle(it)
	if it.SeriesName == "" {
		name = a.playingMediaName
	}
	if automatic {
		if duration := a.player.Duration().Seconds(); duration > 0 {
			a.noteMediaPlayback(duration, duration, time.Now())
			a.flushHistory()
		}
		a.autoNextPending = true
	}
	a.playMediaServerItem(srv, it.ID, name, episode, stampMediaPosterURL(it.ImageURL, srv.ID), srv.origin(), 0)
}

func (a *app) clearPlayingMedia() {
	a.cancelJob(jobMediaEpisodes)
	a.mediaPlayback = mediaPlaybackState{}
	a.playingMedia = false
	a.playingMediaServer = ""
	a.playingMediaUser = ""
	a.playingMediaItem = ""
	a.playingMediaName = ""
	a.playingMediaEpisode = ""
	a.playingMediaPic = ""
	a.playingMediaOrigin = ""
}

func mediaHistoryTitle(it mediaserver.Item) (name, episode string) {
	if it.Type == "Episode" {
		name = it.SeriesName
		if name == "" {
			name = it.Name
		}
		code := mediaItemRemark(it)
		episode = strings.TrimSpace(strings.TrimSpace(code + " " + it.Name))
		if episode == "" {
			episode = "正片"
		}
		return name, episode
	}
	if it.Name == "" {
		return it.ID, "正片"
	}
	return it.Name, "正片"
}

func mediaItemRemark(it mediaserver.Item) string {
	if it.Type != "Episode" {
		return ""
	}
	if it.ParentIndexNumber > 0 && it.IndexNumber > 0 {
		return fmt.Sprintf("S%02dE%02d", it.ParentIndexNumber, it.IndexNumber)
	}
	if it.IndexNumber > 0 {
		return fmt.Sprintf("第%d集", it.IndexNumber)
	}
	return ""
}

func (a *app) sourcesMediaTab(c *ui.Context) {
	p := paletteFor(c)
	twoCol := a.sourcesUseTwoColumns(c)
	total := a.totalMediaServerCount()

	renderServers := func(fillHeight bool) {
		card := ui.Column(c).FillWidth().Clip()
		if fillHeight {
			card.FillHeight().MinHeight(0)
		}
		applySurface(card, p, 14).Children(func() {
			ui.Row(c).FillWidth().Padding(14, 18).Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "我的服务器").FontSize(15.5).Bold()
					ui.Text(c, "连接你自己的媒体服务器或共享目录").FontSize(12).TextColor(p.textFaint)
				})
				if total > 0 {
					ui.Text(c, fmt.Sprintf("%d 个连接", total)).
						Padding(2, 8).Radius(99).FontSize(11).Bold().FontFeatures("tnum").
						Background(p.surfaceSubtle).Border(1, p.border).TextColor(p.textMuted).SingleLine()
				}
			})
			ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()

			renderBody := func() {
				if total == 0 {
					ui.Column(c).FillWidth().Padding(36, 20).Gap(10).Center().Children(func() {
						ui.Text(c, "还没有服务器").FontSize(15.5).Bold()
						ui.Text(c, "支持 Emby / Jellyfin、SMB 局域网共享、OpenList 与 WebDAV。").
							FontSize(12.5).TextColor(p.textMuted)
						if primaryButton(c, "添加服务器").Label("空态添加服务器").Clicked() {
							a.openAddMediaServer("")
						}
					})
					return
				}
				for _, srv := range a.media.servers {
					a.mediaServerRow(c, srv)
				}
				for _, srv := range a.smbServers() {
					a.smbSourceRow(c, srv)
				}
				for _, srv := range a.openList.servers {
					a.openListSourceRow(c, srv)
				}
				for _, srv := range a.webdav.servers {
					a.webDAVSourceRow(c, srv)
				}
			}

			if fillHeight {
				ui.Scroll(c).Key("sources-media-list-scroll").Grow(1).FillWidth().MinHeight(0).Padding(14, 18, 18, 18).Gap(8).ScrollbarStyle(appScrollbar).Children(renderBody)
			} else {
				ui.Column(c).FillWidth().Padding(14, 18, 18, 18).Gap(8).Children(renderBody)
			}
		})
	}

	renderPrivacyNote := func() {
		noteCard := ui.Column(c).FillWidth().Padding(15, 16).Gap(8)
		applySurface(noteCard, p, 14).Children(func() {
			ui.Text(c, "本地隐私与协议").FontSize(14).Bold()
			ui.Text(c, "连接你自己的媒体服务器或共享目录。地址和登录信息仅保存在本机，不会上传到任何第三方服务。").
				FontSize(12).TextColor(p.textMuted)
			ui.Box(c).FillWidth().Height(1).Background(p.divider).PassThrough()
			ui.Text(c, "已支持：Emby / Jellyfin · SMB · OpenList · WebDAV").FontSize(11.5).TextColor(p.textFaint)
		})
	}

	if twoCol {
		ui.Row(c).Fill().Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() {
				renderServers(true)
			})
			ui.Scroll(c).Key("sources-media-inspector").Width(sourcesInspectorW).FillHeight().Gap(12).ScrollbarStyle(appScrollbar).Children(renderPrivacyNote)
		})
		return
	}

	ui.Scroll(c).Key("sources-scroll-media").Grow(1).FillWidth().MinHeight(0).Padding(0, scrollGutter, 0, 0).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
		renderServers(false)
		renderPrivacyNote()
	})
}

func (a *app) mediaServerRow(c *ui.Context, srv savedMediaServer) {
	p := paletteFor(c)
	row := ui.Row(c).Key("media-server-"+srv.ID).FillWidth().Padding(10, 12).Gap(10).AlignItems(ui.Center)
	applyInnerSurface(row, p, 10).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, srv.Name).FontSize(14).Bold().SingleLine()
			meta := srv.productLabel()
			if srv.Username != "" {
				meta += " · " + srv.Username
			}
			ui.Text(c, meta).FontSize(12).TextColor(p.textMuted).SingleLine()
			if srv.BaseURL != "" {
				ui.Text(c, srv.BaseURL).FontSize(11.5).TextColor(p.textFaint).SingleLine().Selectable()
			}
		})
		if glassButton(c, "进入").Label("进入 " + srv.Name).Clicked() {
			a.openMediaServer(srv.ID)
		}
		if glassButton(c, "重新登录").Label("重新登录 " + srv.Name).Clicked() {
			a.openAddMediaServer(srv.ID)
		}
		if a.armedDangerButton(c, "media-remove-"+srv.ID, "移除", "确认移除？") {
			a.removeMediaServer(srv.ID)
		}
	})
}

func (a *app) mediaServerDialog(c *ui.Context) {
	m := &a.media
	if m.addOpen && !m.addWasOpen {
		m.addWasOpen = true
	}
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-media-server", &m.addOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(520).MaxWidth(520).MaxHeight(max(float32(280), winH-32)).Padding(24).Gap(12).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		title := "添加服务器"
		if m.replaceID != "" {
			switch m.addKind {
			case addKindOpenList:
				title = "重新连接 OpenList"
			case addKindWebDAV:
				title = "重新连接 WebDAV"
			case addKindSMB:
				title = "重新连接"
			default:
				title = "重新登录"
			}
		}
		ui.Text(c, title).FontSize(24).Bold()
		if m.replaceID == "" {
			kinds := []string{"", addKindSMB, addKindOpenList, addKindWebDAV}
			kind := max(0, slices.Index(kinds, m.addKind))
			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "类型").FontSize(13).TextColor(p.textMuted)
				if slidingSegmented(c, "server-kind", &kind, "Emby / Jellyfin", "SMB", "OpenList", "WebDAV").
					Grow(1).Height(40).Label("服务器类型").Changed() {
					a.cancelJob(jobMediaConnect)
					m.addKind = kinds[kind]
					m.addErr, m.addURL, m.addUser, m.addPass = "", "", "", ""
				}
			})
		}
		smbAdd := m.addKind == addKindSMB
		fileServer := m.addKind == addKindOpenList || m.addKind == addKindWebDAV
		if smbAdd {
			panel.Padding(20).Gap(8)
			field := func(label string, input func() ui.Element) {
				ui.Field(c, label, func() {
					if input().FillWidth().Submitted() {
						a.submitSMB()
					}
				}).Width(0).MinWidth(0).Grow(1).Gap(4)
			}
			formHeight := winH - 202
			if m.addErr != "" {
				formHeight -= 24
			}
			ui.Scroll(c.Key("smb-add-fields")).FillWidth().MaxHeight(max(float32(120), formHeight)).
				Gap(8).ScrollbarStyle(appScrollbar).Children(func() {
				ui.Row(c).FillWidth().Gap(12).Children(func() {
					field("SMB 地址", func() ui.Element {
						return ui.TextInput(c, &m.addURL).Placeholder("IP 或主机名").AutoFocus()
					})
					field("共享名", func() ui.Element {
						return ui.TextInput(c, &m.addShare).Placeholder("服务器上已共享的名称")
					})
				})
				ui.Row(c).FillWidth().Gap(12).Children(func() {
					field("用户名", func() ui.Element {
						return ui.TextInput(c, &m.addUser).Placeholder("共享账号")
					})
					field("密码", func() ui.Element {
						return ui.TextInput(c, &m.addPass).Placeholder("没有密码可留空").Password()
					})
				})
				ui.Row(c).FillWidth().Gap(12).Children(func() {
					field("显示名称（选填）", func() ui.Element {
						return ui.TextInput(c, &m.addName).Placeholder("左侧名称，留空使用共享名")
					})
					field("登录域（选填）", func() ui.Element {
						return ui.TextInput(c, &m.addDomain).Placeholder("例如 CORP")
					})
				})
				ui.Text(c, `公司 Windows 账号若写作 CORP\alice，登录域填 CORP。Mac 本地账号留空。`).FontSize(12).TextColor(p.textMuted)
				ui.Text(c, "密码仅保存在本机，用于重新连接。").FontSize(12).TextColor(p.textMuted)
			})
		} else if fileServer {
			placeholder := "https://openlist.example.com"
			if m.addKind == addKindWebDAV {
				placeholder = "https://dav.example.com/dav"
			}
			if ui.TextInput(c, &m.addURL).Label("服务器地址").Placeholder(placeholder).FillWidth().AutoFocus().Submitted() {
				a.submitFileServer()
			}
			if ui.TextInput(c, &m.addUser).Label("用户名").Placeholder("用户名").FillWidth().Submitted() {
				a.submitFileServer()
			}
			if ui.TextInput(c, &m.addPass).Label("密码").Placeholder("密码").Password().FillWidth().Submitted() {
				a.submitFileServer()
			}
			if m.addKind == addKindWebDAV {
				ui.Text(c, "连接 OpenList 的 WebDAV 时，地址通常以 /dav 结尾。").FontSize(12).TextColor(p.textMuted)
			}
			ui.Text(c, "密码仅保存在本机，用于重新连接。").FontSize(12).TextColor(p.textMuted)
		} else {
			ui.Text(c, "填写你自己的 Emby 或 Jellyfin 地址。密码只用于这次登录，不会写入磁盘；保存的是服务器返回的访问令牌。").
				TextColor(p.textMuted)
			if ui.TextInput(c, &m.addURL).Label("服务器地址").Placeholder("https://emby.example.com:8096").FillWidth().AutoFocus().Submitted() {
				a.submitMediaServer()
			}
			if ui.TextInput(c, &m.addUser).Label("用户名").Placeholder("用户名").FillWidth().Submitted() {
				a.submitMediaServer()
			}
			if ui.TextInput(c, &m.addPass).Label("密码").Placeholder("没有密码可留空").Password().FillWidth().Submitted() {
				a.submitMediaServer()
			}
		}
		if m.addErr != "" {
			ui.Text(c.Key("media-add-err"), m.addErr).FontSize(13).TextColor(p.warning).Transition(transInlineBanner)
		}
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "取消").Clicked() {
				m.addOpen = false
			}
			running := a.running(jobMediaConnect)
			label := "连接"
			if running {
				label = "连接中…"
			}
			if primaryButton(c, label).Disabled(running).Clicked() {
				switch {
				case fileServer:
					a.submitFileServer()
				case smbAdd:
					a.submitSMB()
				default:
					a.submitMediaServer()
				}
			}
		})
	})
	if !m.addOpen && m.addWasOpen {
		a.cancelJob(jobMediaConnect)
		m.addWasOpen = false
		m.addPass = ""
		m.addErr = ""
	}
}

func (a *app) submitFileServer() {
	switch a.media.addKind {
	case addKindOpenList:
		a.submitOpenList()
	case addKindWebDAV:
		a.submitWebDAV()
	}
}

func (a *app) mediaLibraryView(c *ui.Context) {
	p := paletteFor(c)
	m := &a.media
	ui.Column(c).Fill().Gap(12).Children(func() {
		if len(m.stack) > 1 {
			a.mediaBreadcrumbs(c)
			ui.Text(c, m.stack[len(m.stack)-1].Title).FontSize(17).Bold().SingleLine()
		}
		items := m.items
		loading := a.running(jobMediaBrowse)
		if !loading && m.requested {
			m.requested, m.err = false, "已取消加载。"
		}
		if m.layoutItems != len(items) {
			// TrackScroll supplies the new limit when it lays out the grid.
			m.layoutItems, m.scroll.MaxY = len(items), -1
		}
		if m.next > 0 && !loading && m.err == "" {
			if len(items) == 0 || (m.scroll.MaxY >= 0 && m.scroll.MaxY-m.scroll.Y <= 1) {
				a.readMediaPage()
				loading = true
				c.AnimationFrame()
			} else if m.scroll.MaxY < 0 {
				c.AnimationFrame()
			}
		}
		if len(items) == 0 {
			if loading {
				if skeletonReady(c, &m.skeletonSince, true, skeletonShowDelay) {
					posterGridSkeleton(c, "media-skeleton", "正在读取媒体库…", false)
				} else {
					ui.Box(c.Key("media-wait")).Grow(1).FillWidth().Label("正在读取媒体库…").PassThrough()
				}
				return
			}
			m.skeletonSince = time.Time{}
			if m.err != "" {
				if strings.Contains(m.err, "登录已失效") && m.activeID != "" {
					a.mediaLibraryAuthError(c, m.err)
				} else {
					emptyStateWithAction(c, "没有读到内容", m.err, "重试", a.readMediaPage)
				}
			} else if len(m.stack) <= 1 {
				emptyState(c, "没有可浏览的影视库", "音乐、照片和直播库不会出现在这里。")
			} else {
				emptyState(c, "这里还没有影片", "这个目录里没有可浏览的视频。")
			}
			return
		}
		m.skeletonSince = time.Time{}
		m.grid.Selected = &m.selected
		m.grid.Label = func(i int) string {
			if i < 0 || i >= len(items) {
				return ""
			}
			return items[i].Name
		}
		m.grid.Key = func(i int) any {
			if i < 0 || i >= len(items) {
				return i
			}
			return items[i].ID
		}
		grid := ui.GridView(c, &m.grid, len(items), 152, 252, func(i int) {
			item := items[i]
			video := mediaItemVideo(item, m.activeID)
			name := videoTitle(video)
			action := "播放 "
			if item.Folder {
				action = "进入 "
			}
			card := a.videoCard(c, video, "", false).Label(action + name).Tooltip(name).Role(ui.RoleButton)
			if card.Clicked() {
				a.openMediaItem(item)
			}
		}).Gap(14).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Grow(1).FillWidth().TrackScroll(&m.scroll)
		if grid.Submitted() && m.selected >= 0 && m.selected < len(items) {
			item := items[m.selected]
			m.selected = -1
			a.openMediaItem(item)
		}
		if m.err != "" && !loading {
			ui.Row(c.Key("media-page-error")).FillWidth().Gap(10).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Text(c, m.err).FontSize(13).TextColor(p.textMuted).SingleLine()
				if glassButton(c, "重试").Padding(5, 12).Clicked() {
					a.readMediaPage()
				}
			})
		}
	})
}

func (a *app) mediaLibraryAuthError(c *ui.Context, hint string) {
	p := paletteFor(c)
	activeID := a.media.activeID
	ui.Column(c).Grow(1).FillWidth().Center().Gap(12).Children(func() {
		ui.Text(c, "没有读到内容").FontSize(22).Bold()
		ui.Text(c, hint).TextColor(p.textMuted)
		if primaryButton(c, "重新登录").Clicked() {
			a.openAddMediaServer(activeID)
		}
		retry := ui.ButtonBase(c.Key("media-auth-retry")).Padding(4, 2).Cursor(ui.CursorPointer).Label("重试")
		retryColor := p.textMuted
		if retry.Hovered() {
			retryColor = p.text
		}
		retry.TextColor(retry.AnimateColor("media-auth-retry-fg", retryColor, animColor))
		if retry.Clicked() {
			a.readMediaPage()
		}
	})
}

func (a *app) mediaBreadcrumbs(c *ui.Context) {
	p := paletteFor(c)
	stack := a.media.stack
	ui.ScrollHorizontal(c.Key("media-path")).Label("文件夹路径").FillWidth().Height(32).Gap(6).
		AlignItems(ui.Center).Scrollbars(false).Children(func() {
		for i, crumb := range stack {
			if i == len(stack)-1 {
				ui.Text(c, crumb.Title).FontSize(12.5).TextColor(p.textMuted).SingleLine().Shrink(0)
				break
			}
			if ghostButton(c.Key(i), crumb.Title).Label("返回到 "+crumb.Title).
				FontSize(12.5).Padding(4, 9).Shrink(0).Clicked() {
				a.mediaBackTo(i)
			}
			ui.Icon(c, iconChevronRight).Size(10, 10).TextColor(p.textFaint).Shrink(0).PassThrough()
		}
	})
}

func mediaItemVideo(it mediaserver.Item, serverID string) catalog.Video {
	return catalog.Video{
		ID:      catalog.ID(it.ID),
		Name:    it.Name,
		Pic:     stampMediaPosterURL(it.ImageURL, serverID),
		Year:    it.Year,
		Type:    mediaTypeLabel(it),
		Remarks: mediaItemRemark(it),
	}
}

func mediaTypeLabel(it mediaserver.Item) string {
	switch it.Type {
	case "Movie":
		return "电影"
	case "Series":
		return "剧集"
	case "Season":
		return "季"
	case "BoxSet":
		return "合集"
	case "CollectionFolder", "UserView":
		switch strings.ToLower(it.CollectionType) {
		case "movies":
			return "电影库"
		case "tvshows":
			return "剧集库"
		default:
			return "媒体库"
		}
	default:
		if it.Folder {
			return "文件夹"
		}
		return ""
	}
}

func newLocalID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return hex.EncodeToString([]byte(time.Now().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(buf)
}

// mediaPosterServerQuery selects which saved server should authorize a poster
// request. It is not a credential. The image loader strips it before the
// request leaves the machine, and the access token stays in a header.
const mediaPosterServerQuery = "xiaomu_server"

// Poster images are loaded by the shared image client, which cannot take
// per-URL headers. Tokens stay out of the image URL. A host:port is not an
// identity: two accounts, or two servers under different path prefixes, can
// share one, and an ordinary source poster can happen to live on the same
// address as a saved server. Only a URL stamped by a media-library entry
// point with the saved server id is authorized; unstamped URLs never
// borrow a media server's token.
var (
	mediaPosterMu  sync.RWMutex
	mediaPosterIdx mediaPosterIndex
)

type posterServer struct {
	id      string
	session mediaserver.Session
	scheme  string
	host    string
	path    string
}

type mediaPosterIndex struct {
	byID    map[string]posterServer
	ordered []posterServer
}

func (a *app) syncMediaPosterAuth() {
	idx := mediaPosterIndex{
		byID: make(map[string]posterServer, len(a.media.servers)),
	}
	for _, s := range a.media.servers {
		srv, ok := posterServerFrom(s)
		if !ok {
			continue
		}
		if _, exists := idx.byID[s.ID]; exists {
			continue
		}
		idx.byID[s.ID] = srv
		idx.ordered = append(idx.ordered, srv)
	}
	mediaPosterMu.Lock()
	mediaPosterIdx = idx
	mediaPosterMu.Unlock()
}

func posterServerFrom(s savedMediaServer) (posterServer, bool) {
	if strings.TrimSpace(s.ID) == "" || strings.TrimSpace(s.AccessToken) == "" {
		return posterServer{}, false
	}
	u, err := url.Parse(strings.TrimSpace(s.BaseURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return posterServer{}, false
	}
	return posterServer{
		id:      s.ID,
		session: s.session(),
		scheme:  strings.ToLower(u.Scheme),
		host:    strings.ToLower(u.Host),
		path:    cleanPosterPath(u.EscapedPath()),
	}, true
}

func cleanPosterPath(p string) string {
	p = pathUnescape(strings.TrimRight(p, "/"))
	if p == "/" || p == "." {
		return ""
	}
	return p
}

func pathUnescape(p string) string {
	if decoded, err := url.PathUnescape(p); err == nil {
		return decoded
	}
	return p
}

func (idx mediaPosterIndex) moreSpecific(u *url.URL, srv posterServer) bool {
	for _, other := range idx.ordered {
		if other.id == srv.id || other.scheme != srv.scheme || other.host != srv.host {
			continue
		}
		if len(other.path) > len(srv.path) && other.matches(u) {
			return true
		}
	}
	return false
}

func (s posterServer) matches(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, s.scheme) || !strings.EqualFold(u.Host, s.host) {
		return false
	}
	path := cleanPosterPath(u.EscapedPath())
	if s.path == "" {
		return true
	}
	return path == s.path || strings.HasPrefix(path, s.path+"/")
}

func stampMediaPosterURL(raw, serverID string) string {
	raw = strings.TrimSpace(raw)
	serverID = strings.TrimSpace(serverID)
	if raw == "" || serverID == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return raw
	}
	q := u.Query()
	q.Set(mediaPosterServerQuery, serverID)
	u.RawQuery = q.Encode()
	return u.String()
}

func lookupMediaPoster(u *url.URL) (mediaserver.Session, bool) {
	srv, ok := lookupMediaPosterServer(u)
	if !ok {
		return mediaserver.Session{}, false
	}
	return srv.session, true
}

// lookupMediaPosterServer resolves the saved server a stamped poster URL
// names. The URL must still match that server's scheme, host, and path
// prefix, and no more specific saved server may also claim it.
func lookupMediaPosterServer(u *url.URL) (posterServer, bool) {
	if u == nil || u.Host == "" {
		return posterServer{}, false
	}
	id := strings.TrimSpace(u.Query().Get(mediaPosterServerQuery))
	if id == "" {
		return posterServer{}, false
	}
	mediaPosterMu.RLock()
	defer mediaPosterMu.RUnlock()
	srv, ok := mediaPosterIdx.byID[id]
	if !ok || !srv.matches(u) || mediaPosterIdx.moreSpecific(u, srv) {
		return posterServer{}, false
	}
	return srv, true
}

func mediaPosterHeaders(u *url.URL) map[string]string {
	headers, _, _ := mediaPosterAuth(u)
	return headers
}

// mediaPosterAuth returns the auth headers for a stamped poster URL plus
// the server that authorized them, so redirect handling can keep the
// credentials on that server (including its path prefix) only.
func mediaPosterAuth(u *url.URL) (map[string]string, posterServer, bool) {
	srv, ok := lookupMediaPosterServer(u)
	if !ok {
		return nil, posterServer{}, false
	}
	return mediaserver.AuthHeaders(srv.session), srv, true
}

func stripMediaPosterQuery(u *url.URL) {
	if u == nil || u.RawQuery == "" || !strings.Contains(u.RawQuery, mediaPosterServerQuery) {
		return
	}
	q := u.Query()
	if _, ok := q[mediaPosterServerQuery]; !ok {
		return
	}
	q.Del(mediaPosterServerQuery)
	u.RawQuery = q.Encode()
}
