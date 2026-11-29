package sourcemaps

import (
	"container/list"
	"sync"
)

// mapCache is an LRU of parsed source maps bounded by their approximate memory (sourceMap.size), keyed
// by the SHA-1 of the map's content. Concurrent loads of one key run once (the others wait).
type mapCache struct {
	mu       sync.Mutex
	max      int64
	used     int64
	ll       *list.List
	items    map[string]*list.Element
	inflight map[string]*load
}

type cacheEntry struct {
	key string
	sm  *sourceMap
	sz  int64
}

type load struct {
	done chan struct{}
	sm   *sourceMap
	err  error
}

func newMapCache(maxBytes int64) *mapCache {
	return &mapCache{max: maxBytes, ll: list.New(), items: map[string]*list.Element{}, inflight: map[string]*load{}}
}

// get returns the cached map or runs fn once to load it. Failed loads are not cached.
func (c *mapCache) get(key string, fn func() (*sourceMap, error)) (*sourceMap, error) {
	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		sm := el.Value.(*cacheEntry).sm
		c.mu.Unlock()
		return sm, nil
	}
	if l, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-l.done
		return l.sm, l.err
	}
	l := &load{done: make(chan struct{})}
	c.inflight[key] = l
	c.mu.Unlock()

	l.sm, l.err = fn()

	c.mu.Lock()
	delete(c.inflight, key)
	if l.err == nil && l.sm.size <= c.max {
		c.items[key] = c.ll.PushFront(&cacheEntry{key: key, sm: l.sm, sz: l.sm.size})
		c.used += l.sm.size
		c.evict()
	}
	c.mu.Unlock()
	close(l.done)
	return l.sm, l.err
}

func (c *mapCache) evict() {
	for c.used > c.max {
		el := c.ll.Back()
		if el == nil {
			return
		}
		e := el.Value.(*cacheEntry)
		c.ll.Remove(el)
		delete(c.items, e.key)
		c.used -= e.sz
	}
}

// stats returns entries and bytes held.
func (c *mapCache) stats() (int, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items), c.used
}
