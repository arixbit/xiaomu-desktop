package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/proxy"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/arixbit/xiaomu-desktop/internal/tmdb"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	addKindSMB    = "smb"
	smbModeWorks  = "works"
	smbModeFolder = "folders"
	smbModeSeries = "episodes"
)

// savedSMB is one user-added share. The password stays on this machine so
// the share can be opened again. It is never written into playback history.
type savedSMB struct {
	ID       string `json:"id"`
	Address  string `json:"address"`
	Share    string `json:"share"`
	User     string `json:"user"`
	Password string `json:"password"`
	Domain   string `json:"domain,omitempty"`
}

func (s savedSMB) server() smb.Server {
	return smb.Server{Address: s.Address, Share: s.Share, User: s.User, Password: s.Password, Domain: s.Domain}
}

func (s savedSMB) sameLogin(other smb.Server) bool {
	cur := s.server()
	return cur.Address == other.Address && cur.Share == other.Share && cur.User == other.User && cur.Password == other.Password && cur.Domain == other.Domain
}

type smbCrumb struct {
	Title  string
	Mode   string
	Dir    string
	Series string
}

type smbUI struct {
	path    string
	servers []savedSMB

	mu         sync.Mutex
	clients    map[string]*smb.Client
	scanGen    map[string]uint64
	scanCancel map[string]context.CancelFunc
	dial       smb.DialFunc

	activeID  string
	stack     []smbCrumb
	works     []smb.Work
	entries   []smb.Entry
	err       string
	scanning  bool
	truncated bool
	indexes   map[string][]smb.FileRef
	haveIndex map[string]bool
	posters   map[string]string
	posterGen map[string]uint64
	grid      ui.GridState
	selected  int
}

func smbStorePath() (string, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "smb.json"), nil
}

func (a *app) restoreSMB() {
	path := a.smb.path
	if path == "" {
		var err error
		path, err = smbStorePath()
		if err != nil {
			return
		}
		a.smb.path = path
	}
	servers, err := readSMBServers(path)
	if err != nil {
		a.status = err.Error()
		return
	}
	a.smb.mu.Lock()
	a.smb.servers = servers
	a.smb.mu.Unlock()
	for _, srv := range servers {
		files, ok, err := readSMBIndex(smbIndexPath(path, srv.ID))
		if err != nil || !ok {
			continue
		}
		if a.smb.indexes == nil {
			a.smb.indexes = map[string][]smb.FileRef{}
			a.smb.haveIndex = map[string]bool{}
		}
		a.smb.indexes[srv.ID] = files
		a.smb.haveIndex[srv.ID] = true
	}
}

func smbIndexPath(store, id string) string {
	return filepath.Join(filepath.Dir(store), "smb-index-"+id+".json")
}

func readSMBServers(path string) ([]savedSMB, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Servers []savedSMB `json:"servers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("读取 SMB 失败：%w", err)
	}
	out := make([]savedSMB, 0, len(file.Servers))
	for _, s := range file.Servers {
		s.Address = strings.TrimSpace(s.Address)
		s.Share = strings.TrimSpace(s.Share)
		s.User = strings.TrimSpace(s.User)
		s.Domain = strings.TrimSpace(s.Domain)
		if s.ID == "" || s.Address == "" || s.Share == "" {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func writeSMBFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".smb-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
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

func (a *app) saveSMBServers(servers []savedSMB) error {
	if a.smb.path == "" && !a.persist {
		return nil
	}
	path := a.smb.path
	if path == "" {
		var err error
		path, err = smbStorePath()
		if err != nil {
			return err
		}
		a.smb.path = path
	}
	return writeSMBFile(path, struct {
		Servers []savedSMB `json:"servers"`
	}{Servers: servers})
}

func readSMBIndex(path string) ([]smb.FileRef, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var file struct {
		Files []smb.FileRef `json:"files"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, false, err
	}
	return file.Files, true, nil
}

func (a *app) storeSMBIndex(id string, files []smb.FileRef) {
	if a.smb.indexes == nil {
		a.smb.indexes = map[string][]smb.FileRef{}
		a.smb.haveIndex = map[string]bool{}
	}
	a.smb.indexes[id] = files
	a.smb.haveIndex[id] = true
	if a.smb.path == "" {
		return
	}
	_ = writeSMBFile(smbIndexPath(a.smb.path, id), struct {
		Files []smb.FileRef `json:"files"`
	}{Files: files})
}

