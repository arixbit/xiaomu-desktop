package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/catalog"
	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/library"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/arixbit/xiaomu-desktop/internal/smb"
	"github.com/arixbit/xiaomu-desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

func nextNavigationUpdate(t *testing.T, updates <-chan func()) func() {
	t.Helper()
	select {
	case update := <-updates:
		return update
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the queued UI update")
		return nil
	}
}

func TestKeepRouteRefreshPreservesSiteBelowDetail(t *testing.T) {
	var closed bool
	a := &app{nav: []routeKind{routeSources, routeSite, routeDetail}}
	defer a.close()
	a.browser.site = library.Entry{Site: config.Site{Key: "fixture"}}
	a.browser.session = &navigationSiteSession{closed: &closed}
	a.browser.results = catalog.Page{Videos: []catalog.Video{{ID: "fixture-movie"}}}
	const raw = "https://example.com/refresh.json"
	a.applyLibraryConfigMode(raw, &config.Config{URL: raw}, nil, nil, nil, true)
	a.goBack()
	if a.route() != routeSite || closed || a.browser.site.Site.Key != "fixture" || len(a.browser.results.Videos) != 1 {
		t.Fatalf("goBack after a configuration refresh has route %v, closed session %v, and %d site results, want the open site and its one result", a.route(), closed, len(a.browser.results.Videos))
	}
}

// A site browser only closes this fixture when it loses its session.
type navigationSiteSession struct {
	// Embed the unused methods to match source.Session without setting up a site runtime.
	source.Session
	closed *bool
}

func (s *navigationSiteSession) Close() { *s.closed = true }

func TestKeepRouteRefreshPreservesMediaBrowse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/viewer/Views" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"id":"movies","name":"示例电影库","type":"CollectionFolder","collectionType":"movies"}]}`)
	}))
	defer srv.Close()
	updates := make(chan func(), 8)
	a := &app{nav: []routeKind{routeMedia}, dispatch: func(update func()) { updates <- update }}
	defer a.close()
	a.media.servers = []savedMediaServer{{
		ID: "fixture-server", BaseURL: srv.URL, Product: string(mediaserver.ProductEmby), UserID: "viewer", AccessToken: "fixture-token",
	}}
	a.openMediaServer("fixture-server")
	finish := nextNavigationUpdate(t, updates)
	const raw = "https://example.com/refresh.json"
	a.applyLibraryConfigMode(raw, &config.Config{URL: raw}, nil, nil, nil, true)
	finish()
	if a.route() != routeMedia || a.media.requested || len(a.media.items) != 1 || a.media.items[0].ID != "movies" {
		t.Fatalf("refresh and media browse completed with route %v, request pending %v, and %d items, want the media page with its one item", a.route(), a.media.requested, len(a.media.items))
	}
}

func TestConfigRestorePreservesNavigationAndImportDraft(t *testing.T) {
	a := &app{}
	defer a.close()
	const saved = "https://example.com/saved.json"
	const draft = "https://example.com/draft.json"
	a.switchTab(routeSources)
	a.openImportDialog()
	a.browser.importURL = draft
	a.applyConfigFull(saved, &config.Config{URL: saved, Sites: []config.Site{{Kind: config.KindCSP}}}, true, false, false, "")
	if a.route() != routeSources || !a.browser.importOpen || a.browser.importURL != draft || a.browser.configURL != saved {
		t.Fatalf("saved configuration restore: route=%v, import open=%v, draft=%q, active=%q, want Sources, open dialog and independent URLs", a.route(), a.browser.importOpen, a.browser.importURL, a.browser.configURL)
	}
}

func TestMediaServerDialogCancelDiscardsQueuedLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(navigationMediaLogin))
	defer srv.Close()
	updates := make(chan func(), 1)
	a := &app{dispatch: func(update func()) { updates <- update }}
	defer a.close()
	t.Cleanup(resetMediaPosterAuth)
	a.openAddMediaServer("")
	a.media.addURL, a.media.addUser = srv.URL, "viewer"
	tt := ui.NewTester(a.view, 1120, 760)
	a.submitMediaServer()
	finish := nextNavigationUpdate(t, updates)
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	finish()
	if a.media.addOpen || len(a.media.servers) != 0 {
		t.Fatalf("after Cancel and login completion, dialog open = %v and saved servers = %d, want closed dialog and no saved server", a.media.addOpen, len(a.media.servers))
	}
}

func TestMediaServerDialogCancelDiscardsQueuedSMBConnection(t *testing.T) {
	updates := make(chan func(), 1)
	a := &app{dispatch: func(update func()) { updates <- update }}
	defer a.close()
	a.smb.dial = func(context.Context, smb.Server) (smb.Session, error) {
		return &smbMemSession{share: &smbMem{}}, nil
	}
	a.openAddSMB("")
	a.media.addURL, a.media.addShare = "nas.example.com", "Fixture"
	tt := ui.NewTester(a.view, 1120, 760)
	a.submitSMB()
	finish := nextNavigationUpdate(t, updates)
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	finish()
	if a.media.addOpen || len(a.smbServers()) != 0 || a.route() != routeHome {
		t.Fatalf("after Cancel and SMB completion, dialog open = %v, saved shares = %d, route = %v, want closed dialog, no saved share and Home", a.media.addOpen, len(a.smbServers()), a.route())
	}
}

func TestMediaServerWriteFailurePreservesActiveAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(navigationMediaLogin))
	defer srv.Close()
	a := &app{}
	defer a.close()
	t.Cleanup(resetMediaPosterAuth)
	a.media.path = t.TempDir() // An atomic file rename cannot replace this directory.
	old := savedMediaServer{ID: "fixture-server", Name: "原服务器", BaseURL: srv.URL, UserID: "old", AccessToken: "fixture-old"}
	a.media.servers = []savedMediaServer{old}
	a.openAddMediaServer(old.ID)
	a.media.addUser = "viewer"
	a.submitMediaServer()
	if !a.media.addOpen || !strings.Contains(a.media.addErr, "保存媒体服务器失败") {
		t.Errorf("login with failed write, open = %v, error = %q, want open dialog with a write error", a.media.addOpen, a.media.addErr)
	}
	if current, ok := a.mediaServer(old.ID); !ok || current != old {
		t.Error("failed login save changed the active media account")
	}
	a.removeMediaServer(old.ID)
	if current, ok := a.mediaServer(old.ID); !ok || current != old {
		t.Error("failed removal save changed the active media account")
	}
}

func navigationMediaLogin(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/System/Info/Public":
		_, _ = io.WriteString(w, `{"serverName":"示例库","productName":"Jellyfin Server","id":"fixture-server"}`)
	case "/Users/AuthenticateByName":
		_, _ = io.WriteString(w, `{"accessToken":"fixture-viewer","serverId":"fixture-server","user":{"name":"viewer","id":"viewer"}}`)
	default:
		http.NotFound(w, r)
	}
}
