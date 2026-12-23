package danmaku

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLikesDisplayText(t *testing.T) {
	c := Comment{Text: "原文", Likes: 1944}
	if c.displayText() != "原文 ♡ 1944" || c.Text != "原文" {
		t.Fatalf("unexpected display text: %q", c.displayText())
	}
	for _, n := range []int{-1, 0} {
		c.Likes = n
		if c.displayText() != c.Text {
			t.Fatalf("unexpected suffix for %d", n)
		}
	}
}

func TestBiliLikesBatchFailureKeepsComments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		switch ids[0] {
		case "1":
			if len(ids) != 300 {
				t.Errorf("batch size %d", len(ids))
			}
			io.WriteString(w, `{"code":0,"data":{"1":{"likes":"8"},"2":{"likes":"invalid"},"301":{"likes":99}}}`)
		case "301":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "601":
			io.WriteString(w, `{"code":-1,"data":{"601":{"likes":1}}}`)
		default:
			t.Errorf("unexpected batch %s", ids[0])
		}
	}))
	defer server.Close()
	p := newDirectProvider(server.Client())
	p.endpoints.biliAPI = server.URL
	comments := make([]Comment, 601)
	for i := range comments {
		comments[i] = Comment{Text: "原文", dmid: uint64(i + 1)}
	}
	p.biliLikes(context.Background(), 123, comments)
	for i, c := range comments {
		want := 0
		if i == 0 {
			want = 8
		}
		if c.Likes != want || c.Text != "原文" {
			t.Fatalf("comment %d: %+v", i, c)
		}
	}
}

func TestParseLikes(t *testing.T) {
	for _, s := range []string{"", "0", "-1", "1.1", "NaN", "1e2", "true", "9223372036854775808"} {
		if got := parseLikes(s); got != 0 {
			t.Errorf("%q: %d", s, got)
		}
	}
}
