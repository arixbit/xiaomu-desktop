package douban

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFetchCategoryPageBuildsFilterRequestAndParsesData(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for key := range r.URL.Query() {
			gotQuery[key] = r.URL.Query().Get(key)
		}
		if r.Header.Get("Referer") != categoryReferer || r.Header.Get("User-Agent") != "Mozilla/5.0" {
			t.Errorf("headers=%v", r.Header)
		}
		fmt.Fprint(w, `{"data":[
			{"id":"1","title":"分类电影","cover":"https://img3.doubanio.com/p1.jpg","rate":"8.6"},
			{"id":"2","title":"分类剧集","cover":"https://img3.doubanio.com/p2.jpg","rate":""}
		]}`)
	})

	filter := CategoryFilter{Tags: "电影", Genres: "悬疑", Countries: "中国大陆", YearRange: "2025,2025", Sort: "U"}
	page, err := c.FetchCategoryPage(context.Background(), filter, 20)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/j/new_search_subjects" {
		t.Fatalf("path=%q", gotPath)
	}
	want := map[string]string{
		"sort":       "U",
		"range":      "0,10",
		"tags":       "电影",
		"genres":     "悬疑",
		"countries":  "中国大陆",
		"year_range": "2025,2025",
		"start":      "20",
	}
	for key, value := range want {
		if gotQuery[key] != value {
			t.Fatalf("query[%q]=%q, want %q", key, gotQuery[key], value)
		}
	}
	if len(page.Subjects) != 2 || page.Next != 22 || page.HasMore || page.Subjects[0].Rating != "8.6" {
		t.Fatalf("page=%+v", page)
	}
}

func TestCategoryPaginationCacheAndFallbackAreIndependentByFilter(t *testing.T) {
	var requests int
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Query().Get("tags") == "电视剧" {
			fmt.Fprint(w, `{"data":[{"id":"tv-1","title":"旧剧集","cover":"https://img3.doubanio.com/tv.jpg","rate":"8.0"}]}`)
			return
		}
		if r.URL.Query().Get("start") == "0" {
			fmt.Fprint(w, `{"data":[
				{"id":"m-1","title":"电影一","cover":"https://img3.doubanio.com/m1.jpg","rate":"8.1"},
				{"id":"m-2","title":"电影二","cover":"https://img3.doubanio.com/m2.jpg","rate":"8.2"}
			]}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"m-3","title":"电影三","cover":"https://img3.doubanio.com/m3.jpg","rate":"8.3"}]}`)
	})
	movie := CategoryFilter{Tags: "电影", Genres: "悬疑", Sort: "U"}
	first, err := c.FetchCategoryPage(context.Background(), movie, 0)
	if err != nil {
		t.Fatal(err)
	}
	feed := MergeCategoryPage(CategoryFeed{}, first)
	second, err := c.FetchCategoryPage(context.Background(), movie, first.Next)
	if err != nil {
		t.Fatal(err)
	}
	feed = MergeCategoryPage(feed, second)
	if len(feed.Subjects) != 3 || feed.Next != 3 || feed.HasMore {
		t.Fatalf("merged=%+v", feed)
	}
	if err := c.SaveCategory(feed); err != nil {
		t.Fatal(err)
	}
	if got := c.CachedCategory(movie); len(got.Subjects) != 3 || got.Subjects[2].Title != "电影三" {
		t.Fatalf("cached=%+v", got)
	}
	other := CategoryFilter{Tags: "电视剧", Genres: "悬疑", Sort: "U"}
	otherPage, err := c.FetchCategoryPage(context.Background(), other, 0)
	if err != nil {
		t.Fatal(err)
	}
	otherFeed := MergeCategoryPage(CategoryFeed{}, otherPage)
	if err := c.SaveCategory(otherFeed); err != nil {
		t.Fatal(err)
	}
	if got := c.CachedCategory(other); len(got.Subjects) != 1 || got.Subjects[0].Title != "旧剧集" {
		t.Fatalf("other cache=%+v", got)
	}
	if got := c.CachedCategory(movie); len(got.Subjects) != 3 {
		t.Fatal("category caches were not isolated")
	}
	if requests != 3 {
		t.Fatalf("requests=%d", requests)
	}

	failing := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, "busy")
	})
	if err := failing.SaveCategory(CategoryFeed{
		Filter:   movie,
		Updated:  time.Now().Add(-time.Hour),
		Subjects: feed.Subjects,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := failing.FetchCategoryPage(context.Background(), movie, 0); err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("error=%v", err)
	}
	if got := failing.CachedCategory(movie); len(got.Subjects) != 3 {
		t.Fatalf("fallback cache=%+v", got)
	}
}

