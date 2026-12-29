package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/proxy"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/arixbit/xiaomu-desktop/internal/webdav"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const addKindWebDAV = "webdav"

type savedWebDAV struct {
	ID       string `json:"id"`
	Address  string `json:"address"`
	User     string `json:"user"`
	Password string `json:"password"`
}

type webDAVStore struct {
	Servers []savedWebDAV `json:"servers"`
}

type webDAVIndex struct {
	Root      string         `json:"root,omitempty"`
	Skipped   int            `json:"skipped,omitempty"`
	Files     []webdav.Entry `json:"files"`
	Truncated bool           `json:"truncated,omitempty"`
}

type webDAVScan struct {
	serverID string
	dirs     int
	videos   int
	err      string
}

type webDAVUI struct {
	path    string
	loadErr error
	servers []savedWebDAV

	mu        sync.Mutex // the playback proxy opens files off the UI thread
	clients   map[string]*webdav.Client
	token     string
	playingID string

	active    savedWebDAV
	dir       string
	entries   []webdav.Entry
	query     string
	matches   []webdav.Entry
	inSearch  bool
	browseErr string
	list      ui.ListState

	scan    *webDAVScan
	indexes map[string]webDAVIndex
}

func webDAVStorePath() (string, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "webdav.json"), nil
}

func (a *app) restoreWebDAV() {
	d := &a.webdav
	if d.path == "" {
		var err error
		d.path, err = webDAVStorePath()
		if err != nil {
			return
		}
	}
	store, err := readJSONFile[webDAVStore](d.path, "读取 WebDAV 服务器失败")
	if err != nil {
		d.loadErr = err
		a.status = err.Error()
		return
	}
	d.loadErr = nil
	d.servers = nil
	d.clients = make(map[string]*webdav.Client)
	d.indexes = make(map[string]webDAVIndex)
	for _, srv := range store.Servers {
		if _, err := hex.DecodeString(srv.ID); srv.ID == "" || err != nil {
			continue
		}
		client, err := webdav.New(srv.Address, srv.User, srv.Password)
		if err == nil {
			d.servers = append(d.servers, srv)
			d.clients[srv.ID] = client
		}
	}
}

func (a *app) saveWebDAVServers(servers []savedWebDAV) error {
	d := &a.webdav
	if d.loadErr != nil {
		return d.loadErr
	}
	if d.path == "" && a.persist {
		var err error
		d.path, err = webDAVStorePath()
		if err != nil {
			return err
		}
	}
	if d.path != "" {
		if err := writeJSONFile(d.path, webDAVStore{Servers: servers}); err != nil {
			return err
		}
	}
	d.servers = servers
	return nil
}

func (a *app) webDAVClient(id string) *webdav.Client {
	a.webdav.mu.Lock()
	defer a.webdav.mu.Unlock()
	return a.webdav.clients[id]
}

func (a *app) openAddWebDAV(id string) {
	a.openAddMediaServer("")
	a.media.addKind = addKindWebDAV
	for _, srv := range a.webdav.servers {
		if srv.ID == id {
			a.media.addURL, a.media.addUser, a.media.replaceID = srv.Address, srv.User, srv.ID
			break
		}
	}
}

func (a *app) submitWebDAV() {
	if !a.media.addOpen || a.media.addKind != addKindWebDAV || a.running(jobMediaConnect) {
		return
	}
	srv := savedWebDAV{
		ID:       a.media.replaceID,
		Address:  cleanUserURL(a.media.addURL),
		User:     strings.TrimSpace(a.media.addUser),
		Password: a.media.addPass,
	}
	client, err := webdav.New(srv.Address, srv.User, srv.Password)
	if err != nil {
		a.media.addErr = err.Error()
		return
	}
	a.media.addErr = ""
	a.run(jobMediaConnect, "连接 WebDAV", func(ctx context.Context) (jobResult, error) {
		entries, err := client.List(ctx, "")
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if !a.media.addOpen || a.media.addKind != addKindWebDAV {
				return
			}
			if err := a.commitWebDAVServer(&srv, client); err != nil {
				a.media.addErr = err.Error()
				return
			}
			a.media.addOpen, a.media.addPass = false, ""
			if a.route() == routeHome {
				a.switchTab(routeSources)
			}
			a.sourcesTab = 2
			a.showWebDAV(srv)
			a.webdav.entries = webDAVVideos(entries)
		}}, nil
	}, func(err error) {
		a.media.addErr = jobError("连接 WebDAV", err)
	})
}

