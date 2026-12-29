package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/alist"
	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const addKindOpenList = "openlist"

type openListServer struct {
	ID       string `json:"id"`
	Address  string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (srv openListServer) displayName() string {
	u, err := url.Parse(srv.Address)
	if err != nil || u.Host == "" {
		return "OpenList"
	}
	return "OpenList · " + u.Host
}

func (srv openListServer) open(ctx context.Context) (*alist.Session, catalog.Page, error) {
	session, err := alist.OpenServer(ctx, alist.Drive{
		Server: srv.Address, Password: srv.Password, Search: true,
	}, srv.Username)
	if err != nil {
		return nil, catalog.Page{}, err
	}
	first, err := session.ReadDirectory(ctx, "/", 1)
	if err != nil {
		session.Close()
		return nil, catalog.Page{}, err
	}
	return session, first, nil
}

type openListLocation struct {
	directory string
	query     string
	page      int
}

type openListUI struct {
	store    string
	storeErr error
	servers  []openListServer

	server    openListServer
	session   *alist.Session
	stack     []openListLocation
	queryText string
	results   catalog.Page
	err       string
	playGen   uint64
}

func openListStorePath() (string, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "openlist.json"), nil
}

func (a *app) restoreOpenList() {
	o := &a.openList
	if o.store == "" {
		var err error
		o.store, err = openListStorePath()
		if err != nil {
			return
		}
	}
	o.storeErr = nil
	body, err := os.ReadFile(o.store)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		o.storeErr = err
		a.status = "读取 OpenList 服务器失败：" + err.Error()
		return
	}
	var servers []openListServer
	if err := json.Unmarshal(body, &servers); err != nil {
		o.storeErr = err
		a.status = "读取 OpenList 服务器失败：" + err.Error()
		return
	}
	for i := range servers {
		srv := &servers[i]
		srv.Address, _ = alist.NormalizeServer(srv.Address)
		srv.Username = strings.TrimSpace(srv.Username)
	}
	o.servers = slices.DeleteFunc(servers, func(srv openListServer) bool {
		return srv.ID == "" || srv.Address == ""
	})
}

func (a *app) saveOpenList(servers []openListServer) error {
	o := &a.openList
	if o.storeErr != nil {
		return o.storeErr
	}
	if o.store != "" || a.persist {
		if o.store == "" {
			var err error
			o.store, err = openListStorePath()
			if err != nil {
				return err
			}
		}
		if err := writeJSONFile(o.store, servers); err != nil {
			return err
		}
	}
	o.servers = servers
	return nil
}

func (a *app) openListServer(id string) (openListServer, bool) {
	for _, srv := range a.openList.servers {
		if srv.ID == id {
			return srv, true
		}
	}
	return openListServer{}, false
}

func (a *app) openAddOpenList(id string) {
	a.cancelJob(jobMediaConnect)
	m := &a.media
	m.addKind, m.replaceID = addKindOpenList, id
	m.addURL, m.addUser, m.addPass, m.addErr = "", "", "", ""
	if srv, ok := a.openListServer(id); ok {
		m.addURL, m.addUser = srv.Address, srv.Username
	}
	m.addOpen = true
}

func (a *app) submitOpenList() {
	m := &a.media
	if !m.addOpen || a.running(jobMediaConnect) {
		return
	}
	address, err := alist.NormalizeServer(cleanUserURL(m.addURL))
	if err != nil {
		m.addErr = err.Error()
		return
	}
	srv := openListServer{
		ID: m.replaceID, Address: address, Username: strings.TrimSpace(m.addUser), Password: m.addPass,
	}
	m.addErr = ""
	a.run(jobMediaConnect, "连接 OpenList", func(ctx context.Context) (jobResult, error) {
		session, first, err := srv.open(ctx)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{discard: session.Close, apply: func() {
			if !m.addOpen || m.addKind != addKindOpenList {
				session.Close()
				return
			}
			servers := slices.Clone(a.openList.servers)
			i := slices.IndexFunc(servers, func(existing openListServer) bool {
				if srv.ID != "" {
					return existing.ID == srv.ID
				}
				return existing.Address == srv.Address && existing.Username == srv.Username
			})
			if i < 0 {
				srv.ID = newLocalID()
				servers = append(servers, srv)
			} else {
				srv.ID = servers[i].ID
				servers[i] = srv
			}
			if err := a.saveOpenList(servers); err != nil {
				session.Close()
				m.addErr = "保存 OpenList 服务器失败：" + err.Error()
				return
			}
			m.addOpen = false
			m.addPass = ""
			a.enterOpenList(srv, session, first)
		}}, nil
	}, func(err error) {
		m.addErr = jobError("连接 OpenList", err)
	})
}

