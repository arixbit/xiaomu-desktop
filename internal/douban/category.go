package douban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-desktop/internal/httpx"
)

const (
	CategoryPageSize = 20
	categoryEndpoint = "https://movie.douban.com/j/new_search_subjects"
	categoryReferer  = "https://movie.douban.com/"
	categoryRange    = "0,10"
)

// CategoryFilter is the set of filters accepted by Douban's selection page.
// Tags identifies the broad content type, while the remaining fields are
// optional second-level filters.
type CategoryFilter struct {
	Tags      string `json:"tags"`
	Genres    string `json:"genres,omitempty"`
	Countries string `json:"countries,omitempty"`
	YearRange string `json:"year_range,omitempty"`
	Sort      string `json:"sort"`
}

func (f CategoryFilter) normalized() CategoryFilter {
	f.Tags = strings.TrimSpace(f.Tags)
	f.Genres = strings.TrimSpace(f.Genres)
	f.Countries = strings.TrimSpace(f.Countries)
	f.YearRange = strings.TrimSpace(f.YearRange)
	f.Sort = strings.TrimSpace(f.Sort)
	if f.Sort == "" {
		f.Sort = "U"
	}
	return f
}

func (f CategoryFilter) key() string {
	f = f.normalized()
	b, _ := json.Marshal(f)
	return string(b)
}

// Equal reports whether two filters address the same category result.
func (f CategoryFilter) Equal(other CategoryFilter) bool {
	return f.key() == other.key()
}

// CategoryPage is one response from the selection endpoint.
type CategoryPage struct {
	Filter   CategoryFilter
	Start    int
	Next     int
	Subjects []Subject
	HasMore  bool
	Updated  time.Time
}

// CategoryFeed is the locally cached, incrementally loaded result for one
// exact filter combination.
type CategoryFeed struct {
	Filter     CategoryFilter `json:"filter"`
	Updated    time.Time      `json:"updated"`
	Next       int            `json:"next"`
	HasMore    bool           `json:"has_more"`
	NoNewItems bool           `json:"no_new_items,omitempty"`
	Subjects   []Subject      `json:"subjects"`
}

// Fresh reports whether a category result can be reused without a request.
func (f CategoryFeed) Fresh(now time.Time) bool {
	age := now.Sub(f.Updated)
	return len(f.Subjects) > 0 && age >= 0 && age < cacheAge
}

// MergeCategoryPage appends a category page while preserving the first-page
// refresh timestamp and de-duplicating subjects by Douban ID.
func MergeCategoryPage(base CategoryFeed, page CategoryPage) CategoryFeed {
	page.Filter = page.Filter.normalized()
	if base.Filter.key() != page.Filter.key() {
		base = CategoryFeed{Filter: page.Filter}
	}
	if base.Updated.IsZero() {
		base.Updated = page.Updated
	}
	combined := make([]Subject, 0, len(base.Subjects)+len(page.Subjects))
	combined = append(combined, base.Subjects...)
	combined = append(combined, page.Subjects...)
	subjects := cleanSubjects(combined)
	noNewItems := len(subjects) == len(base.Subjects)
	repeated := base.NoNewItems && noNewItems
	advanced := page.Next > base.Next && !repeated
	base.NoNewItems = noNewItems
	base.Subjects = subjects
	base.Next = page.Next
	base.HasMore = page.HasMore && advanced && len(subjects) < maxSubjects
	return base
}

// FetchCategoryPage requests one page from Douban's "选影视" endpoint.
func (c *Client) FetchCategoryPage(ctx context.Context, filter CategoryFilter, start int) (CategoryPage, error) {
	filter = filter.normalized()
	if filter.Tags == "" {
		return CategoryPage{}, fmt.Errorf("豆瓣分类缺少内容类型")
	}
	if start < 0 {
		start = 0
	}
	reqURL, err := categoryRequestURL(filter, start)
	if err != nil {
		return CategoryPage{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return CategoryPage{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", categoryReferer)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return CategoryPage{}, fmt.Errorf("连接豆瓣分类失败：%w", err)
	}
	defer httpx.DrainAndClose(res.Body)
	if res.StatusCode != http.StatusOK {
		return CategoryPage{}, fmt.Errorf("豆瓣分类暂时不可用（HTTP %d）", res.StatusCode)
	}
	body, exceeded, err := httpx.ReadLimit(res.Body, res.ContentLength, maxBytes)
	if err != nil {
		return CategoryPage{}, fmt.Errorf("读取豆瓣分类：%w", err)
	}
	if exceeded {
		return CategoryPage{}, fmt.Errorf("豆瓣分类响应过大")
	}
	if strings.HasPrefix(strings.TrimSpace(string(body)), "<") || strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "html") {
		return CategoryPage{}, fmt.Errorf("豆瓣返回了网页验证，稍后可重试")
	}
	var response categoryResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return CategoryPage{}, fmt.Errorf("无法读取豆瓣分类：%w", err)
	}
	items := response.Data
	if len(items) == 0 && len(response.Subjects) > 0 {
		items = response.Subjects
	}
	if hasCategoryAPIError(response.R) || hasCategoryAPIError(response.Code) || hasCategoryAPIError(response.Error) || strings.TrimSpace(response.Msg) != "" {
		return CategoryPage{}, fmt.Errorf("豆瓣分类请求受限，稍后可重试")
	}
	rawCount := len(items)
	if rawCount == 0 {
		return CategoryPage{Filter: filter, Start: start, Next: start, Updated: time.Now()}, nil
	}
	subjects := parseCategoryItems(items)
	if len(subjects) == 0 {
		// A valid response can contain no usable item when Douban omits the
		// subject ID or title. Treat that as an empty category so the UI can
		// omit the unusable entries without showing a network error.
		return CategoryPage{Filter: filter, Start: start, Next: start, Updated: time.Now()}, nil
	}
	return CategoryPage{
		Filter:   filter,
		Start:    start,
		Next:     start + rawCount,
		Subjects: subjects,
		HasMore:  rawCount >= CategoryPageSize,
		Updated:  time.Now(),
	}, nil
}

