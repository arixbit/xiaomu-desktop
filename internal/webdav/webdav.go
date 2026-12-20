// Package webdav browses and reads files from one WebDAV endpoint.
package webdav

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

const propfind = "PROPFIND"

const listProperties = `<?xml version="1.0" encoding="utf-8"?>
<propfind xmlns="DAV:"><prop><resourcetype/><getcontentlength/></prop></propfind>`

// Entry is one direct child of the requested directory. Path is relative to
// the configured WebDAV endpoint.
type Entry struct {
	Name  string
	Path  string
	IsDir bool
	Size  int64
}

// Client uses the same credentials for directory requests and file reads.
type Client struct {
	base   url.URL
	meta   *http.Client
	stream *http.Client
}

// New prepares a client for an HTTP or HTTPS WebDAV endpoint.
func New(server, username, password string) (*Client, error) {
	base, err := url.Parse(strings.TrimSpace(server))
	if err != nil || base.Hostname() == "" || !httpURL(base) || base.Opaque != "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("请填写有效的 WebDAV 地址（http:// 或 https://）")
	}
	meta := httpx.NewClient(0)
	stream := *httpx.SharedStreamClient()
	accepted := new(atomic.Pointer[acceptedAuth])
	for _, client := range []*http.Client{meta, &stream} {
		client.Transport = &authTransport{
			base: client.Transport, origin: *base, username: username, password: password, accepted: accepted,
		}
		client.CheckRedirect = redirect
	}
	return &Client{base: *base, meta: meta, stream: &stream}, nil
}

func httpURL(u *url.URL) bool {
	return u.Scheme == "http" || u.Scheme == "https"
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func port(u *url.URL) string {
	if explicit := u.Port(); explicit != "" {
		return explicit
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func sameListingHost(request, href *url.URL) bool {
	if sameOrigin(request, href) {
		return true
	}
	// Some HTTPS reverse proxies expose absolute hrefs from their HTTP backend.
	// Use those as paths only, with the same host and collection checks.
	return request.Scheme == "https" && href.Scheme == "http" &&
		strings.EqualFold(request.Hostname(), href.Hostname()) &&
		(href.Port() == "" || port(href) == port(request) || port(href) == "80" && port(request) == "443")
}

func redirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 || !httpURL(req.URL) || req.URL.User != nil {
		return errors.New("WebDAV 重定向无效")
	}
	req.Header.Del("Authorization")
	req.Header.Del("Referer")
	// net/http changes PROPFIND to GET on a 301/302/303. Keep the
	// read-only WebDAV method when a server canonicalizes a directory URL.
	first := via[0]
	if first.Method == propfind && req.Method != propfind {
		body, err := first.GetBody()
		if err != nil {
			return err
		}
		req.Method, req.Body, req.GetBody = first.Method, body, first.GetBody
		req.ContentLength = first.ContentLength
	}
	return nil
}

func relativePath(raw string) (string, error) {
	for part := range strings.SplitSeq(raw, "/") {
		if part == ".." || strings.ContainsAny(part, "\\\x00") {
			return "", errors.New("WebDAV 路径无效")
		}
	}
	return strings.TrimPrefix(path.Clean("/"+raw), "/"), nil
}

func (c *Client) requestURL(relative string, directory bool) string {
	u := c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + relative
	u.RawPath = ""
	if directory && relative != "" {
		u.Path += "/"
	}
	return u.String()
}

func (c *Client) request(ctx context.Context, client *http.Client, method, target, byteRange string) (*http.Response, error) {
	body := ""
	if method == propfind {
		body = listProperties
	}
	req, err := http.NewRequestWithContext(httpx.WithoutTracing(ctx), method, target, strings.NewReader(body))
	if err != nil {
		return nil, errors.New("WebDAV 请求地址无效")
	}
	if method == propfind {
		req.Header.Set("Depth", "1")
		req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	}
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	if method == http.MethodGet || method == http.MethodHead {
		req.Header.Set("Accept-Encoding", "identity")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, context.DeadlineExceeded
		}
		// A transport error can include a signed redirect URL.
		return nil, fmt.Errorf("WebDAV %s 请求失败", method)
	}
	return resp, nil
}

func statusError(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("WebDAV 认证失败或无权访问（HTTP %d）: %w", status, fs.ErrPermission)
	case http.StatusNotFound, http.StatusGone:
		return fs.ErrNotExist
	default:
		return fmt.Errorf("WebDAV 请求失败（HTTP %d）", status)
	}
}

