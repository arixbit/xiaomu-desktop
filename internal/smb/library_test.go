package smb

import (
	"fmt"
	"testing"
)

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

func TestParseNameStandaloneEpisodeTokens(t *testing.T) {
	for _, tc := range []struct {
		name            string
		season, episode int
	}{
		{"Sample.2024.E01.WEB-DL.2160P.H265.AAC.fixture.mkv", 1, 1},
		{"Sample.ep13.mkv", 1, 13},
		{"Sample.E01.S02E04.mkv", 2, 4},
		{"Sample.E01.2x04.mkv", 2, 4},
		{"Sample.E01.第三集.mkv", 1, 3},
		{"Sample.PRE01.mkv", 0, 0},
		{"Sample.E01extra.mkv", 0, 0},
		{"Sample.E01080.mkv", 0, 0},
		{"Sample.E000.mkv", 0, 0},
		{"代号E01任务.mkv", 0, 0},
		{"Sample.1920x1080.2160P.HEVC.H265.AAC.mkv", 0, 0},
	} {
		got := ParseName(tc.name)
		if got.Season != tc.season || got.Episode != tc.episode || got.Series != (tc.episode > 0) {
			t.Fatalf("ParseName(%q) = %+v, want season %d, episode %d", tc.name, got, tc.season, tc.episode)
		}
	}
}

