package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/config"
	"github.com/arixbit/xiaomu-desktop/internal/mediaserver"
	"github.com/egoist/mygo/ui"
)

func TestPrivateMediaLibraryRendersArtwork(t *testing.T) {
	teal := color.RGBA{63, 158, 165, 255}
	rose := color.RGBA{184, 91, 115, 255}
	blue := color.RGBA{75, 131, 192, 255}
	gold := color.RGBA{195, 142, 78, 255}
	violet := color.RGBA{143, 103, 181, 255}
	covers := map[string][]byte{
		"/Items/animation/Images/Primary":  mediaFixtureArtwork(t, 320, 180, teal),
		"/Items/series-lib/Images/Thumb":   mediaFixtureArtwork(t, 320, 180, rose),
		"/Items/docs/Images/Backdrop/0":    mediaFixtureArtwork(t, 320, 180, blue),
		"/Items/moon/Images/Primary":       mediaFixtureArtwork(t, 180, 280, gold),
		"/Items/lighthouse/Images/Primary": mediaFixtureArtwork(t, 180, 280, violet),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "fixture-artwork" || r.URL.Query().Has(mediaPosterServerQuery) || r.URL.Query().Has("api_key") {
			t.Errorf("incorrect authorization for %s", r.URL.Path)
			http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
			return
		}
		if img, ok := covers[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "image/png")
			w.Write(img)
			return
		}
		switch r.URL.Path {
		case "/Users/viewer/Views":
			io.WriteString(w, `{"Items":[
				{"Name":"动画电影","Id":"animation","Type":"CollectionFolder","CollectionType":"movies","ImageTags":{"Primary":"fixture","Thumb":"unused"}},
				{"Name":"剧集","Id":"series-lib","Type":"CollectionFolder","CollectionType":"tvshows","ImageTags":{"Thumb":"fixture"}},
				{"Name":"纪录片","Id":"docs","Type":"CollectionFolder","CollectionType":"movies","BackdropImageTags":["fixture"]}] }`)
		case "/Users/viewer/Items":
			q := r.URL.Query()
			if q.Get("Recursive") != "false" || q.Get("EnableImageTypes") != "Primary,Thumb,Backdrop" || q.Get("ParentId") != "animation" {
				t.Errorf("unexpected directory query: %v", q)
			}
			io.WriteString(w, `{"Items":[
				{"Name":"纸月亮","Id":"moon","Type":"Movie","ProductionYear":2024,"ImageTags":{"Primary":"fixture"}},
				{"Name":"灯塔日记","Id":"lighthouse","Type":"Series","ProductionYear":2025,"ImageTags":{"Primary":"fixture"}},
				{"Name":"家庭短片","Id":"folder","Type":"Folder","IsFolder":true}] }`)
		case "/Users/viewer/Items/moon":
			io.WriteString(w, `{"Name":"纸月亮","Id":"moon","Type":"Movie","MediaSources":[{"Id":"fixture","Protocol":"File","Container":"mp4","SupportsDirectPlay":true}]}`)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer resetMediaPosterAuth()

	a := &app{}
	defer a.close()
	a.library.root = &config.Config{URL: "https://example.com/fixture-config"}
	a.media.servers = []savedMediaServer{{ID: "fixture-art", Name: "家庭影院", BaseURL: server.URL, Product: string(mediaserver.ProductEmby), UserID: "viewer", AccessToken: "fixture-artwork"}}
	a.syncMediaPosterAuth()
	var opened string
	a.open = func(raw string) (*ui.VideoPlayer, error) {
		opened = playedURL(t, raw)
		return ui.NewVideoPlayer(&timedVideo{})
	}
	tt := ui.NewTester(a.view, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, page shows %v", label, err, tt.Texts())
		}
	}
	assertCover := func(label string, tint color.RGBA) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		var sample color.RGBA
		for time.Now().Before(deadline) {
			tt.Frame()
			tt.Advance(35 * time.Millisecond)
			if card, ok := tt.Find(label); ok {
				if card.H <= card.W {
					t.Fatalf("expected a portrait cover for %s: %+v", label, card)
				}
				sample = tt.Image().RGBAAt(int(card.X+card.W*0.28), int(card.Y+card.H*0.18))
				if math.Abs(float64(sample.R)-float64(tint.R)) < 24 &&
					math.Abs(float64(sample.G)-float64(tint.G)) < 24 &&
					math.Abs(float64(sample.B)-float64(tint.B)) < 24 {
					return
				}
			}
			time.Sleep(12 * time.Millisecond)
		}
		t.Fatalf("server artwork for %s did not paint on the card, sampled %v", label, sample)
	}
	screenshot := func(name string) {
		t.Helper()
		if dir := os.Getenv("XIAOMU_UX_VERIFY_DIR"); dir != "" {
			var buf bytes.Buffer
			if err := png.Encode(&buf, tt.Image()); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}

	click("家庭影院")
	assertCover("进入 动画电影", teal)
	assertCover("进入 剧集", rose)
	assertCover("进入 纪录片", blue)
	screenshot("media-artwork-root.png")
	click("进入 动画电影")
	assertCover("播放 纸月亮", gold)
	assertCover("进入 灯塔日记", violet)
	if _, visible := tt.Find("进入 家庭短片"); !visible {
		t.Fatal("a directory without artwork should still be available")
	}
	screenshot("media-artwork-directory.png")
	click("播放 纸月亮")
	if a.player == nil || !strings.HasPrefix(opened, server.URL+"/Videos/moon/stream.mp4?") {
		t.Fatalf("movie cover did not start normal playback: %q", opened)
	}
	click("返回")
	click("返回到 家庭影院")
	if _, visible := tt.Find("进入 动画电影"); !visible || len(a.media.stack) != 1 {
		t.Fatal("the breadcrumb did not return to the root covers")
	}
}

