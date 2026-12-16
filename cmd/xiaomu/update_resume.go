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
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"
)

// updatePublicKey is mygo.json updates.publicKey. The build injects the same
// key into MyGo, which checks the archive again after this download returns.
const updatePublicKey = "+fHvmj1BfzANUNWPMbHUlnVPJkCBvcFZ26XuzcgYKUI="

const (
	updatePartialMetaName = "partial.json"
	updatePartialBodyName = "partial.bin"
	updateMaxManifestSize = 1 << 20
	updateMaxArchiveSize  = 1 << 30
)

// errUpdateSignature is returned after a finished download fails the manifest
// signature check. The partial file is removed before this error is returned.
var errUpdateSignature = errors.New("更新包签名校验失败")

// updateResumeRetries matches MyGo's archive download: one retry after a
// second, another after three, for a dropped connection or a transient status.
var updateResumeRetries = []time.Duration{time.Second, 3 * time.Second}

// updateArtifact is one file named by an update manifest. URL is the stable
// address from the manifest, not a redirect target.
type updateArtifact struct {
	Version   string
	URL       string
	Size      int64
	Signature string
	PublicKey ed25519.PublicKey
}

type updatePartialMeta struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	Size    int64  `json:"size"`
}

// updateResumeStore keeps one partial archive across failed downloads.
// MyGo still installs it: download() copies this body into a new temp file,
// checks the size and signature, and deletes that temp file when the check
// fails. Bytes that can be resumed have to live outside that temp file.
type updateResumeStore struct {
	dir    string
	delays []time.Duration
	mu     sync.Mutex
}

func openUpdateResumeStore() *updateResumeStore {
	dir, err := mygo.App.Path(mygo.PathCache)
	if err != nil {
		return nil
	}
	dir = filepath.Join(dir, "update-partial")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	return &updateResumeStore{dir: dir, delays: updateResumeRetries}
}

func (s *updateResumeStore) metaPath() string {
	return filepath.Join(s.dir, updatePartialMetaName)
}

func (s *updateResumeStore) bodyPath() string {
	return filepath.Join(s.dir, updatePartialBodyName)
}

func (s *updateResumeStore) remove() {
	_ = os.Remove(s.bodyPath())
	_ = os.Remove(s.metaPath())
	_ = os.Remove(s.metaPath() + ".tmp")
}

// Open returns the full archive. A later call for the same version, URL and
// size continues from the bytes already on disk. The request always uses
// art.URL; redirects are followed for that attempt only.
func (s *updateResumeStore) Open(ctx context.Context, client *http.Client, art updateArtifact, userAgent string) (io.ReadCloser, error) {
	if s == nil {
		return nil, errors.New("更新续传目录不可用")
	}
	if client == nil {
		client = newUpdateDownloadClient()
	}
	if err := art.validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	s.mu.Lock()
	r, err := s.open(ctx, client, art, userAgent)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	r.unlock = s.mu.Unlock
	return r, nil
}

func (a updateArtifact) validate() error {
	u, err := url.Parse(a.URL)
	if err != nil || !allowedUpdateURL(u) {
		return errors.New("拒绝通过非 HTTPS 地址下载更新")
	}
	if a.Version == "" || a.Size <= 0 || a.Size > updateMaxArchiveSize {
		return errors.New("更新清单缺少版本或大小")
	}
	return nil
}

