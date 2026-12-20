package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
)

func fixPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{uint8(x), uint8(y), 120, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func fixPump(t *testing.T, q <-chan func(), ready func() bool, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for !ready() {
		select {
		case f := <-q:
			f()
		case <-time.After(time.Millisecond):
		case <-timer.C:
			t.Fatal("work did not settle")
		}
	}
}

func TestPosterBudgetAndNetImageCache(t *testing.T) {
	small, large, tooLarge := fixPNG(t, 512, 512), fixPNG(t, 2048, 2048), fixPNG(t, 4097, 1024)
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/large":
			w.Header().Set("Content-Type", "image/png")
			w.Write(large)
		case "/small":
			w.Header().Set("Content-Type", "image/png")
			w.Write(small)
		case "/oversize":
			w.Header().Set("Content-Type", "image/png")
			w.Write(tooLarge)
		case "/cached":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "max-age=3600")
			w.Write(small)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	img, err := fetchPoster(context.Background(), srv.URL+"/large")
	if err != nil {
		t.Fatal(err)
	}
	w, h := ui.ImageSize(img)
	if w != posterMaxSide || h != posterMaxSide {
		t.Fatalf("large poster size=%vx%v want=%dx%d", w, h, posterMaxSide, posterMaxSide)
	}
	smallImg, err := fetchPoster(context.Background(), srv.URL+"/small")
	if err != nil {
		t.Fatal(err)
	}
	sw, sh := ui.ImageSize(smallImg)
	if sw != 512 || sh != 512 {
		t.Fatalf("small poster was resized: %vx%v", sw, sh)
	}
	if _, err := fetchPoster(context.Background(), srv.URL+"/oversize"); err == nil {
		t.Error("over-budget dimensions decoded")
	}

	// Verify app.poster delegates cleanly to MyGo ui/netimage with warm cache hits.
	cachedURL := fmt.Sprintf("%s/cached", srv.URL)
	defer netimage.Forget(cachedURL)

	a := &app{}
	defer a.close()
	var got ui.ImageSource
	tt := ui.NewTester(func(c *ui.Context) {
		got = a.poster(c, cachedURL)
		if a.poster(c, "javascript:alert(1)") != nil {
			t.Error("non-http poster URL should be ignored")
		}
	}, 200, 200)

	deadline := time.Now().Add(2 * time.Second)
	for got == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if got == nil {
		t.Fatal("netimage poster did not load")
	}
	before := requests.Load()
	for range 10 {
		tt.Frame()
		if got == nil {
			t.Fatal("warm netimage cache lost image")
		}
	}
	if requests.Load() != before {
		t.Errorf("warm netimage cache hit network: before=%d after=%d", before, requests.Load())
	}
}

func isolatePosterCache(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LocalAppData", dir)
	cache, err := os.UserCacheDir()
	rel, relErr := filepath.Rel(dir, cache)
	if err != nil || relErr != nil || !filepath.IsLocal(rel) {
		t.Fatalf("poster cache outside test directory: %q", cache)
	}
}

func diskTestPosters(t *testing.T, raw string) (*discoveryPosters, string) {
	t.Helper()
	isolatePosterCache(t)
	path, _, _ := cachedDiscoveryPoster(raw)
	p := &discoveryPosters{decodeSlots: make(chan struct{}, discoveryDecodes)}
	// Run pruning synchronously before TempDir cleanup, which needs exclusive access on Windows.
	p.pruneOnce.Do(func() {
		t.Cleanup(func() { pruneDiscoveryPosters(filepath.Dir(path)) })
	})
	return p, path
}