func (a *app) smbServers() []savedSMB {
	a.smb.mu.Lock()
	defer a.smb.mu.Unlock()
	return slices.Clone(a.smb.servers)
}

func (a *app) smbServer(id string) (savedSMB, bool) {
	a.smb.mu.Lock()
	defer a.smb.mu.Unlock()
	for _, s := range a.smb.servers {
		if s.ID == id {
			return s, true
		}
	}
	return savedSMB{}, false
}

func (a *app) smbServerForHistory(e historyEntry) (savedSMB, bool) {
	if e.SiteKey != "" && e.SiteKey != historyKindNAS {
		if srv, ok := a.smbServer(e.SiteKey); ok {
			return srv, true
		}
	}
	addr, share := strings.TrimSpace(e.Line), strings.TrimSpace(e.NASShare)
	if parsed, ok := smb.ParseSMBURL(e.ConfigURL); ok {
		if addr == "" {
			addr = parsed.Address
		}
		if share == "" {
			share = parsed.Share
		}
	}
	if addr == "" || share == "" {
		return savedSMB{}, false
	}
	for _, srv := range a.smbServers() {
		if strings.EqualFold(srv.Address, addr) && strings.EqualFold(srv.Share, share) {
			return srv, true
		}
	}
	return savedSMB{}, false
}

func smbLabel(servers []savedSMB, s savedSMB) string {
	share := strings.TrimSpace(s.Share)
	if share == "" {
		share = "SMB"
	}
	sameShare := 0
	for _, other := range servers {
		if strings.EqualFold(strings.TrimSpace(other.Share), share) {
			sameShare++
		}
	}
	if sameShare <= 1 {
		return share
	}
	addr := strings.TrimSpace(s.Address)
	label := share + " · " + addr
	sameAddr := 0
	for _, other := range servers {
		if strings.EqualFold(strings.TrimSpace(other.Share), share) && strings.EqualFold(strings.TrimSpace(other.Address), addr) {
			sameAddr++
		}
	}
	if sameAddr <= 1 || strings.TrimSpace(s.User) == "" {
		return label
	}
	return label + " · " + strings.TrimSpace(s.User)
}

func (a *app) smbClient(srv savedSMB) *smb.Client {
	a.smb.mu.Lock()
	defer a.smb.mu.Unlock()
	if a.smb.clients == nil {
		a.smb.clients = map[string]*smb.Client{}
	}
	if c := a.smb.clients[srv.ID]; c != nil && srv.sameLogin(c.Server) {
		return c
	}
	if old := a.smb.clients[srv.ID]; old != nil {
		go old.Close()
	}
	var c *smb.Client
	if a.smb.dial != nil {
		c = smb.NewWithDial(srv.server(), a.smb.dial)
	} else {
		c = smb.New(srv.server())
	}
	a.smb.clients[srv.ID] = c
	return c
}

func (a *app) upsertSMB(s savedSMB) {
	if s.ID == "" {
		s.ID = newLocalID()
	}
	a.smb.mu.Lock()
	replaced := false
	for i := range a.smb.servers {
		if a.smb.servers[i].ID != s.ID {
			continue
		}
		a.smb.servers[i] = s
		replaced = true
		break
	}
	if !replaced {
		a.smb.servers = append(a.smb.servers, s)
	}
	if old := a.smb.clients[s.ID]; old != nil {
		delete(a.smb.clients, s.ID)
		go old.Close()
	}
	servers := slices.Clone(a.smb.servers)
	a.smb.mu.Unlock()
	if err := a.saveSMBServers(servers); err != nil {
		a.status = "保存 SMB 失败：" + err.Error()
	}
}

func (a *app) removeSMB(id string) {
	a.smb.mu.Lock()
	if cancel := a.smb.scanCancel[id]; cancel != nil {
		cancel()
		delete(a.smb.scanCancel, id)
	}
	if a.smb.scanGen == nil {
		a.smb.scanGen = map[string]uint64{}
	}
	a.smb.scanGen[id]++
	var removed savedSMB
	kept := a.smb.servers[:0]
	for _, s := range a.smb.servers {
		if s.ID == id {
			removed = s
			continue
		}
		kept = append(kept, s)
	}
	a.smb.servers = kept
	if old := a.smb.clients[id]; old != nil {
		delete(a.smb.clients, id)
		go old.Close()
	}
	servers := slices.Clone(a.smb.servers)
	a.smb.mu.Unlock()
	if a.proxy != nil {
		a.proxy.RevokeSMBServer(id)
	}
	if a.playingSMBServer == id {
		a.leavePlayer()
	}
	if a.smb.path != "" {
		_ = os.Remove(smbIndexPath(a.smb.path, id))
	}
	delete(a.smb.indexes, id)
	delete(a.smb.haveIndex, id)
	if err := a.saveSMBServers(servers); err != nil {
		a.status = "移除 SMB 失败：" + err.Error()
		return
	}
	if a.smb.activeID == id {
		a.closeSMBBrowse()
		if a.route() == routeSMB {
			a.switchTab(routeSources)
		}
	}
	name := removed.Share
	if name == "" {
		name = "SMB"
	}
	a.setNotice("已移除「" + name + "」")
}