func (s *updateResumeStore) open(ctx context.Context, client *http.Client, art updateArtifact, userAgent string) (*updateResumeReader, error) {
	offset, err := s.prepare(art)
	if err != nil {
		return nil, err
	}
	if offset == art.Size {
		f, err := os.OpenFile(s.bodyPath(), os.O_RDWR, 0o600)
		if err == nil {
			if verifyUpdateFile(f, art) == nil {
				return &updateResumeReader{
					store:      s,
					file:       f,
					prefix:     io.NewSectionReader(f, 0, art.Size),
					prefixLeft: art.Size,
					art:        art,
					checked:    true,
				}, nil
			}
			_ = f.Close()
			s.remove()
			if err := s.saveMeta(updatePartialMeta{Version: art.Version, URL: art.URL, Size: art.Size}); err != nil {
				return nil, err
			}
			offset = 0
		}
	}
	file, err := os.OpenFile(s.bodyPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	body, prefixLeft, err := s.fetch(ctx, client, file, art, userAgent, offset)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	r := &updateResumeReader{store: s, file: file, body: body, prefixLeft: prefixLeft, art: art}
	if prefixLeft > 0 {
		r.prefix = io.NewSectionReader(file, 0, prefixLeft)
	}
	return r, nil
}

// prepare keeps the partial only when it belongs to this version, URL and size.
func (s *updateResumeStore) prepare(art updateArtifact) (int64, error) {
	meta, n, ok := s.load()
	if !ok || meta.Version != art.Version || meta.URL != art.URL || meta.Size != art.Size || n > art.Size {
		s.remove()
		n = 0
	}
	if err := s.saveMeta(updatePartialMeta{Version: art.Version, URL: art.URL, Size: art.Size}); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *updateResumeStore) load() (updatePartialMeta, int64, bool) {
	data, err := os.ReadFile(s.metaPath())
	if err != nil {
		return updatePartialMeta{}, 0, false
	}
	var meta updatePartialMeta
	if json.Unmarshal(data, &meta) != nil || meta.Version == "" || meta.URL == "" || meta.Size <= 0 {
		return updatePartialMeta{}, 0, false
	}
	info, err := os.Stat(s.bodyPath())
	if err != nil {
		return meta, 0, true
	}
	return meta, info.Size(), true
}

func (s *updateResumeStore) saveMeta(meta updatePartialMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp := s.metaPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.metaPath())
}

// fetch reads art.URL. A 206 whose range starts at offset is appended.
// A 200, or a 206 that does not continue at offset, replaces the partial.
func (s *updateResumeStore) fetch(ctx context.Context, client *http.Client, file *os.File, art updateArtifact, userAgent string, offset int64) (io.ReadCloser, int64, error) {
	from := offset
	restarted := false
	attempt := 0
	for {
		resp, err := s.roundTrip(ctx, client, art.URL, userAgent, from)
		if err != nil {
			if !s.retry(ctx, err, attempt) {
				return nil, 0, err
			}
			attempt++
			continue
		}
		switch resp.StatusCode {
		case http.StatusPartialContent:
			start, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
			if from > 0 && ok && start == from && (total < 0 || total == art.Size) {
				if _, err := file.Seek(from, io.SeekStart); err != nil {
					httpx.DrainAndClose(resp.Body)
					return nil, 0, err
				}
				return resp.Body, from, nil
			}
			httpx.DrainAndClose(resp.Body)
			if restarted {
				return nil, 0, fmt.Errorf("GET %s: 断点响应与已下载位置不符", art.URL)
			}
			if err := resetUpdateFile(file); err != nil {
				return nil, 0, err
			}
			from = 0
			restarted = true
		case http.StatusOK:
			if err := resetUpdateFile(file); err != nil {
				httpx.DrainAndClose(resp.Body)
				return nil, 0, err
			}
			return resp.Body, 0, nil
		case http.StatusRequestedRangeNotSatisfiable:
			httpx.DrainAndClose(resp.Body)
			if restarted || from == 0 {
				return nil, 0, fmt.Errorf("GET %s: %s", art.URL, resp.Status)
			}
			if err := resetUpdateFile(file); err != nil {
				return nil, 0, err
			}
			from = 0
			restarted = true
		default:
			status := resp.Status
			code := resp.StatusCode
			httpx.DrainAndClose(resp.Body)
			if transientUpdateStatus(code) && s.retry(ctx, nil, attempt) {
				attempt++
				continue
			}
			return nil, 0, fmt.Errorf("GET %s: %s", art.URL, status)
		}
	}
}

func (s *updateResumeStore) retry(ctx context.Context, err error, attempt int) bool {
	if attempt >= len(s.delays) {
		return false
	}
	if err != nil && (ctx.Err() != nil || errors.Is(err, errInsecureUpdateRedirect)) {
		return false
	}
	timer := time.NewTimer(s.delays[attempt])
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *updateResumeStore) roundTrip(ctx context.Context, client *http.Client, rawURL, userAgent string, offset int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if userAgent == "" {
		userAgent = "xiaomu-updater"
	}
	req.Header.Set("User-Agent", userAgent)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	return client.Do(req)
}

func resetUpdateFile(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}

func transientUpdateStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= http.StatusInternalServerError
}

