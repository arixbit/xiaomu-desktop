package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SMBFile is one open SMB file. The proxy only reads it with ReadAt, so a
// Range request does not depend on another request's position.
type SMBFile interface {
	io.ReaderAt
	Size() int64
	Close() error
}

// SMBOpener opens one file on a saved share. The app owns the connection.
// serverID is the local record id, never a password.
type SMBOpener func(ctx context.Context, serverID, path string) (SMBFile, error)

type smbBinding struct {
	serverID, path string
	ctx            context.Context
	cancel         context.CancelFunc
}

// IssueSMBFile binds one share file to a random token. The token opens only
// that file.
func (p *Proxy) IssueSMBFile(serverID, path string) (string, error) {
	if strings.TrimSpace(serverID) == "" || strings.TrimSpace(path) == "" {
		return "", errors.New("缺少 SMB 文件")
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	if p.smbTokens == nil {
		p.smbTokens = map[string]smbBinding{}
	}
	p.smbTokens[token] = smbBinding{serverID: serverID, path: path, ctx: ctx, cancel: cancel}
	p.mu.Unlock()
	return token, nil
}

// WrapSMB returns the loopback URL that plays the file bound to token.
// The URL carries the token only.
func (p *Proxy) WrapSMB(token string) string {
	return p.base + "/smb?token=" + url.QueryEscape(token)
}

// RevokeSMBFile revokes one token and interrupts its requests.
func (p *Proxy) RevokeSMBFile(token string) {
	if token == "" {
		return
	}
	p.mu.Lock()
	if binding, ok := p.smbTokens[token]; ok {
		delete(p.smbTokens, token)
		binding.cancel()
	}
	p.mu.Unlock()
}

// RevokeSMBServerAll revokes every SMB playback token.
func (p *Proxy) RevokeSMBServerAll() {
	p.mu.Lock()
	for _, binding := range p.smbTokens {
		binding.cancel()
	}
	p.smbTokens = nil
	p.mu.Unlock()
}

// RevokeSMBServer revokes every token for one saved share.
func (p *Proxy) RevokeSMBServer(serverID string) {
	if serverID == "" {
		return
	}
	p.mu.Lock()
	for token, binding := range p.smbTokens {
		if binding.serverID != serverID {
			continue
		}
		delete(p.smbTokens, token)
		binding.cancel()
	}
	p.mu.Unlock()
}

// RegisterSMBOpener sets the opener used by /smb.
func (p *Proxy) RegisterSMBOpener(op SMBOpener) {
	p.mu.Lock()
	p.smbOpener = op
	p.mu.Unlock()
}

func (p *Proxy) serveSMB(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	token := r.URL.Query().Get("token")
	if token == "" {
		http.Error(w, "缺少播放令牌", http.StatusForbidden)
		return
	}
	p.mu.RLock()
	binding, ok := p.smbTokens[token]
	opener := p.smbOpener
	p.mu.RUnlock()
	if !ok {
		http.Error(w, "播放令牌无效或已撤销", http.StatusForbidden)
		return
	}
	if opener == nil {
		http.Error(w, "SMB 未连接", http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithCancel(binding.ctx)
	defer cancel()
	stopRequest := context.AfterFunc(r.Context(), cancel)
	defer stopRequest()
	revoked := make(chan struct{})
	stop := context.AfterFunc(binding.ctx, func() {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now())
		close(revoked)
	})
	defer func() {
		if !stop() {
			<-revoked
		}
	}()
	if ctx.Err() != nil || r.Context().Err() != nil {
		return
	}
	f, err := opener(ctx, binding.serverID, binding.path)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "文件不存在", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer f.Close()
	if ctx.Err() != nil {
		return
	}
	size := f.Size()
	w.Header().Set("Accept-Ranges", "bytes")
	if ct := smbContentType(binding.path); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	rg := r.Header.Get("Range")
	if rg == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.Copy(w, io.NewSectionReader(f, 0, size))
		return
	}
	start, length, ok := parseByteRange(rg, size)
	if !ok {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
		http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(http.StatusPartialContent)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.CopyN(w, io.NewSectionReader(f, start, length), length)
}

func parseByteRange(header string, size int64) (start, length int64, ok bool) {
	if size < 0 || !strings.HasPrefix(header, "bytes=") || strings.Contains(header, ",") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	lo, hi, found := strings.Cut(spec, "-")
	if !found || lo == "" && hi == "" {
		return 0, 0, false
	}
	if lo == "" {
		suffix, err := strconv.ParseInt(hi, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, false
		}
		if size == 0 {
			return 0, 0, false
		}
		if suffix > size {
			suffix = size
		}
		return size - suffix, suffix, true
	}
	start, err := strconv.ParseInt(lo, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	if hi == "" {
		return start, size - start, true
	}
	end, err := strconv.ParseInt(hi, 10, 64)
	if err != nil || end < start {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end - start + 1, true
}

func smbContentType(path string) string {
	switch strings.ToLower(pathExt(path)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	case ".mkv":
		return "video/x-matroska"
	case ".webm":
		return "video/webm"
	case ".avi":
		return "video/x-msvideo"
	case ".ts", ".m2ts":
		return "video/mp2t"
	case ".flv":
		return "video/x-flv"
	case ".wmv":
		return "video/x-ms-wmv"
	default:
		return "application/octet-stream"
	}
}

func pathExt(path string) string {
	path = strings.ReplaceAll(path, `\`, "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		path = path[i+1:]
	}
	if i := strings.LastIndex(path, "."); i >= 0 {
		return path[i:]
	}
	return ""
}