func (a *app) closeSMBClients() {
	a.smb.mu.Lock()
	for _, cancel := range a.smb.scanCancel {
		cancel()
	}
	a.smb.scanCancel = nil
	clients := a.smb.clients
	a.smb.clients = nil
	a.smb.mu.Unlock()
	for _, c := range clients {
		_ = c.Close()
	}
}

func (a *app) openAddSMB(id string) {
	a.media.addErr = ""
	a.media.addPass = ""
	a.media.replaceID = ""
	a.media.addURL = ""
	a.media.addUser = ""
	a.media.addShare = ""
	a.media.addDomain = ""
	a.media.addKind = addKindSMB
	if srv, ok := a.smbServer(id); ok {
		a.media.replaceID = srv.ID
		a.media.addURL = srv.Address
		a.media.addShare = srv.Share
		a.media.addUser = srv.User
		a.media.addDomain = srv.Domain
	}
	a.media.addOpen = true
}

func (a *app) submitSMB() {
	if a.running(jobSMB) {
		return
	}
	srv := smb.Server{
		Address:  strings.TrimSpace(a.media.addURL),
		Share:    strings.TrimSpace(a.media.addShare),
		User:     strings.TrimSpace(a.media.addUser),
		Password: a.media.addPass,
		Domain:   strings.TrimSpace(a.media.addDomain),
	}
	if err := srv.Validate(); err != nil {
		a.media.addErr = err.Error()
		return
	}
	replaceID := a.media.replaceID
	saved := savedSMB{
		ID: replaceID, Address: srv.Address, Share: srv.Share,
		User: srv.User, Password: srv.Password, Domain: srv.Domain,
	}
	if saved.ID == "" {
		saved.ID = newLocalID()
	}
	dial := a.smb.dial
	a.media.addErr = ""
	a.run(jobSMB, "连接 SMB", func(ctx context.Context) (jobResult, error) {
		var client *smb.Client
		if dial != nil {
			client = smb.NewWithDial(srv, dial)
		} else {
			client = smb.New(srv)
		}
		if err := client.Dial(ctx); err != nil {
			_ = client.Close()
			return jobResult{}, err
		}
		if _, err := client.ReadDir(ctx, ""); err != nil {
			_ = client.Close()
			return jobResult{}, err
		}
		_ = client.Close()
		return jobResult{apply: func() {
			if a.media.addOpen && a.route() == routeHome {
				a.switchTab(routeSources)
			}
			a.upsertSMB(saved)
			a.media.addOpen = false
			a.media.addPass = ""
			a.media.addErr = ""
			a.sourcesTab = 2
			a.openSMB(saved.ID)
			a.startSMBScan(saved.ID)
			a.setNotice("已连接「" + saved.Share + "」")
		}}, nil
	}, func(err error) {
		a.media.addErr = strings.TrimPrefix(jobError("连接", err), "连接失败：")
		if a.media.addErr == "" {
			a.media.addErr = "连接失败"
		}
	})
}

func (a *app) openSMB(id string) {
	srv, ok := a.smbServer(id)
	if !ok {
		return
	}
	servers := a.smbServers()
	a.smb.activeID = id
	a.smb.stack = []smbCrumb{{Title: smbLabel(servers, srv), Mode: smbModeWorks}}
	a.smb.works = smb.Group(a.smb.indexes[id])
	a.smb.entries = nil
	a.smb.err = ""
	a.smb.scanning = false
	a.smb.selected = -1
	if a.route() != routeSMB {
		a.push(routeSMB)
	}
	if !a.smb.haveIndex[id] {
		a.startSMBScan(id)
	}
}

