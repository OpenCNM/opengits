package mcp

import (
	"container/list"
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// detachedCacheCtx decouples shared singleflight cache loads from caller #1's cancellation
// so one client disconnect cannot abort coalesced waiters or poison cache results.
func detachedCacheCtx(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// joinCacheKey builds a cache key from free-form parts. Joining with a separator is not injective:
// a part that itself contains the separator aliases another tuple of parts, which let a
// caller-supplied edition collide with another user's per-user entry.
func joinCacheKey(parts ...string) string {
	var sb strings.Builder
	for _, p := range parts {
		sb.WriteString(strconv.Itoa(len(p)))
		sb.WriteByte(':')
		sb.WriteString(p)
	}
	return sb.String()
}

// splitCacheKey reverses joinCacheKey. It returns nil for a key that is not length-prefixed.
func splitCacheKey(key string) []string {
	var parts []string
	for len(key) > 0 {
		colon := strings.IndexByte(key, ':')
		if colon < 0 {
			return nil
		}
		n, err := strconv.Atoi(key[:colon])
		if err != nil || n < 0 || n > len(key)-colon-1 {
			return nil
		}
		start := colon + 1
		parts = append(parts, key[start:start+n])
		key = key[start+n:]
	}
	return parts
}

type ttlCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	maxKeys  int
	ll       *list.List
	entries  map[string]*list.Element
	inflight map[string]*cacheCall
	// generation is advanced by deleteIf; a load that started before an invalidation is neither joined
	// nor stored afterwards.
	generation uint64
}

type cacheEntry struct {
	key     string
	value   any
	expires time.Time
}

type cacheCall struct {
	done  chan struct{}
	value any
	err   error

	generation uint64
}

func newTTLCache(ttl time.Duration, maxKeys int) *ttlCache {
	if maxKeys < 1 {
		maxKeys = 1
	}
	return &ttlCache{
		ttl:     ttl,
		maxKeys: maxKeys,
		ll:      list.New(),
		entries: make(map[string]*list.Element),
	}
}

func (c *ttlCache) get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if !time.Now().Before(e.expires) {
		c.ll.Remove(el)
		delete(c.entries, key)
		return nil, false
	}
	c.ll.MoveToFront(el)
	return e.value, true
}

func (c *ttlCache) putLocked(key string, value any, itemTTL time.Duration) {
	if itemTTL <= 0 {
		itemTTL = c.ttl
	}
	if c.ll == nil {
		c.ll = list.New()
	}
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	exp := time.Now().Add(itemTTL)
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*cacheEntry)
		e.value = value
		e.expires = exp
		c.ll.MoveToFront(el)
		return
	}
	el := c.ll.PushFront(&cacheEntry{key: key, value: value, expires: exp})
	c.entries[key] = el
	for c.maxKeys > 0 && c.ll.Len() > c.maxKeys {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ev := c.ll.Remove(back).(*cacheEntry)
		delete(c.entries, ev.key)
	}
}

func (c *ttlCache) set(key string, value any, itemTTL time.Duration) {
	c.mu.Lock()
	c.putLocked(key, value, itemTTL)
	c.mu.Unlock()
}

// deleteIf removes every entry for which pred returns true and reports how many were removed. It also
// retires every load in flight: that load is served to the waiters that already joined it, but later
// callers start a fresh load and the stale result is never stored.
func (c *ttlCache) deleteIf(pred func(key string, value any) bool) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	for key, el := range c.entries {
		if !pred(key, el.Value.(*cacheEntry).value) {
			continue
		}
		c.ll.Remove(el)
		delete(c.entries, key)
		removed++
	}
	// Bumped even when nothing was removed: a load can be in flight for a key that has no entry yet.
	c.generation++
	return removed
}

func (c *ttlCache) getOrLoad(key string, load func() (any, error)) (any, error) {
	return c.getOrLoadWithCustomTTL(key, func() (any, time.Duration, error) {
		val, err := load()
		return val, c.ttl, err
	})
}

func (c *ttlCache) getOrLoadWithCustomTTL(key string, load func() (any, time.Duration, error)) (any, error) {
	c.mu.Lock()
	if c.inflight == nil {
		c.inflight = make(map[string]*cacheCall)
	}
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*cacheEntry)
		if time.Now().Before(e.expires) {
			c.ll.MoveToFront(el)
			val := e.value
			c.mu.Unlock()
			return val, nil
		}
		c.ll.Remove(el)
		delete(c.entries, key)
	}
	if call, ok := c.inflight[key]; ok && call.generation == c.generation {
		c.mu.Unlock()
		<-call.done
		return call.value, call.err
	}
	call := &cacheCall{done: make(chan struct{}), generation: c.generation}
	c.inflight[key] = call
	generation := c.generation
	c.mu.Unlock()

	var (
		value   any
		itemTTL time.Duration
		err     error
		paniced = true
	)
	defer func() {
		if paniced {
			c.mu.Lock()
			if c.inflight[key] == call {
				delete(c.inflight, key)
			}
			call.err = fmt.Errorf("cache loader panicked")
			c.mu.Unlock()
			close(call.done)
		}
	}()

	value, itemTTL, err = load()
	paniced = false

	c.mu.Lock()
	if c.inflight[key] == call {
		delete(c.inflight, key)
	}
	if err == nil && generation == c.generation {
		c.putLocked(key, value, itemTTL)
	}
	call.value, call.err = value, err
	c.mu.Unlock()
	close(call.done)
	return value, err
}
