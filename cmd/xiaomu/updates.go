package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
	"github.com/arixbit/xiaomu-desktop/internal/updatefeed"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	updatenative "github.com/egoist/mygo/plugins/updater/native"
	"github.com/egoist/mygo/ui"
)

const projectURL = updatefeed.Project
const updateWebsiteBase = "https://xiaomu.arixbit.me/desktop/"
const updateReleaseDownloadBase = projectURL + "/releases/latest/download/"

var errInsecureUpdateRedirect = errors.New("拒绝不安全的更新跳转")

type desktopUpdateSource struct {
	target    string
	client    *http.Client
	archive   *http.Client
	delays    []time.Duration
	partial   *updateResumeStore
	pub       ed25519.PublicKey
	mu        sync.Mutex
	artifacts map[string]updateArtifact
}

func newDesktopUpdateSource(platform, arch string) *desktopUpdateSource {
	if (platform != "darwin" && platform != "windows" && platform != "linux") || (arch != "arm64" && arch != "amd64") {
		return nil
	}
	return &desktopUpdateSource{
		target:  platform + "-" + arch,
		client:  httpx.NewStreamClient(30*time.Second, false),
		archive: newUpdateDownloadClient(),
		delays:  []time.Duration{time.Second, 2 * time.Second},
		pub:     updateSigningKey(),
	}
}

func (s *desktopUpdateSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	for _, base := range []string{updatefeed.Base, updateWebsiteBase} {
		body, _, err := s.readManifest(ctx, base, s.target)
		if err == nil || ctx.Err() != nil || errors.Is(err, errInsecureUpdateRedirect) || errors.Is(err, errUpdateSignature) {
			return body, err
		}
	}
	body, status, err := s.readManifest(ctx, updateReleaseDownloadBase, s.target)
	if status == http.StatusNotFound && strings.HasPrefix(s.target, "darwin-") && ctx.Err() == nil {
		body, _, err = s.readManifest(ctx, updateReleaseDownloadBase, "darwin-universal")
	}
	return body, err
}

func (s *desktopUpdateSource) readManifest(ctx context.Context, base, target string) (io.ReadCloser, int, error) {
	address := base
	if base != updateReleaseDownloadBase {
		address += "stable/"
	}
	address += "update-" + target + ".json"
	// Bound the entire read, including a server that sends headers and then stalls.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, status, err := s.get(ctx, address)
	if err != nil {
		return nil, status, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, updateMaxManifestSize+1))
	if err != nil {
		return nil, status, err
	}
	if err := ctx.Err(); err != nil {
		return nil, status, err
	}
	// Match MyGo's case-sensitive manifest fields before selecting a feed.
	// Desktop releases only publish full archives.
	var m struct {
		updateArtifact
		Notes    string     `json:"notes"`
		Date     string     `json:"date"`
		Deltas   []struct{} `json:"deltas"`
		Previous []struct{} `json:"previous"`
	}
	if len(data) > updateMaxManifestSize || json.Unmarshal(data, &m) != nil || m.validate() != nil ||
		m.Signature == "" || len(m.Deltas) != 0 || len(m.Previous) != 0 {
		return nil, status, errors.New("更新清单无效或过大")
	}
	art := m.updateArtifact
	sig, err := base64.StdEncoding.DecodeString(art.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || len(s.pub) != ed25519.PublicKeySize {
		return nil, status, errUpdateSignature
	}
	dl, github := updatefeed.Archives(art.Version, target)
	switch {
	case target == "darwin-universal":
		if art.Version != "0.9.8" || art.URL != projectURL+"/releases/download/v0.9.8/xiaomu-0.9.8-darwin-universal.tar.gz" {
			return nil, status, errors.New("过渡更新清单无效")
		}
	case art.URL == dl:
		// Only reconstruct the host after validating the entire canonical URL.
		// Keep the manifest URL as the cache key across mirror changes.
		site := updateWebsiteBase + strings.TrimPrefix(dl, updatefeed.Base)
		switch base {
		case updatefeed.Base:
			art.sources = []string{dl, site, github}
		case updateWebsiteBase:
			art.sources = []string{site, github}
		case updateReleaseDownloadBase:
			art.sources = []string{github}
		}
	// The initial stable routes and a rollback to them serve the original
	// v0.11.5 manifests. Do not bypass that pin by consulting latest.
	case art.URL != github || (base != updateReleaseDownloadBase && art.Version != "0.11.5"):
		return nil, status, errors.New("更新包地址与版本或平台不符")
	}
	art.PublicKey = s.pub
	s.mu.Lock()
	if s.artifacts == nil {
		s.artifacts = make(map[string]updateArtifact)
	}
	s.artifacts[art.URL] = art
	s.mu.Unlock()
	return io.NopCloser(bytes.NewReader(data)), status, nil
}