func (a *app) closeSMBBrowse() {
	a.cancelJob(jobSMB)
	a.smb.activeID = ""
	a.smb.stack = nil
	a.smb.works = nil
	a.smb.entries = nil
	a.smb.err = ""
	a.smb.scanning = false
}

func (a *app) smbCurrent() smbCrumb {
	if len(a.smb.stack) == 0 {
		return smbCrumb{Mode: smbModeWorks}
	}
	return a.smb.stack[len(a.smb.stack)-1]
}

func (a *app) smbBack() bool {
	if len(a.smb.stack) <= 1 {
		return false
	}
	a.smb.stack = a.smb.stack[:len(a.smb.stack)-1]
	a.clearArmed()
	top := a.smbCurrent()
	if top.Mode == smbModeFolder {
		a.loadSMBDir(top.Dir)
	}
	return true
}

func (a *app) showSMBWorks() {
	srv, ok := a.smbServer(a.smb.activeID)
	if !ok {
		return
	}
	a.smb.stack = []smbCrumb{{Title: smbLabel(a.smbServers(), srv), Mode: smbModeWorks}}
	a.smb.works = smb.Group(a.smb.indexes[a.smb.activeID])
	a.smb.err = ""
}

func (a *app) showSMBFolders() {
	srv, ok := a.smbServer(a.smb.activeID)
	if !ok {
		return
	}
	a.smb.stack = []smbCrumb{{Title: smbLabel(a.smbServers(), srv), Mode: smbModeFolder}}
	a.loadSMBDir("")
}

func (a *app) openSMBSeries(work smb.Work) {
	a.smb.stack = append(a.smb.stack, smbCrumb{Title: work.Title, Mode: smbModeSeries, Series: work.Key})
	a.clearArmed()
}

func (a *app) loadSMBDir(dir string) {
	id := a.smb.activeID
	srv, ok := a.smbServer(id)
	if !ok {
		return
	}
	dir = smb.Clean(dir)
	if len(a.smb.stack) > 0 {
		a.smb.stack[len(a.smb.stack)-1].Dir = dir
	}
	a.smb.entries = nil
	a.smb.err = ""
	a.run(jobSMB, "", func(ctx context.Context) (jobResult, error) {
		entries, err := a.smbClient(srv).ReadDir(ctx, dir)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			top := a.smbCurrent()
			if a.smb.activeID != id || top.Mode != smbModeFolder || smb.Clean(top.Dir) != dir {
				return
			}
			a.smb.entries = entries
			a.smb.err = ""
		}}, nil
	}, func(err error) {
		if a.smb.activeID == id {
			a.smb.err = strings.TrimPrefix(jobError("读取", err), "读取失败：")
		}
	})
}

func (a *app) startSMBScan(id string) {
	srv, ok := a.smbServer(id)
	if !ok {
		return
	}
	client := a.smbClient(srv)
	ctx, cancel := context.WithCancel(context.Background())
	a.smb.mu.Lock()
	if a.smb.scanGen == nil {
		a.smb.scanGen = map[string]uint64{}
	}
	if prev := a.smb.scanCancel[id]; prev != nil {
		prev()
	}
	if a.smb.scanCancel == nil {
		a.smb.scanCancel = map[string]context.CancelFunc{}
	}
	a.smb.scanGen[id]++
	gen := a.smb.scanGen[id]
	a.smb.scanCancel[id] = cancel
	a.smb.mu.Unlock()
	if a.smb.activeID == id {
		a.smb.scanning = true
		a.smb.err = ""
	}
	run := func() {
		files, truncated, err := client.Walk(ctx, "")
		apply := func() {
			if a.closed {
				return
			}
			a.smb.mu.Lock()
			current := a.smb.scanGen[id] == gen
			a.smb.mu.Unlock()
			if !current {
				return
			}
			if a.smb.activeID == id {
				a.smb.scanning = false
			}
			if err != nil {
				if a.smb.activeID == id && ctx.Err() == nil {
					a.smb.err = err.Error()
				}
				return
			}
			a.storeSMBIndex(id, files)
			if a.smb.activeID == id {
				a.smb.truncated = truncated
				a.smb.works = smb.Group(files)
				a.smb.err = ""
				a.queueSMBPosters(id, a.smb.works)
			}
		}
		if a.dispatch != nil {
			a.dispatch(apply)
		} else {
			apply()
		}
	}
	if a.dispatch == nil {
		run()
	} else {
		go run()
	}
}