func (a *app) commitWebDAVServer(srv *savedWebDAV, client *webdav.Client) error {
	d := &a.webdav
	servers := slices.Clone(d.servers)
	i := slices.IndexFunc(servers, func(old savedWebDAV) bool {
		return srv.ID == old.ID || (srv.ID == "" && srv.Address == old.Address && srv.User == old.User)
	})
	if i >= 0 {
		srv.ID = servers[i].ID
		servers[i] = *srv
	} else {
		srv.ID = newLocalID()
		servers = append(servers, *srv)
	}
	if err := a.saveWebDAVServers(servers); err != nil {
		return err
	}
	if d.playingID == srv.ID {
		a.leavePlayer()
	}
	if a.proxy != nil {
		a.proxy.RevokeWebDAVServer(srv.ID)
	}
	d.mu.Lock()
	if d.clients == nil {
		d.clients = make(map[string]*webdav.Client)
	}
	d.clients[srv.ID] = client
	d.mu.Unlock()
	a.invalidateWebDAVIndex(srv.ID)
	return nil
}

func (a *app) webDAVIndexPath(id string) string {
	return filepath.Join(filepath.Dir(a.webdav.path), "webdav-index-"+id+".json")
}

func (a *app) invalidateWebDAVIndex(id string) {
	d := &a.webdav
	if d.scan != nil && d.scan.serverID == id {
		a.cancelJob(jobWebDAVScan)
		d.scan = nil
	}
	delete(d.indexes, id)
	if d.path != "" {
		_ = os.Remove(a.webDAVIndexPath(id))
	}
}

func (a *app) removeWebDAV(srv savedWebDAV) {
	d := &a.webdav
	servers := slices.DeleteFunc(slices.Clone(d.servers), func(s savedWebDAV) bool { return s.ID == srv.ID })
	if err := a.saveWebDAVServers(servers); err != nil {
		a.status = err.Error()
		return
	}
	if d.playingID == srv.ID {
		a.leavePlayer()
	}
	if a.proxy != nil {
		a.proxy.RevokeWebDAVServer(srv.ID)
	}
	d.mu.Lock()
	delete(d.clients, srv.ID)
	d.mu.Unlock()
	a.invalidateWebDAVIndex(srv.ID)
	if d.active.ID == srv.ID {
		if a.route() == routeWebDAV {
			a.pop()
		} else {
			a.closeWebDAVBrowse()
		}
	}
	a.setNotice("已移除 WebDAV 服务器")
}

func (a *app) showWebDAV(srv savedWebDAV) {
	a.closeWebDAVBrowse()
	a.webdav.active = srv
	a.push(routeWebDAV)
}

func (a *app) openWebDAV(srv savedWebDAV) {
	d := &a.webdav
	a.showWebDAV(srv)
	if _, known := d.indexes[srv.ID]; !known && d.path != "" {
		indexPath := a.webDAVIndexPath(srv.ID)
		index, err := readJSONFile[*webDAVIndex](indexPath, "读取 WebDAV 索引失败")
		if err == nil && index != nil {
			if d.indexes == nil {
				d.indexes = make(map[string]webDAVIndex)
			}
			d.indexes[srv.ID] = *index
		}
	}
	a.loadWebDAVDir("")
}