func (s *desktopUpdateSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	s.mu.Lock()
	art, ok := s.artifacts[rawURL]
	s.mu.Unlock()
	if !ok {
		return nil, errors.New("更新包不在已读取的清单中")
	}
	if s.partial != nil {
		return s.partial.Open(ctx, s.archiveClient(), art, "xiaomu-updater")
	}
	// Without a writable cache MyGo still verifies the full size and signature.
	resp, err := openArchiveResponse(ctx, s.archiveClient(), art, "xiaomu-updater", 0)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("下载更新包失败: %s", resp.Status)
	}
	return resp.Body, nil
}

func (s *desktopUpdateSource) archiveClient() *http.Client {
	if s.archive != nil {
		return s.archive
	}
	return newUpdateDownloadClient()
}

func (s *desktopUpdateSource) manifestClient() *http.Client {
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
			if !allowedManifestRedirect(via[0].URL, via[len(via)-1].URL, req.URL) {
				return errInsecureUpdateRedirect
			}
			if policy != nil {
				return policy(req, via)
			}
			return nil
		},
	}
}

// Manifest metadata is not covered by the archive signature. Restrict each
// redirect separately from archive downloads, which also use mirror CDNs.
func allowedManifestRedirect(origin, previous, dst *url.URL) bool {
	if dst.User != nil {
		return false
	}
	if isUpdateLoopback(origin.Hostname()) {
		return isUpdateLoopback(dst.Hostname())
	}
	if dst.Scheme != "https" || (dst.Port() != "" && dst.Port() != "443") {
		return false
	}
	name := path.Base(origin.Path)
	switch strings.ToLower(dst.Hostname()) {
	case "dl.arixbit.me", "xiaomu.arixbit.me":
		return origin.Path == "/desktop/stable/"+name && dst.EscapedPath() == origin.Path && dst.RawQuery == ""
	case "github.com":
		rest, ok := strings.CutPrefix(dst.String(), projectURL+"/releases/download/v")
		version, file, _ := strings.Cut(rest, "/")
		return ok && file == name && updatefeed.IsStableVersion(version) &&
			(origin.String() == updateReleaseDownloadBase+name || version == "0.11.5")
	case "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com":
		// GitHub supplies signed CDN URLs, including their query parameters.
		return previous.Hostname() == "github.com" || strings.EqualFold(previous.Hostname(), dst.Hostname())
	}
	return false
}

func (s *desktopUpdateSource) get(ctx context.Context, rawURL string) (io.ReadCloser, int, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, err
	}
	if !allowedUpdateURL(u) {
		return nil, 0, fmt.Errorf("拒绝通过非 HTTPS 地址获取更新：%s", rawURL)
	}
	// The custom source issues its own requests. Apply the same
	// transport policy without changing the shared client.
	client := s.manifestClient()
	for try := 0; ; try++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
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
		if !retryable || try >= len(s.delays) || strings.HasPrefix(rawURL, updatefeed.Base) || strings.HasPrefix(rawURL, updateWebsiteBase) {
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
	button := ui.ButtonBase(c.Key("side-act-update")).FillWidth().Height(34).Padding(0, 12).Gap(10).Radius(9).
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
		ui.Text(c, label).FontSize(12.5).TextColor(animFg).SingleLine().ContentTransition(ctReplace).PassThrough()
		if version != "" {
			ui.Spacer(c)
			ui.Box(c.Key("upd-dot")).Size(7, 7).Radius(6).Background(p.accent).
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
			ui.Box(c.Key("rail-upd-dot")).Size(7, 7).Radius(6).Absolute().Right(10).Top(8).
				Background(p.accent).Label("新版本提示").Transition(transMicroBadge).PassThrough()
		}
	})
	return btn
}

// initUpdates runs before App.Run. The native plugin checks in the background
// and asks before installing, unless the user opts into automatic downloads.
func (a *app) initUpdates() {
	if src := newDesktopUpdateSource(runtime.GOOS, runtime.GOARCH); src != nil {
		src.partial = openUpdateResumeStore()
		mygo.Updater.SetSource(src)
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