func (a *app) queueSMBPosters(id string, works []smb.Work) {
	if a.preferences.DisableAutoLocalPoster {
		return
	}
	if a.localPoster.workerURL == "" && strings.TrimSpace(a.preferences.TMDBToken) == "" && a.localPoster.newSearcher == nil {
		return
	}
	searcher, err := a.localPoster.searcher(a.preferences.TMDBToken)
	if err != nil || searcher == nil {
		return
	}
	a.smb.mu.Lock()
	if a.smb.posterGen == nil {
		a.smb.posterGen = map[string]uint64{}
	}
	a.smb.posterGen[id]++
	gen := a.smb.posterGen[id]
	a.smb.mu.Unlock()
	works = slices.Clone(works)
	run := func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		for _, work := range works {
			a.smb.mu.Lock()
			current := a.smb.posterGen[id] == gen && !a.closed
			a.smb.mu.Unlock()
			if !current {
				return
			}
			kind := tmdb.Movie
			if work.Kind == smb.KindSeries {
				kind = tmdb.TV
			}
			poster, stop := lookupExactPoster(ctx, searcher, work.Title, work.Year, kind)
			if stop {
				return
			}
			if poster == "" {
				continue
			}
			key := work.Key
			apply := func() {
				a.smb.mu.Lock()
				defer a.smb.mu.Unlock()
				if a.smb.posterGen[id] != gen {
					return
				}
				if a.smb.posters == nil {
					a.smb.posters = map[string]string{}
				}
				a.smb.posters[id+"\n"+key] = poster
			}
			if a.dispatch != nil {
				a.dispatch(apply)
			} else {
				apply()
			}
		}
	}
	if a.dispatch == nil {
		run()
	} else {
		go run()
	}
}

func lookupExactPoster(ctx context.Context, searcher localPosterSearcher, title, year string, kind tmdb.Kind) (string, bool) {
	matches, err := searcher.Search(ctx, title, year, kind)
	if err != nil {
		return "", posterLookupStop(err)
	}
	if m, ok := exactLocalPoster(title, year, matches); ok {
		return m.PosterURL, false
	}
	if year == "" {
		return "", false
	}
	matches, err = searcher.Search(ctx, title, "", kind)
	if err != nil {
		return "", posterLookupStop(err)
	}
	if m, ok := exactLocalPoster(title, "", matches); ok {
		return m.PosterURL, false
	}
	return "", false
}

func posterLookupStop(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "过多") || strings.Contains(err.Error(), "暂不可用"))
}

func (a *app) smbPoster(id, key string) string {
	a.smb.mu.Lock()
	defer a.smb.mu.Unlock()
	return a.smb.posters[id+"\n"+key]
}

func (a *app) smbWork(key string) (smb.Work, bool) {
	for _, work := range a.smb.works {
		if work.Key == key {
			return work, true
		}
	}
	for _, work := range smb.Group(a.smb.indexes[a.smb.activeID]) {
		if work.Key == key {
			return work, true
		}
	}
	return smb.Work{}, false
}

func (a *app) ensureSMBProxy() (*proxy.Proxy, error) {
	p, err := a.ensureProxy()
	if err != nil {
		return nil, err
	}
	p.RegisterSMBOpener(a.openSMBForProxy)
	return p, nil
}

func (a *app) openSMBForProxy(ctx context.Context, id, path string) (proxy.SMBFile, error) {
	srv, ok := a.smbServer(id)
	if !ok {
		return nil, fmt.Errorf("这台 SMB 已移除")
	}
	return a.smbClient(srv).Open(ctx, path)
}