func (a *app) closeWebDAVBrowse() {
	d := &a.webdav
	a.cancelJob(jobWebDAV)
	d.active, d.dir, d.query, d.browseErr = savedWebDAV{}, "", "", ""
	d.entries, d.matches = nil, nil
	d.inSearch = false
	d.list.ScrollTo(0, ui.Start)
}

func (a *app) webDAVBack() bool {
	d := &a.webdav
	if d.inSearch {
		d.inSearch, d.query, d.matches = false, "", nil
		d.list.ScrollTo(0, ui.Start)
		return true
	}
	if d.dir == "" {
		return false
	}
	dir := path.Dir(d.dir)
	if dir == "." {
		dir = ""
	}
	a.loadWebDAVDir(dir)
	return true
}

func webDAVVideos(entries []webdav.Entry) []webdav.Entry {
	return slices.DeleteFunc(entries, func(entry webdav.Entry) bool {
		return !entry.IsDir && !smb.IsVideo(entry.Name)
	})
}

func (a *app) loadWebDAVDir(dir string) {
	d := &a.webdav
	client := a.webDAVClient(d.active.ID)
	if client == nil {
		return
	}
	d.dir, d.entries, d.browseErr = dir, nil, ""
	d.list.ScrollTo(0, ui.Start)
	a.run(jobWebDAV, "", func(ctx context.Context) (jobResult, error) {
		entries, err := client.List(ctx, dir)
		if err != nil {
			return jobResult{}, err
		}
		entries = webDAVVideos(entries)
		return jobResult{apply: func() {
			d.entries = entries
		}}, nil
	}, func(err error) {
		d.browseErr = jobError("读取文件夹", err)
	})
}

func scanWebDAV(ctx context.Context, root string, list func(context.Context, string) ([]webdav.Entry, error), limit int, progress func(dirs, videos int)) (webDAVIndex, error) {
	const maxDepth = 64 // matches the SMB scan
	index := webDAVIndex{Root: root}
	dirs := 0
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxDepth {
			index.Truncated = true
			return nil
		}
		dirCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		entries, err := list(dirCtx, dir)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dirs++
		if err != nil {
			if depth == 0 {
				return err
			}
			index.Skipped++
			progress(dirs, len(index.Files))
			return nil
		}
		for _, entry := range webDAVVideos(entries) {
			if len(index.Files) >= limit {
				index.Truncated = true
				break
			}
			if entry.IsDir {
				if err := walk(entry.Path, depth+1); err != nil {
					return err
				}
			} else {
				index.Files = append(index.Files, entry)
			}
		}
		progress(dirs, len(index.Files))
		return ctx.Err()
	}
	if err := walk(root, 0); err != nil {
		return webDAVIndex{}, err
	}
	return index, nil
}

func (a *app) startWebDAVScan() {
	d := &a.webdav
	id, root := d.active.ID, d.dir
	client := a.webDAVClient(id)
	if client == nil || a.running(jobWebDAVScan) {
		return
	}
	scan := &webDAVScan{serverID: id}
	d.scan = scan
	dispatch := a.dispatch
	a.run(jobWebDAVScan, "", func(ctx context.Context) (jobResult, error) {
		var nextUpdate time.Time
		index, err := scanWebDAV(ctx, root, client.List, smb.ScanLimit, func(dirs, videos int) {
			now := time.Now()
			if dispatch == nil || now.Before(nextUpdate) {
				return
			}
			nextUpdate = now.Add(250 * time.Millisecond)
			dispatch(func() {
				if d.scan == scan && a.running(jobWebDAVScan) {
					scan.dirs, scan.videos = dirs, videos
				}
			})
		})
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if d.indexes == nil {
				d.indexes = make(map[string]webDAVIndex)
			}
			d.indexes[id] = index
			if d.path != "" {
				if err := writeJSONFile(a.webDAVIndexPath(id), index); err != nil {
					scan.err = jobError("保存本地索引", err)
				}
			}
			if d.active.ID == id && d.inSearch {
				a.searchWebDAV()
			}
		}}, nil
	}, func(err error) {
		scan.err = jobError("扫描目录", err)
	})
}

