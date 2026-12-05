package smb

import "testing"

func TestSearchWorks(t *testing.T) {
	works := Group([]FileRef{
		{Path: Join("云海纪行", "01.山城篇.MP4")},
		{Path: Join("云海纪行", "02.古镇篇.MP4")},
		{Path: Join("电影", "远山.2023.1080p.mkv")},
	})
	for _, tt := range []struct {
		query string
		kind  string
		title string
	}{
		{query: " 云海纪行 ", kind: KindSeries, title: "云海纪行"},
		{query: "古镇篇", kind: KindSeries, title: "云海纪行"},
		{query: "篇.mp4", kind: KindSeries, title: "云海纪行"},
		{query: "远山", kind: KindMovie, title: "远山"},
		{query: "1080P", kind: KindMovie, title: "远山"},
		{query: "不存在"},
		{query: "  "},
	} {
		t.Run(tt.query, func(t *testing.T) {
			got := SearchWorks(works, tt.query)
			if tt.kind == "" {
				if len(got) != 0 {
					t.Fatalf("got %d works, want none", len(got))
				}
				return
			}
			if len(got) != 1 || got[0].Kind != tt.kind || got[0].Title != tt.title {
				t.Fatalf("got %+v, want one %s titled %q", got, tt.kind, tt.title)
			}
			if tt.kind == KindSeries && (len(got[0].Episodes) != 2 || got[0].Episodes[0].Number != 1 || got[0].Episodes[1].Number != 2) {
				t.Fatalf("episodes = %+v, want the full series in episode order", got[0].Episodes)
			}
		})
	}
}
