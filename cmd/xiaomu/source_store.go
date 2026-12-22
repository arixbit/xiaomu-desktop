package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/egoist/mygo"
)

type sourceProfile struct {
	Name   string `json:"name,omitempty"`
	URL    string `json:"url"`
	Assets string `json:"assets,omitempty"`
}

func sourceProfileDisplayName(p sourceProfile) string {
	if name := strings.TrimSpace(p.Name); name != "" {
		return name
	}
	raw := strings.TrimSpace(p.URL)
	if raw == "" {
		return "未命名配置"
	}
	if u, err := url.Parse(raw); err == nil {
		if base := strings.TrimSpace(path.Base(strings.TrimSuffix(u.Path, "/"))); base != "" && base != "." && base != "/" {
			return base
		}
		if host := strings.TrimSpace(u.Host); host != "" {
			return host
		}
	}
	return shortDisplayURL(raw)
}

func shortDisplayURL(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	return s
}

// savedSource keeps the active addresses and the user's saved profiles in the
// local data directory.
type savedSource struct {
	URL          string          `json:"url"`
	Assets       string          `json:"assets,omitempty"`
	LiveURL      string          `json:"live_url,omitempty"`
	VODProfiles  []sourceProfile `json:"vod_profiles,omitempty"`
	LiveProfiles []sourceProfile `json:"live_profiles,omitempty"`
}

func upsertSourceProfile(profiles []sourceProfile, profile sourceProfile) []sourceProfile {
	if profile.URL == "" {
		return profiles
	}
	profile.Name = strings.TrimSpace(profile.Name)
	for i, existing := range profiles {
		if existing.URL == profile.URL {
			if profile.Name == "" && existing.Name != "" {
				profile.Name = existing.Name
			}
			if existing == profile {
				return profiles
			}
			profiles = slices.Clone(profiles)
			profiles[i] = profile
			return profiles
		}
	}
	return append(slices.Clone(profiles), profile)
}

func deleteSourceProfile(profiles []sourceProfile, raw string) []sourceProfile {
	if raw == "" {
		return profiles
	}
	return slices.DeleteFunc(slices.Clone(profiles), func(p sourceProfile) bool { return p.URL == raw })
}

func (s *savedSource) includeActiveProfiles() {
	s.VODProfiles = upsertSourceProfile(s.VODProfiles, sourceProfile{URL: s.URL, Assets: s.Assets})
	s.LiveProfiles = upsertSourceProfile(s.LiveProfiles, sourceProfile{URL: s.LiveURL})
}

func (s *savedSource) profiles(live bool) (list *[]sourceProfile, active sourceProfile) {
	if live {
		return &s.LiveProfiles, sourceProfile{URL: s.LiveURL}
	}
	return &s.VODProfiles, sourceProfile{URL: s.URL, Assets: s.Assets}
}

// cachedConfig preserves config.Config fields that carry json:"-" so a
// locally cached depot or line restores identically without hitting the network.
type cachedConfig struct {
	Config    config.Config `json:"config"`
	FromDepot bool          `json:"from_depot,omitempty"`
	Line      string        `json:"line,omitempty"`
	Lines     []config.Line `json:"lines,omitempty"`
}

// cachedSourceConfig is the local snapshot of the imported VOD configuration,
// any depot sub-documents loaded from it, and any channels/EPG loaded from its lives.
type cachedSourceConfig struct {
	URL          string                    `json:"url"`
	Root         *cachedConfig             `json:"root"`
	Docs         map[string]*cachedConfig  `json:"docs,omitempty"`
	LiveChannels map[string][]iptv.Channel `json:"live_channels,omitempty"`
	LiveEPG      map[string]string         `json:"live_epg,omitempty"`
}

// cachedLiveSource is the local snapshot of a separately imported live source
// and any external playlists/EPG resolved from it.
type cachedLiveSource struct {
	URL      string                    `json:"url"`
	Sources  []iptv.Source             `json:"sources"`
	Channels map[string][]iptv.Channel `json:"channels,omitempty"`
	EPG      map[string]string         `json:"epg,omitempty"`
}

func savedSourcePath() (string, error) {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "source.json"), nil
}

func (a *app) resolvedSourcePath() (string, error) {
	if a.sourcePath != "" {
		return a.sourcePath, nil
	}
	return savedSourcePath()
}

func configCachePath(sourcePath string) string {
	return filepath.Join(filepath.Dir(sourcePath), "source-config.json")
}

func liveCachePath(sourcePath string) string {
	return filepath.Join(filepath.Dir(sourcePath), "source-live.json")
}

func removeFileIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func snapshotConfig(doc *config.Config) *cachedConfig {
	if doc == nil {
		return nil
	}
	return &cachedConfig{
		Config:    *doc,
		FromDepot: doc.FromDepot,
		Line:      doc.Line,
		Lines:     append([]config.Line(nil), doc.Lines...),
	}
}

