package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

// WebDAVFile is a request-scoped file that supports independent byte ranges.
type WebDAVFile interface {
	io.ReaderAt
	Size() int64
	Close() error
}

// WebDAVOpener uses the local server record to open a file with its credentials.
type WebDAVOpener func(ctx context.Context, serverID, path, method, rangeHeader string) (WebDAVFile, error)

type webDAVBinding struct {
	serverID, path string
	ctx            context.Context
	cancel         context.CancelFunc
}

// IssueWebDAVFile binds one file on a saved server to a random token.
func (p *Proxy) IssueWebDAVFile(serverID, path string) (string, error) {
	if strings.TrimSpace(serverID) == "" || strings.TrimSpace(path) == "" {
		return "", errors.New("缺少 WebDAV 文件")
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	if p.davTokens == nil {
		p.davTokens = make(map[string]webDAVBinding)
	}
	p.davTokens[token] = webDAVBinding{serverID: serverID, path: path, ctx: ctx, cancel: cancel}
	p.mu.Unlock()
	return token, nil
}

// WrapWebDAV returns the loopback URL containing only the playback token.
func (p *Proxy) WrapWebDAV(token string) string {
	return p.base + "/webdav?token=" + url.QueryEscape(token)
}

// RevokeWebDAVFile revokes one token and interrupts its requests.
func (p *Proxy) RevokeWebDAVFile(token string) {
	p.mu.Lock()
	if binding, ok := p.davTokens[token]; ok {
		delete(p.davTokens, token)
		binding.cancel()
	}
	p.mu.Unlock()
}

// RevokeWebDAVServer revokes every token for one saved server.
func (p *Proxy) RevokeWebDAVServer(serverID string) {
	p.mu.Lock()
	for token, binding := range p.davTokens {
		if binding.serverID == serverID {
			delete(p.davTokens, token)
			binding.cancel()
		}
	}
	p.mu.Unlock()
}

func (p *Proxy) revokeWebDAVAll() {
	p.mu.Lock()
	for _, binding := range p.davTokens {
		binding.cancel()
	}
	p.davTokens = nil
	p.mu.Unlock()
}

// RegisterWebDAVOpener sets the opener used by /webdav.
func (p *Proxy) RegisterWebDAVOpener(op WebDAVOpener) {
	p.mu.Lock()
	p.davOpener = op
	p.mu.Unlock()
}

func (p *Proxy) serveWebDAV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	p.mu.RLock()
	binding, ok := p.davTokens[r.URL.Query().Get("token")]
	opener := p.davOpener
	p.mu.RUnlock()
	if !ok {
		http.Error(w, "播放令牌无效或已撤销", http.StatusForbidden)
		return
	}
	if opener == nil {
		http.Error(w, "WebDAV 未连接", http.StatusBadGateway)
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
	method, rangeHeader := r.Method, r.Header.Get("Range")
	if rangeHeader != "" {
		if _, _, ok := httpx.ParseByteRange(rangeHeader, math.MaxInt64); !ok {
			// Reject malformed and multipart ranges locally. Query only the
			// size so the 416 response can include Content-Range.
			method, rangeHeader = http.MethodHead, ""
		}
	}
	f, err := opener(ctx, binding.serverID, binding.path, method, rangeHeader)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "文件不存在", http.StatusNotFound)
			return
		}
		http.Error(w, "无法打开 WebDAV 文件", http.StatusBadGateway)
		return
	}
	defer f.Close()
	if ctx.Err() != nil {
		return
	}
	serveReadAtFile(w, r, f, f.Size(), smbContentType(binding.path))
}
