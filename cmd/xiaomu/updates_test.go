package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// nearRect allows for sub-pixel differences in text metrics across platforms.
func nearRect(a, b ui.Rect) bool {
	return math.Abs(float64(a.X-b.X)) < 0.5 && math.Abs(float64(a.Y-b.Y)) < 0.5 &&
		math.Abs(float64(a.W-b.W)) < 0.5 && math.Abs(float64(a.H-b.H)) < 0.5
}

func TestSidebarUpdateHint(t *testing.T) {
	a := &app{}
	t.Cleanup(a.close)
	tt := ui.NewTester(a.view, 640, 420)
	before, ok := tt.Find("检查更新")
	if !ok {
		t.Fatal("update entry is missing")
	}
	if _, ok := tt.Find("新版本提示"); ok {
		t.Fatal("an unchecked version already shows an update hint")
	}
	a.setAvailableUpdate("0.8.5")
	tt.Frame()
	button, ok := tt.Find("有新版本")
	if !ok || !nearRect(button, before) {
		t.Fatalf("update hint moved or replaced the sidebar entry: before=%+v after=%+v", before, button)
	}
	dot, ok := tt.Find("新版本提示")
	if !ok || dot.W < 1 || dot.H < 1 || dot.X < button.X || dot.Y < button.Y || dot.X+dot.W > button.X+button.W || dot.Y+dot.H > button.Y+button.H {
		t.Fatalf("update dot is outside its button: button=%+v dot=%+v", button, dot)
	}
	if button.X+button.W > sidebarWidth+20 || button.Y < 210 || button.Y+button.H > 420 {
		t.Fatalf("update hint does not fit the bottom-left sidebar: %+v", button)
	}
	// The updater clears availability for up-to-date, failed and skipped checks.
	a.setAvailableUpdate("")
	tt.Frame()
	if !tt.HasText("检查更新") || tt.HasText("有新版本") {
		t.Fatalf("cleared availability left a stale hint: %v", tt.Texts())
	}
	if _, ok := tt.Find("新版本提示"); ok {
		t.Fatal("cleared availability left a stale dot")
	}
}

func TestAvailableUpdateUsesWindowDispatch(t *testing.T) {
	queued := make(chan func(), 2)
	a := &app{dispatch: func(update func()) { queued <- update }}
	t.Cleanup(a.close)
	go a.setAvailableUpdate("0.8.5")
	var apply func()
	select {
	case apply = <-queued:
	case <-time.After(time.Second):
		t.Fatal("update availability did not dispatch to the UI thread")
	}
	if a.availableUpdate != "" {
		t.Fatal("background update changed UI state before dispatch")
	}
	apply()
	if a.availableUpdate != "0.8.5" {
		t.Fatal("dispatched availability did not reach the sidebar state")
	}
	a.setAvailableUpdate("")
	a.close()
	(<-queued)()
	if a.availableUpdate != "0.8.5" {
		t.Fatal("a queued update changed state after the window closed")
	}
}

func TestUpdateButtonRemainsClickable(t *testing.T) {
	for _, version := range []string{"", "0.8.5"} {
		t.Run("version="+version, func(t *testing.T) {
			clicks := 0
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Box(c).Fill().Children(func() {
					if updateButton(c, version).Clicked() {
						clicks++
					}
				})
			}, sidebarWidth-20, 60)
			label := "检查更新"
			if version != "" {
				label = "有新版本"
			}
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
			if clicks != 1 {
				t.Fatalf("clicking %s activated the button %d times", label, clicks)
			}
			if version != "" {
				dot, ok := tt.Find("新版本提示")
				if !ok {
					t.Fatal("missing update dot")
				}
				tt.ClickAt(dot.X+dot.W/2, dot.Y+dot.H/2)
				if clicks != 2 {
					t.Fatal("update dot swallowed the button click")
				}
			}
		})
	}
}

// Serve the actual request URLs entirely in process, with no DNS or network.
func localUpdateSource(t *testing.T, platform, arch string, pub ed25519.PublicKey, handler http.HandlerFunc) *desktopUpdateSource {
	t.Helper()
	s := newDesktopUpdateSource(platform, arch)
	s.client = &http.Client{Transport: updateRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler(w, r)
		return w.Result(), nil
	}), CheckRedirect: updateResumeRedirect}
	s.archive = s.client
	s.pub = pub
	s.delays = nil
	s.partial = newTestStore(t)
	return s
}