func (c *cachedConfig) toConfig() *config.Config {
	if c == nil {
		return nil
	}
	doc := c.Config
	doc.FromDepot = c.FromDepot
	doc.Line = c.Line
	doc.Lines = append([]config.Line(nil), c.Lines...)
	if len(doc.Sites) > 0 {
		doc.Sites = append([]config.Site(nil), doc.Sites...)
		for i := range doc.Sites {
			if doc.Sites[i].Kind == "" || doc.Sites[i].Kind.Unsupported() {
				doc.Sites[i].Kind = config.Classify(doc.Sites[i].Type, doc.Sites[i].API, doc.Sites[i].Ext, "")
			}
		}
	}
	return &doc
}

func snapshotSourceConfig(raw string, root *config.Config, docs map[string]*config.Config, liveChannels map[string][]iptv.Channel, liveEPG map[string]string) cachedSourceConfig {
	snap := cachedSourceConfig{
		URL:          raw,
		Root:         snapshotConfig(root),
		LiveChannels: cloneLiveChannelsMap(liveChannels),
		LiveEPG:      cloneStringMap(liveEPG),
	}
	if len(docs) > 0 {
		copied := make(map[string]*cachedConfig, len(docs))
		for k, doc := range docs {
			if doc == nil || doc == root {
				continue
			}
			copied[k] = snapshotConfig(doc)
		}
		if len(copied) > 0 {
			snap.Docs = copied
		}
	}
	return snap
}

func (c cachedSourceConfig) restoreDocuments() (*config.Config, map[string]*config.Config) {
	root := c.Root.toConfig()
	docs := map[string]*config.Config{}
	byURL := map[string]*config.Config{}
	if root != nil && root.URL != "" {
		docs[root.URL] = root
		byURL[root.URL] = root
	}
	keys := make([]string, 0, len(c.Docs))
	for k := range c.Docs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		snap := c.Docs[k]
		if snap == nil {
			continue
		}
		if snap.Config.URL != "" {
			if existing := byURL[snap.Config.URL]; existing != nil {
				docs[k] = existing
				continue
			}
		}
		doc := snap.toConfig()
		docs[k] = doc
		if doc.URL != "" {
			byURL[doc.URL] = doc
			if docs[doc.URL] == nil {
				docs[doc.URL] = doc
			}
		}
	}
	return root, docs
}

func readCachedSourceConfig(path, expectedURL string) (cachedSourceConfig, bool) {
	if expectedURL == "" {
		return cachedSourceConfig{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cachedSourceConfig{}, false
	}
	var cached cachedSourceConfig
	if err := json.Unmarshal(data, &cached); err != nil {
		return cachedSourceConfig{}, false
	}
	if cached.URL != expectedURL || cached.Root == nil {
		return cachedSourceConfig{}, false
	}
	if len(cached.Root.Config.Sites) == 0 && len(cached.Root.Lines) == 0 {
		return cachedSourceConfig{}, false
	}
	return cached, true
}

func readCachedLiveSource(path, expectedURL string) (cachedLiveSource, bool) {
	if expectedURL == "" {
		return cachedLiveSource{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cachedLiveSource{}, false
	}
	var cached cachedLiveSource
	if err := json.Unmarshal(data, &cached); err != nil {
		return cachedLiveSource{}, false
	}
	if cached.URL != expectedURL || len(cached.Sources) == 0 {
		return cachedLiveSource{}, false
	}
	return cached, true
}

func readSavedSource(path string) (savedSource, error) {
	return readJSONFile[savedSource](path, "读取已保存片源")
}

func readJSONFile[T any](path, label string) (T, error) {
	var zero T
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		return zero, fmt.Errorf("%s：%w", label, err)
	}
	return value, nil
}

func writeSavedSource(path string, source savedSource) error {
	return writeJSONFile(path, source)
}

// writeJSONFile replaces path with v in one step, so a crash keeps the old file.
func writeJSONFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".source-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (a *app) saveConfigCache() error {
	if a.browser.configURL == "" || a.library.root == nil {
		return nil
	}
	path, err := a.resolvedSourcePath()
	if err != nil {
		return err
	}
	snap := snapshotSourceConfig(a.browser.configURL, a.library.root, a.library.cached, a.library.liveChannels, a.library.liveEPG)
	return writeJSONFile(configCachePath(path), snap)
}

func (a *app) saveLiveCache() error {
	if a.live.url == "" || len(a.live.sources) == 0 {
		return nil
	}
	path, err := a.resolvedSourcePath()
	if err != nil {
		return err
	}
	snap := cachedLiveSource{
		URL:      a.live.url,
		Sources:  a.live.sources,
		Channels: cloneLiveChannelsMap(a.live.cachedChannels),
		EPG:      cloneStringMap(a.live.cachedEPG),
	}
	return writeJSONFile(liveCachePath(path), snap)
}

func (a *app) updateSourceProfiles(update func(*savedSource) error) error {
	saved := a.sourceProfiles
	var path string
	if a.persist {
		var err error
		path, err = a.resolvedSourcePath()
		if err != nil {
			return err
		}
		saved, err = readSavedSource(path)
		if err != nil {
			return err
		}
	}
	saved.includeActiveProfiles()
	if err := update(&saved); err != nil {
		return err
	}
	if a.persist {
		if err := writeSavedSource(path, saved); err != nil {
			return err
		}
	}
	a.sourceProfiles = saved
	return nil
}