func (a *app) searchWebDAV() {
	d := &a.webdav
	query := strings.ToLower(strings.TrimSpace(d.query))
	d.inSearch = query != ""
	d.matches = nil
	d.list.ScrollTo(0, ui.Start)
	if !d.inSearch {
		return
	}
	for _, entry := range d.indexes[d.active.ID].Files {
		if strings.Contains(strings.ToLower(entry.Name), query) {
			d.matches = append(d.matches, entry)
		}
	}
}

func (a *app) openWebDAVForProxy(ctx context.Context, id, file, method, byteRange string) (proxy.WebDAVFile, error) {
	client := a.webDAVClient(id)
	if client == nil {
		return nil, fmt.Errorf("WebDAV 服务器已移除")
	}
	return client.OpenRange(ctx, file, method, byteRange)
}

func (a *app) playWebDAV(srv savedWebDAV, entry webdav.Entry) {
	pxy, err := a.ensureProxy()
	if err != nil {
		a.status = jobError("启动代理", err)
		return
	}
	pxy.RegisterWebDAVOpener(a.openWebDAVForProxy)
	token, err := pxy.IssueWebDAVFile(srv.ID, entry.Path)
	if err != nil {
		a.status = jobError("准备播放", err)
		return
	}
	player, err := a.openMediaURL(pxy.WrapWebDAV(token))
	if err != nil {
		pxy.RevokeWebDAVFile(token)
		a.status = jobError("打开视频", err)
		return
	}
	a.prepareExternalPlayback()
	a.adoptPlayer(player)
	if a.proxySession != "" {
		pxy.RemoveSession(a.proxySession)
		a.proxySession = ""
	}
	a.webdav.token, a.webdav.playingID = token, srv.ID
	a.playingLive, a.playingDirect = false, true
	a.playingName = entry.Name
	a.status = "正在播放"
	a.syncNowPlaying()
}

func (a *app) clearWebDAVPlayback() {
	if a.proxy != nil && a.webdav.token != "" {
		a.proxy.RevokeWebDAVFile(a.webdav.token)
	}
	a.webdav.token, a.webdav.playingID = "", ""
}

func (a *app) webDAVView(c *ui.Context) {
	d := &a.webdav
	p := paletteFor(c)
	ui.Column(c).Fill().Gap(10).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).FillWidth().Children(func() {
			if ui.TextInput(c, &d.query).Label("搜索 WebDAV 索引").Placeholder("搜索片名").Grow(1).MinWidth(0).Submitted() {
				a.searchWebDAV()
			}
			if glassButton(c, "搜索").Clicked() {
				a.searchWebDAV()
			}
			if a.running(jobWebDAVScan) {
				if glassButton(c, "取消扫描").Clicked() {
					a.cancelJob(jobWebDAVScan)
					d.scan = nil
				}
			} else if glassButton(c, "扫描此目录").Clicked() {
				a.startWebDAVScan()
			}
		})
		index, indexed := d.indexes[d.active.ID]
		switch {
		case a.running(jobWebDAVScan) && d.scan != nil:
			label := fmt.Sprintf("已读取 %d 个目录，找到 %d 个视频", d.scan.dirs, d.scan.videos)
			if d.scan.serverID != d.active.ID {
				label = "另一台 WebDAV 服务器正在扫描"
			}
			ui.Text(c, label).FontSize(12.5).TextColor(p.textMuted)
		case d.scan != nil && d.scan.serverID == d.active.ID && d.scan.err != "":
			ui.Text(c, d.scan.err).FontSize(12.5).TextColor(p.warning)
		case indexed:
			label := fmt.Sprintf("索引 /%s · %d 个视频", index.Root, len(index.Files))
			if index.Skipped > 0 {
				label += fmt.Sprintf(" · 跳过 %d 个无法读取的目录", index.Skipped)
			}
			if index.Truncated {
				label += " · 已达到扫描上限"
			}
			ui.Text(c, label).FontSize(12.5).TextColor(p.textMuted).SingleLine()
		}
		if d.inSearch {
			if ghostButton(c, "返回文件夹").Clicked() {
				a.webDAVBack()
			}
			if len(d.matches) == 0 {
				hint := "本地索引中没有匹配的视频。"
				if _, ok := d.indexes[d.active.ID]; !ok {
					hint = "先在要搜索的文件夹点击「扫描此目录」。"
				}
				emptyState(c, "没有搜索结果", hint)
				return
			}
			a.webDAVEntriesView(c, d.matches)
			return
		}
		ui.Text(c, "/"+d.dir).FontSize(12.5).TextColor(p.textMuted).SingleLine()
		switch {
		case d.browseErr != "":
			emptyState(c, "没有读到文件夹", d.browseErr)
			if glassButton(c, "重试").Clicked() {
				a.loadWebDAVDir(d.dir)
			}
		case a.running(jobWebDAV):
			ui.Text(c, "正在读取文件夹…").FontSize(12.5).TextColor(p.textMuted)
		case len(d.entries) == 0:
			emptyState(c, "这个文件夹是空的", "里面没有子文件夹或可播放的视频。")
		default:
			a.webDAVEntriesView(c, d.entries)
		}
	})
}

