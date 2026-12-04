// Package smb reads one SMB share. It never writes, deletes or renames
// anything on the share. Playback goes through the loopback proxy, which
// reads files with ReadAt so Range requests do not share a cursor.
package smb

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	smb2 "github.com/hirochachacha/go-smb2/v2"
	"github.com/hirochachacha/go-smb2/v2/auth"
)

const (
	// ScanLimit is how many videos one walk remembers.
	ScanLimit    = 50000
	maxWalkDepth = 64
)

// Server is one saved share. Address is a host or host:port. The port
// defaults to 445.
type Server struct {
	Address  string
	Share    string
	User     string
	Password string
	Domain   string
}

// Validate reports a missing address or share name.
func (s Server) Validate() error {
	if strings.TrimSpace(s.Address) == "" {
		return fmt.Errorf("请填写地址")
	}
	if strings.ContainsAny(strings.TrimSpace(s.Address), `/\`) {
		return fmt.Errorf("地址不要包含共享名，共享名单独填写")
	}
	share := strings.TrimSpace(s.Share)
	if share == "" {
		return fmt.Errorf("请填写共享名")
	}
	if strings.ContainsAny(share, `/\`) {
		return fmt.Errorf("共享名不能包含斜杠")
	}
	return nil
}

// URL is the smb:// address of the share, used as the history marker.
// The password is not part of it.
func (s Server) URL() string {
	u := url.URL{Scheme: "smb", Host: strings.TrimSpace(s.Address), Path: "/" + strings.TrimSpace(s.Share)}
	return u.String()
}

// ParseSMBURL splits smb://server/share into the server and the share name.
func ParseSMBURL(raw string) (Server, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "smb") || u.Host == "" {
		return Server{}, false
	}
	share := strings.Trim(u.Path, "/")
	if decoded, err := url.PathUnescape(share); err == nil {
		share = decoded
	}
	if i := strings.IndexAny(share, `/\`); i >= 0 {
		share = share[:i]
	}
	if share == "" {
		return Server{}, false
	}
	return Server{Address: u.Host, Share: share}, true
}

// Join appends a name to a share-relative directory.
func Join(dir, name string) string {
	if dir == "" {
		return Clean(name)
	}
	return Clean(dir + `\` + name)
}

// Base is the last component of a share-relative path.
func Base(path string) string {
	path = Clean(path)
	if i := strings.LastIndex(path, `\`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// Parent is the directory above path. The share root is "".
func Parent(path string) string {
	path = Clean(path)
	if i := strings.LastIndex(path, `\`); i >= 0 {
		return path[:i]
	}
	return ""
}

// Clean normalises a share-relative path. ".." is dropped, so a path cannot
// climb out of the share.
func Clean(path string) string {
	path = strings.ReplaceAll(path, "/", `\`)
	parts := make([]string, 0, 4)
	for _, part := range strings.Split(path, `\`) {
		if part == "" || part == "." || part == ".." {
			continue
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, `\`)
}

// Entry is one row of a directory listing.
type Entry struct {
	Name  string
	IsDir bool
	Size  int64
	Video bool
}

// Session, Share and ShareFile are the slice of go-smb2 this package uses.
// Tests substitute fakes and never dial a real server.
type Session interface {
	Mount(ctx context.Context, share string) (Share, error)
	Close() error
}

type Share interface {
	ReadDir(ctx context.Context, dir string) ([]os.FileInfo, error)
	Open(ctx context.Context, name string) (ShareFile, error)
	Unmount(ctx context.Context) error
}

type ShareFile interface {
	ReadAt(ctx context.Context, b []byte, off int64) (int, error)
	Stat(ctx context.Context) (os.FileInfo, error)
	Close(ctx context.Context) error
}

type realSession struct{ s *smb2.Session }

func (r *realSession) Mount(ctx context.Context, share string) (Share, error) {
	sh, err := r.s.Mount(ctx, share)
	if err != nil {
		return nil, err
	}
	return &realShare{sh: sh}, nil
}

func (r *realSession) Close() error { return r.s.Close() }

type realShare struct{ sh *smb2.Share }

func (r *realShare) ReadDir(ctx context.Context, dir string) ([]os.FileInfo, error) {
	return r.sh.ReadDir(ctx, dir)
}

func (r *realShare) Open(ctx context.Context, name string) (ShareFile, error) {
	f, err := r.sh.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (r *realShare) Unmount(ctx context.Context) error { return r.sh.Unmount(ctx) }

// DialFunc opens one session. Tests inject it.
type DialFunc func(ctx context.Context, srv Server) (Session, error)

func defaultDial(ctx context.Context, srv Server) (Session, error) {
	var domain *string
	if strings.TrimSpace(srv.Domain) != "" {
		d := strings.TrimSpace(srv.Domain)
		domain = &d
	}
	d := &smb2.Dialer{Credentials: auth.NTLMCredential{
		User: srv.User, Password: srv.Password, Domain: domain,
	}}
	sess, err := d.Dial(ctx, strings.TrimSpace(srv.Address))
	if err != nil {
		return nil, err
	}
	return &realSession{s: sess}, nil
}

// Client is one mounted share. Close only drops the client's own reference:
// a file already opened keeps its handle. gen ignores a dial that finishes
// after Close.
type Client struct {
	Server Server

	dial  DialFunc
	mu    sync.Mutex
	sess  Session
	share Share
	gen   int
}

// New dials the real server.
func New(srv Server) *Client { return &Client{Server: srv, dial: defaultDial} }

// NewWithDial returns a client whose dial step is supplied by the caller.
func NewWithDial(srv Server, dial DialFunc) *Client {
	if dial == nil {
		dial = defaultDial
	}
	return &Client{Server: srv, dial: dial}
}

// Dial connects and mounts the share. A dial that finishes after Close
// installs nothing.
func (c *Client) Dial(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.Server.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.sess != nil && c.share != nil {
		c.mu.Unlock()
		return nil
	}
	gen := c.gen
	c.mu.Unlock()

	sess, err := c.dial(ctx, c.Server)
	if err != nil {
		return err
	}
	share, err := sess.Mount(ctx, strings.TrimSpace(c.Server.Share))
	if err != nil {
		_ = sess.Close()
		return err
	}
	if err := ctx.Err(); err != nil {
		releaseOpened(share, sess)
		return err
	}
	c.mu.Lock()
	disconnected := c.gen != gen
	if disconnected || c.sess != nil {
		c.mu.Unlock()
		releaseOpened(share, sess)
		if disconnected {
			return fmt.Errorf("SMB 已断开")
		}
		return nil
	}
	c.sess, c.share = sess, share
	c.mu.Unlock()
	return nil
}

func releaseOpened(share Share, sess Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = share.Unmount(ctx)
	cancel()
	_ = sess.Close()
}

// ReadDir lists directories and video files. Other files are omitted.
func (c *Client) ReadDir(ctx context.Context, dir string) ([]Entry, error) {
	if err := c.Dial(ctx); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.share == nil {
		return nil, fmt.Errorf("SMB 未连接")
	}
	infos, err := c.share.ReadDir(ctx, Clean(dir))
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(infos))
	for _, info := range infos {
		name := info.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		if info.IsDir() {
			entries = append(entries, Entry{Name: name, IsDir: true})
			continue
		}
		if !IsVideo(name) {
			continue
		}
		entries = append(entries, Entry{Name: name, Size: info.Size(), Video: true})
	}
	sortEntries(entries)
	return entries, nil
}

func sortEntries(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

// Walk lists videos under dir, which is "" for the share root. An unreadable
// subdirectory is skipped. The root's own error is returned. truncated is
// set when ScanLimit stopped the walk.
func (c *Client) Walk(ctx context.Context, dir string) (files []FileRef, truncated bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxWalkDepth || len(files) >= ScanLimit {
			truncated = len(files) >= ScanLimit
			return nil
		}
		entries, err := c.ReadDir(ctx, dir)
		if err != nil {
			if dir == "" || depth == 0 {
				return err
			}
			return nil
		}
		for _, entry := range entries {
			if len(files) >= ScanLimit {
				truncated = true
				return nil
			}
			path := Join(dir, entry.Name)
			if entry.IsDir {
				if err := walk(path, depth+1); err != nil {
					return err
				}
				continue
			}
			files = append(files, FileRef{Path: path, Name: entry.Name})
		}
		return nil
	}
	err = walk(Clean(dir), 0)
	return files, truncated, err
}

// Open opens a file for the proxy. Directories are rejected.
func (c *Client) Open(ctx context.Context, path string) (*File, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.Dial(ctx); err != nil {
		return nil, err
	}
	path = Clean(path)
	if path == "" {
		return nil, fmt.Errorf("请选择一个文件")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.share == nil {
		return nil, fmt.Errorf("SMB 未连接")
	}
	f, err := c.share.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat(ctx)
	if err != nil {
		_ = closeShareFile(ctx, f)
		return nil, err
	}
	if info.IsDir() {
		_ = closeShareFile(ctx, f)
		return nil, fmt.Errorf("%s 是文件夹", Base(path))
	}
	return &File{c: c, f: f, size: info.Size(), ctx: ctx}, nil
}

// Close unmounts the share. Files already opened stay open until they close.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	share, sess := c.share, c.sess
	c.share, c.sess = nil, nil
	c.gen++
	var err error
	if share != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = share.Unmount(ctx)
		cancel()
	}
	if sess != nil {
		if cerr := sess.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// File is one open share file. Size is known at open so the proxy can
// answer Range without another stat. Reads use the context that opened
// the file, so a canceled playback stops the read.
type File struct {
	c      *Client
	f      ShareFile
	size   int64
	ctx    context.Context
	closed bool
}

// ReadAt reads len(p) bytes from off.
func (f *File) ReadAt(p []byte, off int64) (int, error) {
	if f == nil || f.c == nil {
		return 0, io.ErrClosedPipe
	}
	if f.ctx != nil && f.ctx.Err() != nil {
		return 0, f.ctx.Err()
	}
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	if f.closed || f.f == nil {
		return 0, io.ErrClosedPipe
	}
	return f.f.ReadAt(f.ctx, p, off)
}

// Size is the file length in bytes.
func (f *File) Size() int64 {
	if f == nil {
		return 0
	}
	return f.size
}

// Close closes the file. It does not close the client.
func (f *File) Close() error {
	if f == nil || f.c == nil {
		return nil
	}
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	file := f.f
	f.f = nil
	if file == nil {
		return nil
	}
	return closeShareFile(f.ctx, file)
}

func closeShareFile(ctx context.Context, file ShareFile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return file.Close(closeCtx)
}