func parseContentRange(h string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.ToLower(strings.TrimSpace(h)), "bytes ")
	if !found {
		return 0, 0, false
	}
	startStr, rest, found := strings.Cut(rest, "-")
	if !found {
		return 0, 0, false
	}
	_, totalStr, _ := strings.Cut(rest, "/")
	start, err := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	total = -1
	totalStr = strings.TrimSpace(totalStr)
	if totalStr != "" && totalStr != "*" {
		total, err = strconv.ParseInt(totalStr, 10, 64)
		if err != nil || total < 0 {
			return 0, 0, false
		}
	}
	return start, total, true
}

func verifyUpdateFile(f *os.File, art updateArtifact) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != art.Size {
		return fmt.Errorf("更新包大小是 %d 字节，应为 %d", info.Size(), art.Size)
	}
	if len(art.PublicKey) == 0 {
		return nil
	}
	sig, err := base64.StdEncoding.DecodeString(art.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errUpdateSignature
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return err
	}
	if !ed25519.Verify(art.PublicKey, sum.Sum(nil), sig) {
		return errUpdateSignature
	}
	return nil
}

// updateResumeReader serves bytes already on disk, then bytes from the
// response, and appends the new bytes to the partial file.
type updateResumeReader struct {
	store      *updateResumeStore
	file       *os.File
	prefix     *io.SectionReader
	prefixLeft int64
	body       io.ReadCloser
	art        updateArtifact
	served     int64
	checked    bool
	err        error
	unlock     func()
}

func (r *updateResumeReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.prefixLeft > 0 {
		if int64(len(p)) > r.prefixLeft {
			p = p[:r.prefixLeft]
		}
		n, err := r.prefix.Read(p)
		if n > 0 {
			r.prefixLeft -= int64(n)
			r.served += int64(n)
		}
		if r.prefixLeft == 0 && r.body == nil && r.served == r.art.Size {
			return r.finish(n)
		}
		if err != nil && err != io.EOF {
			r.err = err
			return n, err
		}
		if err == io.EOF && r.prefixLeft > 0 {
			r.err = io.ErrUnexpectedEOF
			return n, r.err
		}
		return n, nil
	}
	if r.served == r.art.Size {
		return r.finish(0)
	}
	if r.body == nil {
		r.err = io.ErrUnexpectedEOF
		return 0, r.err
	}
	need := r.art.Size - r.served
	if int64(len(p)) > need {
		p = p[:need]
	}
	n, err := r.body.Read(p)
	if n > 0 {
		nw, werr := r.file.Write(p[:n])
		if nw > 0 {
			r.served += int64(nw)
		}
		if werr != nil {
			r.err = werr
			return nw, werr
		}
		n = nw
	}
	if r.served == r.art.Size {
		return r.finish(n)
	}
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		r.err = err
		return n, err
	}
	return n, nil
}

func (r *updateResumeReader) finish(n int) (int, error) {
	if !r.checked {
		if err := verifyUpdateFile(r.file, r.art); err != nil {
			r.discard()
			r.err = err
			return n, err
		}
		r.checked = true
	}
	r.err = io.EOF
	return n, io.EOF
}

// discard drops a package that failed the size or signature check so the
// next download cannot continue it and the caller cannot install it.
func (r *updateResumeReader) discard() {
	if r.body != nil {
		r.body.Close()
		r.body = nil
	}
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	if r.store != nil {
		r.store.remove()
	}
}

func (r *updateResumeReader) Close() error {
	var err error
	if r.body != nil {
		err = r.body.Close()
		r.body = nil
	}
	if r.file != nil {
		if r.served < r.art.Size {
			_ = r.file.Sync()
		}
		if cerr := r.file.Close(); err == nil {
			err = cerr
		}
		r.file = nil
	}
	if r.unlock != nil {
		r.unlock()
		r.unlock = nil
	}
	return err
}

func updateSigningKey() ed25519.PublicKey {
	key, err := parseUpdatePublicKey(updatePublicKey)
	if err != nil {
		return nil
	}
	return key
}

func parseUpdatePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("invalid update public key")
	}
	return ed25519.PublicKey(b), nil
}

func newUpdateDownloadClient() *http.Client {
	transport := netproxy.Transport().Clone()
	transport.DisableCompression = true
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: transport, CheckRedirect: updateResumeRedirect}
}

func updateResumeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 || !allowedUpdateURL(req.URL) || (req.URL.Scheme == "http" && via[len(via)-1].URL.Scheme == "https") {
		return errInsecureUpdateRedirect
	}
	if len(via) >= 10 {
		return http.ErrUseLastResponse
	}
	return nil
}