func (a *app) saveSourceProfile(live bool, profile sourceProfile) error {
	profile.URL = cleanUserURL(profile.URL)
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.URL == "" {
		return fmt.Errorf("请先粘贴配置地址")
	}
	if live {
		profile.Assets = ""
	}
	return a.updateSourceProfiles(func(saved *savedSource) error {
		profiles, active := saved.profiles(live)
		if profile.URL == active.URL && profile.Assets != active.Assets {
			return fmt.Errorf("该配置正在使用")
		}
		*profiles = upsertSourceProfile(*profiles, profile)
		return nil
	})
}

func (a *app) removeSourceProfile(live bool, raw string) error {
	return a.updateSourceProfiles(func(saved *savedSource) error {
		profiles, active := saved.profiles(live)
		if raw != "" && raw == active.URL {
			return fmt.Errorf("该配置正在使用")
		}
		*profiles = deleteSourceProfile(*profiles, raw)
		return nil
	})
}

// persistSourceSelection records a verified selection before its runtime state
// changes. An empty URL removes only the current profile.
func (a *app) persistSourceSelection(live bool, profile sourceProfile) error {
	return a.updateSourceProfiles(func(saved *savedSource) error {
		profiles, active := saved.profiles(live)
		if profile.URL == "" {
			profile = sourceProfile{}
			*profiles = deleteSourceProfile(*profiles, active.URL)
		} else {
			if live {
				profile.Assets = ""
			}
			*profiles = upsertSourceProfile(*profiles, profile)
		}
		if live {
			saved.LiveURL = profile.URL
		} else {
			saved.URL, saved.Assets = profile.URL, profile.Assets
		}
		return nil
	})
}

func (a *app) saveImportedSource(raw string) error {
	return a.saveImportedSourceWithName(raw, "")
}

func (a *app) saveImportedSourceWithName(raw, name string) error {
	if err := a.persistSourceSelection(false, sourceProfile{Name: strings.TrimSpace(name), URL: raw, Assets: a.browser.assets}); err != nil || !a.persist {
		return err
	}
	if raw != "" {
		return a.saveConfigCache()
	}
	path, err := a.resolvedSourcePath()
	if err != nil {
		return err
	}
	return removeFileIfExists(configCachePath(path))
}

func (a *app) saveLiveSource(raw string) error {
	return a.saveLiveSourceWithName(raw, "")
}

func (a *app) saveLiveSourceWithName(raw, name string) error {
	if err := a.persistSourceSelection(true, sourceProfile{Name: strings.TrimSpace(name), URL: raw}); err != nil || !a.persist {
		return err
	}
	if raw != "" {
		return a.saveLiveCache()
	}
	path, err := a.resolvedSourcePath()
	if err != nil {
		return err
	}
	return removeFileIfExists(liveCachePath(path))
}

type startupSources struct {
	source       savedSource
	live         cachedLiveSource
	root         *config.Config
	docs         map[string]*config.Config
	liveChannels map[string][]iptv.Channel
	liveEPG      map[string]string
	err          error
}

// Read only local files here. A cache miss may start a job, but only after
// the window, preferences and dispatch callback are ready.
func readStartupSources(path string, err error) startupSources {
	if err != nil {
		return startupSources{err: fmt.Errorf("读取本机配置目录失败：%w", err)}
	}
	source, err := readSavedSource(path)
	if err != nil {
		return startupSources{err: err}
	}
	source.includeActiveProfiles()
	data := startupSources{source: source}
	if source.LiveURL != "" {
		data.live, _ = readCachedLiveSource(liveCachePath(path), source.LiveURL)
	}
	if source.URL != "" {
		if vod, ok := readCachedSourceConfig(configCachePath(path), source.URL); ok {
			data.root, data.docs = vod.restoreDocuments()
			data.liveChannels, data.liveEPG = vod.LiveChannels, vod.LiveEPG
		}
	}
	return data
}

func (a *app) applyStartupSources(data startupSources) {
	if data.err != nil {
		a.status = data.err.Error()
		return
	}
	source := data.source
	a.sourceProfiles = source
	if source.LiveURL != "" {
		a.live.url, a.live.input = source.LiveURL, source.LiveURL
		if cached := data.live; len(cached.Sources) > 0 {
			// The decoded cache belongs to this window alone. Selecting a
			// playlist still makes a separate copy for the active channels.
			a.live.cachedChannels = cached.Channels
			a.live.cachedEPG = cloneStringMap(cached.EPG)
			a.setLiveSources(cached.Sources)
			a.live.restore = false
		} else {
			a.live.restore = true
		}
	}
	if source.URL != "" {
		a.browser.configURL, a.browser.assets = source.URL, source.Assets
		if data.root != nil {
			a.browser.importOpen = false
			a.applyLibraryConfig(source.URL, data.root, data.docs, data.liveChannels, data.liveEPG)
		} else {
			a.readConfig(source.URL, true)
		}
	} else if source.LiveURL != "" {
		a.switchTab(routeLive)
	}
}
