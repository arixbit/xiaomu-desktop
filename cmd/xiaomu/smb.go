package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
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
	Name     string `json:"name,omitempty"`
	User     string `json:"user"`
	Password string `json:"password"`
	Domain   string `json:"domain,omitempty"`
}

func (s savedSMB) server() smb.Server {
	return smb.Server{Address: s.Address, Share: s.Share, User: s.User, Password: s.Password, Domain: s.Domain}
}

func sameSMBAddress(first, second string) bool {
	withoutDefaultPort := func(address string) string {
		if host, port, err := net.SplitHostPort(address); err == nil && port == "445" {
			return host
		}
		return address
	}
	return strings.EqualFold(withoutDefaultPort(first), withoutDefaultPort(second))
}

func (s savedSMB) sameIdentity(other savedSMB) bool {
	return sameSMBAddress(s.Address, other.Address) && s.Share == other.Share && s.User == other.User && s.Domain == other.Domain
}

type smbCrumb struct {
	Title  string
	Mode   string
	Dir    string
	Series string
}

type smbPlaybackState struct {
	work          smb.Work
	list          *ui.ListState
	completedFrom time.Duration
}

type smbPosterTask struct {
	cancel context.CancelFunc
}

type smbUI struct {
	path    string
	servers []savedSMB

	mu         sync.Mutex
	clients    map[string]*smb.Client
	scanGen    map[string]uint64
	scanCancel map[string]context.CancelFunc
	dial       smb.DialFunc

	activeID    string
	stack       []smbCrumb
	works       []smb.Work
	entries     []smb.Entry
	err         string
	scanning    bool
	truncated   bool
	indexes     map[string][]smb.FileRef
	haveIndex   map[string]bool
	posters     map[string]string
	posterTasks map[string]*smbPosterTask
	grid        ui.GridState
	selected    int
}

func smbStorePath() (string, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "smb.json"), nil
}

type startupSMB struct {
	path    string
	servers []savedSMB
	indexes map[string][]smb.FileRef
	err     error
}

func readStartupSMB(path string) startupSMB {
	if path == "" {
		var err error
		path, err = smbStorePath()
		if err != nil {
			return startupSMB{}
		}
	}
	servers, err := readSMBServers(path)
	data := startupSMB{path: path, servers: servers, err: err}
	for _, srv := range servers {
		files, ok, err := readSMBIndex(smbIndexPath(path, srv.ID))
		if err != nil || !ok {
			continue
		}
		if data.indexes == nil {
			data.indexes = map[string][]smb.FileRef{}
		}
		data.indexes[srv.ID] = files
	}
	return data
}

