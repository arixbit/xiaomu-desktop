package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSavedSourceProfilesMigrateAndRestoreSelection(t *testing.T) {
	var goodPlaylistReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.json", "/b.json":
			fmt.Fprint(w, `{"sites":[{"key":"cms","name":"测试站","type":1,"api":"./cms"}]}`)
		case "/cms":
			fmt.Fprint(w, `{"pagecount":1,"list":[]}`)
		case "/old.m3u":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:-1,原频道\nhttps://example.com/old.m3u8\n")
		case "/new.json":
			fmt.Fprint(w, `{"lives":[{"name":"已失效","url":"./unavailable"},{"name":"可用","url":"./good.m3u"}]}`)
		case "/good.m3u":
			goodPlaylistReads.Add(1)
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:-1,新频道\nhttps://example.com/new.m3u8\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "source.json")
	originalVOD := sourceProfile{URL: server.URL + "/a.json", Assets: "/script/a"}
	newVOD := sourceProfile{URL: server.URL + "/b.json", Assets: "/script/b"}
	originalLive := sourceProfile{URL: server.URL + "/old.m3u"}
	newLive := sourceProfile{URL: server.URL + "/new.json"}
	if err := writeSavedSource(path, savedSource{URL: originalVOD.URL, Assets: originalVOD.Assets, LiveURL: originalLive.URL}); err != nil {
		t.Fatal(err)
	}
	a := &app{persist: true, sourcePath: path}
	defer a.close()
	a.restoreSavedSource()
	a.switchTab(routeSources)
	if n, m := len(a.sourceProfiles.VODProfiles), len(a.sourceProfiles.LiveProfiles); n != 1 || m != 1 ||
		a.sourceProfiles.VODProfiles[0] != originalVOD || a.sourceProfiles.LiveProfiles[0] != originalLive {
		t.Fatalf("legacy profiles were not preserved: %+v", a.sourceProfiles)
	}
	for _, op := range []struct {
		live    bool
		profile sourceProfile
	}{{false, newVOD}, {true, newLive}} {
		if err := a.saveSourceProfile(op.live, op.profile); err != nil {
			t.Fatal(err)
		}
		if err := a.saveSourceProfile(op.live, op.profile); err != nil {
			t.Fatal(err)
		}
	}
	a.activateSourceProfile(false, newVOD)
	if a.route() != routeSources || a.browser.configURL != newVOD.URL || a.browser.assets != newVOD.Assets ||
		a.configAvailable(originalVOD.URL) || a.live.url != originalLive.URL {
		t.Fatalf("switching VOD did not isolate active configuration: %s", a.status)
	}
	a.activateSourceProfile(true, newLive)
	if a.route() != routeSources || a.live.url != newLive.URL || a.browser.configURL != newVOD.URL ||
		len(a.live.channels) != 1 || a.live.channels[0].Name != "新频道" || goodPlaylistReads.Load() != 1 {
		t.Fatalf("switching live did not select the usable list: %s", a.status)
	}

	restarted := &app{persist: true, sourcePath: path}
	defer restarted.close()
	restarted.restoreSavedSource()
	restarted.switchTab(routeLive)
	if restarted.browser.configURL != newVOD.URL || restarted.browser.assets != newVOD.Assets ||
		restarted.live.url != newLive.URL || len(restarted.live.channels) != 1 ||
		restarted.live.channels[0].Name != "新频道" || goodPlaylistReads.Load() != 1 {
		t.Fatalf("could not restore the active configs and channel cache: %s", restarted.status)
	}
	if len(restarted.sourceProfiles.VODProfiles) != 2 || len(restarted.sourceProfiles.LiveProfiles) != 2 {
		t.Fatalf("duplicate or missing saved addresses: %+v", restarted.sourceProfiles)
	}
	restarted.switchTab(routeSources)
	restarted.activateSourceProfile(false, originalVOD)
	if restarted.browser.configURL != originalVOD.URL || restarted.browser.assets != originalVOD.Assets ||
		restarted.live.url != newLive.URL || !restarted.configAvailable(originalVOD.URL) || restarted.configAvailable(newVOD.URL) {
		t.Fatalf("could not switch back to the previous VOD config: %s", restarted.status)
	}
}

func TestSavedSourceProfileActivationFailurePreservesCurrentSource(t *testing.T) {
	var candidateReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		candidateReads.Add(1)
		switch r.URL.Path {
		case "/valid.json":
			fmt.Fprint(w, `{"sites":[{"key":"other","name":"候选站","type":1,"api":"./cms"}]}`)
		case "/unavailable.json":
			fmt.Fprint(w, `{"lives":[{"name":"无频道","url":"./missing.m3u"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	vod := sourceProfile{URL: "https://example.com/a.json", Assets: "/script/a"}
	live := sourceProfile{URL: "https://example.com/live.m3u"}
	path := filepath.Join(t.TempDir(), "source.json")
	a := &app{persist: true, sourcePath: path}
	defer a.close()
	if err := writeSavedSource(path, savedSource{URL: vod.URL, Assets: vod.Assets, LiveURL: live.URL}); err != nil {
		t.Fatal(err)
	}
	a.browser.configURL, a.browser.assets, a.live.url = vod.URL, vod.Assets, live.URL
	badProfile := sourceProfile{URL: server.URL + "/unavailable.json"}
	a.activateSourceProfile(false, badProfile)
	if candidateReads.Load() != 0 {
		t.Fatal("saved profile was fetched outside source management")
	}
	a.switchTab(routeSources)
	a.activateSourceProfile(false, badProfile)
	if !strings.Contains(a.status, "没有影视站点") {
		t.Fatalf("unexpected VOD failure status: %q", a.status)
	}
	a.activateSourceProfile(true, badProfile)
	if !strings.Contains(a.status, "未能加载任何直播频道") {
		t.Fatalf("unexpected live failure status: %q", a.status)
	}
	a.sourcePath = t.TempDir()
	a.activateSourceProfile(false, sourceProfile{URL: server.URL + "/valid.json"})
	if !strings.Contains(a.status, "启用影视配置失败") || a.browser.configURL != vod.URL ||
		a.browser.assets != vod.Assets || a.live.url != live.URL {
		t.Fatalf("failed activation changed the current source: %s", a.status)
	}
	if saved, err := readSavedSource(path); err != nil || saved.URL != vod.URL || saved.LiveURL != live.URL {
		t.Fatalf("failed activation changed persisted selection: %+v, %v", saved, err)
	}
}

func TestSavedSourceProfileResultIgnoredAfterLeavingManagement(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"sites":[{"key":"cms","name":"测试站","type":1,"api":"./cms"}]}`)
	}))
	defer server.Close()

	updates := make(chan func(), 1)
	a := &app{nav: []routeKind{routeSources}, dispatch: func(update func()) { updates <- update }}
	defer a.close()
	profile := sourceProfile{URL: server.URL + "/new.json"}
	if err := a.saveSourceProfile(false, profile); err != nil {
		t.Fatal(err)
	}
	a.activateSourceProfile(false, profile)
	select {
	case update := <-updates:
		a.switchTab(routeHistory)
		a.switchTab(routeSources)
		update()
	case <-time.After(5 * time.Second):
		t.Fatal("profile load did not finish")
	}
	if a.route() != routeSources || a.browser.configURL != "" || a.sourceProfiles.URL != "" {
		t.Fatal("a late activation changed the source after leaving and returning to source management")
	}
}