func TestDesktopUpdateSources(t *testing.T) {
	if newDesktopUpdateSource("darwin", "ppc64") != nil || newDesktopUpdateSource("freebsd", "amd64") != nil {
		t.Fatal("unsupported target")
	}
	pub, priv := updateTestKey(t)
	for _, platform := range []string{"darwin", "windows", "linux"} {
		for _, arch := range []string{"arm64", "amd64"} {
			target := platform + "-" + arch
			t.Run(target, func(t *testing.T) {
				const base = "https://dl.arixbit.me/desktop/"
				name := "update-" + target + ".json"
				path := "v0.11.6/xiaomu-0.11.6-" + target + ".tar.gz"
				payload := packageBytes(70)
				art := signedPackage("0.11.6", base+path, payload, pub, priv)
				calls := 0
				src := localUpdateSource(t, platform, arch, pub, func(w http.ResponseWriter, r *http.Request) {
					calls++
					if r.UserAgent() != "xiaomu-updater" {
						t.Errorf("UA %q", r.UserAgent())
					}
					switch r.URL.String() {
					case base + "stable/" + name:
						if calls == 1 {
							http.NotFound(w, r)
							return
						}
						json.NewEncoder(w).Encode(art)
					case "https://xiaomu.arixbit.me/desktop/stable/" + name:
						http.NotFound(w, r)
					case updateReleaseDownloadBase + name:
						if calls != 3 {
							t.Fatal("unexpected manifest fallback")
						}
						json.NewEncoder(w).Encode(art)
					case base + path:
						http.Redirect(w, r, "https://example.com/cdn", 302)
					case "https://example.com/cdn":
						w.Write(payload[:25])
					case "https://xiaomu.arixbit.me/desktop/" + path:
						if r.Header.Get("Range") != "bytes=25-" {
							t.Fatal("website lost range")
						}
						w.WriteHeader(503)
					case projectURL + "/releases/download/" + path:
						if r.Header.Get("Range") != "bytes=25-" {
							t.Fatal("lost range")
						}
						w.Header().Set("Content-Range", "bytes 25-69/70")
						w.WriteHeader(206)
						w.Write(payload[25:])
					default:
						t.Fatalf("unexpected %s", r.URL)
					}
				})
				for _, want := range []int{3, 4} {
					body, err := src.Manifest(t.Context(), false)
					if err != nil {
						t.Fatal(err)
					}
					var got updateArtifact
					err = json.NewDecoder(body).Decode(&got)
					body.Close()
					if calls != want || err != nil || got.URL != art.URL || got.Signature != art.Signature {
						t.Fatalf("manifest %+v calls=%d err=%v", got, calls, err)
					}
				}
				body, err := src.Open(t.Context(), art.URL)
				if err != nil {
					t.Fatal(err)
				}
				data, err := readResume(t, body)
				if err != nil || string(data) != string(payload) || calls != 8 {
					t.Fatalf("download = %q calls=%d err=%v", data, calls, err)
				}
			})
		}
	}
}

func TestDesktopUpdateManifestFailures(t *testing.T) {
	for _, mode := range []string{"network", "oversize", "cancel", "downgrade"} {
		t.Run(mode, func(t *testing.T) {
			s := newDesktopUpdateSource("linux", "amd64")
			s.delays = []time.Duration{0, 0}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			s.client = &http.Client{Transport: updateRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if _, ok := r.Context().Deadline(); !ok {
					t.Fatal("unbounded request")
				}
				if mode == "cancel" {
					cancel()
					return nil, context.Canceled
				}
				if mode == "network" {
					return nil, io.ErrUnexpectedEOF
				}
				w := httptest.NewRecorder()
				if mode == "downgrade" {
					http.Redirect(w, r, "http://example.com/manifest", 302)
				} else {
					w.Write(make([]byte, updateMaxManifestSize+1))
				}
				return w.Result(), nil
			})}
			if _, err := s.Manifest(ctx, false); err == nil {
				t.Fatal("accepted broken manifest")
			}
			want := map[string]int{"network": 5, "oversize": 3, "cancel": 1, "downgrade": 1}
			if calls != want[mode] {
				t.Fatalf("requests=%d, want %d", calls, want[mode])
			}
		})
	}
}

type updateRoundTripFunc func(*http.Request) (*http.Response, error)

