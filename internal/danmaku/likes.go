package danmaku

import (
	"encoding/json"
	"strconv"
	"strings"
)

// displayText formats a filtered comment without changing its merge key.
func (c Comment) displayText() string {
	if c.Likes <= 0 {
		return c.Text
	}
	return c.Text + " ♡ " + strconv.Itoa(c.Likes)
}

func parseLikes(raw string) int {
	n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, strconv.IntSize-1)
	if err != nil {
		return 0
	}
	return int(n)
}

// A malformed optional extension must not invalidate the entire window.
func youkuLikes(raw json.RawMessage) int {
	var ext struct {
		VoteUp flexString `json:"voteUp"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &ext) != nil {
		return 0
	}
	return parseLikes(string(ext.VoteUp))
}
