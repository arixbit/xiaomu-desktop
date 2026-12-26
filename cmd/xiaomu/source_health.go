package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	siteHealthStoreLimit      = 2048
	siteHealthTTL             = 30 * time.Minute // legacy JSON migration default
	siteHealthMaxStreak       = 4
	siteHealthPlayCoolMin     = 2
	siteHealthPlayToHideMin   = 4
	siteHealthPlayTitlesLimit = 8
)

var siteHealthCooldownTiers = [...]time.Duration{
	5 * time.Minute,
	30 * time.Minute,
	2 * time.Hour,
	24 * time.Hour,
}

type siteHealthReason string

const (
	siteHealthReasonHome      siteHealthReason = "home"
	siteHealthReasonSpeedTest siteHealthReason = "speed_test"
	siteHealthReasonOpen      siteHealthReason = "open"
	siteHealthReasonPlayback  siteHealthReason = "playback"
)

func siteHealthReasonLabel(r siteHealthReason) string {
	switch r {
	case siteHealthReasonHome:
		return "首页扫描失败"
	case siteHealthReasonSpeedTest:
		return "测速失败"
	case siteHealthReasonOpen:
		return "打开站点失败"
	case siteHealthReasonPlayback:
		return "播放连续失败"
	default:
		return "检测失败"
	}
}

func siteHealthCooldownFor(streak int) time.Duration {
	if streak <= 1 {
		return siteHealthCooldownTiers[0]
	}
	if streak >= len(siteHealthCooldownTiers) {
		return siteHealthCooldownTiers[len(siteHealthCooldownTiers)-1]
	}
	return siteHealthCooldownTiers[streak-1]
}

func formatCooldownRemaining(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%dh", int(d/time.Hour))
}

type siteHealthEntry struct {
	FailedAt          time.Time        `json:"failed_at,omitempty"`
	CooldownUntil     time.Time        `json:"cooldown_until,omitempty"`
	Streak            int              `json:"streak,omitempty"`
	Reason            siteHealthReason `json:"reason,omitempty"`
	PlayStreak        int              `json:"play_streak,omitempty"`
	PlayCooldownUntil time.Time        `json:"play_cooldown_until,omitempty"`
	PlayTitles        []string         `json:"play_titles,omitempty"`
}

func (e siteHealthEntry) isSiteFailedAt(now time.Time) bool {
	return !e.CooldownUntil.IsZero() && now.Before(e.CooldownUntil)
}

func (e siteHealthEntry) isPlayCoolingAt(now time.Time) bool {
	return e.isSiteFailedAt(now) || (e.PlayStreak >= siteHealthPlayCoolMin && !e.PlayCooldownUntil.IsZero() && now.Before(e.PlayCooldownUntil))
}

// siteHealthStore remembers site entry keys that failed live checks (home feed,
// speed test, opening the site, or repeated playback failures across titles).
// Broken sites use tiered cool-down windows, are filtered out on the sources
// page, and are skipped during search until cool-down expires, manual recovery,
// speed test, config refresh, or a successful load restores them.
type siteHealthStore struct {
	failed map[string]siteHealthEntry
	path   string
	writer *siteHealthWriter
}

type siteHealthWriter struct {
	mu      sync.Mutex
	pending map[string]siteHealthEntry
	dirty   bool
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	path    string
	err     error
}

func cloneSiteHealthMap(src map[string]siteHealthEntry) map[string]siteHealthEntry {
	if len(src) == 0 {
		return map[string]siteHealthEntry{}
	}
	out := make(map[string]siteHealthEntry, len(src))
	for k, e := range src {
		if len(e.PlayTitles) > 0 {
			e.PlayTitles = slices.Clone(e.PlayTitles)
		}
		out[k] = e
	}
	return out
}