func TestMediaHistoryPosterAfterReaddingServer(t *testing.T) {
	const token = "fixture-current"
	cover := mediaFixtureArtwork(t, 20, 30, color.RGBA{63, 158, 165, 255})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Sessions/Logout":
			w.WriteHeader(http.StatusNoContent)
		case "/Items/movie/Images/Primary":
			if r.Header.Get("X-Emby-Token") != token {
				http.Error(w, "fixture authentication failed", http.StatusUnauthorized)
				return
			}
			if q := r.URL.Query(); q.Get("maxHeight") != "480" || q.Has(mediaPosterServerQuery) {
				t.Errorf("unexpected poster query: %v", q)
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(cover)
		case "/Users/viewer/Items/movie":
			io.WriteString(w, `{"Name":"示例电影","Id":"movie","Type":"Movie"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer resetMediaPosterAuth()
	a := &app{open: func(string) (*ui.VideoPlayer, error) { return ui.NewVideoPlayer(&timedVideo{}) }}
	defer a.close()
	old := savedMediaServer{ID: "removed", BaseURL: server.URL, Product: string(mediaserver.ProductEmby), UserID: "viewer", AccessToken: "fixture-old", ServerID: "stable"}
	a.upsertMediaServer(old)
	imageURL := server.URL + "/Items/movie/Images/Primary?maxHeight=480"
	entry := historyEntry{Kind: historyKindMedia, SiteKey: old.historyKey(), MediaUser: old.UserID, VideoID: "movie", Name: "示例电影", Pic: stampMediaPosterURL(imageURL, old.ID)}
	a.removeMediaServer(old.ID)
	other := old
	other.ID, other.UserID, other.AccessToken = "other", "other-viewer", "fixture-other"
	a.upsertMediaServer(other)
	current := old
	current.ID, current.AccessToken = "", token
	a.upsertMediaServer(current)
	current, ok := a.mediaServerForHistory(entry)
	if !ok || current.ID == old.ID {
		t.Fatal("history entry did not resolve to the re-added account")
	}

	var src ui.ImageSource
	tt := ui.NewTester(func(c *ui.Context) { src = a.historyPoster(c, entry) }, 320, 200)
	deadline := time.Now().Add(3 * time.Second)
	for src == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if src == nil {
		t.Fatal("restored history did not load the authenticated poster")
	}

	a.resumeMedia(entry)
	if a.player == nil || a.playingMediaPic != stampMediaPosterURL(imageURL, current.ID) {
		t.Fatalf("resumed playback did not rebind the poster: %q (%s)", a.playingMediaPic, a.status)
	}
}

// Synthetic artwork with a known sky color for sampling the rendered card.
func mediaFixtureArtwork(t *testing.T, width, height int, sky color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			fx, fy := float64(x)/float64(width), float64(y)/float64(height)
			shade := 1.12 - fy*0.54
			if fy > 0.57+0.07*math.Sin(fx*9+1.2) {
				shade *= 0.65
			}
			if fy > 0.73+0.09*math.Sin(fx*11+0.6) {
				shade *= 0.6
			}
			px := color.RGBA{uint8(float64(sky.R) * shade), uint8(float64(sky.G) * shade), uint8(float64(sky.B) * shade), 255}
			dx, dy := float64(x)-float64(width)*0.71, float64(y)-float64(height)*0.30
			if math.Hypot(dx, dy) < float64(min(width, height))*0.10 {
				px = color.RGBA{250, 207, 142, 255}
			}
			img.SetRGBA(x, y, px)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