type multiStatus struct {
	XMLName   xml.Name      `xml:"DAV: multistatus"`
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href      string     `xml:"href"`
	Status    string     `xml:"status"`
	PropStats []propStat `xml:"propstat"`
}

type propStat struct {
	Status string `xml:"status"`
	Prop   struct {
		Resource *struct {
			Collection *struct{} `xml:"collection"`
		} `xml:"resourcetype"`
		Length string `xml:"getcontentlength"`
	} `xml:"prop"`
}

// List reads a collection at Depth 1. An empty path is the endpoint root.
func (c *Client) List(ctx context.Context, dir string) ([]Entry, error) {
	dir, err := relativePath(dir)
	if err != nil {
		return nil, err
	}
	resp, err := c.request(ctx, c.meta, propfind, c.requestURL(dir, true), "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus {
		return nil, statusError(resp.StatusCode)
	}
	data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, 64<<20)
	if err != nil {
		return nil, fmt.Errorf("读取 WebDAV 目录失败: %w", err)
	}
	if exceeded {
		return nil, errors.New("WebDAV 目录响应过大")
	}
	var listing multiStatus
	if err := xml.Unmarshal(data, &listing); err != nil {
		return nil, errors.New("WebDAV 目录响应格式无效")
	}
	listURL := resp.Request.URL
	basePath := strings.TrimRight(listURL.Path, "/")
	entries := make([]Entry, 0, len(listing.Responses))
	seen := make(map[string]struct{}, len(listing.Responses))
	for _, row := range listing.Responses {
		rawHref := strings.TrimSpace(row.Href)
		ref, err := url.Parse(rawHref)
		if err != nil || rawHref == "" || ref.User != nil {
			continue
		}
		href := listURL.ResolveReference(ref)
		if !sameListingHost(listURL, href) {
			continue
		}
		itemPath := strings.TrimRight(href.Path, "/")
		if itemPath == basePath {
			if status := row.collectionErrorStatus(); status != 0 {
				return nil, statusError(status)
			}
			continue
		}
		name, ok := strings.CutPrefix(itemPath, basePath+"/")
		if !ok || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		entry := Entry{Name: name, Path: path.Join(dir, name), IsDir: strings.HasSuffix(href.Path, "/"), Size: -1}
		success := false
		for _, prop := range row.PropStats {
			status := xmlStatus(prop.Status)
			if status < 200 || status >= 300 {
				continue
			}
			success = true
			if prop.Prop.Resource != nil {
				entry.IsDir = prop.Prop.Resource.Collection != nil
			}
			if size, err := strconv.ParseInt(strings.TrimSpace(prop.Prop.Length), 10, 64); err == nil && size >= 0 {
				entry.Size = size
			}
		}
		if success {
			seen[name] = struct{}{}
			entries = append(entries, entry)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

func (r davResponse) collectionErrorStatus() int {
	if status := xmlStatus(r.Status); status >= 400 {
		return status
	}
	failure := 0
	for _, prop := range r.PropStats {
		status := xmlStatus(prop.Status)
		if status >= 200 && status < 300 {
			// A valid collection can omit a requested file property.
			return 0
		}
		if status >= 400 && failure == 0 {
			failure = status
		}
	}
	return failure
}

func xmlStatus(line string) int {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	status, _ := strconv.Atoi(fields[1])
	return status
}
