package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/proxy"
)

type adFilterPreferences struct {
	Enabled       bool     `json:"enabled"`
	DisabledSites []string `json:"disabled_sites,omitempty"`
}

func defaultAdFilterPreferences() adFilterPreferences {
	// Trial builds stay off until the user turns the switch on.
	return adFilterPreferences{}
}

func (p adFilterPreferences) normalized() adFilterPreferences {
	if len(p.DisabledSites) == 0 {
		p.DisabledSites = nil
		return p
	}
	seen := make(map[string]struct{}, len(p.DisabledSites))
	out := make([]string, 0, len(p.DisabledSites))
	for _, s := range p.DisabledSites {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		p.DisabledSites = nil
		return p
	}
	slices.Sort(out)
	p.DisabledSites = out
	return p
}

func (p adFilterPreferences) isSiteDisabled(siteID string) bool {
	return siteID != "" && slices.Contains(p.DisabledSites, siteID)
}

func (p adFilterPreferences) effectiveEnabled(siteID string) (bool, string) {
	if !p.Enabled {
		return false, proxy.BypassDisabled
	}
	// Site ID is only an explicit user override. Detection never depends on it.
	if p.isSiteDisabled(siteID) {
		return false, proxy.BypassSiteDisabled
	}
	return true, ""
}

type subtitlePreferences struct {
	Scale         float64 `json:"scale"`
	Pos           int     `json:"pos"`
	PreferChinese bool    `json:"prefer_chinese"`
	ASSRTToken    string  `json:"assrt_token,omitempty"`
}

func defaultSubtitlePreferences() subtitlePreferences {
	return subtitlePreferences{Scale: 1.0, Pos: 100, PreferChinese: true}
}

func (p subtitlePreferences) normalized() subtitlePreferences {
	if math.IsNaN(p.Scale) || p.Scale < 0.5 || p.Scale > 2.0 {
		p.Scale = 1.0
	}
	if p.Pos < 50 || p.Pos > 100 {
		p.Pos = 100
	}
	p.ASSRTToken = strings.TrimSpace(p.ASSRTToken)
	return p
}

type playerPreferences struct {
	Volume    float64             `json:"volume"`
	Rate      float64             `json:"rate"`
	AutoNext  bool                `json:"auto_next"`
	Danmaku   danmakuPreferences  `json:"danmaku"`
	Subtitle  subtitlePreferences `json:"subtitle"`
	TMDBToken string              `json:"tmdb_token,omitempty"`

	DisableAutoLocalPoster bool                `json:"disable_auto_local_poster,omitempty"`
	DisableAutoFailover    bool                `json:"disable_auto_failover,omitempty"`
	SidebarCollapsed       bool                `json:"sidebar_collapsed,omitempty"`
	AdFilter               adFilterPreferences `json:"ad_filter"`
}

func defaultPlayerPreferences() playerPreferences {
	return playerPreferences{
		Volume:   1,
		Rate:     1,
		AutoNext: true,
		Danmaku:  defaultDanmakuPreferences(),
		Subtitle: defaultSubtitlePreferences(),
		AdFilter: defaultAdFilterPreferences(),
	}
}

func readPlayerPreferences(path string) (playerPreferences, error) {
	p := defaultPlayerPreferences()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return defaultPlayerPreferences(), fmt.Errorf("读取播放偏好：%w", err)
	}
	if math.IsNaN(p.Volume) || p.Volume < 0 || p.Volume > 1 {
		p.Volume = 1
	}
	switch p.Rate {
	case 1, 1.25, 1.5, 2:
	default:
		p.Rate = 1
	}
	p.Danmaku = p.Danmaku.normalized()
	p.Subtitle = p.Subtitle.normalized()
	p.AdFilter = p.AdFilter.normalized()
	p.TMDBToken = strings.TrimSpace(p.TMDBToken)
	return p, nil
}

func (a *app) restorePreferences() {
	a.preferences = defaultPlayerPreferences()
	a.autoNext = a.preferences.AutoNext
	a.sidebarCollapsed = a.preferences.SidebarCollapsed
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.preferencesPath = filepath.Join(filepath.Dir(sourcePath), "preferences.json")
	a.preferences, a.prefsReadErr = readPlayerPreferences(a.preferencesPath)
	a.autoNext = a.preferences.AutoNext
	a.sidebarCollapsed = a.preferences.SidebarCollapsed
	if a.prefsReadErr != nil {
		a.status = a.prefsReadErr.Error()
	}
}

func (a *app) ensurePreferences() {
	if a.preferences.Rate == 0 {
		disableFailover := a.preferences.DisableAutoFailover
		adFilter := a.preferences.AdFilter
		a.preferences = defaultPlayerPreferences()
		a.preferences.DisableAutoFailover = disableFailover
		// Trial default is off. Keep an explicit choice made before rate init.
		a.preferences.AdFilter = adFilter.normalized()
	}
	a.preferences.Danmaku = a.preferences.Danmaku.normalized()
	a.preferences.Subtitle = a.preferences.Subtitle.normalized()
	a.preferences.AdFilter = a.preferences.AdFilter.normalized()
}

func (a *app) savePreferences() error {
	a.ensurePreferences()
	a.preferences.AutoNext = a.autoNext
	a.preferences.SidebarCollapsed = a.sidebarCollapsed
	if a.preferencesPath != "" {
		err := a.prefsReadErr
		if err == nil {
			err = writeJSONFile(a.preferencesPath, a.preferences)
		}
		if err != nil {
			a.status = "保存播放偏好失败：" + err.Error()
			return err
		}
	}
	return nil
}

func (a *app) autoFailoverEnabled() bool {
	return !a.preferences.DisableAutoFailover
}

func (a *app) applyPlayerPreferences(p mediaPlayer) {
	if p == nil {
		return
	}
	a.ensurePreferences()
	p.SetVolume(a.preferences.Volume)
	p.SetRate(a.preferences.Rate)
	a.applySubtitlePreferences(p)
}