func (a *app) playSMBFile(srv savedSMB, path, title, episode, fileName, pic string, at time.Duration) {
	if fileName == "" {
		fileName = smb.Base(path)
	}
	if !smb.IsVideo(fileName) {
		a.status = "小幕不支持打开该文件格式，请选择常见视频文件（如 mp4、mkv、mov、ts、flv 等）"
		return
	}
	if title == "" {
		title = smb.ParseName(fileName).Title
	}
	if title == "" {
		title = fileName
	}
	if episode == "" {
		episode = "正片"
	}
	a.run(jobPlay, "准备播放", func(ctx context.Context) (jobResult, error) {
		f, err := a.smbClient(srv).Open(ctx, path)
		if err != nil {
			return jobResult{}, err
		}
		_ = f.Close()
		return jobResult{apply: func() {
			pxy, err := a.ensureSMBProxy()
			if err != nil {
				a.status = "代理启动失败：" + err.Error()
				return
			}
			token, err := pxy.IssueSMBFile(srv.ID, smb.Clean(path))
			if err != nil {
				a.status = err.Error()
				return
			}
			player, err := a.openMediaURL(pxy.WrapSMB(token))
			if err != nil {
				pxy.RevokeSMBFile(token)
				if a.status == "" {
					a.status = "无法打开：" + err.Error()
				}
				return
			}
			if a.player != nil && a.playingSMB {
				a.history.noted = time.Time{}
				a.recordHistory(a.player, time.Now())
				a.flushHistory()
			}
			a.adoptPlayer(player)
			a.playingSMB = true
			a.playingSMBToken = token
			a.playingSMBServer = srv.ID
			a.playingSMBPath = smb.Clean(path)
			a.playingSMBFile = fileName
			a.playingSMBName = title
			a.playingSMBEpisode = episode
			a.playingSMBOrigin = smbLabel(a.smbServers(), srv)
			a.playingSMBPic = pic
			a.playingName = title
			if episode != "正片" {
				a.playingName = strings.TrimSpace(title + " · " + episode)
			}
			a.resumeAt = at
			a.status = "正在播放"
			a.revealContinueWatchingKey(smbHistoryKey(srv.ID, a.playingSMBPath))
			a.syncNowPlaying()
			a.danmaku.title, a.danmaku.query, a.danmaku.preferredAnime = "", "", ""
			a.startDanmaku()
		}}, nil
	}, func(err error) {
		a.status = jobError("播放", err)
	})
}

func (a *app) resumeSMB(e historyEntry) {
	srv, ok := a.smbServerForHistory(e)
	if !ok {
		a.status = "这台 SMB 已移除，重新添加后可继续播放"
		return
	}
	var at time.Duration
	if !e.finished() && e.Position > 0 {
		at = time.Duration(e.Position * float64(time.Second))
	}
	a.playSMBFile(srv, e.VideoID, e.Name, e.Episode, smb.Base(e.VideoID), e.Pic, at)
}

func (a *app) clearPlayingSMB() {
	token := a.playingSMBToken
	a.playingSMB = false
	a.playingSMBToken = ""
	a.playingSMBServer = ""
	a.playingSMBPath = ""
	a.playingSMBFile = ""
	a.playingSMBName = ""
	a.playingSMBEpisode = ""
	a.playingSMBOrigin = ""
	a.playingSMBPic = ""
	if token != "" && a.proxy != nil {
		a.proxy.RevokeSMBFile(token)
	}
}

func smbHistoryKey(serverID, path string) string {
	return "smb:" + serverID + ":" + smb.Clean(path)
}

func (a *app) smbLibraryView(c *ui.Context) {
	p := paletteFor(c)
	srv, ok := a.smbServer(a.smb.activeID)
	if !ok {
		emptyState(c, "这台 SMB 已移除", "回到片源管理可以再添加一台。")
		return
	}
	top := a.smbCurrent()
	ui.Column(c).Fill().Gap(12).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			worksOn := top.Mode == smbModeWorks || top.Mode == smbModeSeries
			if a.smbModeButton(c, "作品", worksOn).Clicked() {
				a.showSMBWorks()
			}
			if a.smbModeButton(c, "文件夹", top.Mode == smbModeFolder).Clicked() && top.Mode != smbModeFolder {
				a.showSMBFolders()
			}
			ui.Spacer(c)
			if a.smb.scanning {
				ui.Text(c, "正在扫描…").FontSize(12.5).TextColor(p.textMuted)
			} else if a.smb.truncated {
				ui.Text(c, "索引已达到上限").FontSize(12.5).TextColor(p.textMuted)
			}
			label := "刷新"
			if a.smb.scanning {
				label = "扫描中…"
			}
			if glassButton(c, label).Disabled(a.smb.scanning).Clicked() {
				a.startSMBScan(srv.ID)
			}
		})
		switch top.Mode {
		case smbModeFolder:
			a.smbFolderView(c)
		case smbModeSeries:
			a.smbEpisodeView(c, top.Series)
		default:
			a.smbWorksView(c)
		}
	})
}

func (a *app) smbModeButton(c *ui.Context, label string, selected bool) ui.Element {
	if selected {
		return primaryButton(c, label)
	}
	return ghostButton(c, label)
}

