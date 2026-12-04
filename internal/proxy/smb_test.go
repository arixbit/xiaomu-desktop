package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type memSMBFile struct {
	data []byte
}

func (f memSMBFile) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if off+int64(n) >= int64(len(f.data)) {
		return n, io.EOF
	}
	return n, nil
}

func (f memSMBFile) Size() int64  { return int64(len(f.data)) }
func (f memSMBFile) Close() error { return nil }

func TestSMBRange(t *testing.T) {
	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	const body = "0123456789abcdef"
	p.RegisterSMBOpener(func(_ context.Context, serverID, path string) (SMBFile, error) {
		if serverID != "srv" || path != `Show\clip.mkv` {
			t.Fatalf("open %s %s", serverID, path)
		}
		return memSMBFile{data: []byte(body)}, nil
	})
	token, err := p.IssueSMBFile("srv", `Show\clip.mkv`)
	if err != nil {
		t.Fatal(err)
	}
	url := p.WrapSMB(token)
	if strings.Contains(url, "clip.mkv") || strings.Contains(url, "srv") {
		t.Fatalf("playback url leaked the path: %s", url)
	}
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(got) != body || res.Header.Get("Content-Type") != "video/x-matroska" || res.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("full status=%d type=%s body=%q", res.StatusCode, res.Header.Get("Content-Type"), got)
	}
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Range", "bytes=4-7")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusPartialContent || string(got) != "4567" || res.Header.Get("Content-Range") != "bytes 4-7/16" {
		t.Fatalf("range status=%d range=%s body=%q", res.StatusCode, res.Header.Get("Content-Range"), got)
	}
	req, _ = http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Range", "bytes=-4")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if string(got) != "cdef" {
		t.Fatalf("suffix body=%q", got)
	}
	p.RevokeSMBFile(token)
	res, err = http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked status=%d", res.StatusCode)
	}
	if p.BytesServed() < int64(len(body)) {
		t.Fatalf("served = %d", p.BytesServed())
	}
}