func (a *app) enterOpenList(srv openListServer, session *alist.Session, first catalog.Page) {
	a.closeOpenList()
	o := &a.openList
	o.server, o.session, o.results = srv, session, first
	o.stack = []openListLocation{{directory: "/", page: 1}}
	a.push(routeOpenList)
}

func (a *app) openSavedOpenList(srv openListServer) {
	a.closeOpenList()
	a.openList.server = srv
	a.push(routeOpenList)
	a.run(jobOpenList, "打开 OpenList", func(ctx context.Context) (jobResult, error) {
		session, first, err := srv.open(ctx)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{discard: session.Close, apply: func() {
			a.enterOpenList(srv, session, first)
		}}, nil
	}, func(err error) {
		a.openList.err = jobError("打开 OpenList", err)
	})
}

func (a *app) closeOpenList() {
	o := &a.openList
	a.cancelJob(jobOpenList)
	a.cancelJobIfGen(jobPlay, o.playGen)
	if o.session != nil {
		o.session.Close()
	}
	*o = openListUI{store: o.store, storeErr: o.storeErr, servers: o.servers}
}

func (a *app) openListBack() bool {
	o := &a.openList
	if len(o.stack) <= 1 {
		return false
	}
	o.stack = o.stack[:len(o.stack)-1]
	o.queryText = o.stack[len(o.stack)-1].query
	a.readOpenList()
	return true
}

func (a *app) readOpenList() {
	o := &a.openList
	session, loc := o.session, o.stack[len(o.stack)-1]
	o.results, o.err = catalog.Page{}, ""
	label := "读取 OpenList 目录"
	if loc.query != "" {
		label = "搜索 OpenList"
	}
	a.run(jobOpenList, label, func(ctx context.Context) (jobResult, error) {
		var page catalog.Page
		var err error
		if loc.query != "" {
			page, err = session.Search(ctx, loc.query, loc.page)
		} else {
			page, err = session.ReadDirectory(ctx, loc.directory, loc.page)
		}
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() { o.results = page }}, nil
	}, func(err error) {
		o.err = jobError(label, err)
	})
}

func (a *app) findOpenList() {
	o := &a.openList
	query := strings.TrimSpace(o.queryText)
	top := len(o.stack) - 1
	if query == "" {
		if o.stack[top].query != "" {
			a.openListBack()
		}
		return
	}
	loc := openListLocation{query: query, page: 1}
	if o.stack[top].query != "" {
		o.stack[top] = loc
	} else {
		o.stack = append(o.stack, loc)
	}
	a.readOpenList()
}

func (a *app) playOpenList(item catalog.Video) {
	o := &a.openList
	session := o.session
	if session == nil {
		return
	}
	a.run(jobPlay, "准备播放", func(ctx context.Context) (jobResult, error) {
		play, err := session.Play(ctx, "", catalog.Episode{ID: string(item.ID), Name: item.Name})
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.prepareExternalPlayback()
			if stream, _, ok := selectPlaybackStream(play); ok && a.openPlaybackStream(stream, a.player != nil) {
				a.playingDirect, a.playingName = true, item.Name
				a.playingOpenListServer = o.server.ID
				a.syncNowPlaying()
			}
		}}, nil
	}, nil)
	if a.running(jobPlay) {
		o.playGen = a.jobGen(jobPlay)
	}
}

func (a *app) removeOpenList(id string) {
	servers := slices.Clone(a.openList.servers)
	index := slices.IndexFunc(servers, func(srv openListServer) bool { return srv.ID == id })
	if index < 0 {
		return
	}
	removed := servers[index]
	if err := a.saveOpenList(slices.Delete(servers, index, index+1)); err != nil {
		a.status = "移除 OpenList 服务器失败：" + err.Error()
		return
	}
	if a.playingOpenListServer == id {
		a.leavePlayer()
	}
	if a.openList.server.ID == id {
		if a.route() == routeOpenList {
			a.pop()
		} else {
			a.closeOpenList()
		}
	}
	a.setNotice("已移除「" + removed.displayName() + "」")
}

