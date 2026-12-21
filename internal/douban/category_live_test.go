package douban

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestDoubanCategoryVarietyMappingsLive(t *testing.T) {
	if os.Getenv("XIAOMU_DOUBAN_LIVE_TEST") != "1" {
		t.Skip("set XIAOMU_DOUBAN_LIVE_TEST=1 to run live Douban category test")
	}

	type liveCase struct {
		name      string
		filter    CategoryFilter
		wantItems bool
	}
	var cases []liveCase
	for _, genre := range []string{"真人秀", "脱口秀", "音乐", "歌舞", "喜剧"} {
		cases = append(cases, liveCase{
			name:      "genres_" + genre,
			filter:    CategoryFilter{Tags: "综艺", Genres: genre, Sort: "U"},
			wantItems: true,
		})
	}
	for _, tag := range []string{"访谈", "选秀", "旅游", "亲子", "文化", "职场", "情感", "演唱会", "晚会", "美食"} {
		cases = append(cases, liveCase{
			name:      "tags_" + tag,
			filter:    CategoryFilter{Tags: "综艺," + tag, Sort: "U"},
			wantItems: true,
		})
	}
	cases = append(cases, liveCase{
		name:      "genres_访谈_empty_control",
		filter:    CategoryFilter{Tags: "综艺", Genres: "访谈", Sort: "U"},
		wantItems: false,
	})

	client := New("")
	for i, tc := range cases {
		if i > 0 {
			time.Sleep(1600 * time.Millisecond)
		}
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			page, err := client.FetchCategoryPage(ctx, tc.filter, 0)
			if err != nil {
				t.Fatalf("FetchCategoryPage(%+v) error: %v", tc.filter, err)
			}
			if tc.wantItems {
				if len(page.Subjects) == 0 {
					t.Fatalf("FetchCategoryPage(%+v) returned 0 subjects, want > 0", tc.filter)
				}
				for _, subject := range page.Subjects {
					if subject.ID == "" || subject.Title == "" {
						t.Fatalf("parsed subject missing ID or Title: %+v", subject)
					}
				}
				return
			}
			if len(page.Subjects) != 0 {
				t.Fatalf("FetchCategoryPage(%+v) returned %d subjects, want 0", tc.filter, len(page.Subjects))
			}
		})
	}
}
