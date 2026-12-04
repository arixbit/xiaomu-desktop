package smb

import "testing"

func TestParseNameEpisodeMarkers(t *testing.T) {
	cases := []struct {
		name    string
		title   string
		year    string
		season  int
		episode int
		series  bool
		label   string
	}{
		{"The.Show.S01E02.1080p.mkv", "The Show", "", 1, 2, true, "S01E02"},
		{"Show s1e3.mkv", "Show", "", 1, 3, true, "S01E03"},
		{"Clip.1x02.mkv", "Clip", "", 1, 2, true, "S01E02"},
		{"Movie.1920x1080.2024.mkv", "Movie", "2024", 0, 0, false, ""},
		{"剧名 第01集.mp4", "剧名", "", 1, 1, true, "第1集"},
		{"剧名.第1季第2集.mkv", "剧名", "", 1, 2, true, "S01E02"},
		{"剧名 第十二集.mp4", "剧名", "", 1, 12, true, "第12集"},
		{"Rocky 2.mkv", "Rocky 2", "", 0, 0, false, ""},
		{"1917.2019.1080p.mkv", "1917", "2019", 0, 0, false, ""},
		{"Other/Show.S01E01.mkv", "Show", "", 1, 1, true, "S01E01"},
	}
	for _, tc := range cases {
		got := ParseName(tc.name)
		if got.Title != tc.title || got.Year != tc.year || got.Season != tc.season || got.Episode != tc.episode || got.Series != tc.series || got.Label != tc.label {
			t.Fatalf("ParseName(%q) = %+v, want title %q year %q s%d e%d series %v label %q", tc.name, got, tc.title, tc.year, tc.season, tc.episode, tc.series, tc.label)
		}
	}
}

func TestGroupMergesSeriesAcrossFolders(t *testing.T) {
	works := Group([]FileRef{
		{Path: `A\Show.S01E02.mkv`, Name: "Show.S01E02.mkv"},
		{Path: `B\Show.S01E01.mkv`, Name: "Show.S01E01.mkv"},
		{Path: `C\Show.1x03.mkv`, Name: "Show.1x03.mkv"},
		{Path: `Movies\Example.2024.mkv`, Name: "Example.2024.mkv"},
		{Path: `note.txt`, Name: "note.txt"},
	})
	if len(works) != 2 {
		t.Fatalf("works = %+v, want a series and a movie", works)
	}
	if works[0].Kind != KindMovie || works[0].Title != "Example" || works[0].Path != `Movies\Example.2024.mkv` {
		t.Fatalf("first = %+v", works[0])
	}
	series := works[1]
	if series.Kind != KindSeries || series.Title != "Show" || len(series.Episodes) != 3 {
		t.Fatalf("series = %+v", series)
	}
	if series.Episodes[0].Label != "S01E01" || series.Episodes[1].Path != `A\Show.S01E02.mkv` || series.Episodes[2].Number != 3 {
		t.Fatalf("episodes = %+v", series.Episodes)
	}
}

func TestCleanPathStaysInShare(t *testing.T) {
	if got := Clean(`..\..\secret.mkv`); got != "secret.mkv" {
		t.Fatalf("Clean = %q", got)
	}
	if got := Join(`A\B`, `..\C.mkv`); got != `A\B\C.mkv` {
		t.Fatalf("Join = %q", got)
	}
	srv, ok := ParseSMBURL("smb://192.0.2.10/Movies")
	if !ok || srv.Address != "192.0.2.10" || srv.Share != "Movies" {
		t.Fatalf("parse = %+v ok %v", srv, ok)
	}
	if got := (Server{Address: "192.0.2.10", Share: "Movies"}).URL(); got != "smb://192.0.2.10/Movies" {
		t.Fatal(got)
	}
}
