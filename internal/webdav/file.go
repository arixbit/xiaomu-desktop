package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

// File is one request-scoped reader. It reuses the response for consecutive
// reads, and starts a new range when ReadAt asks for a different offset.
type File struct {
	client       *Client
	target       string
	ctx          context.Context
	cancel       context.CancelFunc
	size         int64
	start, limit int64 // selected range, used if the upstream serves it in parts

	mu           sync.Mutex
	body         io.ReadCloser
	cancelStream context.CancelFunc
	next, end    int64 // start and exclusive end of the unread portion
}

// OpenRange sends the player's request upstream and keeps its response for
// ReadAt. The total size and the selected range come from the same response.
func (c *Client) OpenRange(ctx context.Context, name, method, byteRange string) (*File, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return nil, errors.New("WebDAV 文件只支持读取")
	}
	name, err := relativePath(name)
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, errors.New("请选择一个 WebDAV 文件")
	}
	target := c.requestURL(name, false)
	fileCtx, cancel := context.WithCancel(ctx)
	streamCtx, cancelStream := context.WithCancel(fileCtx)
	client := c.stream
	if method == http.MethodHead {
		client = c.meta
	}
	resp, err := c.request(streamCtx, client, method, target, byteRange)
	if err != nil {
		cancelStream()
		cancel()
		return nil, err
	}
	f := &File{client: c, target: target, ctx: fileCtx, cancel: cancel}
	f.size, f.start, f.end, f.limit, err = c.responseRange(ctx, resp, target, method, byteRange)
	if err != nil || method == http.MethodHead || f.end == 0 {
		cancelStream()
		_ = resp.Body.Close()
		if err != nil {
			cancel()
			return nil, err
		}
		return f, nil
	}
	f.body, f.cancelStream, f.next = resp.Body, cancelStream, f.start
	return f, nil
}

func (c *Client) responseRange(ctx context.Context, resp *http.Response, target, method, byteRange string) (size, start, end, limit int64, err error) {
	switch resp.StatusCode {
	case http.StatusPartialContent:
		first, last, total, valid := contentRange(resp.Header.Get("Content-Range"))
		wantStart, length, ok := httpx.ParseByteRange(byteRange, total)
		if valid && ok && first == wantStart && last < wantStart+length && identityEncoding(resp) &&
			(resp.ContentLength == last-first+1 || resp.ContentLength < 0) {
			return total, first, last + 1, wantStart + length, nil
		}
		return 0, 0, 0, 0, errors.New("WebDAV 服务器未返回正确的文件范围")
	case http.StatusOK:
		if !identityEncoding(resp) {
			return 0, 0, 0, 0, errors.New("WebDAV 服务器未返回正确的文件范围")
		}
		size = resp.ContentLength
		if method == http.MethodGet && byteRange != "" {
			// Some servers ignore Range. Their full body is usable only
			// when it exactly covers the player's requested bytes.
			wantStart, length, ok := httpx.ParseByteRange(byteRange, size)
			if !ok || wantStart != 0 || length != size {
				return 0, 0, 0, 0, errors.New("WebDAV 服务器未返回正确的文件范围")
			}
		}
		if size < 0 {
			size, err = c.probeSize(ctx, target)
		}
		return size, 0, size, size, err
	case http.StatusRequestedRangeNotSatisfiable:
		total, ok := unsatisfiedSize(resp)
		if _, _, valid := httpx.ParseByteRange(byteRange, total); ok && byteRange != "" && !valid {
			return total, 0, 0, 0, nil
		}
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		if method == http.MethodHead {
			total, err := c.probeSize(ctx, target)
			return total, 0, 0, 0, err
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		// A redirect can point to a download URL signed for GET only.
		if method == http.MethodHead && !sameOrigin(resp.Request.URL, &c.base) {
			total, err := c.probeSize(ctx, target)
			return total, 0, 0, 0, err
		}
	}
	return 0, 0, 0, 0, statusError(resp.StatusCode)
}

// probeSize covers servers that omit Content-Length or reject HEAD.
func (c *Client) probeSize(ctx context.Context, target string) (int64, error) {
	resp, err := c.request(ctx, c.meta, http.MethodGet, target, "bytes=0-0")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, end, total, ok := contentRange(resp.Header.Get("Content-Range"))
		if !ok || start != 0 || end != 0 || !identityEncoding(resp) ||
			resp.ContentLength >= 0 && resp.ContentLength != 1 {
			return 0, errors.New("WebDAV 文件范围无效")
		}
		if _, err := io.CopyN(io.Discard, resp.Body, 1); err != nil {
			return 0, fmt.Errorf("读取 WebDAV 文件失败: %w", err)
		}
		return total, nil
	case http.StatusOK:
		if resp.ContentLength < 0 || !identityEncoding(resp) {
			return 0, errors.New("无法获取 WebDAV 文件大小")
		}
		return resp.ContentLength, nil
	case http.StatusRequestedRangeNotSatisfiable:
		if total, ok := unsatisfiedSize(resp); ok && total == 0 {
			return total, nil
		}
	}
	return 0, statusError(resp.StatusCode)
}

