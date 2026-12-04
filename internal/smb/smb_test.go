package smb

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/hirochachacha/go-smb2/v2/x/protocol"
)

type memSession struct{ share *memShare }

func (s *memSession) Mount(context.Context, string) (Share, error) { return s.share, nil }
func (s *memSession) Close() error                                 { return nil }

type memShare struct {
	dirs map[string][]memItem
}

type memItem struct {
	name  string
	dir   bool
	bytes []byte
}

func (s *memShare) ReadDir(_ context.Context, dir string) ([]os.FileInfo, error) {
	items := s.dirs[Clean(dir)]
	out := make([]os.FileInfo, len(items))
	for i, item := range items {
		out[i] = memInfo{name: item.name, dir: item.dir, size: int64(len(item.bytes))}
	}
	return out, nil
}

func (s *memShare) Open(_ context.Context, name string) (ShareFile, error) {
	name = Clean(name)
	dir, base := Parent(name), Base(name)
	for _, item := range s.dirs[dir] {
		if item.name == base && !item.dir {
			return &memFile{data: append([]byte(nil), item.bytes...)}, nil
		}
	}
	return nil, os.ErrNotExist
}

func (s *memShare) Unmount(context.Context) error { return nil }

type memInfo struct {
	name string
	dir  bool
	size int64
}