func (a *app) smbWorksView(c *ui.Context) {
	works := a.smb.works
	if a.smb.scanning && len(works) == 0 {
		p := paletteFor(c)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			loadingIndicator(c, 14, p.textMuted)
			ui.Text(c, "正在扫描共享里的视频…").FontSize(13).TextColor(p.textMuted)
		})
		return
	}
	if len(works) == 0 {
		if a.smb.err != "" {
			emptyState(c, "没有完成扫描", a.smb.err)
			return
		}
		if !a.smb.haveIndex[a.smb.activeID] {
			emptyState(c, "还没有索引", "点刷新后，小幕会在后台找出视频并分成电影和剧集。")
			return
		}
		emptyState(c, "没有发现视频", "共享里没有可播放的视频。可以改看文件夹。")
		return
	}
	m := &a.smb
	m.grid.Selected = &m.selected
	m.grid.Label = func(i int) string {
		if i < 0 || i >= len(works) {
			return ""
		}
		return works[i].Title
	}
	m.grid.Key = func(i int) any {
		if i < 0 || i >= len(works) {
			return i
		}
		return works[i].Key
	}
	open := func(work smb.Work) {
		if work.Kind == smb.KindSeries {
			a.openSMBSeries(work)
			return
		}
		a.playSMBFile(a.mustSMB(), work.Path, work.Title, "正片", work.Name, a.smbPoster(a.smb.activeID, work.Key), a.smbResumeAt(work.Path))
	}
	grid := ui.GridView(c, &m.grid, len(works), 152, 252, func(i int) {
		work := works[i]
		video := a.smbWorkVideo(work)
		card := a.videoCard(c, video, "", false).Label(video.Name).Tooltip(video.Name).Role(ui.RoleButton)
		if card.Clicked() {
			open(work)
		}
	}).Gap(14).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Grow(1).FillWidth()
	if grid.Submitted() && m.selected >= 0 && m.selected < len(works) {
		work := works[m.selected]
		m.selected = -1
		open(work)
	}
}

func (a *app) smbWorkVideo(work smb.Work) catalog.Video {
	kind := "电影"
	if work.Kind == smb.KindSeries {
		kind = "剧集"
	}
	return catalog.Video{
		ID:   catalog.ID(work.Key),
		Name: work.Title,
		Pic:  a.smbPoster(a.smb.activeID, work.Key),
		Year: work.Year,
		Type: kind,
	}
}

func (a *app) smbEpisodeView(c *ui.Context, key string) {
	work, ok := a.smbWork(key)
	if !ok {
		emptyState(c, "找不到这部剧", "刷新索引后再打开。")
		return
	}
	p := paletteFor(c)
	ui.Text(c, fmt.Sprintf("%d 集", len(work.Episodes))).FontSize(12.5).TextColor(p.textMuted)
	ui.Scroll(c).Key("smb-episodes").Grow(1).FillWidth().MinHeight(0).Gap(8).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Children(func() {
		for _, ep := range work.Episodes {
			label := ep.Label
			if ep.Name != "" {
				label = strings.TrimSpace(label + "  " + ep.Name)
			}
			row := ui.Row(c).Key("smb-ep-"+ep.Path).FillWidth().Padding(10, 12).Gap(10).AlignItems(ui.Center).
				Cursor(ui.CursorPointer).Label("播放 " + label)
			applyInteractiveSurface(row, p, 10, row.Hovered())
			episode := ep
			row.Children(func() {
				ui.Text(c, label).FontSize(14).SingleLine().Grow(1).MinWidth(0)
			})
			if row.Clicked() {
				a.playSMBFile(a.mustSMB(), episode.Path, work.Title, episode.Label, episode.Name, a.smbPoster(a.smb.activeID, work.Key), a.smbResumeAt(episode.Path))
			}
		}
	})
}

