package library

import (
	"container/heap"
	"time"
)

// scanQueue owns pending work on the Scan goroutine. Each site class has
// a heap of the best pending site from each document, and each document
// has a static heap of its sites in that class. A dispatch only changes
// the selected document's two heads, even when it owns many queued sites.
type scanQueue struct {
	docs   []task
	groups map[string]*scanSiteGroup
	heads  [2]scanHeadHeap // indexes are taskPriority's light and script classes
	order  int
}

type scanSiteGroup struct {
	served int
	heads  [2]scanGroupHead
}

type scanGroupHead struct {
	group *scanSiteGroup
	sites scanSiteHeap
	index int
}

type scanSite struct {
	target    Target
	entryKey  string
	preferred bool
	latency   time.Duration
	order     int
}

func earlierScanSite(a, b *scanSite, aServed, bServed int) bool {
	if a.preferred != b.preferred {
		return a.preferred
	}
	if a.latency != b.latency {
		return a.latency < b.latency
	}
	if aServed != bServed {
		return aServed < bServed
	}
	return a.order < b.order
}

func (q *scanQueue) addSite(target Target, entryKey string, options Options) {
	url := target.Entry.Config.URL
	group := q.groups[url]
	if group == nil {
		if q.groups == nil {
			q.groups = make(map[string]*scanSiteGroup)
		}
		group = &scanSiteGroup{}
		q.groups[url] = group
	}
	latency := options.Latency[entryKey]
	if latency <= 0 {
		latency = unknownLatencyThreshold
	}
	site := &scanSite{target: target, entryKey: entryKey, preferred: options.PreferredKeys[entryKey], latency: latency, order: q.order}
	q.order++
	class := taskPriority(task{target: &site.target})
	head := &group.heads[class]
	wasEmpty := len(head.sites) == 0
	heap.Push(&head.sites, site)
	if wasEmpty {
		head.group = group
		heap.Push(&q.heads[class], head)
	} else if head.sites[0] == site {
		heap.Fix(&q.heads[class], head.index)
	}
}

func (q *scanQueue) empty() bool {
	return len(q.docs) == 0 && len(q.heads[0]) == 0 && len(q.heads[1]) == 0
}

func (q *scanQueue) next(runningDocs, docLimit int, allowScript bool) (task, bool) {
	var site *scanSite
	if len(q.heads[0]) > 0 {
		site = q.heads[0][0].sites[0]
	}
	if allowScript && len(q.heads[1]) > 0 {
		script := q.heads[1][0].sites[0]
		// Preferred wins across classes, then light work comes before scripts.
		if site == nil || script.preferred && !site.preferred {
			site = script
		}
	}
	if len(q.docs) > 0 && (site == nil || runningDocs < docLimit) {
		return q.docs[0], true
	}
	if site == nil {
		return task{}, false
	}
	return task{target: &site.target, entryKey: site.entryKey}, true
}

// dispatched removes the selected task only after the worker accepts it.
func (q *scanQueue) dispatched(work task) {
	if work.target == nil {
		q.docs[0] = task{}
		q.docs = q.docs[1:]
		return
	}
	class := taskPriority(work)
	heads := &q.heads[class]
	head := (*heads)[0]
	heap.Pop(&head.sites)
	head.group.served++
	if len(head.sites) == 0 {
		heap.Pop(heads)
		head.sites = nil
	} else {
		heap.Fix(heads, 0)
	}
	other := &head.group.heads[1-class]
	if len(other.sites) > 0 {
		heap.Fix(&q.heads[1-class], other.index)
	}
}

type scanSiteHeap []*scanSite

func (h scanSiteHeap) Len() int           { return len(h) }
func (h scanSiteHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h scanSiteHeap) Less(i, j int) bool { return earlierScanSite(h[i], h[j], 0, 0) }
func (h *scanSiteHeap) Push(x any)        { *h = append(*h, x.(*scanSite)) }

func (h *scanSiteHeap) Pop() any {
	last := len(*h) - 1
	site := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return site
}

type scanHeadHeap []*scanGroupHead

func (h scanHeadHeap) Len() int { return len(h) }

func (h scanHeadHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	return earlierScanSite(a.sites[0], b.sites[0], a.group.served, b.group.served)
}

func (h scanHeadHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *scanHeadHeap) Push(x any) {
	head := x.(*scanGroupHead)
	head.index = len(*h)
	*h = append(*h, head)
}

func (h *scanHeadHeap) Pop() any {
	last := len(*h) - 1
	head := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return head
}
