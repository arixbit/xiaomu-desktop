package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/arixbit/xiaomu-desktop/internal/iptv"
	"github.com/arixbit/xiaomu-desktop/internal/pan"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/egoist/mygo"
)

// Tests that exercise just one store use their own paths without a window.
func (a *app) restoreSavedSource() {
	a.applyStartupSources(readStartupSources(a.resolvedSourcePath()))
}

func (a *app) restoreSMB() {
	a.applyStartupSMB(readStartupSMB(a.smb.path))
}

func TestStartupRestoresIndexesAndLiveBeforeNavigation(t *testing.T) {
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	defer pan.SetDefaultCredentials(pan.DefaultCredentials())
	t.Cleanup(resetMediaPosterAuth)
	const raw = "https://example.com/list.m3u"
	path := filepath.Join(dir, "source.json")
	if err := writeSavedSource(path, savedSource{LiveURL: raw}); err != nil {
		t.Fatal(err)
	}
	cache := cachedLiveSource{
		URL: raw, Sources: []iptv.Source{{Name: "示例", URL: raw}},
		Channels: map[string][]iptv.Channel{raw: {{Name: "频道", Streams: []iptv.Stream{{URL: "https://example.com/1"}}}}},
	}
	if err := writeJSONFile(liveCachePath(path), cache); err != nil {
		t.Fatal(err)
	}
	seed := &app{}
	seed.smb.path = filepath.Join(dir, "smb.json")
	if err := seed.saveSMBServers([]savedSMB{
		{ID: "movies", Address: "nas.example.com", Share: "Movies"},
		{ID: "empty", Address: "nas.example.com", Share: "Empty"},
		{ID: "broken", Address: "nas.example.com", Share: "Broken"},
	}); err != nil {
		t.Fatal(err)
	}
	seed.storeSMBIndex("movies", []smb.FileRef{{Path: "sample.mkv"}})
	seed.storeSMBIndex("empty", nil)
	if err := os.WriteFile(smbIndexPath(seed.smb.path, "broken"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	data := preloadStartup()
	a := &app{}
	defer a.close()
	a.restoreStartup(data)
	if a.route() != routeLive || len(a.live.channels) != 1 || a.live.channels[0].Name != "频道" || a.status != "" {
		t.Fatalf("live route = %v, channels = %v, status = %q", a.route(), a.live.channels, a.status)
	}
	a.live.channels[0].Streams[0].URL = ""
	if a.live.cachedChannels[raw][0].Streams[0].URL == "" {
		t.Fatal("the active playlist modified the startup cache")
	}
	targets := a.privateSearchTargets()
	if len(targets) != 3 || !targets[0].indexed || len(targets[0].files) != 1 ||
		!targets[1].indexed || targets[2].indexed {
		t.Fatal("first search must distinguish populated, empty, and unreadable indexes")
	}
}