func (a *app) smbFolderView(c *ui.Context) {
	p := paletteFor(c)
	if len(a.smb.stack) > 1 || a.smbCurrent().Dir != "" {
		a.smbFolderCrumbs(c)
	}
	if a.running(jobSMB) && len(a.smb.entries) == 0 && a.smb.err == "" {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			loadingIndicator(c, 14, p.textMuted)
			ui.Text(c, "正在读取文件夹…").FontSize(13).TextColor(p.textMuted)
		})
		return
	}
	if a.smb.err != "" && len(a.smb.entries) == 0 {
		emptyState(c, "没有读到文件夹", a.smb.err)
		return
	}
	if len(a.smb.entries) == 0 {
		emptyState(c, "这个文件夹是空的", "里面没有子文件夹或可播放的视频。")
		return
	}
	ui.Scroll(c).Key("smb-folders").Grow(1).FillWidth().MinHeight(0).Gap(8).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Children(func() {
		for _, entry := range a.smb.entries {
			item := entry
			label := item.Name
			if item.IsDir {
				label = item.Name + "  文件夹"
			}
			row := ui.Row(c).Key("smb-file-"+smb.Join(a.smbCurrent().Dir, item.Name)).FillWidth().Padding(10, 12).AlignItems(ui.Center).
				Cursor(ui.CursorPointer).Label(label)
			applyInteractiveSurface(row, p, 10, row.Hovered())
			row.Children(func() {
				ui.Text(c, item.Name).FontSize(14).SingleLine().Grow(1).MinWidth(0)
				hint := "视频"
				if item.IsDir {
					hint = "文件夹"
				}
				ui.Text(c, hint).FontSize(12).TextColor(p.textMuted).Shrink(0)
			})
			if row.Clicked() {
				if item.IsDir {
					a.smb.stack = append(a.smb.stack, smbCrumb{
						Title: item.Name,
						Mode:  smbModeFolder,
						Dir:   smb.Join(a.smbCurrent().Dir, item.Name),
					})
					a.loadSMBDir(a.smbCurrent().Dir)
					return
				}
				path := smb.Join(a.smbCurrent().Dir, item.Name)
				meta := smb.ParseName(item.Name)
				title := meta.Title
				episode := "正片"
				if meta.Series {
					episode = meta.Label
				}
				a.playSMBFile(a.mustSMB(), path, title, episode, item.Name, "", a.smbResumeAt(path))
			}
		}
	})
}

func (a *app) smbFolderCrumbs(c *ui.Context) {
	p := paletteFor(c)
	stack := a.smb.stack
	ui.ScrollHorizontal(c.Key("smb-path")).Label("文件夹路径").FillWidth().Height(32).Gap(6).
		AlignItems(ui.Center).Scrollbars(false).Children(func() {
		for i, crumb := range stack {
			if crumb.Mode != smbModeFolder {
				continue
			}
			title := crumb.Title
			if i == len(stack)-1 {
				ui.Text(c, title).FontSize(12.5).TextColor(p.textMuted).SingleLine().Shrink(0)
				break
			}
			if ghostButton(c.Key(i), title).Label("返回到 "+title).FontSize(12.5).Padding(4, 9).Shrink(0).Clicked() {
				a.smb.stack = a.smb.stack[:i+1]
				a.loadSMBDir(a.smb.stack[i].Dir)
			}
			ui.Icon(c, iconChevronRight).Size(10, 10).TextColor(p.textFaint).Shrink(0).PassThrough()
		}
	})
}

func (a *app) mustSMB() savedSMB {
	srv, _ := a.smbServer(a.smb.activeID)
	return srv
}

func (a *app) smbResumeAt(path string) time.Duration {
	key := smbHistoryKey(a.smb.activeID, path)
	for _, e := range a.history.entries {
		if !e.isNAS() || e.dedupKey() != key || e.finished() || e.Position <= 0 {
			continue
		}
		return time.Duration(e.Position * float64(time.Second))
	}
	return 0
}

func (a *app) smbSourceRow(c *ui.Context, srv savedSMB) {
	p := paletteFor(c)
	servers := a.smbServers()
	name := smbLabel(servers, srv)
	row := ui.Row(c).Key("smb-server-"+srv.ID).FillWidth().Padding(10, 12).Gap(10).AlignItems(ui.Center)
	applyInnerSurface(row, p, 10).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, name).FontSize(14).Bold().SingleLine()
			meta := "SMB"
			if srv.User != "" {
				meta += " · " + srv.User
			}
			ui.Text(c, meta).FontSize(12).TextColor(p.textMuted).SingleLine()
			ui.Text(c, srv.Address+" / "+srv.Share).FontSize(11.5).TextColor(p.textFaint).SingleLine().Selectable()
		})
		if glassButton(c, "进入").Label("进入 " + name).Clicked() {
			a.openSMB(srv.ID)
		}
		if glassButton(c, "重新连接").Label("重新连接 " + name).Clicked() {
			a.openAddSMB(srv.ID)
		}
		if a.armedDangerButton(c, "smb-remove-"+srv.ID, "移除", "确认移除？") {
			a.removeSMB(srv.ID)
		}
	})
}