func TestFetchCategoryPageTreatsMissingTitlesAsEmptyResult(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[
			{"id":"missing-title","title":"","cover":"https://img3.doubanio.com/empty.jpg","rate":"8.0"},
			{"id":"","title":"没有 ID","cover":"https://img3.doubanio.com/no-id.jpg","rate":"8.0"}
		]}`)
	})

	page, err := c.FetchCategoryPage(context.Background(), CategoryFilter{Tags: "电影", Sort: "U"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Subjects) != 0 || page.HasMore || page.Next != 0 {
		t.Fatalf("page=%+v", page)
	}
}

func TestFetchCategoryPageOmitsEmptyDimensionsAndSeparatesCacheKeys(t *testing.T) {
	var queries []string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		title := r.URL.Query().Get("tags") + "-" + r.URL.Query().Get("countries") + "-" + r.URL.Query().Get("year_range") + "-" + r.URL.Query().Get("genres")
		fmt.Fprintf(w, `{"data":[{"id":%q,"title":%q,"cover":"https://img3.doubanio.com/p.jpg","rate":"8.5"}]}`, title, title)
	})

	combined := CategoryFilter{Tags: "电视剧", Countries: "韩国", YearRange: "2025,2025", Genres: "悬疑", Sort: "U"}
	clearedCountry := CategoryFilter{Tags: "电视剧", YearRange: "2025,2025", Genres: "悬疑"}

	page1, err := c.FetchCategoryPage(context.Background(), combined, 0)
	if err != nil {
		t.Fatal(err)
	}
	page2, err := c.FetchCategoryPage(context.Background(), clearedCountry, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 {
		t.Fatalf("queries=%v", queries)
	}
	if !strings.Contains(queries[0], "countries=") || !strings.Contains(queries[0], "year_range=2025%2C2025") || !strings.Contains(queries[0], "genres=") {
		t.Fatalf("combined query missing params: %q", queries[0])
	}
	if strings.Contains(queries[1], "countries=") {
		t.Fatalf("cleared country should omit countries param: %q", queries[1])
	}
	if !strings.Contains(queries[1], "sort=U") || !strings.Contains(queries[1], "year_range=2025%2C2025") || !strings.Contains(queries[1], "genres=") {
		t.Fatalf("cleared country query lost remaining params: %q", queries[1])
	}

	if err := c.SaveCategory(MergeCategoryPage(CategoryFeed{}, page1)); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveCategory(MergeCategoryPage(CategoryFeed{}, page2)); err != nil {
		t.Fatal(err)
	}
	got1 := c.CachedCategory(combined)
	got2 := c.CachedCategory(clearedCountry)
	if len(got1.Subjects) != 1 || got1.Subjects[0].Title != "电视剧-韩国-2025,2025-悬疑" {
		t.Fatalf("combined cache=%+v", got1)
	}
	if len(got2.Subjects) != 1 || got2.Subjects[0].Title != "电视剧--2025,2025-悬疑" {
		t.Fatalf("cleared cache=%+v", got2)
	}
}

func TestFetchCategoryPageReportsAPIErrorPayloads(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "r_and_msg", body: `{"r":1,"msg":"检测到有异常请求从您的IP发出，请登录再试!"}`},
		{name: "r_nonzero_only", body: `{"r":1}`},
		{name: "r_nonzero_with_empty_data", body: `{"r":1,"data":[]}`},
		{name: "code_nonzero", body: `{"code":112,"data":[]}`},
		{name: "error_field", body: `{"error":"rate_limit_exceeded"}`},
		{name: "msg_only", body: `{"msg":"too many requests","data":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			})
			if _, err := c.FetchCategoryPage(context.Background(), CategoryFilter{Tags: "电影"}, 0); err == nil || !strings.Contains(err.Error(), "受限") {
				t.Fatalf("body=%s error=%v", tc.body, err)
			}
		})
	}
}

func TestFetchCategoryPageAllowsGenuineEmptyDataWithZeroStatus(t *testing.T) {
	for _, body := range []string{`{"data":[]}`, `{"r":0,"code":0,"data":[]}`} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		})
		page, err := c.FetchCategoryPage(context.Background(), CategoryFilter{Tags: "电影"}, 0)
		if err != nil {
			t.Fatalf("body=%s err=%v", body, err)
		}
		if len(page.Subjects) != 0 || page.HasMore || page.Next != 0 {
			t.Fatalf("body=%s page=%+v", body, page)
		}
	}
}
