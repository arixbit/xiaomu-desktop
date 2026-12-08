package webdav

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestListBasicDepthOne(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != propfind || r.Header.Get("Depth") != "1" {
			t.Errorf("unexpected directory request: %s depth %q", r.Method, r.Header.Get("Depth"))
			http.Error(w, "method", http.StatusBadRequest)
			return
		}
		if user, pass, _ := r.BasicAuth(); user != "fixture" || pass != "private" {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/dav/" {
			http.Redirect(w, r, "/remote/dav/", http.StatusMovedPermanently)
			return
		}
		body, err := io.ReadAll(r.Body)
		if r.URL.Path != "/remote/dav/" || err != nil || !strings.Contains(string(body), "<getcontentlength/>") {
			t.Errorf("bad redirected PROPFIND: %s %s (%v)", r.Method, r.URL.Path, err)
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, `<D:multistatus xmlns:D="DAV:">
 <D:response><D:href>/remote/dav/</D:href>
  <D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  <D:propstat><D:prop><D:getcontentlength/></D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat>
 </D:response>
 <D:response><D:href>/remote/dav/Film%20%23%20%2520.mp4</D:href>
  <D:propstat><D:prop><D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  <D:propstat><D:prop><D:getcontentlength>20</D:getcontentlength></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
 </D:response>
 <D:response><D:href>/remote/dav/Shows</D:href>
  <D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
 </D:response>
 <D:response><D:href>/remote/dav/hidden.mp4</D:href>
  <D:propstat><D:prop><D:resourcetype/></D:prop><D:status>HTTP/1.1 403 Forbidden</D:status></D:propstat>
 </D:response>
 <D:response><D:href>http://unrelated.invalid/remote/dav/not-a-child.mp4</D:href>
  <D:propstat><D:prop><D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
 </D:response>
</D:multistatus>`)
	}))
	defer srv.Close()
	client := fixtureClient(t, srv.URL+"/dav")
	got, err := client.List(context.Background(), "")
	want := []Entry{
		{Name: "Shows", Path: "Shows", IsDir: true, Size: -1},
		{Name: "Film # %20.mp4", Path: "Film # %20.mp4", Size: 20},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %#v, %v; want %#v", got, err, want)
	}
	if _, err := client.List(context.Background(), "../escape"); err == nil {
		t.Fatal("List accepted an escaping path")
	}
}

func TestListPermissionErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "forbidden", status: http.StatusForbidden},
		{name: "failed collection properties", status: http.StatusMultiStatus, body: `
<multistatus xmlns="DAV:"><response><href>/dav/</href>
 <propstat><prop><resourcetype/><getcontentlength/></prop><status>HTTP/1.1 403 Forbidden</status></propstat>
</response></multistatus>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := fixtureClient(t, srv.URL+"/dav").List(t.Context(), "")
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("List returned %v; want permission error", err)
			}
		})
	}
}

func TestListDigest(t *testing.T) {
	const realm = "fixtures, read-only"
	var anonymous, stale atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := "fixed-test-nonce"
		if r.URL.Path == "/dav/Expired/" || r.URL.Path == "/dav/Next/" {
			nonce = "renewed-test-nonce"
		}
		challenge := func() {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture", Digest realm="`+realm+`", nonce="`+nonce+`", qop="auth-int,auth", algorithm=SHA-256-sess`)
			w.WriteHeader(http.StatusUnauthorized)
		}
		auth := r.Header.Get("Authorization")
		if auth == "" {
			anonymous.Add(1)
			challenge()
			return
		}
		challenges, basic := authChallenges([]string{auth})
		if basic || len(challenges) != 1 {
			t.Error("request did not prefer Digest")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		digest := challenges[0]
		if digest["nonce"] != nonce {
			stale.Add(1)
			challenge()
			return
		}
		nc := "00000001"
		if r.URL.Path == "/dav/Nested/" || r.URL.Path == "/dav/Next/" {
			nc = "00000002"
		}
		uri := r.URL.RequestURI()
		hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
		ha1 := hash(hash("fixture:"+realm+":private") + ":" + nonce + ":" + digest["cnonce"])
		ha2 := hash(propfind + ":" + uri)
		want := hash(ha1 + ":" + nonce + ":" + nc + ":" + digest["cnonce"] + ":auth:" + ha2)
		if digest["response"] != want || digest["qop"] != "auth" || digest["uri"] != uri || digest["realm"] != realm {
			t.Error("invalid Digest response")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, `<multistatus xmlns="DAV:"/>`)
	}))
	defer srv.Close()
	client := fixtureClient(t, srv.URL+"/dav")
	for _, dir := range []string{"", "Nested", "Expired", "Next"} {
		if _, err := client.List(t.Context(), dir); err != nil {
			t.Fatal(err)
		}
	}
	if anonymous.Load() != 1 || stale.Load() != 1 {
		t.Fatalf("authentication round trips: %d anonymous, %d stale", anonymous.Load(), stale.Load())
	}
}

func TestListingOrigins(t *testing.T) {
	request, _ := url.Parse("https://dav.example.com:443/dav/")
	for _, tc := range []struct {
		href       string
		list, auth bool
	}{
		{href: "https://dav.example.com/dav/Film.mp4", list: true, auth: true},
		{href: "http://dav.example.com/dav/Film.mp4", list: true},
		{href: "http://dav.example.com:80/dav/Film.mp4", list: true},
		{href: "https://dav.example.com:8443/dav/Film.mp4"},
		{href: "http://other.example.com/dav/Film.mp4"},
	} {
		href, _ := url.Parse(tc.href)
		if sameListingHost(request, href) != tc.list || sameOrigin(request, href) != tc.auth {
			t.Errorf("origin matching for %s; want listing=%v auth=%v", tc.href, tc.list, tc.auth)
		}
	}
}