func (a *app) openListSourceRow(c *ui.Context, srv openListServer) {
	p := paletteFor(c)
	name := srv.displayName()
	row := ui.Row(c).Key("openlist-server-"+srv.ID).FillWidth().Padding(10, 12).Gap(10).AlignItems(ui.Center)
	applyInnerSurface(row, p, 10).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, name).FontSize(14).Bold().SingleLine()
			ui.Text(c, srv.Address).FontSize(11).TextColor(p.textFaint).SingleLine().Selectable()
			if srv.Username != "" {
				ui.Text(c, srv.Username).FontSize(12.5).TextColor(p.textMuted).SingleLine()
			}
		})
		if glassButton(c, "进入").Label("进入 " + name).Clicked() {
			a.openSavedOpenList(srv)
		}
		if glassButton(c, "重新连接").Label("重新连接 " + name).Clicked() {
			a.openAddOpenList(srv.ID)
		}
		if a.armedDangerButton(c, "openlist-remove-"+srv.ID, "移除", "确认移除？") {
			a.removeOpenList(srv.ID)
		}
	})
}

func (a *app) openListView(c *ui.Context) {
	o := &a.openList
	p := paletteFor(c)
	ui.Column(c).Fill().Gap(12).Children(func() {
		if o.session == nil {
			if a.running(jobOpenList) {
				loadingIndicator(c, 16, p.accent)
				return
			}
			emptyState(c, "无法打开 OpenList", o.err)
			if glassButton(c, "重试").Clicked() {
				a.openSavedOpenList(o.server)
			}
			return
		}
		loc := &o.stack[len(o.stack)-1]
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			submitted := ui.TextInput(c, &o.queryText).Grow(1).Label("搜索片名").Placeholder("搜索片名").Submitted()
			clicked := glassButton(c, "搜索").Clicked()
			if submitted || clicked {
				a.findOpenList()
			}
		})
		loc = &o.stack[len(o.stack)-1]
		if loc.query == "" {
			ui.Text(c, loc.directory).FontSize(12.5).TextColor(p.textMuted).SingleLine().Selectable()
		}
		if a.running(jobOpenList) {
			loadingIndicator(c, 16, p.accent)
			return
		}
		if o.err != "" {
			emptyState(c, "读取失败", o.err)
			if glassButton(c, "重试").Clicked() {
				a.readOpenList()
			}
			return
		}
		nextLabel := "下一页"
		if len(o.results.Videos) == 0 {
			message := "本页没有子文件夹或可播放的视频"
			switch {
			case o.results.HasNext:
				message = "本页的非视频文件已隐藏，后面还有条目"
				nextLabel = "继续查看"
			case loc.query != "" && loc.page == 1:
				message = "未找到匹配的影片或文件夹"
			}
			ui.Text(c, message).FontSize(12.5).TextColor(p.textMuted)
		}
		ui.Scroll(c.Key(*loc)).Grow(1).FillWidth().MinHeight(0).Gap(8).Padding(0, scrollGutter, 0, 0).
			ScrollbarStyle(appScrollbar).Children(func() {
			for _, item := range o.results.Videos {
				directory, isDir := alist.DirectoryPath(item.ID)
				hint := "视频"
				if isDir {
					hint = "文件夹"
				}
				row := ui.Row(c.Key(item.ID)).FillWidth().Padding(10, 12).AlignItems(ui.Center).
					Cursor(ui.CursorPointer).Label(item.Name + "  " + hint)
				applyInteractiveSurface(row, p, 9, row.Hovered())
				row.Children(func() {
					ui.Text(c, item.Name).FontSize(14).SingleLine().Grow(1).MinWidth(0)
					ui.Text(c, hint).FontSize(12.5).TextColor(p.textMuted).Shrink(0)
				})
				if row.Clicked() {
					if isDir {
						o.stack = append(o.stack, openListLocation{directory: directory, page: 1})
						o.queryText = ""
						a.readOpenList()
					} else {
						a.playOpenList(item)
					}
					break
				}
			}
		})
		if loc.page > 1 || o.results.HasNext {
			ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
				if glassButton(c, "上一页").Disabled(loc.page == 1).Clicked() {
					loc.page--
					a.readOpenList()
				}
				if glassButton(c, nextLabel).Disabled(!o.results.HasNext).Clicked() {
					loc.page++
					a.readOpenList()
				}
			})
		}
	})
}
