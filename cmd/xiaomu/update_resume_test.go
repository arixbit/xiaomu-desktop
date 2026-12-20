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
	"time"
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
	writePartial(t, store.dir, updatePartialMeta{Version: art.Version, URL: rawURL, Size: art.Size}, prefix)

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
	writePartial(t, store.dir, updatePartialMeta{Version: art.Version, URL: rawURL, Size: art.Size}, bytes.Repeat([]byte{0xA1}, 16))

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
	writePartial(t, store.dir, updatePartialMeta{Version: "1.0.0", URL: rawURL, Size: art.Size}, bytes.Repeat([]byte{0xA1}, 16))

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

func TestDarwinArchUpdateSourceResumesPackage(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(70)
	const failAt = 25
	rawURL := ""
	state := &pkgServer{payload: payload, interruptAt: failAt}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.handler().ServeHTTP(w, r)
	}))
	defer srv.Close()
	rawURL = srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("1.4.0", rawURL, payload, pub, priv)
	manifest, err := json.Marshal(map[string]any{
		"version":   art.Version,
		"url":       art.URL,
		"size":      art.Size,
		"signature": art.Signature,
	})
	if err != nil {
		t.Fatal(err)
	}
	state.manifest = manifest
	client := resumeClient(srv)
	src := &darwinArchUpdateSource{
		baseURL: srv.URL,
		arch:    "arm64",
		client:  client,
		archive: client,
		delays:  []time.Duration{time.Millisecond},
		partial: newTestStore(t),
		pub:     pub,
	}

	body, err := src.Manifest(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	body.Close()

	rc, err := src.Open(context.Background(), rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readResume(t, rc); err == nil {
		t.Fatal("first macOS download finished without a failure")
	}
	rc, err = src.Open(context.Background(), rawURL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readResume(t, rc)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("macOS resume = %d bytes, err %v", len(got), err)
	}
	ranges := signedRanges(state.snapshot())
	if len(ranges) != 2 || ranges[0] != "" || ranges[1] != fmt.Sprintf("bytes=%d-", failAt) {
		t.Fatalf("macOS ranges = %#v", ranges)
	}
	if meta := metaText(t, src.partial.dir); strings.Contains(meta, "exp=") || !strings.Contains(meta, rawURL) {
		t.Fatalf("macOS partial metadata = %s", meta)
	}
}

func TestUpdateResumeTransportResumesPackage(t *testing.T) {
	pub, priv := updateTestKey(t)
	payload := packageBytes(70)
	const failAt = 25
	state := &pkgServer{payload: payload, interruptAt: failAt}
	srv := httptest.NewServer(state.handler())
	defer srv.Close()
	rawURL := srv.URL + "/xiaomu.tar.gz"
	art := signedPackage("1.4.0", rawURL, payload, pub, priv)
	manifest, err := json.Marshal(map[string]any{
		"version":   art.Version,
		"url":       art.URL,
		"size":      art.Size,
		"signature": art.Signature,
	})
	if err != nil {
		t.Fatal(err)
	}
	state.manifest = manifest

	store := newTestStore(t)
	transport := newUpdateResumeTransport(store, srv.Client().Transport)
	transport.client = resumeClient(srv)
	transport.pub = pub
	outer := &http.Client{Transport: transport, CheckRedirect: updateResumeRedirect}

	resp, err := outer.Get(srv.URL + "/update-windows-amd64.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	download := func() (*http.Response, []byte, error) {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("User-Agent", "mygo-updater")
		resp, err := outer.Do(req)
		if err != nil {
			return nil, nil, err
		}
		data, err := readResume(t, resp.Body)
		return resp, data, err
	}
	resp, _, err = download()
	if err == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("first Windows download status=%v err=%v", resp, err)
	}
	resp, got, err := download()
	if err != nil || resp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("Windows resume status=%v bytes=%d err=%v", resp.StatusCode, len(got), err)
	}
	ranges := signedRanges(state.snapshot())
	if len(ranges) != 2 || ranges[0] != "" || ranges[1] != fmt.Sprintf("bytes=%d-", failAt) {
		t.Fatalf("Windows ranges = %#v", ranges)
	}
	sawCDNManifest := false
	for _, hit := range state.snapshot() {
		if hit.path == "/cdn/manifest" {
			sawCDNManifest = true
		}
		if hit.path == "/xiaomu.tar.gz" && hit.agent != "mygo-updater" {
			t.Fatalf("Windows User-Agent = %q", hit.agent)
		}
	}
	if !sawCDNManifest {
		t.Fatal("manifest was not read from the redirected response")
	}
	if meta := metaText(t, store.dir); strings.Contains(meta, "exp=") || !strings.Contains(meta, rawURL) {
		t.Fatalf("Windows partial metadata = %s", meta)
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