func TestFileReadAtRedirect(t *testing.T) {
	const content = "0123456789"
	var mu sync.Mutex
	var ranges []string
	var unauthenticated atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
			t.Error("redirect forwarded private request headers")
		}
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		mu.Unlock()
		http.ServeContent(w, r, "file.mp4", time.Time{}, strings.NewReader(content))
	}))
	defer cdn.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, _ := r.BasicAuth(); user != "fixture" || pass != "private" {
			unauthenticated.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/dav/Film%20%23%20%2520.mp4" {
			t.Errorf("unexpected file request: %s %s", r.Method, r.URL.EscapedPath())
		}
		http.Redirect(w, r, cdn.URL+"/file.mp4?signature=fixture", http.StatusFound)
	}))
	defer server.Close()
	file, err := fixtureClient(t, server.URL+"/dav").OpenRange(t.Context(), "Film # %20.mp4", http.MethodGet, "bytes=0-5")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if file.Size() != int64(len(content)) {
		t.Fatalf("size = %d", file.Size())
	}
	for _, tc := range []struct {
		off  int64
		want string
		err  error
	}{
		{off: 0, want: "012"},
		{off: 3, want: "345"},
		{off: 8, want: "89", err: io.EOF},
		{off: 1, want: "123"},
	} {
		buf := make([]byte, 3)
		n, err := file.ReadAt(buf, tc.off)
		if string(buf[:n]) != tc.want || !errors.Is(err, tc.err) {
			t.Fatalf("ReadAt(%d) = %q, %v", tc.off, buf[:n], err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"bytes=0-5", "bytes=8-9", "bytes=1-5"}; !reflect.DeepEqual(ranges, want) {
		t.Fatalf("upstream ranges = %q; want %q", ranges, want)
	}
	if unauthenticated.Load() != 1 {
		t.Fatalf("unauthenticated requests = %d, want 1", unauthenticated.Load())
	}
}

func TestFileFullResponseToRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "all")
	}))
	defer server.Close()
	client := fixtureClient(t, server.URL)
	for _, byteRange := range []string{"", "bytes=0-", "bytes=0-2"} {
		t.Run(byteRange, func(t *testing.T) {
			file, err := client.OpenRange(t.Context(), "fixture.mp4", http.MethodGet, byteRange)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			buf := make([]byte, 3)
			if n, err := file.ReadAt(buf, 0); n != 3 || err != nil || string(buf) != "all" {
				t.Fatalf("ReadAt after %q = %d, %q, %v; want full file", byteRange, n, buf, err)
			}
			if n, err := file.ReadAt(make([]byte, 1), 1); n != 0 || err == nil {
				t.Fatalf("ReadAt accepted ignored seek after %q: %d, %v", byteRange, n, err)
			}
		})
	}
	for _, byteRange := range []string{"bytes=0-1", "bytes=1-2"} {
		if file, err := client.OpenRange(t.Context(), "fixture.mp4", http.MethodGet, byteRange); err == nil {
			file.Close()
			t.Errorf("OpenRange accepted 200 for partial range %q", byteRange)
		}
	}
}

func TestFileReadAtClippedUpstreamRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Range") {
		case "bytes=2-5":
			w.Header().Set("Content-Range", "bytes 2-3/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "23")
		case "bytes=4-5":
			w.Header().Set("Content-Range", "bytes 4-5/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "45")
		default:
			t.Errorf("unexpected Range %q", r.Header.Get("Range"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	file, err := fixtureClient(t, srv.URL).OpenRange(t.Context(), "file.mp4", http.MethodGet, "bytes=2-5")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	p := make([]byte, 4)
	if n, err := file.ReadAt(p, 2); n != len(p) || err != nil || string(p) != "2345" {
		t.Fatalf("ReadAt got %q (%d bytes), %v", p, n, err)
	}
}

func TestFileHeadFallbackForSignedRedirect(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Range") != "bytes=0-0" {
			t.Errorf("fallback range = %s, want a one-byte GET", r.Header.Get("Range"))
		}
		http.ServeContent(w, r, "file.mp4", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer cdn.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/file.mp4?signature=fixture", http.StatusFound)
	}))
	defer srv.Close()
	file, err := fixtureClient(t, srv.URL).OpenRange(t.Context(), "file.mp4", http.MethodHead, "bytes=2-5")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if file.Size() != 10 {
		t.Fatalf("file size = %d, want 10", file.Size())
	}
}

func TestFileCloseInterruptsRead(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-2/3")
		w.Header().Set("Content-Length", "3")
		w.WriteHeader(http.StatusPartialContent)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	file, err := fixtureClient(t, server.URL).OpenRange(ctx, "fixture.mp4", http.MethodGet, "bytes=0-2")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result := make(chan error, 1)
	go func() {
		_, err := file.ReadAt(make([]byte, 3), 0)
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("upstream read did not start")
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("read after close = %v", err)
	}
}

func fixtureClient(t *testing.T, address string) *Client {
	t.Helper()
	client, err := New(address, "fixture", "private")
	if err != nil {
		t.Fatal(err)
	}
	return client
}