func readSiteHealth(path string) (map[string]siteHealthEntry, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取站点状态记录：%w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("读取站点状态记录：%w", err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]siteHealthEntry, len(raw))
	for k, msg := range raw {
		trimmed := bytes.TrimSpace(msg)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		if trimmed[0] == '{' {
			var e siteHealthEntry
			if err := json.Unmarshal(trimmed, &e); err != nil {
				return nil, fmt.Errorf("读取站点状态记录：%w", err)
			}
			if e.Streak <= 0 && !e.FailedAt.IsZero() {
				e.Streak = 1
			}
			if e.CooldownUntil.IsZero() && !e.FailedAt.IsZero() {
				e.CooldownUntil = e.FailedAt.Add(siteHealthCooldownFor(e.Streak))
			}
			out[k] = e
			continue
		}
		var ts time.Time
		if err := json.Unmarshal(trimmed, &ts); err != nil {
			return nil, fmt.Errorf("读取站点状态记录：%w", err)
		}
		if ts.IsZero() {
			continue
		}
		out[k] = siteHealthEntry{
			FailedAt:      ts,
			CooldownUntil: ts.Add(siteHealthTTL),
			Streak:        1,
		}
	}
	return out, nil
}

func (a *app) restoreSiteHealth() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.siteHealth.path = filepath.Join(filepath.Dir(sourcePath), "source-health.json")
	entries, err := readSiteHealth(a.siteHealth.path)
	if err != nil {
		a.status = err.Error()
		return
	}
	a.siteHealth.failed = entries
}

func (a *app) isSiteFailed(key string) bool {
	if key == "" || a.siteHealth.failed == nil {
		return false
	}
	e, ok := a.siteHealth.failed[key]
	if !ok {
		return false
	}
	return e.isSiteFailedAt(time.Now())
}

func (a *app) siteHealthInfo(key string, now time.Time) (siteHealthEntry, time.Duration, bool) {
	if key == "" || a.siteHealth.failed == nil {
		return siteHealthEntry{}, 0, false
	}
	e, ok := a.siteHealth.failed[key]
	if !ok || !e.isSiteFailedAt(now) {
		return e, 0, false
	}
	return e, e.CooldownUntil.Sub(now), true
}

func (a *app) isSitePlayCooling(key string, now time.Time) bool {
	if key == "" || a.siteHealth.failed == nil {
		return false
	}
	e, ok := a.siteHealth.failed[key]
	if !ok {
		return false
	}
	return e.isPlayCoolingAt(now)
}

func (a *app) evictOldestSiteHealthLocked() {
	if len(a.siteHealth.failed) < siteHealthStoreLimit {
		return
	}
	oldest, oldestAt := "", time.Time{}
	for k, v := range a.siteHealth.failed {
		at := v.FailedAt
		if at.IsZero() {
			at = v.PlayCooldownUntil
		}
		if oldest == "" || (!at.IsZero() && (oldestAt.IsZero() || at.Before(oldestAt))) {
			oldest, oldestAt = k, at
		}
	}
	if oldest != "" {
		delete(a.siteHealth.failed, oldest)
	}
}

func (a *app) markSiteFailed(key string) {
	a.markSiteFailedWithReason(key, "")
}

func (a *app) markSiteFailedWithReason(key string, reason siteHealthReason) {
	if key == "" || a.closed {
		return
	}
	if a.siteHealth.failed == nil {
		a.siteHealth.failed = map[string]siteHealthEntry{}
	}
	now := time.Now()
	e, already := a.siteHealth.failed[key]
	if already && e.isSiteFailedAt(now) {
		return
	}
	if !already {
		a.evictOldestSiteHealthLocked()
	}
	e.Streak = min(e.Streak+1, siteHealthMaxStreak)
	e.FailedAt = now
	e.CooldownUntil = now.Add(siteHealthCooldownFor(e.Streak))
	e.Reason = reason
	a.siteHealth.failed[key] = e
	a.scheduleSiteHealthSave()
}

