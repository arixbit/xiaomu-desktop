package smb

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Video extensions match the containers the desktop player accepts for a
// local file, including MKV, AVI and TS.
var videoExts = map[string]bool{
	".mp4": true, ".mov": true, ".m4v": true, ".m3u8": true,
	".mkv": true, ".webm": true, ".flv": true, ".ts": true, ".m2ts": true,
	".avi": true, ".wmv": true, ".mpg": true, ".mpeg": true,
	".rmvb": true, ".3gp": true, ".ogv": true,
}

// IsVideo reports whether name has a container extension the player can open.
func IsVideo(name string) bool {
	return videoExts[strings.ToLower(filepath.Ext(name))]
}

// FileRef is one video the scan remembered. Only the share-relative path
// and the file name are kept.
type FileRef struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// Episode is one file inside a grouped series.
type Episode struct {
	Season int
	Number int
	Label  string
	Name   string
	Path   string
}

// Work is one movie file or one series merged across folders.
type Work struct {
	Key      string
	Title    string
	Year     string
	Kind     string // "movie" or "series"
	Path     string // movie file
	Name     string // movie file name
	Episodes []Episode
}

// Meta is the title, year and episode parsed from a file name.
type Meta struct {
	Title   string
	Year    string
	Season  int
	Episode int
	Series  bool
	Label   string
}

const (
	KindMovie  = "movie"
	KindSeries = "series"
)

var (
	reSeasonEpisode = regexp.MustCompile(`(?i)s0*(\d{1,2})[\s._-]*e0*(\d{1,3})`)
	reCrossEpisode  = regexp.MustCompile(`(?i)(\d{1,2})x0*(\d{1,3})`)
	reChineseSeason = regexp.MustCompile(`第\s*0*(\d{1,3})\s*季\s*第\s*0*(\d{1,4})\s*[集话話期]`)
	reChineseEp     = regexp.MustCompile(`第\s*0*(\d{1,4})\s*[集话話期]`)
	reChineseEpWord = regexp.MustCompile(`第\s*([一二三四五六七八九十百零〇两]+)\s*[集话話期]`)
	reYearNum       = regexp.MustCompile(`(?:19|20)[0-9]{2}`)
	reResolution    = regexp.MustCompile(`(?i)\d{3,4}x\d{3,4}`)
	// reTitleToken matches a release tag. The caller checks the characters
	// around it, so a leading year such as 1917 stays part of the title.
	reTitleToken = regexp.MustCompile(`(?i)\d{3,4}x\d{3,4}|2160p|1080p|720p|480p|4k|uhd|hdr10\+?|hdr|web-?dl|webrip|bluray|blu-ray|bdrip|remux|h\.?26[45]|x26[45]|hevc|avc|aac|(?:19|20)[0-9]{2}`)
	reBrackets   = regexp.MustCompile(`(?:\[[^\]]*\]|【[^】]*】|\([^)]*\)|（[^）]*）)`)
)

// ParseName reads a title and, when the name carries S01E01, 1x02 or 第几集,
// the season and episode. A name without those markers is a movie.
func ParseName(name string) Meta {
	base := strings.TrimSpace(filepath.Base(name))
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	meta := Meta{}
	if base == "" {
		return meta
	}
	if start, season, episode, label, ok := episodeMarker(base); ok && start >= 0 {
		title, year := cleanTitle(base[:start])
		if title == "" {
			title, year = cleanTitle(base)
		}
		if season <= 0 {
			season = 1
		}
		meta.Title, meta.Year = title, year
		meta.Season, meta.Episode = season, episode
		meta.Series, meta.Label = episode > 0, label
		if !meta.Series {
			meta.Season = 0
		}
		return meta
	}
	meta.Title, meta.Year = cleanTitle(base)
	return meta
}

type marker struct {
	start, season, episode int
	label                  string
}

func episodeMarker(name string) (start, season, episode int, label string, ok bool) {
	var hits []marker
	if loc := firstMarker(reSeasonEpisode, name, false); loc != nil {
		season, episode := atoi(name[loc[2]:loc[3]]), atoi(name[loc[4]:loc[5]])
		hits = append(hits, marker{loc[0], season, episode, formatSeasonEpisode(season, episode)})
	}
	if loc := firstMarker(reCrossEpisode, name, true); loc != nil {
		season, episode := atoi(name[loc[2]:loc[3]]), atoi(name[loc[4]:loc[5]])
		hits = append(hits, marker{loc[0], season, episode, formatSeasonEpisode(season, episode)})
	}
	if loc := reChineseSeason.FindStringSubmatchIndex(name); loc != nil {
		season, episode := atoi(name[loc[2]:loc[3]]), atoi(name[loc[4]:loc[5]])
		hits = append(hits, marker{loc[0], season, episode, formatSeasonEpisode(season, episode)})
	}
	if loc := reChineseEp.FindStringSubmatchIndex(name); loc != nil {
		episode := atoi(name[loc[2]:loc[3]])
		hits = append(hits, marker{loc[0], 1, episode, "第" + strconv.Itoa(episode) + "集"})
	}
	if loc := reChineseEpWord.FindStringSubmatchIndex(name); loc != nil {
		if episode, ok := chineseInt(name[loc[2]:loc[3]]); ok {
			hits = append(hits, marker{loc[0], 1, episode, "第" + strconv.Itoa(episode) + "集"})
		}
	}
	if len(hits) == 0 {
		return 0, 0, 0, "", false
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].start != hits[j].start {
			return hits[i].start < hits[j].start
		}
		return hits[i].season > hits[j].season
	})
	hit := hits[0]
	if hit.episode <= 0 {
		return 0, 0, 0, "", false
	}
	return hit.start, hit.season, hit.episode, hit.label, true
}

