package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/webdav"
)

func TestWebDAVPlayback(t *testing.T) {
	for _, mode := range []string{"direct", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			const (
				file = "/Shows/Clip.mkv"
				user = "test-viewer"
				pass = "test-password"
			)
			media := make([]byte, 96<<10)
			for i := range media {
				media[i] = byte(i % 251)
			}
			var requests []string
			var mu sync.Mutex
			serveMedia := func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.Method+" "+r.Header.Get("Range"))
				mu.Unlock()
				http.ServeContent(w, r, "Clip.mkv", time.Time{}, bytes.NewReader(media))
			}
			storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("WebDAV credentials reached the redirect destination")
					http.Error(w, "unexpected authorization", http.StatusBadRequest)
					return
				}
				serveMedia(w, r)
			}))
			defer storage.Close()
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/dav"+file {
					t.Errorf("WebDAV request path = %q, want %q", r.URL.Path, "/dav"+file)
					http.NotFound(w, r)
					return
				}
				if username, password, ok := r.BasicAuth(); !ok || username != user || password != pass {
					w.Header().Set("WWW-Authenticate", `Basic realm="WebDAV"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if mode == "redirect" {
					http.Redirect(w, r, storage.URL+"/clip.mkv?sign=test", http.StatusFound)
					return
				}
				serveMedia(w, r)
			}))
			defer source.Close()

			client, err := webdav.New(source.URL+"/dav", user, pass)
			if err != nil {
				t.Fatal(err)
			}
			p, err := Start(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			p.RegisterWebDAVOpener(func(ctx context.Context, serverID, path, method, rangeHeader string) (WebDAVFile, error) {
				if serverID != "test-server" || path != file {
					return nil, fmt.Errorf("unexpected WebDAV file binding %q %q", serverID, path)
				}
				return client.OpenRange(ctx, path, method, rangeHeader)
			})
			token, err := p.IssueWebDAVFile("test-server", file)
			if err != nil {
				t.Fatal(err)
			}
			playURL := p.WrapWebDAV(token)
			parsed, err := url.Parse(playURL)
			if err != nil || parsed.User != nil || parsed.Path != "/webdav" || parsed.RawQuery != "token="+token {
				t.Fatalf("unexpected playback URL %q (%v)", playURL, err)
			}

			player := &http.Client{Timeout: 5 * time.Second}
			cases := []struct {
				name, method, requestRange, contentRange, upstream string
				status                                             int
				body                                               []byte
			}{
				{name: "full", method: http.MethodGet, upstream: "GET ", status: http.StatusOK, body: media},
				{
					name: "seek", method: http.MethodGet, requestRange: "bytes=37101-77100",
					contentRange: fmt.Sprintf("bytes 37101-77100/%d", len(media)), upstream: "GET bytes=37101-77100",
					status: http.StatusPartialContent, body: media[37101:77101],
				},
				{
					name: "suffix", method: http.MethodGet, requestRange: "bytes=-16",
					contentRange: fmt.Sprintf("bytes %d-%d/%d", len(media)-16, len(media)-1, len(media)), upstream: "GET bytes=-16",
					status: http.StatusPartialContent, body: media[len(media)-16:],
				},
				{
					name: "open ended", method: http.MethodGet, requestRange: "bytes=98101-",
					contentRange: fmt.Sprintf("bytes 98101-%d/%d", len(media)-1, len(media)), upstream: "GET bytes=98101-",
					status: http.StatusPartialContent, body: media[98101:],
				},
				{
					name: "invalid", method: http.MethodGet, requestRange: "bytes=1-2,3-4",
					contentRange: fmt.Sprintf("bytes */%d", len(media)), upstream: "HEAD ",
					status: http.StatusRequestedRangeNotSatisfiable, body: []byte("range not satisfiable\n"),
				},
				{
					name: "beyond file", method: http.MethodGet, requestRange: "bytes=1000000-",
					contentRange: fmt.Sprintf("bytes */%d", len(media)), upstream: "GET bytes=1000000-",
					status: http.StatusRequestedRangeNotSatisfiable, body: []byte("range not satisfiable\n"),
				},
				{name: "head", method: http.MethodHead, upstream: "HEAD ", status: http.StatusOK},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					req, err := http.NewRequestWithContext(t.Context(), tc.method, playURL, nil)
					if err != nil {
						t.Fatal(err)
					}
					if tc.requestRange != "" {
						req.Header.Set("Range", tc.requestRange)
					}
					res, err := player.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					got, err := io.ReadAll(res.Body)
					if err != nil || !bytes.Equal(got, tc.body) {
						t.Errorf("body size = %d, want %d matching bytes, read error %v", len(got), len(tc.body), err)
					}
					if res.StatusCode != tc.status || res.Header.Get("Content-Range") != tc.contentRange {
						t.Errorf("status/range = %d %q, want %d %q", res.StatusCode, res.Header.Get("Content-Range"), tc.status, tc.contentRange)
					}
					if tc.status != http.StatusRequestedRangeNotSatisfiable &&
						(res.Header.Get("Accept-Ranges") != "bytes" || res.Header.Get("Content-Type") != "video/x-matroska") {
						t.Errorf("Accept-Ranges/Content-Type = %q %q", res.Header.Get("Accept-Ranges"), res.Header.Get("Content-Type"))
					}
					mu.Lock()
					if want := []string{tc.upstream}; !slices.Equal(requests, want) {
						t.Errorf("upstream requests = %q, want %q", requests, want)
					}
					requests = nil
					mu.Unlock()
				})
			}
			p.RevokeWebDAVFile(token)
			res, err := player.Get(playURL)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Errorf("revoked token status = %d, want %d", res.StatusCode, http.StatusForbidden)
			}
		})
	}
}