func (a *app) applyStartupSMB(data startupSMB) {
	a.smb.path = data.path
	if data.err != nil {
		a.status = data.err.Error()
		return
	}
	a.smb.mu.Lock()
	a.smb.servers = data.servers
	a.smb.mu.Unlock()
	a.smb.indexes = data.indexes
	a.smb.haveIndex = make(map[string]bool, len(data.indexes))
	for id := range data.indexes {
		a.smb.haveIndex[id] = true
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
		s.Name = strings.TrimSpace(s.Name)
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
	return a.smbServerLocked(id)
}

func (a *app) smbServerLocked(id string) (savedSMB, bool) {
	for _, s := range a.smb.servers {
		if s.ID == id {
			return s, true
		}
	}
	return savedSMB{}, false
}

func smbHistoryTarget(e historyEntry) (addr, share string) {
	addr, share = strings.TrimSpace(e.Line), strings.TrimSpace(e.NASShare)
	if parsed, ok := smb.ParseSMBURL(e.ConfigURL); ok {
		if addr == "" {
			addr = parsed.Address
		}
		if share == "" {
			share = parsed.Share
		}
	}
	return addr, share
}

func (a *app) smbServerForHistory(e historyEntry) (savedSMB, bool) {
	addr, share := smbHistoryTarget(e)
	if e.SiteKey != "" && e.SiteKey != historyKindNAS {
		srv, ok := a.smbServer(e.SiteKey)
		if !ok || addr != "" && !sameSMBAddress(srv.Address, addr) || share != "" && srv.Share != share {
			return savedSMB{}, false
		}
		return srv, true
	}
	if addr == "" || share == "" {
		return savedSMB{}, false
	}
	var match savedSMB
	for _, srv := range a.smbServers() {
		if sameSMBAddress(srv.Address, addr) && srv.Share == share {
			if match.ID != "" {
				return savedSMB{}, false
			}
			match = srv
		}
	}
	return match, match.ID != ""
}

func smbLabel(servers []savedSMB, s savedSMB) string {
	if s.Name != "" {
		return s.Name
	}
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

func smbSearchLabels(servers []savedSMB) map[string]string {
	groups := make(map[string][]savedSMB)
	for _, srv := range servers {
		label := smbLabel(servers, srv)
		groups[label] = append(groups[label], srv)
	}
	labels := make(map[string]string, len(servers))
	for label, group := range groups {
		for _, srv := range group {
			labels[srv.ID] = label
			if len(group) > 1 {
				// Put the distinguishing part first on narrow poster cards.
				labels[srv.ID] = smbSearchQualifier(group, srv) + " · " + label
			}
		}
	}
	return labels
}

func smbSearchQualifier(group []savedSMB, srv savedSMB) string {
	qualifier := srv.Share
	for _, other := range group {
		if other.ID == srv.ID || !strings.EqualFold(other.Share, srv.Share) {
			continue
		}
		qualifier = srv.Address + " / " + srv.Share
		if sameSMBAddress(other.Address, srv.Address) {
			account := srv.User
			if account == "" {
				account = "访客"
			} else if srv.Domain != "" {
				account = srv.Domain + "\\" + account
			}
			return account + " · " + qualifier
		}
	}
	return qualifier
}

func (a *app) smbClient(id string) (*smb.Client, error) {
	a.smb.mu.Lock()
	defer a.smb.mu.Unlock()
	srv, ok := a.smbServerLocked(id)
	if !ok {
		return nil, fmt.Errorf("这台 SMB 已移除")
	}
	if a.smb.clients == nil {
		a.smb.clients = map[string]*smb.Client{}
	}
	if c := a.smb.clients[id]; c != nil {
		return c, nil
	}
	var c *smb.Client
	if a.smb.dial != nil {
		c = smb.NewWithDial(srv.server(), a.smb.dial)
	} else {
		c = smb.New(srv.server())
	}
	a.smb.clients[id] = c
	return c, nil
}

func (a *app) commitSMBShare(s savedSMB, replaceID string) (savedSMB, error) {
	servers := a.smbServers()
	var previous savedSMB
	if replaceID != "" {
		i := slices.IndexFunc(servers, func(candidate savedSMB) bool { return candidate.ID == replaceID })
		if i < 0 {
			return savedSMB{}, fmt.Errorf("这台 SMB 已移除")
		}
		previous = servers[i]
		if previous.sameIdentity(s) {
			s.ID = previous.ID
		} else {
			s.ID = newLocalID()
			if err := a.bindRetiringSMBHistory(previous, servers); err != nil {
				return savedSMB{}, err
			}
		}
		servers[i] = s
	} else {
		s.ID = newLocalID()
		servers = append(servers, s)
	}
	if err := a.saveSMBServers(servers); err != nil {
		return savedSMB{}, fmt.Errorf("保存 SMB 失败：%w", err)
	}
	a.smb.mu.Lock()
	a.smb.servers = servers
	if old := a.smb.clients[s.ID]; old != nil && old.Server != s.server() {
		delete(a.smb.clients, s.ID)
		go old.Close()
	}
	a.smb.mu.Unlock()
	if previous.ID != "" && previous.ID != s.ID {
		a.retireSMB(previous.ID)
	}
	return s, nil
}

// bindRetiringSMBHistory keeps legacy endpoint-only records with the old
// share identity before a reconnect or removal can make them resolve elsewhere.
func (a *app) bindRetiringSMBHistory(srv savedSMB, servers []savedSMB) error {
	var count int
	for _, candidate := range servers {
		if sameSMBAddress(candidate.Address, srv.Address) && candidate.Share == srv.Share {
			count++
		}
	}
	h := a.history
	h.entries = slices.Clone(h.entries)
	boundID := srv.ID
	changed := false
	for i, entry := range h.entries {
		if !entry.isNAS() || entry.SiteKey != "" && entry.SiteKey != historyKindNAS {
			continue
		}
		addr, share := smbHistoryTarget(entry)
		if !sameSMBAddress(srv.Address, addr) || srv.Share != share {
			continue
		}
		if count > 1 && boundID == srv.ID {
			// This legacy record had more than one possible account. Leave it
			// unavailable even if only one account remains after the change.
			boundID = newLocalID()
		}
		h.entries[i].SiteKey = boundID
		changed = true
	}
	if !changed {
		return nil
	}
	h.byTitle, h.rowsCache, h.dirty = nil, nil, true
	if err := h.flush(); err != nil {
		return fmt.Errorf("保存 SMB 播放历史失败：%w", err)
	}
	a.history = h
	return nil
}

func (a *app) retireSMB(id string) {
	a.cancelSMBPosters(id)
	a.smb.mu.Lock()
	if cancel := a.smb.scanCancel[id]; cancel != nil {
		cancel()
		delete(a.smb.scanCancel, id)
	}
	if a.smb.scanGen == nil {
		a.smb.scanGen = map[string]uint64{}
	}
	a.smb.scanGen[id]++
	if old := a.smb.clients[id]; old != nil {
		delete(a.smb.clients, id)
		go old.Close()
	}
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
	if a.smb.activeID == id {
		a.closeSMBBrowse()
	}
}

func (a *app) removeSMB(id string) {
	servers := a.smbServers()
	i := slices.IndexFunc(servers, func(srv savedSMB) bool { return srv.ID == id })
	if i < 0 {
		return
	}
	removed := servers[i]
	if err := a.bindRetiringSMBHistory(removed, servers); err != nil {
		a.status = err.Error()
		return
	}
	servers = slices.Delete(servers, i, i+1)
	if err := a.saveSMBServers(servers); err != nil {
		a.status = "移除 SMB 失败：" + err.Error()
		return
	}
	a.smb.mu.Lock()
	a.smb.servers = servers
	a.smb.mu.Unlock()
	a.retireSMB(id)
	if a.smb.activeID == "" && a.route() == routeSMB {
		a.switchTab(routeSources)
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
	a.cancelJob(jobMediaConnect)
	a.media.addErr = ""
	a.media.addPass = ""
	a.media.replaceID = ""
	a.media.addURL = ""
	a.media.addUser = ""
	a.media.addShare = ""
	a.media.addName = ""
	a.media.addDomain = ""
	a.media.addKind = addKindSMB
	if srv, ok := a.smbServer(id); ok {
		a.media.replaceID = srv.ID
		a.media.addURL = srv.Address
		a.media.addShare = srv.Share
		a.media.addName = srv.Name
		a.media.addUser = srv.User
		a.media.addDomain = srv.Domain
	}
	a.media.addOpen = true
}

func normalizeSMBAddress(raw string) (string, error) {
	address := strings.TrimSpace(raw)
	if !strings.Contains(address, "://") {
		return strings.TrimSuffix(address, "/"), nil
	}
	u, err := url.Parse(address)
	if err != nil || !strings.EqualFold(u.Scheme, "smb") || u.Hostname() == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("请填写主机名、IP 或 smb:// 开头的主机地址")
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("SMB 地址只填主机，共享名单独填写")
	}
	return u.Host, nil
}

func (a *app) submitSMB() {
	if !a.media.addOpen || a.running(jobMediaConnect) {
		return
	}
	address, err := normalizeSMBAddress(a.media.addURL)
	if err != nil {
		a.media.addErr = err.Error()
		return
	}
	srv := smb.Server{
		Address:  address,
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
		Address: srv.Address, Share: srv.Share, Name: strings.TrimSpace(a.media.addName),
		User: srv.User, Password: srv.Password, Domain: srv.Domain,
	}
	dial := a.smb.dial
	a.media.addErr = ""
	a.run(jobMediaConnect, "连接 SMB", func(ctx context.Context) (jobResult, error) {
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
			if !a.media.addOpen {
				return
			}
			committed, err := a.commitSMBShare(saved, replaceID)
			if err != nil {
				a.media.addErr = err.Error()
				return
			}
			if a.route() == routeHome {
				a.switchTab(routeSources)
			}
			a.media.addOpen = false
			a.media.addPass = ""
			a.media.addErr = ""
			a.sourcesTab = 2
			hadIndex := a.smb.haveIndex[committed.ID]
			a.openSMB(committed.ID)
			if hadIndex {
				a.startSMBScan(committed.ID)
			}
			a.setNotice("已连接「" + committed.Share + "」")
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
	if id == "" {
		return
	}
	dir = smb.Clean(dir)
	if len(a.smb.stack) > 0 {
		a.smb.stack[len(a.smb.stack)-1].Dir = dir
	}
	a.smb.entries = nil
	a.smb.err = ""
	a.run(jobSMB, "", func(ctx context.Context) (jobResult, error) {
		client, err := a.smbClient(id)
		if err != nil {
			return jobResult{}, err
		}
		entries, err := client.ReadDir(ctx, dir)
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
	client, err := a.smbClient(id)
	if err != nil {
		return
	}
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

// cancelSMBPosters stops one share's requests, or all of them if id is empty.
func (a *app) cancelSMBPosters(id string) {
	a.smb.mu.Lock()
	defer a.smb.mu.Unlock()
	if id != "" {
		if task := a.smb.posterTasks[id]; task != nil {
			task.cancel()
			delete(a.smb.posterTasks, id)
		}
		return
	}
	for _, task := range a.smb.posterTasks {
		task.cancel()
	}
	clear(a.smb.posterTasks)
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
	ctx, cancel := context.WithCancel(context.Background())
	task := &smbPosterTask{cancel: cancel}
	a.smb.mu.Lock()
	if a.smb.posterTasks == nil {
		a.smb.posterTasks = map[string]*smbPosterTask{}
	}
	if previous := a.smb.posterTasks[id]; previous != nil {
		previous.cancel()
	}
	a.smb.posterTasks[id] = task
	a.smb.mu.Unlock()
	works = slices.Clone(works)
	run := func() {
		defer cancel()
		for _, work := range works {
			if ctx.Err() != nil {
				return
			}
			kind := tmdb.Movie
			if work.Kind == smb.KindSeries {
				kind = tmdb.TV
			}
			poster, stop := lookupExactPoster(ctx, searcher, work.Title, work.Year, kind)
			if stop || ctx.Err() != nil {
				return
			}
			if poster == "" {
				continue
			}
			key := work.Key
			apply := func() {
				a.smb.mu.Lock()
				defer a.smb.mu.Unlock()
				// UI callbacks can drain after the worker finishes. Reject
				// only those from a canceled or superseded lookup.
				if a.smb.posterTasks[id] != task {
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
	client, err := a.smbClient(id)
	if err != nil {
		return nil, err
	}
	return client.Open(ctx, path)
}

func (a *app) hasSMBSeries() bool {
	return a.playingSMB && len(a.smbPlayback.work.Episodes) > 0
}

func (a *app) currentSMBEpisodeIndex() int {
	return slices.IndexFunc(a.smbPlayback.work.Episodes, func(ep smb.Episode) bool {
		return ep.Path == a.playingSMBPath
	})
}

func (a *app) adjacentSMBEpisodeIndex(offset int) (int, bool) {
	current := a.currentSMBEpisodeIndex()
	next := current + offset
	return next, a.hasSMBSeries() && current >= 0 && next >= 0 && next < len(a.smbPlayback.work.Episodes)
}

func (a *app) indexedSMBSeries(id, path string) (smb.Work, int, bool) {
	path = smb.Clean(path)
	works := a.smb.works
	if id != a.smb.activeID || works == nil {
		works = smb.Group(a.smb.indexes[id])
	}
	for _, work := range works {
		if index := slices.IndexFunc(work.Episodes, func(ep smb.Episode) bool { return ep.Path == path }); index >= 0 {
			return work, index, true
		}
	}
	return smb.Work{}, -1, false
}

func (a *app) playSMBEpisode(index int, automatic bool) {
	work := a.smbPlayback.work
	if a.player == nil || !a.hasSMBSeries() || index < 0 || index >= len(work.Episodes) ||
		index == a.currentSMBEpisodeIndex() || a.running(jobPlay) {
		return
	}
	srv, ok := a.smbServer(a.playingSMBServer)
	if !ok {
		a.status = "这台 SMB 已移除，重新添加后可继续播放"
		return
	}
	a.openSMBEpisode(srv, work, work.Episodes[index], a.playingSMBPic, 0, automatic)
}

func (a *app) openSMBEpisode(srv savedSMB, work smb.Work, episode smb.Episode, pic string, at time.Duration, automatic bool) {
	if pic == "" {
		pic = a.smbPoster(srv.ID, work.Key)
	}
	a.openSMBFile(srv, episode.Path, work.Title, episode.Label, episode.Name, pic, at, work, automatic)
}

func (a *app) playSMBFile(srv savedSMB, path, title, episode, fileName, pic string, at time.Duration) {
	if work, index, ok := a.indexedSMBSeries(srv.ID, path); ok {
		a.openSMBEpisode(srv, work, work.Episodes[index], pic, at, false)
		return
	}
	a.openSMBFile(srv, path, title, episode, fileName, pic, at, smb.Work{}, false)
}

func (a *app) openSMBFile(srv savedSMB, path, title, episode, fileName, pic string, at time.Duration, work smb.Work, automatic bool) {
	if a.closed {
		return
	}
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
	previous := a.player
	if automatic {
		if duration := previous.Duration(); duration > 0 {
			a.smbPlayback.completedFrom = max(previous.Position(), time.Nanosecond)
			a.noteSMBPlayback(duration.Seconds(), duration.Seconds(), time.Now())
			a.flushHistory()
		}
		a.autoNextPending = true
	}
	stopAutoNext := func() {
		if automatic && a.player == previous && a.autoNextPending && !a.running(jobPlay) {
			a.autoNextPending, a.autoNextCanceled = false, true
		}
	}
	a.run(jobPlay, "准备播放", func(ctx context.Context) (jobResult, error) {
		client, err := a.smbClient(srv.ID)
		if err != nil {
			return jobResult{discard: stopAutoNext}, err
		}
		f, err := client.Open(ctx, path)
		if err != nil {
			return jobResult{discard: stopAutoNext}, err
		}
		_ = f.Close()
		return jobResult{discard: stopAutoNext, apply: func() {
			current, ok := a.smbServer(srv.ID)
			if !ok {
				stopAutoNext()
				a.status = "这台 SMB 已移除，重新添加后可继续播放"
				return
			}
			srv = current
			pxy, err := a.ensureSMBProxy()
			if err != nil {
				stopAutoNext()
				a.status = "代理启动失败：" + err.Error()
				return
			}
			token, err := pxy.IssueSMBFile(srv.ID, smb.Clean(path))
			if err != nil {
				stopAutoNext()
				a.status = err.Error()
				return
			}
			player, err := a.openMediaURL(pxy.WrapSMB(token))
			if err != nil {
				stopAutoNext()
				pxy.RevokeSMBFile(token)
				if a.status == "" {
					a.status = "无法打开：" + err.Error()
				}
				return
			}
			replacing := a.player != nil && a.playingSMB
			sameSeries := replacing && srv.ID == a.playingSMBServer && work.Key != "" && work.Key == a.smbPlayback.work.Key
			list := a.smbPlayback.list
			panelOpen, panelTouched := a.panelOpen, a.panelTouched
			panelSkipOpen, panelWasShown := a.panelSkipOpen, a.panelWasShown
			if replacing && !a.autoNextPending && a.player.Ready() && a.player.Err() == nil && a.resumeAt == 0 {
				a.history.noted = time.Time{}
				a.recordHistory(a.player, time.Now())
				a.flushHistory()
			}
			a.adoptPlayer(player)
			a.history.noted = time.Time{}
			a.playingLive, a.playingDirect = false, false
			a.playingSMB = true
			if len(work.Episodes) > 0 {
				a.smbPlayback = smbPlaybackState{work: work, list: &ui.ListState{}}
				if sameSeries {
					a.smbPlayback.list = list
					a.panelOpen, a.panelTouched = panelOpen, panelTouched
					a.panelSkipOpen, a.panelWasShown = panelSkipOpen, panelWasShown
				}
			}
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
		stopAutoNext()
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
	if work, index, ok := a.indexedSMBSeries(srv.ID, e.VideoID); ok {
		if e.finished() && index+1 < len(work.Episodes) {
			index++
		}
		a.openSMBEpisode(srv, work, work.Episodes[index], e.Pic, at, false)
		return
	}
	a.openSMBFile(srv, e.VideoID, e.Name, e.Episode, smb.Base(e.VideoID), e.Pic, at, smb.Work{}, false)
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
	a.smbPlayback = smbPlaybackState{}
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
			ui.Text(c, "正在扫描共享里的视频…").FontSize(12.5).TextColor(p.textMuted)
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
		a.playSMBFile(a.mustSMB(), work.Path, work.Title, "正片", work.Name, a.smbPoster(a.smb.activeID, work.Key), a.smbResumeAt(a.smb.activeID, work.Path))
	}
	grid := ui.GridView(c, &m.grid, len(works), 152, 252, func(i int) {
		work := works[i]
		video := a.smbWorkVideo(a.smb.activeID, work)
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

func (a *app) smbWorkVideo(serverID string, work smb.Work) catalog.Video {
	kind := "电影"
	if work.Kind == smb.KindSeries {
		kind = "剧集"
	}
	return catalog.Video{
		ID:   catalog.ID(work.Key),
		Name: work.Title,
		Pic:  a.smbPoster(serverID, work.Key),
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
	a.smbEpisodeList(c, a.mustSMB(), work)
}

func (a *app) smbEpisodeList(c *ui.Context, srv savedSMB, work smb.Work) {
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
			applyInteractiveSurface(row, p, 9, row.Hovered())
			episode := ep
			row.Children(func() {
				ui.Text(c, label).FontSize(14).SingleLine().Grow(1).MinWidth(0)
			})
			if row.Clicked() {
				a.openSMBEpisode(srv, work, episode, "", a.smbResumeAt(srv.ID, episode.Path), false)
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
			ui.Text(c, "正在读取文件夹…").FontSize(12.5).TextColor(p.textMuted)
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
			applyInteractiveSurface(row, p, 9, row.Hovered())
			row.Children(func() {
				ui.Text(c, item.Name).FontSize(14).SingleLine().Grow(1).MinWidth(0)
				hint := "视频"
				if item.IsDir {
					hint = "文件夹"
				}
				ui.Text(c, hint).FontSize(12.5).TextColor(p.textMuted).Shrink(0)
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
				a.playSMBFile(a.mustSMB(), path, title, episode, item.Name, "", a.smbResumeAt(a.smb.activeID, path))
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

func (a *app) smbResumeAt(serverID, path string) time.Duration {
	key := smbHistoryKey(serverID, path)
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
			ui.Text(c, meta).FontSize(12.5).TextColor(p.textMuted).SingleLine()
			ui.Text(c, srv.Address+" / "+srv.Share).FontSize(11).TextColor(p.textFaint).SingleLine().Selectable()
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