func (a *app) recordSitePlaybackFailure(key, titleName string, now time.Time) {
	tk := titleKey(titleName)
	if key == "" || tk == "" || a.closed {
		return
	}
	if a.siteHealth.failed == nil {
		a.siteHealth.failed = map[string]siteHealthEntry{}
	}
	e, already := a.siteHealth.failed[key]
	if !already {
		a.evictOldestSiteHealthLocked()
	}
	changed := false
	if !slices.Contains(e.PlayTitles, tk) {
		if len(e.PlayTitles) < siteHealthPlayTitlesLimit {
			e.PlayTitles = append(slices.Clone(e.PlayTitles), tk)
		}
		e.PlayStreak = len(e.PlayTitles)
		changed = true
	}
	if e.PlayStreak >= siteHealthPlayCoolMin {
		until := now.Add(siteHealthCooldownFor(e.PlayStreak - 1))
		if until.After(e.PlayCooldownUntil) {
			e.PlayCooldownUntil = until
			changed = true
		}
	}
	if e.PlayStreak >= siteHealthPlayToHideMin && !e.isSiteFailedAt(now) {
		e.Streak = min(max(e.Streak+1, 2), siteHealthMaxStreak)
		e.FailedAt = now
		e.CooldownUntil = now.Add(siteHealthCooldownFor(e.Streak))
		e.Reason = siteHealthReasonPlayback
		changed = true
	}
	if !changed {
		return
	}
	a.siteHealth.failed[key] = e
	a.scheduleSiteHealthSave()
}

func (a *app) markSiteHealthy(key string) {
	if key == "" || a.closed || a.siteHealth.failed == nil {
		return
	}
	if _, exists := a.siteHealth.failed[key]; !exists {
		return
	}
	delete(a.siteHealth.failed, key)
	a.scheduleSiteHealthSave()
}

func (a *app) clearSiteHealth() {
	if len(a.siteHealth.failed) == 0 {
		return
	}
	a.siteHealth.failed = nil
	a.scheduleSiteHealthSave()
}

func (s *siteHealthStore) snapshotKeys() map[string]bool {
	if len(s.failed) == 0 {
		return nil
	}
	now := time.Now()
	out := make(map[string]bool, len(s.failed))
	for k, e := range s.failed {
		if !e.isSiteFailedAt(now) {
			continue
		}
		out[k] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *app) scheduleSiteHealthSave() {
	s := &a.siteHealth
	if s.path == "" {
		return
	}
	snap := cloneSiteHealthMap(s.failed)
	if a.dispatch == nil {
		_ = writeJSONFile(s.path, snap)
		return
	}
	if s.writer == nil {
		w := &siteHealthWriter{
			wake: make(chan struct{}, 1),
			stop: make(chan struct{}),
			done: make(chan struct{}),
			path: s.path,
		}
		s.writer = w
		go w.run()
	}
	w := s.writer
	w.mu.Lock()
	w.pending = snap
	w.dirty = true
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *siteHealthWriter) run() {
	defer close(w.done)
	for {
		closing := false
		select {
		case <-w.stop:
			closing = true
		case <-w.wake:
		}
		if !closing {
			timer := time.NewTimer(50 * time.Millisecond)
			select {
			case <-timer.C:
			case <-w.stop:
				closing = true
			}
			timer.Stop()
		}
		w.savePending()
		if closing {
			return
		}
	}
}

func (w *siteHealthWriter) savePending() {
	w.mu.Lock()
	dirty := w.dirty
	snap := w.pending
	w.dirty = false
	w.mu.Unlock()
	if dirty {
		w.err = writeJSONFile(w.path, snap)
		if w.err != nil {
			// pending always holds the latest snapshot, even if a newer
			// one was queued while this write was in progress.
			w.mu.Lock()
			w.dirty = true
			w.mu.Unlock()
		}
	}
}

func (s *siteHealthStore) flush() error {
	w := s.writer
	if w == nil {
		return nil
	}
	close(w.stop)
	<-w.done
	s.writer = nil
	return w.err
}
