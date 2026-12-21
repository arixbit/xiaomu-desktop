package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestFetchPoster(t *testing.T) {
	var pngData bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&pngData, img); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/poster.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngData.Bytes())
		case "/blocked":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte("blocked"))
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>blocked</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	poster, err := fetchPoster(context.Background(), srv.URL+"/poster.png")
	if err != nil || poster == nil {
		t.Fatalf("poster %v, error %v", poster, err)
	}
	if _, err := fetchPoster(context.Background(), srv.URL+"/blocked"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("HTTP error: %v", err)
	}
	if _, err := fetchPoster(context.Background(), srv.URL+"/html"); err == nil {
		t.Fatal("HTML response accepted as a poster")
	}
}

type posterTestTransport func(*http.Request) (*http.Response, error)

func (f posterTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoubanPosterRetriesOneAlternateHost(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, raw, alternate string
		secondFails          bool
	}{
		{"verification page", "https://img9.doubanio.com/view/photo/poster.jpg?size=small", "img2.doubanio.com", false},
		{"secondary unavailable", "https://img2.doubanio.com/view/photo/poster.jpg", "img9.doubanio.com", false},
		{"primary unavailable", "https://img1.doubanio.com/view/photo/poster.jpg", "img3.doubanio.com", false},
		{"bounded failure", "https://img3.doubanio.com/view/photo/poster.jpg", "img2.doubanio.com", true},
		{"other source", "https://example.com/view/photo/poster.jpg", "", false},
		{"lookalike host", "https://img9.doubanio.com.example.com/view/photo/poster.jpg", "", false},
		{"unrelated path", "https://img9.doubanio.com/other.jpg", "", false},
		{"custom port", "https://img9.doubanio.com:8443/view/photo/poster.jpg", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			original, _ := url.Parse(tt.raw)
			calls := 0
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			previous := posterClient
			defer func() { posterClient = previous }()
			posterClient = &http.Client{Transport: posterTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				gotDeadline, ok := r.Context().Deadline()
				if !ok {
					t.Fatal("poster request has no deadline")
				}
				if !gotDeadline.Equal(deadline) {
					t.Fatal("request escaped caller deadline")
				}
				if calls == 2 && (r.URL.Host != tt.alternate || r.Host != tt.alternate) {
					t.Fatalf("retry went to %s instead of %s", r.URL, tt.alternate)
				}
				if r.URL.RequestURI() != original.RequestURI() {
					t.Fatal("retry changed the requested image")
				}
				body := []byte("<html>verification required</html>")
				if calls == 2 && !tt.secondFails {
					if r.Header.Get("Referer") != "https://movie.douban.com/" || r.Header.Get("User-Agent") != "Mozilla/5.0" {
						t.Fatal("retry lost image headers")
					}
					body = data.Bytes()
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
			})}
			_, err := fetchPoster(ctx, tt.raw)
			wantErr := tt.alternate == "" || tt.secondFails
			wantCalls := 1
			if tt.alternate != "" {
				wantCalls = 2
			}
			if (err != nil) != wantErr || calls != wantCalls {
				t.Fatalf("error=%v calls=%d, want error=%v calls=%d", err, calls, wantErr, wantCalls)
			}
		})
	}
}

func TestDoubanPosterHeadersOnlyReachDoubanHosts(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantReferer := ""
		if r.URL.Path == "/douban" {
			wantReferer = "https://movie.douban.com/"
		}
		if got := r.Header.Get("Referer"); got != wantReferer {
			t.Errorf("referer=%q want=%q", got, wantReferer)
		}
		if wantReferer != "" && r.Header.Get("User-Agent") != "Mozilla/5.0" {
			t.Errorf("user agent=%q", r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(data.Bytes())
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	previous := posterClient
	posterClient = &http.Client{Transport: metadataTestTransport{u, srv.Client().Transport}}
	defer func() { posterClient = previous }()
	for _, raw := range []string{"https://img3.doubanio.com/douban", "https://example.com/ordinary", "https://doubanio.com.example.com/ordinary"} {
		if _, err := fetchPoster(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDoubanPosterIdleTimeout(t *testing.T) {
	img := fixPNG(t, 48, 72)
	for _, tc := range []struct {
		name    string
		chunks  int
		want    time.Duration
		calls   int
		success bool
	}{
		{"steady progress", 4, 8 * time.Second, 1, true},
		{"stalled body", 1, 5 * time.Second, 2, true},
		{"total deadline", 6, 10 * time.Second, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const host = "img3.doubanio.com"
				defer slowDoubanHosts.Delete(host)
				previous := posterClient
				defer func() { posterClient = previous }()
				var calls int
				posterClient = &http.Client{Transport: posterTestTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.URL.Host != host {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(img))}, nil
					}
					reader, writer := io.Pipe()
					go func() {
						defer writer.Close()
						for i := range tc.chunks {
							select {
							case <-r.Context().Done():
								return
							case <-time.After(2 * time.Second):
							}
							if _, err := writer.Write(img[i*len(img)/6 : (i+1)*len(img)/6]); err != nil {
								return
							}
						}
						if tc.chunks == 1 {
							<-r.Context().Done()
							return
						}
						writer.Write(img[tc.chunks*len(img)/6:])
					}()
					return &http.Response{StatusCode: http.StatusOK, Body: reader}, nil
				})}

				started := time.Now()
				src, err := fetchPoster(t.Context(), "https://"+host+"/view/photo/example.png")
				success := err == nil && src != nil
				if success != tc.success || calls != tc.calls || time.Since(started) != tc.want {
					t.Fatalf("calls=%d elapsed=%v error=%v", calls, time.Since(started), err)
				}
			})
		})
	}
}

func TestSlowDoubanPosterUsesRemainingTime(t *testing.T) {
	img := fixPNG(t, 48, 72)
	previous := posterClient
	defer func() { posterClient = previous }()
	synctest.Test(t, func(t *testing.T) {
		defer slowDoubanHosts.Delete("img3.doubanio.com")
		started := time.Now()
		var calls int
		posterClient = &http.Client{Transport: posterTestTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}

			// The working alternate can need more than the primary timeout.
			if calls == 3 {
				time.Sleep(4 * time.Second)
				if r.Context().Err() != nil {
					t.Fatal("reused alternate did not get the remaining budget")
				}
			}

			want := "img2.doubanio.com"
			if calls == 4 {
				want = "img3.doubanio.com"
			}
			if r.URL.Host != want || r.Host != want || r.URL.Path != "/view/photo/poster.jpg" {
				t.Fatalf("unexpected request %d: %s", calls, r.URL)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(img))}, nil
		})}

		const raw = "https://img3.doubanio.com/view/photo/poster.jpg"
		src, err := fetchPoster(t.Context(), raw)
		if err != nil || src == nil || calls != 2 || time.Since(started) != 3*time.Second {
			t.Fatalf("calls=%d elapsed=%v error=%v", calls, time.Since(started), err)
		}

		if _, err := fetchPoster(t.Context(), raw); err != nil || calls != 3 {
			t.Fatalf("did not reuse working alternate: calls=%d err=%v", calls, err)
		}
		time.Sleep(31 * time.Second)
		if _, err := fetchPoster(t.Context(), raw); err != nil || calls != 4 {
			t.Fatalf("did not restore original host: calls=%d err=%v", calls, err)
		}
	})
}