// updateResumeTransport resumes archives for the default MyGo feed.
// macOS uses darwinArchUpdateSource instead, and SetHTTPClient does not
// apply to an UpdateSource. Windows keeps MyGo's feed and reaches this
// transport through SetHTTPClient.
type updateResumeTransport struct {
	base   http.RoundTripper
	client *http.Client
	store  *updateResumeStore
	pub    ed25519.PublicKey
	mu     sync.Mutex
	arts   map[string]updateArtifact
}

func newUpdateResumeTransport(store *updateResumeStore, base http.RoundTripper) *updateResumeTransport {
	if base == nil {
		base = netproxy.Transport().Clone()
	}
	return &updateResumeTransport{
		base:   base,
		client: newUpdateDownloadClient(),
		store:  store,
		pub:    updateSigningKey(),
		arts:   map[string]updateArtifact{},
	}
}

func (t *updateResumeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if art, ok := t.match(req); ok {
		ua := req.Header.Get("User-Agent")
		body, err := t.store.Open(req.Context(), t.client, art, ua)
		if err != nil {
			return nil, err
		}
		header := make(http.Header)
		header.Set("Content-Length", strconv.FormatInt(art.Size, 10))
		return &http.Response{
			Status:        "200 OK",
			StatusCode:    http.StatusOK,
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        header,
			Body:          body,
			ContentLength: art.Size,
			Request:       req,
		}, nil
	}
	if t.base == nil {
		return nil, errors.New("更新下载传输不可用")
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK || resp.Body == nil {
		return resp, err
	}
	if resp.ContentLength > updateMaxManifestSize {
		return resp, nil
	}
	resp.Body = &manifestSniff{ReadCloser: resp.Body, t: t}
	return resp, nil
}

func (t *updateResumeTransport) match(req *http.Request) (updateArtifact, bool) {
	if t == nil || t.store == nil || req == nil || req.Method != http.MethodGet || req.URL == nil || req.Body != nil {
		return updateArtifact{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	art, ok := t.arts[req.URL.String()]
	return art, ok
}

func (t *updateResumeTransport) remember(data []byte) {
	found := artifactsFromManifest(data, t.pub)
	if len(found) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.arts == nil {
		t.arts = map[string]updateArtifact{}
	}
	for key, art := range found {
		t.arts[key] = art
	}
}

type manifestSniff struct {
	io.ReadCloser
	t    *updateResumeTransport
	buf  bytes.Buffer
	skip bool
	once sync.Once
}

func (b *manifestSniff) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.capture(p[:n])
	if err == io.EOF {
		b.consider()
	}
	return n, err
}

func (b *manifestSniff) Close() error {
	err := b.ReadCloser.Close()
	b.consider()
	return err
}

func (b *manifestSniff) capture(p []byte) {
	if b.skip || len(p) == 0 {
		return
	}
	remain := updateMaxManifestSize - b.buf.Len()
	if remain <= 0 || len(p) > remain {
		b.skip = true
		b.buf.Reset()
		return
	}
	_, _ = b.buf.Write(p)
}

func (b *manifestSniff) consider() {
	b.once.Do(func() {
		if !b.skip && b.t != nil {
			b.t.remember(b.buf.Bytes())
		}
	})
}

func artifactsFromManifest(data []byte, pub ed25519.PublicKey) map[string]updateArtifact {
	var manifest struct {
		Version   string `json:"version"`
		URL       string `json:"url"`
		Size      int64  `json:"size"`
		Signature string `json:"signature"`
		Deltas    []struct {
			URL       string `json:"url"`
			Size      int64  `json:"size"`
			Signature string `json:"signature"`
		} `json:"deltas"`
	}
	if json.Unmarshal(data, &manifest) != nil || manifest.Version == "" {
		return nil
	}
	out := map[string]updateArtifact{}
	add := func(raw string, size int64, signature string) {
		if !isUpdateArchiveURL(raw) || size <= 0 || size > updateMaxArchiveSize {
			return
		}
		art := updateArtifact{Version: manifest.Version, URL: raw, Size: size, Signature: signature, PublicKey: pub}
		out[raw] = art
		if u, err := url.Parse(raw); err == nil {
			out[u.String()] = art
		}
	}
	add(manifest.URL, manifest.Size, manifest.Signature)
	for _, d := range manifest.Deltas {
		add(d.URL, d.Size, d.Signature)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isUpdateArchiveURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !allowedUpdateURL(u) {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.EscapedPath()), ".tar.gz")
}