func (f updateRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDesktopUpdateBridge(t *testing.T) {
	for _, platform := range []string{"darwin", "linux", "windows"} {
		for _, status := range []int{404, 503} {
			var urls []string
			s := localUpdateSource(t, platform, "arm64", updateSigningKey(), func(w http.ResponseWriter, r *http.Request) {
				urls = append(urls, r.URL.String())
				if r.URL.String() == updateReleaseDownloadBase+"update-darwin-universal.json" {
					data, err := os.ReadFile("../../scripts/update-darwin-universal-bridge.json")
					if err != nil {
						t.Fatal(err)
					}
					w.Write(data)
					return
				}
				w.WriteHeader(status)
			})
			body, err := s.Manifest(t.Context(), false)
			if body != nil {
				body.Close()
			}
			if platform == "darwin" && status == 404 {
				if err != nil || len(urls) != 4 {
					t.Fatalf("bridge %v %v", urls, err)
				}
			} else if err == nil || len(urls) != 3 {
				t.Fatalf("unexpected fallback %v %v", urls, err)
			}
		}
	}
}

func TestDarwinArchUpdateSourceRetriesTransientErrorsAndRequiresHTTPS(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/update-darwin-universal.json" {
			t.Error("transient 503 must not fall back to universal manifest")
		}
		if attempts.Add(1) == 1 {
			http.Error(w, "temporary", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"version":"0.9.9"}`)
	}))
	defer srv.Close()

	src := &desktopUpdateSource{client: srv.Client(), delays: []time.Duration{time.Millisecond}}
	rc, _, err := src.get(t.Context(), srv.URL)
	if err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	rc.Close()
	if attempts.Load() != 2 {
		t.Fatalf("attempts=%d, want 2", attempts.Load())
	}

	if _, _, err := src.get(context.Background(), "http://example.com/xiaomu.tar.gz"); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("plain HTTP update URL was not rejected: %v", err)
	}

	// Loopback HTTP is allowed for local tests.
	rc, _, err = src.get(context.Background(), srv.URL+"/update-darwin-arm64.json")
	if err != nil {
		t.Fatalf("loopback Open failed: %v", err)
	}
	rc.Close()
}

func TestDarwinArchUpdateSourceKeepsHTTPSAcrossRedirects(t *testing.T) {
	var plainHits atomic.Int32
	var rejectHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		fmt.Fprint(w, "plain")
	}))
	defer plain.Close()

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download":
			http.Redirect(w, r, "/asset", http.StatusFound)
		case "/asset":
			fmt.Fprint(w, "asset")
		default:
			rejectHits.Add(1)
			http.Redirect(w, r, plain.URL+"/asset", http.StatusFound)
		}
	}))
	defer secure.Close()
	upgrade := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secure.URL+"/reject", http.StatusFound)
	}))
	defer upgrade.Close()

	src := &desktopUpdateSource{client: secure.Client(), delays: []time.Duration{time.Millisecond}}
	body, _, err := src.get(context.Background(), secure.URL+"/download")
	if err != nil {
		t.Fatalf("HTTPS redirect failed: %v", err)
	}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil || string(data) != "asset" {
		t.Fatalf("HTTPS redirect response = %q, %v", data, err)
	}
	for _, start := range []string{secure.URL + "/reject", upgrade.URL} {
		body, _, err = src.get(context.Background(), start)
		if body != nil {
			body.Close()
		}
		if !errors.Is(err, errInsecureUpdateRedirect) || plainHits.Load() != 0 {
			t.Fatalf("HTTPS download followed a plain HTTP redirect: err=%v, requests=%d", err, plainHits.Load())
		}
	}
	if rejectHits.Load() != 2 {
		t.Fatalf("insecure redirect should not trigger retries: requests=%d", rejectHits.Load())
	}
}

func TestUniversalBridgeManifestValidForTwoHopMigration(t *testing.T) {
	bridgePath := filepath.Join("..", "..", "scripts", "update-darwin-universal-bridge.json")
	raw, err := os.ReadFile(bridgePath)
	if err != nil {
		t.Fatalf("read bridge manifest: %v", err)
	}
	var manifest struct {
		Version   string `json:"version"`
		Notes     string `json:"notes"`
		URL       string `json:"url"`
		Size      int64  `json:"size"`
		Signature string `json:"signature"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse bridge manifest: %v", err)
	}
	if manifest.Version != "0.9.8" {
		t.Fatalf("bridge manifest version = %q, want 0.9.8", manifest.Version)
	}
	const wantURL = "https://github.com/arixbit/xiaomu-desktop/releases/download/v0.9.8/xiaomu-0.9.8-darwin-universal.tar.gz"
	if manifest.URL != wantURL {
		t.Fatalf("bridge manifest url = %q, want %q", manifest.URL, wantURL)
	}
	if manifest.Size <= 0 {
		t.Fatalf("bridge manifest size = %d, want > 0", manifest.Size)
	}
	if strings.TrimSpace(manifest.Notes) == "" {
		t.Fatal("bridge manifest notes must not be empty")
	}
	sig, err := base64.StdEncoding.DecodeString(manifest.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		t.Fatalf("invalid bridge manifest signature: len=%d err=%v", len(sig), err)
	}

	// Ensure mygo.json still carries a valid Ed25519 public key for updater verification.
	cfgRaw, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil {
		t.Fatalf("read mygo.json: %v", err)
	}
	var cfg struct {
		Updates struct {
			PublicKey string `json:"publicKey"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(cfgRaw, &cfg); err != nil {
		t.Fatalf("parse mygo.json: %v", err)
	}
	pub, err := base64.StdEncoding.DecodeString(cfg.Updates.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("invalid mygo.json updates.publicKey: len=%d err=%v", len(pub), err)
	}
}

func TestDesktopUpdatePinnedStable(t *testing.T) {
	pub, priv := updateTestKey(t)
	const name = "update-linux-arm64.json"
	const release = projectURL + "/releases/download/v0.11.5/"
	art := signedPackage("0.11.5", release+"xiaomu-0.11.5-linux-arm64.tar.gz", []byte("fixture"), pub, priv)
	s := localUpdateSource(t, "linux", "arm64", pub, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.String() {
		case "https://dl.arixbit.me/desktop/stable/" + name:
			http.Redirect(w, r, release+name, http.StatusFound)
		case release + name:
			json.NewEncoder(w).Encode(art)
		default:
			t.Fatalf("bypassed stable: %s", r.URL)
		}
	})
	body, err := s.Manifest(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	var got updateArtifact
	if err := json.NewDecoder(body).Decode(&got); err != nil || got.URL != art.URL || got.Signature != art.Signature {
		t.Fatalf("pinned manifest %+v: %v", got, err)
	}
}

func TestDesktopUpdateManifestTypes(t *testing.T) {
	pub, priv := updateTestKey(t)
	art := signedPackage("0.11.6", "https://dl.arixbit.me/desktop/v0.11.6/xiaomu-0.11.6-linux-arm64.tar.gz", []byte("fixture"), pub, priv)
	valid, err := json.Marshal(art)
	if err != nil {
		t.Fatal(err)
	}
	for field, malformed := range map[string]string{
		"notes":     `{"notes":{},` + string(valid[1:]),
		"date":      `{"date":42,` + string(valid[1:]),
		"deltas":    `{"deltas":{},` + string(valid[1:]),
		"previous":  `{"previous":[{"size":"bad"}],` + string(valid[1:]),
		"URL":       strings.Replace(string(valid), `"url"`, `"URL"`, 1),
		"Signature": strings.Replace(string(valid), `"signature"`, `"Signature"`, 1),
	} {
		t.Run(field, func(t *testing.T) {
			s := localUpdateSource(t, "linux", "arm64", pub, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.String() == updateReleaseDownloadBase+"update-linux-arm64.json" {
					w.Write(valid)
					return
				}
				io.WriteString(w, malformed)
			})
			body, err := s.Manifest(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			got, err := readResume(t, body)
			if err != nil || string(got) != string(valid) {
				t.Fatalf("malformed stable reached MyGo: %s (%v)", got, err)
			}
		})
	}
}

func TestDesktopUpdateMirrorOrder(t *testing.T) {
	pub, priv := updateTestKey(t)
	const dl = "https://dl.arixbit.me/desktop/"
	const site = "https://xiaomu.arixbit.me/desktop/"
	const name = "update-windows-arm64.json"
	const path = "v0.11.6/xiaomu-0.11.6-windows-arm64.tar.gz"
	const gh = projectURL + "/releases/download/"
	payload := packageBytes(70)
	art := signedPackage("0.11.6", dl+path, payload, pub, priv)
	manifest, err := json.Marshal(art)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		feeds, packages []string
	}{
		{"primary", []string{dl}, []string{dl}},
		{"package mirror", []string{dl}, []string{dl, site}},
		{"website first", []string{dl, site}, []string{site}},
		{"website then GitHub", []string{dl, site}, []string{site, gh}},
		{"GitHub only", []string{dl, site, gh}, []string{gh}},
		{"all unavailable", []string{dl}, []string{dl, site, gh}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []string
			for _, base := range tc.feeds {
				if base == gh {
					want = append(want, updateReleaseDownloadBase+name)
				} else {
					want = append(want, base+"stable/"+name)
				}
			}
			for _, base := range tc.packages {
				want = append(want, base+path)
			}
			calls := 0
			s := localUpdateSource(t, "windows", "arm64", pub, func(w http.ResponseWriter, r *http.Request) {
				if calls >= len(want) || r.URL.String() != want[calls] {
					t.Fatalf("request %d: %s, expected %v", calls, r.URL, want)
				}
				calls++
				if calls == len(tc.feeds) {
					w.Write(manifest)
					return
				}
				if calls > len(tc.feeds) && r.Header.Get("Range") != "bytes=25-" {
					t.Fatal("lost partial across mirrors")
				}
				if calls < len(want) || tc.name == "all unavailable" {
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Range", "bytes 25-69/70")
				w.WriteHeader(206)
				w.Write(payload[25:])
			})
			writePartial(t, s.partial.dir, art.partialMeta(), payload[:25])
			body, err := s.Manifest(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := readResume(t, body)
			if err != nil || string(raw) != string(manifest) {
				t.Fatal("manifest was rewritten")
			}
			body, err = s.Open(t.Context(), art.URL)
			if calls != len(want) {
				t.Fatalf("requests=%d expected %v", calls, want)
			}
			if tc.name == "all unavailable" {
				if err == nil {
					body.Close()
					t.Fatal("accepted unavailable package")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := readResume(t, body)
			if err != nil || string(data) != string(payload) {
				t.Fatalf("resumed %d bytes: %v", len(data), err)
			}
		})
	}
}

func TestDesktopUpdateManifestRedirectHosts(t *testing.T) {
	const name = "update-linux-arm64.json"
	const stable = "https://dl.arixbit.me/desktop/stable/" + name
	const pinned = projectURL + "/releases/download/v0.11.5/" + name
	const latest = updateReleaseDownloadBase + name
	const tagged = projectURL + "/releases/download/v0.11.6/" + name
	const asset = "https://release-assets.githubusercontent.com/github-production-release-asset/fixture?download=1"
	for _, tc := range []struct {
		name  string
		chain []string
		allow bool
	}{
		{"stable", []string{stable, pinned, asset}, true},
		{"latest", []string{latest, tagged, asset}, true},
		{"objects", []string{latest, "https://objects.githubusercontent.com/fixture"}, true},
		{"release CDN", []string{latest, "https://github-releases.githubusercontent.com/fixture"}, true},
		{"external", []string{stable, "https://example.com/" + name}, false},
		{"after GitHub", []string{stable, pinned, "https://example.com/" + name}, false},
		{"after asset", []string{latest, tagged, asset, "https://example.com/fixture"}, false},
		{"user content", []string{latest, "https://raw.githubusercontent.com/fixture"}, false},
		{"lookalike", []string{latest, "https://release-assets.githubusercontent.com.example.com/fixture"}, false},
		{"userinfo", []string{latest, "https://example.com@objects.githubusercontent.com/fixture"}, false},
		{"port", []string{latest, "https://objects.githubusercontent.com:8443/fixture"}, false},
		{"other repository", []string{latest, "https://github.com/example/other/releases/download/v0.11.6/" + name}, false},
		{"other target", []string{latest, strings.Replace(tagged, "arm64", "amd64", 1)}, false},
		{"bypass pin", []string{stable, tagged}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := localUpdateSource(t, "linux", "arm64", updateSigningKey(), func(w http.ResponseWriter, r *http.Request) {
				if r.URL.String() != tc.chain[calls] {
					t.Fatalf("unexpected request %s", r.URL)
				}
				calls++
				if calls < len(tc.chain) {
					http.Redirect(w, r, tc.chain[calls], 302)
					return
				}
				w.Write([]byte("fixture"))
			})
			body, _, err := s.get(t.Context(), tc.chain[0])
			if body != nil {
				body.Close()
			}
			if tc.allow {
				if err != nil || calls != len(tc.chain) {
					t.Fatalf("blocked redirect: calls=%d err=%v", calls, err)
				}
			} else if !errors.Is(err, errInsecureUpdateRedirect) || calls != len(tc.chain)-1 {
				t.Fatalf("untrusted redirect: calls=%d err=%v", calls, err)
			}
		})
	}
}