// CachedCategory returns the last valid result for an exact filter set.
func (c *Client) CachedCategory(filter CategoryFilter) CategoryFeed {
	filter = filter.normalized()
	if c.CacheDir == "" || filter.Tags == "" {
		return CategoryFeed{}
	}
	f, err := os.Open(c.categoryCachePath(filter))
	if err != nil {
		return CategoryFeed{}
	}
	defer f.Close()
	var feed CategoryFeed
	if json.NewDecoder(io.LimitReader(f, maxBytes)).Decode(&feed) != nil || feed.Filter.key() != filter.key() || feed.Updated.IsZero() {
		return CategoryFeed{}
	}
	feed.Filter = filter
	feed.Subjects = cleanSubjects(feed.Subjects)
	if len(feed.Subjects) == 0 {
		return CategoryFeed{}
	}
	return feed
}

// SaveCategory atomically persists a successful category result.
func (c *Client) SaveCategory(feed CategoryFeed) error {
	feed.Filter = feed.Filter.normalized()
	feed.Subjects = cleanSubjects(feed.Subjects)
	if c.CacheDir == "" {
		return nil
	}
	if feed.Filter.Tags == "" || feed.Updated.IsZero() || len(feed.Subjects) == 0 {
		return fmt.Errorf("不能缓存空的豆瓣分类")
	}
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	current := c.CachedCategory(feed.Filter)
	if current.Updated.After(feed.Updated) || (current.Updated.Equal(feed.Updated) && current.Next > feed.Next) {
		return nil
	}
	if err := os.MkdirAll(c.CacheDir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(c.CacheDir, ".douban-category-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(feed); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), c.categoryCachePath(feed.Filter))
}

func categoryRequestURL(filter CategoryFilter, start int) (string, error) {
	u, err := url.Parse(categoryEndpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("sort", filter.Sort)
	q.Set("range", categoryRange)
	q.Set("tags", filter.Tags)
	q.Set("start", strconv.Itoa(start))
	if filter.Genres != "" {
		q.Set("genres", filter.Genres)
	}
	if filter.Countries != "" {
		q.Set("countries", filter.Countries)
	}
	if filter.YearRange != "" {
		q.Set("year_range", filter.YearRange)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) categoryCachePath(filter CategoryFilter) string {
	sum := sha256.Sum256([]byte(filter.key()))
	return filepath.Join(c.CacheDir, "douban-category-"+hex.EncodeToString(sum[:])+".json")
}

type categoryResponse struct {
	Data     []categoryItem  `json:"data"`
	Subjects []categoryItem  `json:"subjects"`
	R        json.RawMessage `json:"r"`
	Code     json.RawMessage `json:"code"`
	Error    json.RawMessage `json:"error"`
	Msg      string          `json:"msg"`
}

func hasCategoryAPIError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "false" || s == `""` || s == `"0"` {
		return false
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return n != 0
	}
	return true
}

type categoryItem struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Cover        string `json:"cover"`
	Rate         string `json:"rate"`
	EpisodesInfo string `json:"episodes_info"`
}

func parseCategoryItems(items []categoryItem) []Subject {
	parsed := make([]Subject, 0, len(items))
	for _, item := range items {
		parsed = append(parsed, Subject{
			ID:       item.ID,
			Title:    item.Title,
			Cover:    item.Cover,
			Rating:   item.Rate,
			Episodes: item.EpisodesInfo,
		})
	}
	return cleanSubjects(parsed)
}