func (a *app) webDAVEntriesView(c *ui.Context, entries []webdav.Entry) {
	p := paletteFor(c)
	d := &a.webdav
	ui.List(c.Key("webdav-entries"), &d.list, len(entries), func(i int) {
		entry := entries[i]
		hint := "视频"
		if entry.IsDir {
			hint = "文件夹"
		} else if d.inSearch {
			hint = path.Dir(entry.Path)
			if hint == "." {
				hint = "/"
			}
		}
		row := ui.Row(c.Key(entry.Path)).FillWidth().Height(44).Padding(0, 12).Gap(8).AlignItems(ui.Center).
			Cursor(ui.CursorPointer).Label(entry.Name + " " + hint)
		applyInteractiveSurface(row, p, 9, row.Hovered()).Children(func() {
			ui.Text(c, entry.Name).FontSize(14).SingleLine().Grow(1).MinWidth(0)
			ui.Text(c, hint).FontSize(12.5).TextColor(p.textMuted).SingleLine().MaxWidth(160)
		})
		if row.Clicked() {
			if entry.IsDir {
				a.loadWebDAVDir(entry.Path)
			} else {
				a.playWebDAV(d.active, entry)
			}
		}
	}).Grow(1).FillWidth().MinHeight(0).ScrollbarStyle(appScrollbar)
}

func (a *app) webDAVSourceRow(c *ui.Context, srv savedWebDAV) {
	p := paletteFor(c)
	row := ui.Row(c).Key("webdav-server-"+srv.ID).FillWidth().Padding(10, 12).Gap(10).AlignItems(ui.Center)
	applyInnerSurface(row, p, 10).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			label := "WebDAV"
			if srv.User != "" {
				label += " · " + srv.User
			}
			ui.Text(c, label).FontSize(14).Bold().SingleLine()
			ui.Text(c, srv.Address).FontSize(11).TextColor(p.textFaint).SingleLine().Selectable()
		})
		if glassButton(c, "进入").Label("进入 WebDAV " + srv.Address).Clicked() {
			a.openWebDAV(srv)
		}
		if glassButton(c, "重新连接").Label("重新连接 WebDAV " + srv.Address).Clicked() {
			a.openAddWebDAV(srv.ID)
		}
		if a.armedDangerButton(c, "webdav-remove-"+srv.ID, "移除", "确认移除？") {
			a.removeWebDAV(srv)
		}
	})
}
