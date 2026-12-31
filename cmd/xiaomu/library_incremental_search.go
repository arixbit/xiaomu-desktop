package main

import (
	"slices"
	"strings"

	"github.com/arixbit/xiaomu-desktop/internal/library"
)

// searchGroups owns append-only group storage. Published groups cap their item
// slices at the current length, and receive independent group headers.
type searchGroups struct {
	buckets [3][]searchGroup
	counts  [3]int
	indices map[string]int // position within the title's rank
}

type searchGroup struct {
	key   string
	group titleGroup
}

// appendSearchGroups maintains the stable search order while touching only the
// new replies and shifting the affected ranges. A normalized title has one
// query rank, so its group cannot move between ranks.
func (s *libraryScan) appendSearchGroups(oldLen int, query string) bool {
	delta := len(s.items) - oldLen
	s.keysBuf = slices.Grow(s.keysBuf[:0], delta)[:delta]
	s.ranksBuf = slices.Grow(s.ranksBuf[:0], delta)[:delta]
	var added [3]int
	for i, item := range s.items[oldLen:] {
		key := titleKey(item.Video.Name)
		// Unnamed titles share the legacy synthetic-key namespace with
		// arbitrary strings. Let the full grouping handle those collisions.
		if key == "" || strings.IndexByte(key, 0) >= 0 {
			return false
		}
		rank := libraryItemRankWithKey(item, key, query, nil)
		s.keysBuf[i], s.ranksBuf[i] = key, uint8(rank)
		added[rank]++
	}

	if s.incremental == nil {
		groups := &searchGroups{indices: make(map[string]int, len(s.groups))}
		for _, group := range s.groups {
			first := group.items[0]
			key := titleKey(first.Video.Name)
			if key == "" || strings.IndexByte(key, 0) >= 0 {
				return false
			}
			rank := libraryItemRankWithKey(first, key, query, nil)
			groups.indices[key] = len(groups.buckets[rank])
			groups.buckets[rank] = append(groups.buckets[rank], searchGroup{key: key, group: group})
			groups.counts[rank] += len(group.items)
		}
		s.incremental = groups
	}

	groups := s.incremental
	s.sortBuf = slices.Grow(s.sortBuf[:0], delta)[:delta]
	starts := [3]int{0, added[0], added[0] + added[1]}
	ends := starts
	var newGroupStorage []library.Item
	for i, item := range s.items[oldLen:] {
		key, rank := s.keysBuf[i], s.ranksBuf[i]
		bucket := &groups.buckets[rank]
		if j, ok := groups.indices[key]; ok {
			group := &(*bucket)[j].group
			group.items = append(group.items, item)
		} else {
			// Allocate first items of new groups in blocks to avoid an
			// allocation per result when every title is different.
			if len(newGroupStorage) == 0 {
				newGroupStorage = make([]library.Item, min(32, delta-i))
			}
			newGroupStorage[0] = item
			groups.indices[key] = len(*bucket)
			*bucket = append(*bucket, searchGroup{
				key:   key,
				group: titleGroup{name: videoTitle(item.Video), items: newGroupStorage[:1:1]},
			})
			newGroupStorage = newGroupStorage[1:]
		}
		s.sortBuf[ends[rank]] = item
		ends[rank]++
	}

	// Work backwards so shifting a bucket to make room cannot overwrite
	// any old items in the buckets yet to be moved.
	end, oldEnd := len(s.items), oldLen
	for rank := 2; rank >= 0; rank-- {
		end -= added[rank]
		copy(s.items[end:], s.sortBuf[starts[rank]:ends[rank]])
		count := groups.counts[rank]
		end -= count
		oldEnd -= count
		if end != oldEnd {
			copy(s.items[end:], s.items[oldEnd:oldEnd+count])
		}
		groups.counts[rank] += added[rank]
	}
	clear(s.sortBuf)
	s.sortBuf = s.sortBuf[:0]

	s.groups = make([]titleGroup, 0, len(groups.indices))
	for _, bucket := range groups.buckets {
		for _, entry := range bucket {
			group := entry.group
			group.items = slices.Clip(group.items)
			s.groupIndex[entry.key] = len(s.groups)
			s.groups = append(s.groups, group)
		}
	}
	s.markGroupIndexCurrent()
	return true
}
