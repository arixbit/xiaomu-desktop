package danmaku

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func biliDMID(params string) uint64 {
	// The eighth XML field is the exact row ID. The ninth is a weight.
	for range 7 {
		_, rest, ok := strings.Cut(params, ",")
		if !ok {
			return 0
		}
		params = rest
	}
	raw, _, _ := strings.Cut(params, ",")
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// Limit optional stats to one short budget for the whole episode. Workers
// update disjoint slices before the track is handed to the player.
func (p *directProvider) biliLikes(ctx context.Context, cid int64, comments []Comment) {
	budget := time.Second
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-100*time.Millisecond)
	}
	if budget <= 0 || len(comments) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	const batchSize = 300
	var wg sync.WaitGroup
	slots := make(chan struct{}, 2)
	for batch := range slices.Chunk(comments, batchSize) {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() == nil {
				p.biliLikeBatch(ctx, cid, batch)
			}
		})
	}
	wg.Wait()
}

func (p *directProvider) biliLikeBatch(ctx context.Context, cid int64, batch []Comment) {
	ids := make([]string, 0, len(batch))
	for _, c := range batch {
		if c.dmid != 0 {
			ids = append(ids, strconv.FormatUint(c.dmid, 10))
		}
	}
	if len(ids) == 0 {
		return
	}
	endpoint := fmt.Sprintf("%s/x/v2/dm/thumbup/stats?oid=%d&ids=%s", strings.TrimRight(p.endpoints.biliAPI, "/"), cid, strings.Join(ids, ","))
	raw, err := p.get(ctx, endpoint, map[string]string{"Referer": "https://www.bilibili.com/"})
	if err != nil {
		return
	}
	var stats struct {
		Code *int `json:"code"`
		Data map[string]struct {
			Likes flexString `json:"likes"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &stats) != nil || stats.Code == nil || *stats.Code != 0 {
		return
	}
	for i, c := range batch {
		if c.dmid != 0 {
			batch[i].Likes = parseLikes(string(stats.Data[strconv.FormatUint(c.dmid, 10)].Likes))
		}
	}
}
