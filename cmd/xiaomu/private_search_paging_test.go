package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestPrivateSearchStopsOnRepeatedPage(t *testing.T) {
	var mu sync.Mutex
	var offsets []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offset, err := strconv.Atoi(r.URL.Query().Get("StartIndex"))
		if err != nil {
			t.Error("request has no page offset")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		offsets = append(offsets, offset)
		mu.Unlock()
		switch offset {
		case 0:
			io.WriteString(w, `{"Items":[{"Id":"person","Type":"Person"}],"TotalRecordCount":100}`)
		case 1:
			io.WriteString(w, `{"Items":[{"Id":"movie-a","Type":"Movie"}],"TotalRecordCount":100}`)
		case 2, 4:
			io.WriteString(w, `{"Items":[{"Id":"movie-a","Type":"Movie"},{"Id":"movie-b","Type":"Movie"}],"TotalRecordCount":100}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()

	target := privateSearchTarget{session: privateSearchFixtureServer(server.URL, "fixture").session()}
	var titles []string
	issue := target.search(t.Context(), "夹具", func(results []privateSearchResult) {
		for _, result := range results {
			titles = append(titles, result.title())
		}
	})
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(offsets, []int{0, 1, 2, 4}) {
		t.Fatalf("requested page offsets %v, want [0 1 2 4]", offsets)
	}
	if issue != "" || !slices.Equal(titles, []string{"movie-a", "movie-b"}) {
		t.Fatalf("found %v with issue %q, want the two unique items", titles, issue)
	}
}

func TestPrivateSearchReportsServerTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	target := privateSearchTarget{session: privateSearchFixtureServer(server.URL, "fixture").session()}
	issue := target.search(ctx, "夹具", func([]privateSearchResult) {
		t.Error("timed-out server published results")
	})
	if issue != "服务器响应超时" {
		t.Fatalf("search reported %q, want the server timeout message", issue)
	}
}
