package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	updatenative "github.com/egoist/mygo/plugins/updater/native"
	"github.com/egoist/mygo/ui"
)

const projectURL = "https://github.com/arixbit/xiaomu-desktop"
const updateReleaseDownloadBase = projectURL + "/releases/latest/download/"

var errInsecureUpdateRedirect = errors.New("拒绝通过非 HTTPS 跳转下载更新")

// darwinArchUpdateSource routes macOS update checks to the running CPU's
// single-architecture manifest (update-darwin-arm64.json / amd64.json),
// allowing legacy Universal installations upgraded to this bridge release to
// migrate seamlessly onto per-architecture builds on the next update.
type darwinArchUpdateSource struct {
	baseURL   string
	arch      string
	client    *http.Client
	archive   *http.Client
	delays    []time.Duration
	partial   *updateResumeStore
	pub       ed25519.PublicKey
	mu        sync.Mutex
	artifacts map[string]updateArtifact
}

func newDarwinArchUpdateSource(arch string) *darwinArchUpdateSource {
	if arch != "arm64" && arch != "amd64" {
		return nil
	}
	return &darwinArchUpdateSource{
		baseURL: updateReleaseDownloadBase,
		arch:    arch,
		client:  httpx.NewStreamClient(30*time.Second, false),
		archive: newUpdateDownloadClient(),
		delays:  []time.Duration{time.Second, 2 * time.Second},
		pub:     updateSigningKey(),
	}
}

func (s *darwinArchUpdateSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	base := strings.TrimRight(s.baseURL, "/") + "/"
	primary := base + "update-darwin-" + s.arch + ".json"
	body, status, err := s.get(ctx, primary)
	if err != nil && status == http.StatusNotFound {
		body, _, err = s.get(ctx, base+"update-darwin-universal.json")
	}
	if err != nil {
		return nil, err
	}
	return s.noteManifest(body)
}

func (s *darwinArchUpdateSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	if s.partial != nil {
		if art, ok := s.knownArtifact(rawURL); ok {
			return s.partial.Open(ctx, s.archiveClient(), art, "xiaomu-updater")
		}
	}
	body, _, err := s.get(ctx, rawURL)
	return body, err
}

func (s *darwinArchUpdateSource) noteManifest(body io.ReadCloser) (io.ReadCloser, error) {
	data, err := io.ReadAll(io.LimitReader(body, updateMaxManifestSize+1))
	_ = body.Close()
	if err != nil {
		return nil, err
	}
	if int64(len(data)) <= updateMaxManifestSize {
		s.rememberManifest(data)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *darwinArchUpdateSource) rememberManifest(data []byte) {
	found := artifactsFromManifest(data, s.pub)
	if len(found) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.artifacts == nil {
		s.artifacts = map[string]updateArtifact{}
	}
	for key, art := range found {
		s.artifacts[key] = art
	}
}

func (s *darwinArchUpdateSource) knownArtifact(raw string) (updateArtifact, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if art, ok := s.artifacts[raw]; ok {
		return art, true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return updateArtifact{}, false
	}
	art, ok := s.artifacts[u.String()]
	return art, ok
}

func (s *darwinArchUpdateSource) archiveClient() *http.Client {
	if s.archive != nil {
		return s.archive
	}
	return newUpdateDownloadClient()
}

func (s *darwinArchUpdateSource) manifestClient() *http.Client {
	base := s.client
	if base == nil {
		base = httpx.SharedStreamClient()
	}
	policy := base.CheckRedirect
	return &http.Client{
		Transport: base.Transport,
		Jar:       base.Jar,
		Timeout:   base.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if err := updateResumeRedirect(req, via); err != nil {
				return err
			}
			if policy != nil {
				return policy(req, via)
			}
			return nil
		},
	}
}

func (s *darwinArchUpdateSource) get(ctx context.Context, rawURL string) (io.ReadCloser, int, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, err
	}
	if !allowedUpdateURL(u) {
		return nil, 0, fmt.Errorf("拒绝通过非 HTTPS 地址获取更新：%s", rawURL)
	}
	// The custom macOS source issues its own requests. Apply the same
	// transport policy without changing the shared client.
	client := s.manifestClient()
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, 0, err
		}
		// Keep User-Agent strictly ASCII: GitHub's release asset CDN rejects
		// non-ASCII User-Agent headers on cache misses.
		req.Header.Set("User-Agent", "xiaomu-updater")
		resp, err := client.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp.Body, resp.StatusCode, nil
		}
		status := 0
		var attemptErr error
		retryable := false
		if err != nil {
			attemptErr = err
			retryable = ctx.Err() == nil && !errors.Is(err, errInsecureUpdateRedirect)
		} else {
			status = resp.StatusCode
			httpx.DrainAndClose(resp.Body)
			attemptErr = fmt.Errorf("GET %s: %s", rawURL, resp.Status)
			retryable = status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
		}
		if !retryable || try >= len(s.delays) {
			return nil, status, attemptErr
		}
		timer := time.NewTimer(s.delays[try])
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, 0, ctx.Err()
		case <-timer.C:
		}
	}
}

func allowedUpdateURL(u *url.URL) bool {
	return u.Scheme == "https" || (u.Scheme == "http" && isUpdateLoopback(u.Hostname()))
}

func isUpdateLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// watchUpdates connects the existing background checks to the main window.
// Subscribe before reading so a check completed during startup is also shown.
func (a *app) watchUpdates() {
	refresh := func() { a.setAvailableUpdate(updater.AvailableVersion()) }
	a.window.OnClosed(updater.OnChange(refresh))
	refresh()
}

func (a *app) setAvailableUpdate(version string) {
	apply := func() {
		if !a.closed {
			a.availableUpdate = version
		}
	}
	if a.dispatch == nil {
		apply()
	} else {
		a.dispatch(apply)
	}
}

func updateButton(c *ui.Context, version string) ui.Element {
	p := paletteFor(c)
	label := "检查更新"
	if version != "" {
		label = "有新版本"
	}
	button := ui.ButtonBase(c.Key("side-act-update")).FillWidth().Height(34).Padding(0, 12).Gap(10).Radius(8).
		Justify(ui.Start).AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(label)
	bg := ui.Transparent
	fg := p.textMuted
	if version != "" {
		bg = p.surfaceSubtle
		fg = p.text
	}
	if button.Hovered() {
		bg = p.surfaceHover
		fg = p.text
	}
	button.Background(button.AnimateColor("side-upd-bg", bg, animColor))
	animFg := button.AnimateColor("side-upd-fg", fg, animColor)
	applyPressPose(button)
	if version != "" {
		button.Tooltip("新版本 " + version + " 可用，点击查看更新")
	}
	button.Children(func() {
		ui.Icon(c, navIconUpdate).Size(16, 16).TextColor(animFg).PassThrough()
		ui.Text(c, label).FontSize(13).TextColor(animFg).SingleLine().ContentTransition(ctReplace).PassThrough()
		if version != "" {
			ui.Spacer(c)
			ui.Box(c.Key("upd-dot")).Size(7, 7).Radius(4).Background(p.accent).
				Label("新版本提示").Transition(transMicroBadge).PassThrough()
		}
	})
	return button
}

func updateRailButton(c *ui.Context, version string, height float32) ui.Element {
	p := paletteFor(c)
	label := "检查更新"
	if version != "" {
		label = "有新版本"
	}
	btn := ui.ButtonBase(c.Key("rail-update")).FillWidth().Height(height).Radius(9).
		Center().Cursor(ui.CursorPointer).Label(label).TextColor(p.textMuted)
	if version != "" {
		btn.Tooltip("新版本 " + version + " 可用，点击查看更新")
	} else {
		btn.Tooltip(label)
	}
	bg := ui.Transparent
	fg := p.textMuted
	if version != "" {
		bg = p.surfaceSubtle
		fg = p.text
	}
	if btn.Hovered() {
		bg = p.surfaceHover
		fg = p.text
	}
	btn.Background(btn.AnimateColor("rail-upd-bg", bg, animColor))
	animFg := btn.AnimateColor("rail-upd-fg", fg, animColor)
	applyPressPose(btn)
	btn.Children(func() {
		ui.Icon(c, navIconUpdate).Size(17, 17).TextColor(animFg).PassThrough()
		if version != "" {
			ui.Box(c.Key("rail-upd-dot")).Size(7, 7).Radius(4).Absolute().Right(10).Top(8).
				Background(p.accent).Label("新版本提示").Transition(transMicroBadge).PassThrough()
		}
	})
	return btn
}

// initUpdates runs before App.Run. The native plugin checks in the background
// and asks before installing, unless the user opts into automatic downloads.
func (a *app) initUpdates() {
	// MyGo downloads an update into a new temp file and deletes that file when
	// the transfer or the signature check fails. Resume state therefore lives
	// in the app. macOS fetches the archive through its own source; Windows
	// (and any other target without a custom source) uses MyGo's feed, which
	// honors SetHTTPClient.
	store := openUpdateResumeStore()
	customSource := false
	if runtime.GOOS == "darwin" {
		if src := newDarwinArchUpdateSource(runtime.GOARCH); src != nil {
			src.partial = store
			mygo.Updater.SetSource(src)
			customSource = true
		}
	}
	if !customSource && store != nil {
		mygo.Updater.SetHTTPClient(&http.Client{Transport: newUpdateResumeTransport(store, nil)})
	}
	mygo.Use(updatenative.New(updater.Options{Language: "zh-Hans"}))
	updater.OnInstalled(a.flushHistory)
	fileItems := []*mygo.MenuItem{
		{
			Label:       "打开视频文件…",
			Accelerator: "CmdOrCtrl+O",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				a.deferUntilReady(a.openLocalFileDialog)
			},
		},
		{Role: mygo.RoleOpenRecent},
		mygo.Separator(),
	}
	if runtime.GOOS == "darwin" {
		fileItems = append(fileItems, &mygo.MenuItem{Role: mygo.RoleClose})
	} else {
		fileItems = append(fileItems, &mygo.MenuItem{Role: mygo.RoleQuit})
	}
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Label: "小幕", Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleAbout},
			updater.MenuItem(),
			mygo.Separator(),
			{Role: mygo.RoleServices},
			mygo.Separator(),
			{Role: mygo.RoleHide},
			{Role: mygo.RoleHideOthers},
			{Role: mygo.RoleUnhide},
			mygo.Separator(),
			{Role: mygo.RoleQuit},
		}},
		{Label: "文件", Submenu: fileItems},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleViewMenu},
		{Role: mygo.RoleWindowMenu},
	}))
}