func TestGroupStandaloneEpisodeTokensInNestedSeries(t *testing.T) {
	type seriesFixture struct {
		folder, title, year string
	}
	fixtures := map[string]seriesFixture{
		"林中旅客 Forest Visitor": {folder: `合成动画\收藏\林中旅客 4K(2160p)`, title: "林中旅客.Forest.Visitor", year: "2024"},
		"灯塔邮差 Beacon Courier": {folder: `合成动画\收藏\灯塔邮差 4K(2160p)`, title: "灯塔邮差.Beacon.Courier", year: "2025"},
	}
	var files []FileRef
	for _, example := range fixtures {
		for episode := 13; episode >= 1; episode-- {
			name := fmt.Sprintf("%s.%s.E%02d.WEB-DL.2160P.H265.AAC.fixture.mkv", example.title, example.year, episode)
			files = append(files, FileRef{Path: Join(example.folder, name), Name: name})
		}
	}
	works := Group(files)
	if len(works) != len(fixtures) {
		t.Fatalf("grouped works = %d, want %d series", len(works), len(fixtures))
	}
	for _, work := range works {
		fixture, ok := fixtures[work.Title]
		if !ok || work.Kind != KindSeries || work.Year != fixture.year || len(work.Episodes) != 13 {
			t.Fatalf("series = %+v", work)
		}
		for i, ep := range work.Episodes {
			wantName := fmt.Sprintf("%s.%s.E%02d.WEB-DL.2160P.H265.AAC.fixture.mkv", fixture.title, fixture.year, i+1)
			if ep.Season != 1 || ep.Number != i+1 || ep.Label != formatSeasonEpisode(1, i+1) || ep.Path != Join(fixture.folder, wantName) {
				t.Fatalf("episode %d = %+v, want %s", i+1, ep, wantName)
			}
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
	if series.Key != "series:show" || series.Kind != KindSeries || series.Title != "Show" || len(series.Episodes) != 3 {
		t.Fatalf("series = %+v", series)
	}
	if series.Episodes[0].Label != "S01E01" || series.Episodes[1].Path != `A\Show.S01E02.mkv` || series.Episodes[2].Number != 3 {
		t.Fatalf("episodes = %+v", series.Episodes)
	}
}

func TestGroupSameNameSeriesWithDifferentYears(t *testing.T) {
	t.Parallel()

	files := []FileRef{
		{Path: `Archive\River.Log.2019.E01.mkv`},
		{Path: `Extra\River.Log.S01E01.mkv`},
		{Path: `Recent\river.Log.2024.E02.mkv`},
		{Path: `Archive\River.Log.2024.E01.mkv`},
		{Path: `Extra\River.Log.S01E02.mkv`},
		{Path: `Recent\River.Log.2019.S01E02.mkv`},
	}
	works := Group(files)
	if len(works) != 3 {
		t.Fatalf("Group(%v) = %v, want three separate series including the undated episodes", files, works)
	}
	byYear := make(map[string]Work, len(works))
	for _, work := range works {
		byYear[work.Year] = work
	}
	for _, tc := range []struct {
		year, key   string
		first, next string
	}{
		{"2019", "series-year:2019:river log", files[0].Path, files[5].Path},
		{"2024", "series-year:2024:river log", files[3].Path, files[2].Path},
		{"", "series-year:unknown:river log", files[1].Path, files[4].Path},
	} {
		work := byYear[tc.year]
		if work.Key != tc.key || work.Kind != KindSeries || len(work.Episodes) != 2 ||
			work.Episodes[0].Path != tc.first || work.Episodes[1].Path != tc.next {
			t.Errorf("Group(%v) edition %q = %+v, want key %q and paths %q then %q", files, tc.year, work, tc.key, tc.first, tc.next)
		}
	}
}

func TestGroupSingleKnownYearRetainsSeriesIdentity(t *testing.T) {
	t.Parallel()

	files := []FileRef{
		{Path: `Archive\River.Log.S01E01.mkv`},
		{Path: `Recent\River.Log.2024.E02.mkv`},
		{Path: `Extra\river.Log.2024.E03.mkv`},
	}
	works := Group(files)
	if len(works) != 1 || works[0].Key != "series:river log" || works[0].Year != "2024" || len(works[0].Episodes) != len(files) {
		t.Fatalf("Group(%v) = %v, want one 2024 series with the existing key and all episodes", files, works)
	}
}

func TestGroupNumberedEpisodesInOneFolder(t *testing.T) {
	files := make([]FileRef, 0, 50)
	for episode := 50; episode >= 1; episode-- {
		name := fmt.Sprintf("%02d.mkv", episode)
		files = append(files, FileRef{Path: Join(`Shows\示例剧集`, name)})
	}
	works := Group(files)
	if len(works) != 1 || works[0].Title != "示例剧集" || works[0].Kind != KindSeries || len(works[0].Episodes) != 50 {
		t.Fatalf("grouped works = %d, want one series with 50 episodes", len(works))
	}
	for i, ep := range works[0].Episodes {
		name := fmt.Sprintf("%02d.mkv", i+1)
		if ep.Number != i+1 || ep.Name != name || ep.Path != Join(`Shows\示例剧集`, name) {
			t.Fatalf("episode %d = %+v", i+1, ep)
		}
	}
}

func TestGroupTitleAndNumberMatchParentFolder(t *testing.T) {
	const folder = `Shows\山谷旅记`
	files := make([]FileRef, 0, 73)
	for episode := 73; episode >= 1; episode-- {
		name := fmt.Sprintf("山谷旅记 %02d.mp4", episode)
		if episode%16 == 2 {
			name = fmt.Sprintf("山谷旅记 %02d..mp4", episode)
		}
		files = append(files, FileRef{Path: Join(folder, name), Name: name})
	}
	works := Group(files)
	if len(works) != 1 || works[0].Title != "山谷旅记" || works[0].Kind != KindSeries || len(works[0].Episodes) != 73 {
		t.Fatalf("grouped works = %d, want one series with 73 episodes", len(works))
	}
	for i, episode := range works[0].Episodes {
		want := files[len(files)-1-i]
		if episode.Number != i+1 || episode.Path != want.Path || episode.Name != want.Name {
			t.Fatalf("episode %d = %+v, want %v", i+1, episode, want)
		}
	}
}

func TestGroupMixedNumberPositionsInOneFolder(t *testing.T) {
	const title = "9信标8"
	names := []string{
		"9信标898.mkv", "999信标8.mkv",
		"9信标8 100.mkv", "101 9信标8.mkv",
		"9信标8.102.mkv", "103.9信标8.mkv",
		"9信标8_104.mkv", "105_9信标8.mkv",
		"9信标8-106.mkv", "107-9信标8..mkv",
	}
	var files []FileRef
	for i := len(names) - 1; i >= 0; i-- {
		files = append(files, FileRef{Path: Join(title, names[i])})
	}
	works := Group(files)
	if len(works) != 1 || works[0].Title != title || works[0].Kind != KindSeries || len(works[0].Episodes) != len(names) {
		t.Fatalf("works = %+v, want one series with %d episodes", works, len(names))
	}
	for i, ep := range works[0].Episodes {
		if ep.Number != 98+i || ep.Path != Join(title, names[i]) {
			t.Fatalf("episode %d = %+v, want %s", 98+i, ep, names[i])
		}
	}
}

func TestGroupDistinctEpisodeTitlesInOneFolder(t *testing.T) {
	const title = "示例纪行"
	files := make([]FileRef, 0, 74)
	for episode := 74; episode >= 1; episode-- {
		separator := "."
		if episode == 7 {
			separator = ". "
		}
		name := fmt.Sprintf("%02d%s独立篇章%03d.mp4", episode, separator, episode)
		files = append(files, FileRef{Path: Join(title, name), Name: name})
	}
	works := Group(files)
	if len(works) != 1 || works[0].Title != title || works[0].Kind != KindSeries || len(works[0].Episodes) != len(files) {
		t.Fatalf("grouped works = %d, want one series with 74 episodes", len(works))
	}
	for i, episode := range works[0].Episodes {
		want := files[len(files)-1-i]
		if episode.Number != i+1 || episode.Path != want.Path || episode.Name != want.Name {
			t.Fatalf("episode %d = %+v, want %v", i+1, episode, want)
		}
	}
}

func TestGroupDistinctEpisodeTitlesWithTrailingNumbers(t *testing.T) {
	works := Group([]FileRef{
		{Path: `Example\结语_03.mp4`},
		{Path: `Example\序言 - 01.mp4`},
		{Path: `Example\始末.02.mp4`},
	})
	if len(works) != 1 || works[0].Title != "Example" || works[0].Kind != KindSeries || len(works[0].Episodes) != 3 {
		t.Fatalf("works = %+v, want one series with three episodes", works)
	}
	for i, episode := range works[0].Episodes {
		if episode.Number != i+1 {
			t.Fatalf("episode %d = %+v", i+1, episode)
		}
	}
}

func TestGroupTwoDistinctEpisodeTitlesWithMixedNumberSides(t *testing.T) {
	works := Group([]FileRef{
		{Path: `Example\01.序言.mp4`},
		{Path: `Example\结语 - 02.mp4`},
	})
	if len(works) != 1 || works[0].Kind != KindSeries || len(works[0].Episodes) != 2 ||
		works[0].Episodes[0].Number != 1 || works[0].Episodes[1].Number != 2 {
		t.Fatalf("works = %+v, want one series with two episodes", works)
	}
}

func TestGroupIndependentTitleWithMatchingTitleEpisode(t *testing.T) {
	works := Group([]FileRef{
		{Path: `Example\Example 01.mp4`},
		{Path: `Example\02.结语.mp4`},
	})
	if len(works) != 1 || works[0].Kind != KindSeries || len(works[0].Episodes) != 2 ||
		works[0].Episodes[0].Number != 1 || works[0].Episodes[1].Number != 2 {
		t.Fatalf("works = %+v, want one series with two episodes", works)
	}
}

func TestGroupNumberedFoldersDoNotMergeByName(t *testing.T) {
	works := Group([]FileRef{
		{Path: `A\Show\第02集.mp4`},
		{Path: `A\Show\第01集.mp4`},
		{Path: `B\Show\e01.mkv`},
		{Path: `B\Show\EP02.mkv`},
	})
	if len(works) != 2 || works[0].Key == works[1].Key {
		t.Fatalf("works = %+v, want two distinct series", works)
	}
	for i, first := range []string{`A\Show\第01集.mp4`, `B\Show\e01.mkv`} {
		work := works[i]
		if work.Title != "Show" || work.Kind != KindSeries || len(work.Episodes) != 2 || work.Episodes[0].Path != first {
			t.Fatalf("series %d = %+v", i, work)
		}
	}
}

func TestGroupLeavesAmbiguousNumberedFilesStandalone(t *testing.T) {
	cases := []struct {
		name  string
		dir   string
		files []string
	}{
		{name: "share root", files: []string{"01.mkv", "02.mkv"}},
		{name: "single numbered movie", dir: "Single", files: []string{"01.mkv"}},
		{name: "lone untitled episode marker", dir: "Single", files: []string{"S02E08.mkv"}},
		{name: "missing episode", dir: "Gaps", files: []string{"01.mkv", "03.mkv"}},
		{name: "duplicate episode", dir: "Duplicates", files: []string{"01.mkv", "1.mp4", "02.mkv"}},
		{name: "mixed content", dir: "Mixed", files: []string{"01.mkv", "02.mkv", "Standalone.mkv"}},
		{name: "mixed seasons", dir: "Seasons", files: []string{"S01E01.mkv", "S02E02.mkv"}},
		{name: "movie titles that are years", dir: "Movies", files: []string{"1917.mkv", "1918.mkv"}},
		{name: "title does not match parent", dir: "Film Collection", files: []string{"Saga 01.mkv", "Saga 02.mkv", "Saga 03.mkv"}},
		{name: "unpadded film sequels", dir: "Saga", files: []string{"Saga 1.mkv", "Saga 2.mkv", "Saga 3.mkv"}},
		{name: "title and release year", dir: "Saga", files: []string{"Saga 2023.mkv", "Saga 2024.mkv"}},
		{name: "title and resolution", dir: "Saga", files: []string{"Saga 720p.mkv", "Saga 1080p.mkv"}},
		{name: "joined title does not match parent", dir: "Saga", files: []string{"Other01.mkv", "Other02.mkv"}},
		{name: "joined title and release year", dir: "Saga", files: []string{"Saga2023.mkv", "2024Saga.mkv"}},
		{name: "joined title and resolution", dir: "Saga", files: []string{"Saga720p.mkv", "1080pSaga.mkv"}},
		{name: "year names in a numeric folder", dir: "19", files: []string{"1917.mkv", "1918.mkv"}},
		{name: "resolution names", dir: "1920x1", files: []string{"1920x1080.mkv", "1920x1081.mkv"}},
		{name: "ambiguous leading number", dir: "121", files: []string{"12121.mkv", "13121.mkv"}},
		{name: "ambiguous trailing number", dir: "121", files: []string{"12121.mkv", "12122.mkv"}},
		{name: "numbered titles at share root", files: []string{"Saga 01.mkv", "Saga 02.mkv"}},
		{name: "different episode titles at share root", files: []string{"01.First.mkv", "02.Second.mkv", "03.Third.mkv"}},
		{name: "same leading-numbered title", dir: "Films", files: []string{"01.Saga.mkv", "02.Saga.mkv", "03.Saga.mkv"}},
		{name: "numbered titles with unrelated film", dir: "Films", files: []string{"01.First.mkv", "02.Second.mkv", "03.Third.mkv", "Movie.mkv"}},
		{name: "possible numbers at both edges", dir: "Films", files: []string{"01.First.09.mkv", "02.Second.mkv", "03.Third.mkv"}},
		{name: "resolution-only episode titles", dir: "Films", files: []string{"01.480p.mkv", "02.720p.mkv", "03.1080p.mkv"}},
		{name: "year-only episode titles", dir: "Films", files: []string{"01.2021.mkv", "02.2022.mkv", "03.2023.mkv"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var files []FileRef
			for _, name := range tc.files {
				files = append(files, FileRef{Path: Join(tc.dir, name)})
			}
			works := Group(files)
			if len(works) != len(files) {
				t.Fatalf("works = %+v, want %d standalone files", works, len(files))
			}
			for _, work := range works {
				if work.Kind != KindMovie {
					t.Fatalf("ambiguous work = %+v, want standalone movie", work)
				}
			}
		})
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
