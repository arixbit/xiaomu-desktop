package smb

import (
	"context"
	"io"
	"os"
	"testing"
	"time"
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