func unsatisfiedSize(resp *http.Response) (int64, bool) {
	size, ok := strings.CutPrefix(resp.Header.Get("Content-Range"), "bytes */")
	total, err := strconv.ParseInt(size, 10, 64)
	return total, ok && err == nil && total >= 0
}

// Size returns the file size discovered at Open.
func (f *File) Size() int64 { return f.size }

// Close cancels active reads and closes the upstream response.
func (f *File) Close() error {
	f.cancel()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeStream()
	return nil
}

// ReadAt reads at the requested offset, independent of any prior reads.
func (f *File) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("WebDAV 读取位置无效")
	}
	if len(p) == 0 {
		return 0, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	if off >= f.size {
		return 0, io.EOF
	}
	limit := int(min(int64(len(p)), f.size-off))
	n := 0
	for n < limit {
		if f.body == nil || f.next != off+int64(n) || f.next == f.end {
			f.closeStream()
			if err := f.openStream(off + int64(n)); err != nil {
				return n, err
			}
		}
		chunk := int(min(int64(limit-n), f.end-f.next))
		// The HTTP client bounds the wait for headers. Bound each read
		// separately so a stalled CDN cannot hold playback open indefinitely.
		timer := time.AfterFunc(httpx.DefaultClientTimeout, f.cancelStream)
		read, err := io.ReadFull(f.body, p[n:n+chunk])
		inTime := timer.Stop()
		n += read
		f.next += int64(read)
		if !inTime || err != nil {
			f.closeStream()
		}
		if err != nil {
			if ctxErr := f.ctx.Err(); ctxErr != nil {
				return n, ctxErr
			}
			if !inTime {
				return n, context.DeadlineExceeded
			}
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return n, fmt.Errorf("读取 WebDAV 文件失败: %w", err)
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *File) openStream(off int64) error {
	ctx, cancel := context.WithCancel(f.ctx)
	limit := f.size
	if off >= f.start && off < f.limit {
		limit = f.limit
	}
	resp, err := f.client.request(ctx, f.client.stream, http.MethodGet, f.target, fmt.Sprintf("bytes=%d-%d", off, limit-1))
	if err != nil {
		cancel()
		return err
	}
	var endExclusive int64
	if resp.StatusCode == http.StatusPartialContent && identityEncoding(resp) {
		start, end, total, ok := contentRange(resp.Header.Get("Content-Range"))
		if ok && start == off && end < limit && total == f.size && (resp.ContentLength == end-start+1 || resp.ContentLength < 0) {
			endExclusive = end + 1
		}
	} else if resp.StatusCode == http.StatusOK && off == 0 && limit == f.size && identityEncoding(resp) &&
		(resp.ContentLength == f.size || resp.ContentLength < 0) {
		endExclusive = f.size
	}
	if endExclusive == 0 {
		cancel()
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			return statusError(resp.StatusCode)
		}
		return errors.New("WebDAV 服务器未返回正确的文件范围")
	}
	f.body, f.cancelStream = resp.Body, cancel
	f.next, f.end = off, endExclusive
	return nil
}

func (f *File) closeStream() {
	if f.body != nil {
		_ = f.body.Close()
		f.cancelStream()
		f.body, f.cancelStream = nil, nil
	}
}

func identityEncoding(resp *http.Response) bool {
	encoding := resp.Header.Get("Content-Encoding")
	return encoding == "" || strings.EqualFold(encoding, "identity")
}

func contentRange(value string) (start, end, total int64, ok bool) {
	span, found := strings.CutPrefix(value, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	positions, size, found := strings.Cut(span, "/")
	if !found {
		return 0, 0, 0, false
	}
	first, last, found := strings.Cut(positions, "-")
	if !found {
		return 0, 0, 0, false
	}
	start, startErr := strconv.ParseInt(first, 10, 64)
	end, endErr := strconv.ParseInt(last, 10, 64)
	total, sizeErr := strconv.ParseInt(size, 10, 64)
	ok = startErr == nil && endErr == nil && sizeErr == nil && start >= 0 && end >= start && end < total
	return start, end, total, ok
}
