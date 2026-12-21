package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type pkgHit struct {
	path  string
	rang  string
	agent string
}

// pkgServer redirects the stable archive URL to a temporary signed path and
// can stop the first body early, ignore Range, or answer 206 at the wrong offset.
type pkgServer struct {
	payload     []byte
	manifest    []byte
	interruptAt int
	ignoreRange bool
	badRange    bool
	rejectRange bool

	mu    sync.Mutex
	hits  []pkgHit
	blobN int
}

func (s *pkgServer) snapshot() []pkgHit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]pkgHit(nil), s.hits...)
}

func (s *pkgServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits = append(s.hits, pkgHit{path: r.URL.RequestURI(), rang: r.Header.Get("Range"), agent: r.Header.Get("User-Agent")})
		s.mu.Unlock()
		switch r.URL.Path {
		case "/update-darwin-arm64.json", "/update-windows-amd64.json":
			http.Redirect(w, r, "/cdn/manifest", http.StatusFound)
		case "/cdn/manifest":
			_, _ = w.Write(s.manifest)
		case "/xiaomu.tar.gz":
			http.Redirect(w, r, "/signed?exp=1", http.StatusFound)
		case "/signed":
			s.servePayload(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func (s *pkgServer) servePayload(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.blobN++
	n := s.blobN
	s.mu.Unlock()
	rang := r.Header.Get("Range")
	if s.rejectRange && rang != "" {
		http.Error(w, "range", http.StatusBadRequest)
		return
	}
	if rang != "" && s.badRange && n == 1 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(s.payload)-1, len(s.payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(s.payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(s.payload)
		return
	}
	if rang != "" && !s.ignoreRange && !s.badRange {
		start := rangeStart(rang)
		if start < 0 || start > len(s.payload) {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		body := s.payload[start:]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(s.payload)-1, len(s.payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body)
		return
	}
	if s.interruptAt > 0 && n == 1 && rang == "" {
		_, _ = w.Write(s.payload[:s.interruptAt])
		return
	}
	_, _ = w.Write(s.payload)
}

func rangeStart(h string) int {
	rest, ok := strings.CutPrefix(h, "bytes=")
	if !ok {
		return -1
	}
	start, _, _ := strings.Cut(rest, "-")
	n, err := strconv.Atoi(start)
	if err != nil {
		return -1
	}
	return n
}

func updateTestKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func signedPackage(version, rawURL string, payload []byte, pub ed25519.PublicKey, priv ed25519.PrivateKey) updateArtifact {
	sum := sha256.Sum256(payload)
	return updateArtifact{
		Version:   version,
		URL:       rawURL,
		Size:      int64(len(payload)),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sum[:])),
		PublicKey: pub,
	}
}

func packageBytes(n int) []byte {
	b := bytes.Repeat([]byte("xiaomu-update-package|"), n)
	return b[:n]
}

func newTestStore(t *testing.T) *updateResumeStore {
	t.Helper()
	return &updateResumeStore{dir: t.TempDir()}
}

func resumeClient(srv *httptest.Server) *http.Client {
	client := srv.Client()
	client.CheckRedirect = updateResumeRedirect
	return client
}

func readResume(t *testing.T, rc io.ReadCloser) ([]byte, error) {
	t.Helper()
	defer rc.Close()
	return io.ReadAll(rc)
}

func writePartial(t *testing.T, dir string, meta updatePartialMeta, body []byte) {
	t.Helper()
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, updatePartialMetaName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, updatePartialBodyName), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func metaText(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, updatePartialMetaName))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func signedRanges(hits []pkgHit) []string {
	var out []string
	for _, hit := range hits {
		if strings.HasPrefix(hit.path, "/signed") {
			out = append(out, hit.rang)
		}
	}
	return out
}

func TestUpdateResumeContinuesAfterFailure(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(80)
	const failAt = 30
	state := &pkgServer{payload: payload, interruptAt: failAt}
	srv := httptest.NewServer(state.handler())
	defer srv.Close()

	rawURL := srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("1.2.3", rawURL, payload, pub, priv)
	store := newTestStore(t)
	client := resumeClient(srv)

	rc, err := store.Open(context.Background(), client, art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readResume(t, rc)
	if err == nil || len(got) != failAt || !bytes.Equal(got, payload[:failAt]) {
		t.Fatalf("interrupted download = %q, err %v", got, err)
	}
	info, statErr := os.Stat(filepath.Join(store.dir, updatePartialBodyName))
	if statErr != nil || info.Size() != failAt {
		t.Fatalf("partial file = %v, %v", info, statErr)
	}
	meta := metaText(t, store.dir)
	if !strings.Contains(meta, rawURL) || strings.Contains(meta, "exp=") {
		t.Fatalf("partial metadata kept a redirect target: %s", meta)
	}

	rc, err = store.Open(context.Background(), client, art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err = readResume(t, rc)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("resumed package = %d bytes, err %v", len(got), err)
	}
	ranges := signedRanges(state.snapshot())
	if len(ranges) != 2 || ranges[0] != "" || ranges[1] != fmt.Sprintf("bytes=%d-", failAt) {
		t.Fatalf("signed-url ranges = %#v, want \"\", bytes=%d-", ranges, failAt)
	}
	var stable []string
	for _, hit := range state.snapshot() {
		if hit.path == "/xiaomu.tar.gz" {
			stable = append(stable, hit.rang)
			if hit.agent != "xiaomu-updater" {
				t.Fatalf("User-Agent = %q", hit.agent)
			}
		}
	}
	if len(stable) != 2 || stable[0] != "" || stable[1] != fmt.Sprintf("bytes=%d-", failAt) {
		t.Fatalf("stable URL was not requested again: %#v", stable)
	}
	onDisk, err := os.ReadFile(filepath.Join(store.dir, updatePartialBodyName))
	if err != nil || !bytes.Equal(onDisk, payload) {
		t.Fatalf("kept package = %d bytes, err %v", len(onDisk), err)
	}

	before := len(state.snapshot())
	rc, err = store.Open(context.Background(), client, art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err = readResume(t, rc)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal(err)
	}
	if len(state.snapshot()) != before {
		t.Fatal("verified package was downloaded again")
	}
}

func TestUpdateResumeRestartsWhenRangeIgnored(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(64)
	state := &pkgServer{payload: payload, ignoreRange: true}
	srv := httptest.NewServer(state.handler())
	defer srv.Close()

	rawURL := srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("1.2.3", rawURL, payload, pub, priv)
	store := newTestStore(t)
	prefix := bytes.Repeat([]byte{0xA1}, 16)
	writePartial(t, store.dir, art.partialMeta(), prefix)

	rc, err := store.Open(context.Background(), resumeClient(srv), art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readResume(t, rc)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("download after ignored Range = %d bytes, err %v", len(got), err)
	}
	if bytes.HasPrefix(got, prefix) && !bytes.HasPrefix(payload, prefix) {
		t.Fatal("full 200 response was appended to the partial package")
	}
	ranges := signedRanges(state.snapshot())
	if len(ranges) != 1 || ranges[0] != "bytes=16-" {
		t.Fatalf("ranges = %#v", ranges)
	}
	onDisk, err := os.ReadFile(filepath.Join(store.dir, updatePartialBodyName))
	if err != nil || !bytes.Equal(onDisk, payload) {
		t.Fatalf("stored package = %q, err %v", onDisk, err)
	}
}

func TestUpdateResumeRestartsWhenContentRangeMismatches(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(48)
	state := &pkgServer{payload: payload, badRange: true}
	srv := httptest.NewServer(state.handler())
	defer srv.Close()

	rawURL := srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("1.2.3", rawURL, payload, pub, priv)
	store := newTestStore(t)
	writePartial(t, store.dir, art.partialMeta(), bytes.Repeat([]byte{0xA1}, 16))

	rc, err := store.Open(context.Background(), resumeClient(srv), art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readResume(t, rc)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("download after mismatched 206 = %d bytes, err %v", len(got), err)
	}
	ranges := signedRanges(state.snapshot())
	if len(ranges) != 2 || ranges[0] != "bytes=16-" || ranges[1] != "" {
		t.Fatalf("ranges = %#v, want a ranged attempt then a full download", ranges)
	}
}

func TestUpdateResumeDoesNotAppendAcrossVersions(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(40)
	state := &pkgServer{payload: payload, rejectRange: true}
	srv := httptest.NewServer(state.handler())
	defer srv.Close()

	rawURL := srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("2.0.0", rawURL, payload, pub, priv)
	store := newTestStore(t)
	// Same URL and size as the new package, so only the version distinguishes them.
	writePartial(t, store.dir, updatePartialMeta{Version: "1.0.0", URL: rawURL, Size: art.Size, Signature: art.Signature}, bytes.Repeat([]byte{0xA1}, 16))

	rc, err := store.Open(context.Background(), resumeClient(srv), art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readResume(t, rc)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("new version = %d bytes, err %v", len(got), err)
	}
	if bytes.Contains(got, []byte{0xA1}) {
		t.Fatal("new version contains bytes from the previous partial package")
	}
	for _, hit := range state.snapshot() {
		if hit.rang != "" {
			t.Fatalf("new version resumed the previous package: %s %s", hit.path, hit.rang)
		}
	}
}

func TestUpdateResumeDropsInvalidSignature(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(36)
	state := &pkgServer{payload: payload}
	srv := httptest.NewServer(state.handler())
	defer srv.Close()

	rawURL := srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("1.2.3", rawURL, []byte("different-package"), pub, priv)
	art.URL = rawURL
	art.Size = int64(len(payload))
	store := newTestStore(t)
	client := resumeClient(srv)

	rc, err := store.Open(context.Background(), client, art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readResume(t, rc)
	if !errors.Is(err, errUpdateSignature) {
		t.Fatalf("invalid package err = %v, bytes %d; a failed check must not return a package to install", err, len(got))
	}
	if _, statErr := os.Stat(filepath.Join(store.dir, updatePartialBodyName)); !os.IsNotExist(statErr) {
		t.Fatalf("invalid package left on disk: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(store.dir, updatePartialMetaName)); !os.IsNotExist(statErr) {
		t.Fatalf("invalid package metadata left on disk: %v", statErr)
	}

	rc, err = store.Open(context.Background(), client, art, "xiaomu-updater")
	if err != nil {
		t.Fatal(err)
	}
	_, err = readResume(t, rc)
	if !errors.Is(err, errUpdateSignature) {
		t.Fatal(err)
	}
	for _, rang := range signedRanges(state.snapshot()) {
		if rang != "" {
			t.Fatalf("invalid package was resumed: %s", rang)
		}
	}
}

func TestDesktopUpdateFallback(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(70)
	const path = "v1.4.0/xiaomu-1.4.0-windows-amd64.tar.gz"
	art := signedPackage("1.4.0", "https://dl.arixbit.me/desktop/"+path, payload, pub, priv)
	for _, mode := range []string{"resume", "changed-signature", "bad-signature", "cancel", "downgrade", "no-cache"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			hits := 0
			s := localUpdateSource(t, "windows", "amd64", pub, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.String() {
				case "https://dl.arixbit.me/desktop/stable/update-windows-amd64.json":
					json.NewEncoder(w).Encode(art)
				case art.URL:
					if mode == "cancel" {
						cancel()
					}
					if mode == "downgrade" {
						http.Redirect(w, r, "http://example.com/x", 302)
						return
					}
					w.WriteHeader(503)
				case "https://xiaomu.arixbit.me/desktop/" + path:
					w.WriteHeader(503)
				case projectURL + "/releases/download/" + path:
					hits++
					switch mode {
					case "resume":
						if r.Header.Get("Range") != "bytes=25-" {
							t.Fatal("wrong Range")
						}
						w.Header().Set("Content-Range", "bytes 25-69/70")
						w.WriteHeader(206)
						w.Write(payload[25:])
					case "changed-signature":
						if r.Header.Get("Range") != "" {
							t.Fatal("resumed a different signature")
						}
						w.Write(payload)
					case "bad-signature":
						w.Write(make([]byte, len(payload)))
					default:
						w.Write(payload)
					}
				default:
					t.Fatalf("unexpected request %s", r.URL)
				}
			})
			if mode == "no-cache" {
				s.partial = nil
			}
			body, err := s.Manifest(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			body.Close()
			if mode == "resume" || mode == "changed-signature" {
				meta := art.partialMeta()
				if mode == "changed-signature" {
					meta.Signature = "different"
				}
				writePartial(t, s.partial.dir, meta, payload[:25])
			}
			body, err = s.Open(ctx, art.URL)
			if mode == "cancel" || mode == "downgrade" {
				if err == nil || hits != 0 {
					t.Fatalf("err=%v hits=%d", err, hits)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := readResume(t, body)
			if hits != 1 {
				t.Fatalf("fallback hits=%d", hits)
			}
			if mode == "bad-signature" {
				if !errors.Is(err, errUpdateSignature) {
					t.Fatalf("signature: %v", err)
				}
				return
			}
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("download=%q err=%v", got, err)
			}
		})
	}
}

func TestDesktopUpdateRejectsUnrelatedURLs(t *testing.T) {
	pub, priv := updateTestKey(t)
	const raw = "https://dl.arixbit.me/desktop/v1.4.0/xiaomu-1.4.0-windows-amd64.tar.gz"
	for _, bad := range []string{raw + "?query", raw + "#x", strings.Replace(raw, "windows", "linux", 1), strings.Replace(raw, "amd64", "arm64", 1), strings.Replace(raw, "v1.4.0", "v1.4.1", 1), strings.Replace(raw, "dl.arixbit.me", "example.com", 1), strings.Replace(raw, "dl.arixbit.me", "xiaomu.arixbit.me", 1), strings.Replace(raw, "https", "http", 1)} {
		hits := 0
		s := localUpdateSource(t, "windows", "amd64", pub, func(w http.ResponseWriter, r *http.Request) {
			hits++
			json.NewEncoder(w).Encode(signedPackage("1.4.0", bad, []byte("test"), pub, priv))
		})
		if _, err := s.Manifest(t.Context(), false); err == nil {
			t.Fatalf("accepted %s", bad)
		}
		if _, err := s.Open(t.Context(), bad); err == nil || hits != 3 {
			t.Fatalf("opened %s, hits=%d", bad, hits)
		}
	}
}

func TestUpdatePublicKeyMatchesConfig(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Updates struct {
			PublicKey string `json:"publicKey"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Updates.PublicKey != updatePublicKey {
		t.Fatalf("update public key = %q, mygo.json has %q", updatePublicKey, cfg.Updates.PublicKey)
	}
	if len(updateSigningKey()) != ed25519.PublicKeySize {
		t.Fatal("update public key did not parse")
	}
}

func TestDesktopUpdateInvalidRangeFallback(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(70)
	const path = "v0.11.6/xiaomu-0.11.6-linux-amd64.tar.gz"
	art := signedPackage("0.11.6", "https://dl.arixbit.me/desktop/"+path, payload, pub, priv)
	for _, cache := range []bool{false, true} {
		for _, code := range []int{206, 416} {
			for _, backupOK := range []bool{true, false} {
				t.Run(fmt.Sprintf("cache=%t/%d/backup=%t", cache, code, backupOK), func(t *testing.T) {
					primary, backup := 0, 0
					s := localUpdateSource(t, "linux", "amd64", pub, func(w http.ResponseWriter, r *http.Request) {
						switch r.URL.String() {
						case "https://dl.arixbit.me/desktop/stable/update-linux-amd64.json":
							json.NewEncoder(w).Encode(art)
							return
						case art.URL:
							primary++
							if primary > 2 {
								t.Fatal("repeated primary")
							}
						case "https://xiaomu.arixbit.me/desktop/" + path:
							w.WriteHeader(503)
						case projectURL + "/releases/download/" + path:
							backup++
							if backup > 1 || r.Header.Get("Range") != "" {
								t.Fatal("fallback must make one full request")
							}
							if backupOK {
								w.Write(payload)
								return
							}
						default:
							t.Fatalf("unexpected request %s", r.URL)
						}
						w.Header().Set("Content-Range", "bytes 26-69/70")
						w.WriteHeader(code)
						w.Write(payload[26:])
					})
					if cache {
						writePartial(t, s.partial.dir, art.partialMeta(), payload[:25])
					} else {
						s.partial = nil
					}
					body, err := s.Manifest(t.Context(), false)
					if err != nil {
						t.Fatal(err)
					}
					body.Close()
					body, err = s.Open(t.Context(), art.URL)
					var got []byte
					if err == nil {
						got, err = readResume(t, body)
					}
					if primary != 1 || backup != 1 || (err == nil) != backupOK || (backupOK && !bytes.Equal(got, payload)) {
						t.Fatalf("primary=%d backup=%d bytes=%d err=%v", primary, backup, len(got), err)
					}
				})
			}
		}
	}
}

func TestDesktopUpdateRestartFallbackRange(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(70)
	const path = "v0.11.6/xiaomu-0.11.6-linux-amd64.tar.gz"
	art := signedPackage("0.11.6", "https://dl.arixbit.me/desktop/"+path, payload, pub, priv)
	for _, tc := range []struct {
		code int
		mode string
	}{
		{416, "ok"}, {206, "ok"}, {416, "cancel"}, {206, "bad-signature"}, {416, "short"}, {206, "oversize"}, {416, "repeated"},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.code, tc.mode), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			requests := 0
			s := localUpdateSource(t, "linux", "amd64", pub, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.String() == "https://dl.arixbit.me/desktop/stable/update-linux-amd64.json" {
					json.NewEncoder(w).Encode(art)
					return
				}
				if r.URL.String() == "https://xiaomu.arixbit.me/desktop/"+path {
					if requests != 1 || r.Header.Get("Range") != "bytes=25-" {
						t.Fatal("unexpected website retry")
					}
					w.WriteHeader(503)
					return
				}
				requests++
				wantURL, wantRange := projectURL+"/releases/download/"+path, "bytes=25-"
				if requests == 1 {
					wantURL = art.URL
				}
				if requests == 3 {
					wantRange = ""
				}
				if requests > 3 || r.URL.String() != wantURL || r.Header.Get("Range") != wantRange {
					t.Fatalf("request %d: %s Range=%q", requests, r.URL, r.Header.Get("Range"))
				}
				switch requests {
				case 1:
					w.WriteHeader(http.StatusServiceUnavailable)
				case 2:
					if tc.mode == "cancel" {
						cancel()
					}
					if tc.code == 206 {
						w.Header().Set("Content-Range", "bytes 26-69/70")
					}
					w.WriteHeader(tc.code)
				case 3:
					switch tc.mode {
					case "bad-signature":
						w.Write(make([]byte, len(payload)))
					case "short":
						w.Write(payload[:60])
					case "oversize":
						w.Header().Set("Content-Length", "71")
						w.Write(append(payload, 0))
					case "repeated":
						w.WriteHeader(416)
					default:
						w.Write(payload)
					}
				}
			})
			writePartial(t, s.partial.dir, art.partialMeta(), payload[:25])
			body, err := s.Manifest(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			body.Close()
			body, err = s.Open(ctx, art.URL)
			var got []byte
			if err == nil {
				got, err = readResume(t, body)
			}
			if tc.mode == "cancel" {
				if requests != 2 || !errors.Is(err, context.Canceled) {
					t.Fatalf("requests=%d err=%v", requests, err)
				}
				return
			}
			if requests != 3 {
				t.Fatalf("requests=%d want 3, err=%v", requests, err)
			}
			switch tc.mode {
			case "ok":
				cached, readErr := os.ReadFile(s.partial.bodyPath())
				if err != nil || readErr != nil || !bytes.Equal(got, payload) || !bytes.Equal(cached, payload) {
					t.Fatalf("got=%d cache=%d err=%v read=%v", len(got), len(cached), err, readErr)
				}
			case "bad-signature":
				if !errors.Is(err, errUpdateSignature) {
					t.Fatalf("signature error=%v", err)
				}
			default:
				if err == nil {
					t.Fatal("accepted invalid full response")
				}
			}
		})
	}
}

func TestDesktopUpdateOversizedResponse(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(30)
	const path = "v0.11.6/xiaomu-0.11.6-linux-amd64.tar.gz"
	art := signedPackage("0.11.6", "https://dl.arixbit.me/desktop/"+path, payload, pub, priv)
	for _, host := range []string{"dl.arixbit.me", "xiaomu.arixbit.me", "github.com"} {
		for _, mode := range []string{"cache", "resume", "long-range", "no-cache"} {
			for _, chunked := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/chunked=%t", host, mode, chunked), func(t *testing.T) {
					offset := 0
					if mode == "resume" || mode == "long-range" {
						offset = 25
					}
					s := localUpdateSource(t, "linux", "amd64", pub, func(w http.ResponseWriter, r *http.Request) {
						json.NewEncoder(w).Encode(art)
					})
					if offset > 0 {
						writePartial(t, s.partial.dir, art.partialMeta(), payload[:offset])
					}
					if mode == "no-cache" {
						s.partial = nil
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if !chunked {
							w.Header().Set("Content-Length", strconv.Itoa(len(payload)-offset+1))
						}
						if offset > 0 {
							if r.Header.Get("Range") != "bytes=25-" {
								t.Error("missing Range")
							}
							w.Header().Set("Content-Range", "bytes 25-29/30")
							if mode == "long-range" {
								w.Header().Set("Content-Range", "bytes 25-30/31")
							}
							w.WriteHeader(206)
						}
						w.Write(payload[offset:])
						if chunked {
							w.(http.Flusher).Flush()
						}
						w.Write([]byte("!"))
					}))
					defer server.Close()
					hit := false
					s.archive = &http.Client{Transport: updateRoundTripFunc(func(r *http.Request) (*http.Response, error) {
						if hit {
							t.Fatal("retried after oversized response")
						}
						if r.URL.Host != host {
							w := httptest.NewRecorder()
							w.WriteHeader(503)
							return w.Result(), nil
						}
						hit = true
						req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, server.URL, nil)
						req.Header = r.Header.Clone()
						return server.Client().Transport.RoundTrip(req)
					})}
					body, err := s.Manifest(t.Context(), false)
					if err != nil {
						t.Fatal(err)
					}
					body.Close()
					body, err = s.Open(t.Context(), art.URL)
					if err == nil {
						// Read exactly to the signed boundary before asking for more.
						_, err = io.CopyBuffer(struct{ io.Writer }{io.Discard}, body, make([]byte, 5))
						body.Close()
					}
					if !hit || !errors.Is(err, errUpdateOversize) {
						t.Fatalf("oversized archive hit=%t err=%v", hit, err)
					}
					if s.partial != nil {
						if _, err := os.Stat(s.partial.bodyPath()); !os.IsNotExist(err) {
							t.Fatal("oversized body left a reusable archive")
						}
					}
				})
			}
		}
	}
}