func TestDiscoveryPosterDecodeAndDiskCache(t *testing.T) {
	img := fixPNG(t, 48, 72)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Write(img)
	}))
	defer srv.Close()
	p, path := diskTestPosters(t, srv.URL)
	for range 4 {
		p.decodeSlots <- struct{}{}
	}
	done := make(chan ui.ImageSource, 1)
	go func() { done <- p.fetch(t.Context(), srv.URL) }()
	fixPump(t, nil, func() bool { return hits.Load() == 1 }, 2*time.Second)
	select {
	case <-done:
		t.Fatal("decode ran with four occupied slots")
	case <-time.After(30 * time.Millisecond):
	}
	<-p.decodeSlots
	select {
	case src := <-done:
		if src == nil {
			t.Fatal("poster did not decode")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("decode slot was not reused")
	}
	if p.fetch(t.Context(), srv.URL) == nil || hits.Load() != 1 {
		t.Fatal("second fetch should use disk")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if p.fetch(ctx, srv.URL) != nil || hits.Load() != 1 {
		t.Fatal("canceled disk hit should skip decoding and downloading")
	}

	if err := os.WriteFile(path, []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	if p.fetch(t.Context(), srv.URL) == nil || hits.Load() != 2 {
		t.Fatal("corrupt cache should be replaced")
	}

	// Make the cache directory resolve through an ordinary file.
	t.Setenv("XDG_CACHE_HOME", path)
	t.Setenv("HOME", path)
	t.Setenv("LocalAppData", path)
	if p.fetch(t.Context(), srv.URL) == nil || hits.Load() != 3 {
		t.Fatal("a failed cache write must not hide a decoded poster")
	}
}

func TestDiscoveryPosterCancelWhileWaitingToDecode(t *testing.T) {
	img := fixPNG(t, 48, 72)
	synctest.Test(t, func(t *testing.T) {
		p := &discoveryPosters{decodeSlots: make(chan struct{}, discoveryDecodes)}
		for range discoveryDecodes {
			p.decodeSlots <- struct{}{}
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan ui.ImageSource, 1)
		go func() { done <- p.decode(ctx, img) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case src := <-done:
			if src != nil {
				t.Fatal("canceled poster was decoded")
			}
		default:
			<-p.decodeSlots
			t.Fatal("canceled poster still waiting for a slot")
		}
	})
}

func TestDiscoveryPosterEvictsBrokenFreshCache(t *testing.T) {
	img := fixPNG(t, 48, 72)
	for _, mode := range []string{"offline", "no-store"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "offline" {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				w.Write(img)
			}))
			defer srv.Close()
			p, path := diskTestPosters(t, srv.URL)
			for _, data := range [][]byte{img[:len(img)/2], []byte("broken")} {
				if !(posterMetadata{}).save(path, http.Header{}, data) {
					t.Fatal("could not seed damaged cache")
				}
				src := p.fetch(t.Context(), srv.URL)
				if (src != nil) != (mode == "no-store") {
					t.Fatal("wrong recovery result")
				}
				for _, file := range []string{path, path + ".json"} {
					if _, err := os.Stat(file); !os.IsNotExist(err) {
						t.Fatalf("bad cache retained: %s (%v)", file, err)
					}
				}
			}
		})
	}
}

func TestDiscoveryPosterRepairsTruncatedCacheAfter304(t *testing.T) {
	img := fixPNG(t, 48, 72)
	var hits, revalidations atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			revalidations.Add(1)
			w.Header().Set("Cache-Control", "max-age=0")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Cache-Control", "max-age=0")
		if hits.Load() > 1 {
			w.Header().Set("Cache-Control", "max-age=3600")
		}
		w.Write(img)
	}))
	defer srv.Close()
	p, path := diskTestPosters(t, srv.URL)
	if p.fetch(t.Context(), srv.URL) == nil || p.fetch(t.Context(), srv.URL) == nil {
		t.Fatal("valid poster should survive revalidation")
	}
	if err := os.WriteFile(path, img[:len(img)/2], 0600); err != nil {
		t.Fatal(err)
	}
	if p.fetch(t.Context(), srv.URL) == nil || p.fetch(t.Context(), srv.URL) == nil {
		t.Fatal("a truncated cache should be repaired and reused")
	}
	if hits.Load() != 4 || revalidations.Load() != 2 {
		t.Fatalf("requests=%d revalidations=%d, want 4 and 2", hits.Load(), revalidations.Load())
	}
}