func firstMarker(re *regexp.Regexp, name string, digits bool) []int {
	for _, loc := range re.FindAllStringSubmatchIndex(name, -1) {
		if !boundaryBefore(name, loc[0], digits) {
			continue
		}
		if digits && !boundaryAfter(name, loc[1]) {
			continue
		}
		return loc
	}
	return nil
}

func boundaryBefore(s string, i int, digit bool) bool {
	if i <= 0 {
		return true
	}
	r := rune(s[i-1])
	if r >= 0x80 {
		return true
	}
	if digit {
		return !unicode.IsDigit(r)
	}
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func boundaryAfter(s string, i int) bool {
	if i >= len(s) {
		return true
	}
	r := rune(s[i])
	if r >= 0x80 {
		return true
	}
	return !unicode.IsDigit(r)
}

func formatSeasonEpisode(season, episode int) string {
	if season <= 0 {
		season = 1
	}
	return "S" + pad2(season) + "E" + pad2(episode)
}

func pad2(n int) string {
	if n < 0 {
		n = 0
	}
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func yearsIn(raw string) []string {
	raw = reResolution.ReplaceAllString(raw, " ")
	var years []string
	for _, loc := range reYearNum.FindAllStringIndex(raw, -1) {
		if loc[0] > 0 {
			prev, _ := utf8.DecodeLastRuneInString(raw[:loc[0]])
			if unicode.IsDigit(prev) {
				continue
			}
		}
		if loc[1] < len(raw) {
			next, _ := utf8.DecodeRuneInString(raw[loc[1]:])
			if unicode.IsDigit(next) {
				continue
			}
		}
		years = append(years, raw[loc[0]:loc[1]])
	}
	return years
}

func titleCut(raw string) int {
	for _, loc := range reTitleToken.FindAllStringIndex(raw, -1) {
		if loc[0] == 0 {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(raw[:loc[0]])
		if !isTitleSep(prev) {
			continue
		}
		if loc[1] < len(raw) {
			next, _ := utf8.DecodeRuneInString(raw[loc[1]:])
			if !isTitleSep(next) {
				continue
			}
		}
		return loc[0]
	}
	return len(raw)
}

func isTitleSep(r rune) bool {
	switch r {
	case ' ', '.', '_', '-', '[', ']', '(', ')', '【', '】', '（', '）':
		return true
	default:
		return false
	}
}

func cleanTitle(raw string) (title, year string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	years := yearsIn(raw)
	title = raw[:titleCut(raw)]
	title = strings.NewReplacer(".", " ", "_", " ").Replace(title)
	title = reBrackets.ReplaceAllString(title, " ")
	title = strings.Trim(title, " -–—._")
	title = strings.Join(strings.Fields(title), " ")
	for _, match := range years {
		if match != title {
			year = match
		}
	}
	if title == "" {
		title = strings.Join(strings.Fields(strings.NewReplacer(".", " ", "_", " ").Replace(raw)), " ")
	}
	return title, year
}

var cnDigit = map[rune]int{
	'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
	'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
}

func chineseInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	seen := false
	for _, r := range s {
		switch r {
		case '十':
			if !seen {
				n = 1
			}
			n *= 10
			seen = true
		case '百':
			if !seen {
				n = 1
			}
			n *= 100
			seen = true
		case '零', '〇':
			seen = true
		default:
			d, ok := cnDigit[r]
			if !ok || d == 0 {
				return 0, false
			}
			n += d
			seen = true
		}
	}
	if !seen || n <= 0 {
		return 0, false
	}
	return n, true
}

// Group builds a mixed list of movies and series. Episode markers group a
// series even when the files live in different folders. Everything else is
// its own movie.
func Group(files []FileRef) []Work {
	series := map[string]*Work{}
	var order []string
	var movies []Work
	for _, file := range files {
		name := file.Name
		if name == "" {
			name = Base(file.Path)
		}
		if !IsVideo(name) {
			continue
		}
		meta := ParseName(name)
		title := meta.Title
		if title == "" {
			title = name
		}
		if !meta.Series {
			movies = append(movies, Work{
				Key:   "movie:" + file.Path,
				Title: title,
				Year:  meta.Year,
				Kind:  KindMovie,
				Path:  file.Path,
				Name:  name,
			})
			continue
		}
		key := strings.ToLower(title)
		work := series[key]
		if work == nil {
			work = &Work{Key: "series:" + key, Title: title, Year: meta.Year, Kind: KindSeries}
			series[key] = work
			order = append(order, key)
		} else if work.Year == "" {
			work.Year = meta.Year
		}
		work.Episodes = append(work.Episodes, Episode{
			Season: meta.Season,
			Number: meta.Episode,
			Label:  meta.Label,
			Name:   name,
			Path:   file.Path,
		})
	}
	works := make([]Work, 0, len(order)+len(movies))
	for _, key := range order {
		work := series[key]
		sort.SliceStable(work.Episodes, func(i, j int) bool {
			a, b := work.Episodes[i], work.Episodes[j]
			if a.Season != b.Season {
				return a.Season < b.Season
			}
			if a.Number != b.Number {
				return a.Number < b.Number
			}
			return a.Path < b.Path
		})
		works = append(works, *work)
	}
	works = append(works, movies...)
	sort.SliceStable(works, func(i, j int) bool {
		return strings.ToLower(works[i].Title) < strings.ToLower(works[j].Title)
	})
	return works
}