func (m memInfo) Name() string { return m.name }
func (m memInfo) Size() int64  { return m.size }
func (m memInfo) Mode() os.FileMode {
	if m.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (m memInfo) ModTime() time.Time { return time.Time{} }
func (m memInfo) IsDir() bool        { return m.dir }
func (m memInfo) Sys() any           { return nil }

type memFile struct {
	data   []byte
	closed bool
}

func (f *memFile) ReadAt(_ context.Context, p []byte, off int64) (int, error) {
	if f.closed {
		return 0, io.ErrClosedPipe
	}
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if off+int64(n) >= int64(len(f.data)) {
		return n, io.EOF
	}
	return n, nil
}

func (f *memFile) Stat(context.Context) (os.FileInfo, error) {
	return memInfo{name: "clip.mkv", size: int64(len(f.data))}, nil
}

func (f *memFile) Close(context.Context) error {
	f.closed = true
	return nil
}

func TestClientWalkAndRead(t *testing.T) {
	share := &memShare{dirs: map[string][]memItem{
		"": {
			{name: "Movies", dir: true},
			{name: "note.txt"},
			{name: "Example.2024.mkv", bytes: []byte("movie-bytes")},
		},
		"Movies": {
			{name: "Show.S01E01.mkv", bytes: []byte("ep1")},
		},
	}}
	client := NewWithDial(Server{Address: "192.0.2.10", Share: "Videos"}, func(context.Context, Server) (Session, error) {
		return &memSession{share: share}, nil
	})
	files, truncated, err := client.Walk(context.Background(), "")
	if err != nil || truncated || len(files) != 2 {
		t.Fatalf("walk files=%v truncated=%v err=%v", files, truncated, err)
	}
	f, err := client.Open(context.Background(), `Example.2024.mkv`)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	n, err := f.ReadAt(buf, 6)
	if n != 5 || err != io.EOF || string(buf) != "bytes" {
		t.Fatalf("read n=%d err=%v buf=%q", n, err, buf)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := client.ReadDir(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || !entries[0].IsDir || entries[0].Name != "Movies" || entries[1].Name != "Example.2024.mkv" {
		t.Fatalf("dir = %+v", entries)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadDir(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestClientCloseDropsLateDial(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	client := NewWithDial(Server{Address: "192.0.2.10", Share: "Videos"}, func(context.Context, Server) (Session, error) {
		close(started)
		<-release
		return &memSession{share: &memShare{dirs: map[string][]memItem{}}}, nil
	})
	errc := make(chan error, 1)
	go func() {
		errc <- client.Dial(context.Background())
	}()
	<-started
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-errc; err == nil || err.Error() != "SMB 已断开" {
		t.Fatalf("late dial err = %v", err)
	}
}

type trackedSession struct {
	share  *trackedShare
	closes int
}

func (s *trackedSession) Mount(context.Context, string) (Share, error) { return s.share, nil }
func (s *trackedSession) Close() error {
	s.closes++
	return nil
}

type trackedShare struct {
	memShare
	readErrors map[string]error
	file       *trackedFile
	unmounts   int
}

func (s *trackedShare) ReadDir(ctx context.Context, dir string) ([]os.FileInfo, error) {
	if err := s.readErrors[dir]; err != nil {
		return nil, err
	}
	return s.memShare.ReadDir(ctx, dir)
}

func (s *trackedShare) Open(ctx context.Context, name string) (ShareFile, error) {
	if s.file != nil {
		return s.file, nil
	}
	return s.memShare.Open(ctx, name)
}

func (s *trackedShare) Unmount(context.Context) error {
	s.unmounts++
	return nil
}

type trackedFile struct {
	memFile
	readErr error
}

func (f *trackedFile) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	return f.memFile.ReadAt(ctx, p, off)
}

func TestClientRetiresDisconnectedMountDuringWalk(t *testing.T) {
	first := &trackedSession{share: &trackedShare{
		memShare: memShare{dirs: map[string][]memItem{
			"":  {{name: "A", dir: true}, {name: "B", dir: true}, {name: "C", dir: true}},
			"A": {{name: "clip.mkv"}},
		}},
		readErrors: map[string]error{"B": os.ErrPermission, "C": &protocol.TransportError{Err: io.EOF}},
	}}
	second := &trackedSession{share: &trackedShare{}}
	dials := 0
	client := NewWithDial(Server{Address: "example.com", Share: "Videos"}, func(context.Context, Server) (Session, error) {
		dials++
		if dials == 1 {
			return first, nil
		}
		return second, nil
	})
	t.Cleanup(func() { _ = client.Close() })

	files, truncated, err := client.Walk(t.Context(), "")
	if !errors.Is(err, io.EOF) || len(files) != 0 || truncated {
		t.Fatalf("walk after disconnect = %v, truncated=%v, %v; want no partial index and transport error", files, truncated, err)
	}
	if first.closes != 1 || first.share.unmounts != 1 || dials != 1 {
		t.Fatalf("failed mount closes=%d unmounts=%d dials=%d; want 1 each", first.closes, first.share.unmounts, dials)
	}
	entries, err := client.ReadDir(t.Context(), "")
	if err != nil || len(entries) != 0 || dials != 2 {
		t.Fatalf("next listing = %v, %v, dials=%d; want restored mount", entries, err, dials)
	}
}

func TestClientKeepsOpenFilesAcrossMountReplacement(t *testing.T) {
	first := &trackedSession{share: &trackedShare{
		file: &trackedFile{memFile: memFile{data: []byte("first")}},
	}}
	second := &trackedSession{share: &trackedShare{}}
	dials := 0
	client := NewWithDial(Server{Address: "example.com", Share: "Videos"}, func(context.Context, Server) (Session, error) {
		dials++
		if dials == 1 {
			return first, nil
		}
		return second, nil
	})
	t.Cleanup(func() { _ = client.Close() })

	file, err := client.Open(t.Context(), "clip.mkv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Dial(t.Context()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if n, err := file.ReadAt(buf, 0); n != 1 || err != nil || string(buf) != "f" || first.closes != 0 || first.share.unmounts != 0 {
		t.Fatalf("old file read after replacement = %d, %v, %q, closes=%d, unmounts=%d", n, err, buf, first.closes, first.share.unmounts)
	}

	first.share.file.readErr = &protocol.TransportError{Err: net.ErrClosed}
	if _, err := file.ReadAt(buf, 0); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("old file read = %v, want closed connection", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadDir(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if first.closes != 1 || first.share.unmounts != 1 || second.closes != 0 || dials != 2 {
		t.Fatalf("stale generation cleanup: old closes=%d, old unmounts=%d, replacement closes=%d, dials=%d",
			first.closes, first.share.unmounts, second.closes, dials)
	}
}

func TestDisconnectedErrorExcludesRequestAndFileFailures(t *testing.T) {
	for _, tc := range []struct {
		err          error
		disconnected bool
	}{
		{err: &protocol.TransportError{Err: io.EOF}, disconnected: true},
		{err: net.ErrClosed, disconnected: true},
		{err: &protocol.ResponseError{Code: 0xC000035C}, disconnected: true}, // STATUS_NETWORK_SESSION_EXPIRED
		{err: &protocol.TransportError{Err: context.Canceled}},
		{err: &protocol.TransportError{Err: context.DeadlineExceeded}},
		{err: &protocol.TransportError{Err: os.ErrPermission}},
		{err: &protocol.ResponseError{Code: 0xC0000128}}, // STATUS_FILE_CLOSED
		{err: os.ErrNotExist},
		{err: io.EOF},
	} {
		err := &os.PathError{Op: "read", Path: "clip.mkv", Err: tc.err}
		if got := isDisconnected(err); got != tc.disconnected {
			t.Errorf("isDisconnected(%v) = %v, want %v", err, got, tc.disconnected)
		}
	}
}
