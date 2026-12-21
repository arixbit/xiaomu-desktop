package main

import (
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
var errUpdateOversize = errors.New("更新包超出清单大小")

// updateResumeRetries matches MyGo's archive download: one retry after a
// second, another after three, for a dropped connection or a transient status.
var updateResumeRetries = []time.Duration{time.Second, 3 * time.Second}

// updateArtifact is one file named by an update manifest. URL is the stable
// address from the manifest, not a redirect target.
type updateArtifact struct {
	Version   string            `json:"version"`
	URL       string            `json:"url"`
	Size      int64             `json:"size"`
	Signature string            `json:"signature"`
	PublicKey ed25519.PublicKey `json:"-"`
	sources   []string
}

type updatePartialMeta struct {
	Version   string `json:"version"`
	URL       string `json:"url"`
	Size      int64  `json:"size"`
	Signature string `json:"signature"`
}

func (a updateArtifact) partialMeta() updatePartialMeta {
	return updatePartialMeta{Version: a.Version, URL: a.URL, Size: a.Size, Signature: a.Signature}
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

// Open returns the full archive. A later call for the same version, URL,
// size and signature continues from the bytes already on disk. Redirects and mirrors
// never replace the manifest URL in partial metadata.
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
			if err := s.saveMeta(art.partialMeta()); err != nil {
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
		if errors.Is(err, errUpdateOversize) {
			s.remove()
		}
		return nil, err
	}
	r := &updateResumeReader{store: s, file: file, body: body, prefixLeft: prefixLeft, art: art}
	if prefixLeft > 0 {
		r.prefix = io.NewSectionReader(file, 0, prefixLeft)
	}
	return r, nil
}

// prepare keeps the partial only when it belongs to this version, URL, size and signature.
func (s *updateResumeStore) prepare(art updateArtifact) (int64, error) {
	meta, n, ok := s.load()
	if !ok || meta != art.partialMeta() || n > art.Size {
		s.remove()
		n = 0
	}
	if err := s.saveMeta(art.partialMeta()); err != nil {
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
	attempt := 0
	for {
		resp, err := openArchiveResponse(ctx, client, art, userAgent, from)
		if err != nil {
			if errors.Is(err, errUpdateOversize) || len(art.sources) > 0 || !s.retry(ctx, err, attempt) {
				return nil, 0, err
			}
			attempt++
			continue
		}
		switch {
		case validArchiveRange(resp, from, art.Size):
			if _, err := file.Seek(from, io.SeekStart); err != nil {
				resp.Body.Close()
				return nil, 0, err
			}
			return resp.Body, from, nil
		case resp.StatusCode == http.StatusOK:
			if err := resetUpdateFile(file); err != nil {
				resp.Body.Close()
				return nil, 0, err
			}
			return resp.Body, 0, nil
		case resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
			resp.Body.Close()
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			if from == 0 {
				return nil, 0, fmt.Errorf("GET %s: 断点响应与已下载位置不符", art.URL)
			}
			if err := resetUpdateFile(file); err != nil {
				return nil, 0, err
			}
			// Only the last source can return a disputed range. Retry just
			// that source from zero, without cycling back to either mirror.
			if len(art.sources) > 0 {
				art.sources = art.sources[len(art.sources)-1:]
			}
			from = 0
		default:
			status := resp.Status
			code := resp.StatusCode
			resp.Body.Close()
			if len(art.sources) == 0 && transientUpdateStatus(code) && s.retry(ctx, nil, attempt) {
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

// Advance through the validated sources once. A response received before
// streaming may replace the partial file; after streaming only an exact
// continuation is safe.
func openArchiveResponse(ctx context.Context, client *http.Client, art updateArtifact, userAgent string, offset int64) (*http.Response, error) {
	urls := art.sources
	if len(urls) == 0 {
		urls = []string{art.URL}
	}
	next := func(from int64, streaming bool) (*http.Response, error) {
		for len(urls) > 0 {
			address := urls[0]
			urls = urls[1:]
			resp, err := archiveRequest(ctx, client, address, userAgent, from)
			if err != nil {
				if len(urls) == 0 || ctx.Err() != nil || errors.Is(err, errInsecureUpdateRedirect) {
					return nil, err
				}
				continue
			}
			if err := ctx.Err(); err != nil {
				resp.Body.Close()
				return nil, err
			}
			switch resp.StatusCode {
			case http.StatusOK:
				if resp.ContentLength > art.Size {
					resp.Body.Close()
					return nil, errUpdateOversize
				}
				if !streaming || from == 0 {
					return resp, nil
				}
			case http.StatusPartialContent:
				if oversizedArchiveRange(resp, art.Size) {
					resp.Body.Close()
					return nil, errUpdateOversize
				}
				if validArchiveRange(resp, from, art.Size) {
					return resp, nil
				}
			}
			if len(urls) == 0 {
				if !streaming && from == offset {
					return resp, nil
				}
				resp.Body.Close()
				return nil, fmt.Errorf("备用更新包断点响应不符: %s", resp.Status)
			}
			resp.Body.Close()
			if !streaming && (resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) {
				from = 0
			}
		}
		return nil, io.ErrUnexpectedEOF
	}
	resp, err := next(offset, false)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		offset = 0
	} else if !validArchiveRange(resp, offset, art.Size) {
		return resp, nil
	}
	resp.Body = &archiveFallbackBody{ReadCloser: resp.Body, ctx: ctx, offset: offset, size: art.Size, next: next}
	return resp, nil
}

type archiveFallbackBody struct {
	io.ReadCloser
	offset, size int64
	ctx          context.Context
	next         func(int64, bool) (*http.Response, error)
}

func (b *archiveFallbackBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if b.offset == b.size {
		return 0, io.EOF
	}
	if int64(len(p)) > b.size-b.offset {
		p = p[:b.size-b.offset]
	}
	n, err := b.ReadCloser.Read(p)
	b.offset += int64(n)
	if b.offset == b.size {
		// Even a signed prefix is not a complete response. Probe across chunk
		// boundaries before exposing the last bytes to the cache or MyGo.
		if err == nil {
			var extra [1]byte
			var more int
			more, err = io.ReadFull(b.ReadCloser, extra[:])
			if more != 0 {
				return 0, errUpdateOversize
			}
		}
		if err := b.ctx.Err(); err != nil {
			return 0, err
		}
		if err != io.EOF {
			return 0, err
		}
		return n, io.EOF
	}
	if err == nil {
		return n, nil
	}
	b.ReadCloser.Close()
	if err := b.ctx.Err(); err != nil {
		return n, err
	}
	resp, err := b.next(b.offset, true)
	if err != nil {
		return n, err
	}
	b.ReadCloser = resp.Body
	return n, nil
}

// Match MyGo's idle timeout without limiting a healthy large download.
type archiveBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *archiveBody) Read(p []byte) (int, error) {
	timer := time.AfterFunc(time.Minute, b.cancel)
	defer timer.Stop()
	return b.ReadCloser.Read(p)
}

func (b *archiveBody) Close() error {
	b.cancel()
	return b.ReadCloser.Close()
}

func archiveRequest(ctx context.Context, client *http.Client, rawURL, userAgent string, offset int64) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	if userAgent == "" {
		userAgent = "xiaomu-updater"
	}
	req.Header.Set("User-Agent", userAgent)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	timer := time.AfterFunc(30*time.Second, cancel)
	resp, err := client.Do(req)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &archiveBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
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

// Check the advertised extent before treating a mismatched 206 as retryable.
// A server may have started earlier than requested, so length alone is only
// meaningful relative to the response's own start.
func oversizedArchiveRange(resp *http.Response, size int64) bool {
	if resp.ContentLength > size {
		return true
	}
	value, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Range"))), "bytes ")
	if !ok {
		return false
	}
	span, total, _ := strings.Cut(value, "/")
	first, last, _ := strings.Cut(span, "-")
	if n, err := strconv.ParseInt(total, 10, 64); err == nil && n > size {
		return true
	}
	if end, err := strconv.ParseInt(last, 10, 64); err == nil && end >= size {
		return true
	}
	start, err := strconv.ParseInt(first, 10, 64)
	return err == nil && start >= 0 && (start >= size || resp.ContentLength > size-start)
}

// Our open-ended Range request must return exactly the remaining bytes.
func validArchiveRange(resp *http.Response, offset, size int64) bool {
	if resp.StatusCode != http.StatusPartialContent || offset <= 0 || offset >= size ||
		(resp.ContentLength >= 0 && resp.ContentLength != size-offset) {
		return false
	}
	want := fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size)
	return strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Range")), want)
}

func verifyUpdateFile(f *os.File, art updateArtifact) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != art.Size {
		return fmt.Errorf("更新包大小是 %d 字节，应为 %d", info.Size(), art.Size)
	}
	if len(art.PublicKey) != ed25519.PublicKeySize {
		return errUpdateSignature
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
	if r.body == nil {
		r.err = io.ErrUnexpectedEOF
		return 0, r.err
	}
	n, err := r.body.Read(p)
	if errors.Is(err, errUpdateOversize) || r.served+int64(n) > r.art.Size {
		r.discard()
		r.err = errUpdateOversize
		return 0, r.err
	}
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
	if err == io.EOF && r.served == r.art.Size {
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
