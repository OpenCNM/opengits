package rsg

import (
	"crypto/sha1"
	"encoding/hex"
	"sync"
)

const DefaultMaxAstCacheEntries = 50000

type AstCacheStats struct {
	Hits      int64 `json:"hits"`
	Misses    int64 `json:"misses"`
	Evictions int64 `json:"evictions"`
	Entries   int   `json:"entries"`
}

type astCacheNode struct {
	key   string
	value *FileAstExtraction
	prev  *astCacheNode
	next  *astCacheNode
}

type AstCache struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[string]*astCacheNode
	head       *astCacheNode
	tail       *astCacheNode
	hits       int64
	misses     int64
	evictions  int64
}

var (
	defaultCacheMu  sync.RWMutex
	DefaultAstCache = NewAstCache(DefaultMaxAstCacheEntries)
)

func GetDefaultAstCache() *AstCache {
	defaultCacheMu.RLock()
	defer defaultCacheMu.RUnlock()
	return DefaultAstCache
}

func SetDefaultAstCache(cache *AstCache) {
	defaultCacheMu.Lock()
	defer defaultCacheMu.Unlock()
	DefaultAstCache = cache
}

func NewAstCache(maxEntries int) *AstCache {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxAstCacheEntries
	}
	return &AstCache{
		maxEntries: maxEntries,
		entries:    make(map[string]*astCacheNode),
	}
}

func MakeAstCacheKey(blobSha, lang string) string {
	if blobSha == "" {
		return ""
	}
	if lang == "" {
		lang = "unknown"
	}
	return lang + ":" + blobSha
}

func ComputeContentSha(content string) string {
	h := sha1.Sum([]byte(content))
	return hex.EncodeToString(h[:])
}

func (c *AstCache) Get(key string) (*FileAstExtraction, bool) {
	if c == nil || key == "" {
		return nil, false
	}

	c.mu.Lock()
	node, exists := c.entries[key]
	if !exists {
		c.misses++
		c.mu.Unlock()
		return nil, false
	}

	c.hits++
	c.moveToFront(node)
	// Cached values are immutable once inserted (Put replaces node.value with a fresh clone),
	// so cloning after releasing c.mu avoids holding the global cache lock during deep slice copies.
	val := node.value
	c.mu.Unlock()
	return val.Clone(), true
}

func (c *AstCache) Put(key string, val *FileAstExtraction) {
	if c == nil || key == "" || val == nil {
		return
	}

	cloned := val.Clone()

	c.mu.Lock()
	defer c.mu.Unlock()
	c.putOwnedLocked(key, cloned)
}

// PutBatchOwned inserts caller-owned extractions under a single lock acquisition without extra cloning.
func (c *AstCache) PutBatchOwned(entries map[string]*FileAstExtraction, keys []string) int {
	if c == nil || len(keys) == 0 {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	put := 0
	for _, k := range keys {
		if k == "" {
			continue
		}
		if e := entries[k]; e != nil {
			c.putOwnedLocked(k, e)
			put++
		}
	}
	return put
}

func (c *AstCache) putOwnedLocked(key string, val *FileAstExtraction) {
	if node, exists := c.entries[key]; exists {
		node.value = val
		c.moveToFront(node)
		return
	}

	newNode := &astCacheNode{
		key:   key,
		value: val,
	}

	if len(c.entries) >= c.maxEntries {
		c.evictTail()
	}

	c.addToFront(newNode)
	c.entries[key] = newNode
}

func (c *AstCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *AstCache) Stats() AstCacheStats {
	if c == nil {
		return AstCacheStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return AstCacheStats{
		Hits:      c.hits,
		Misses:    c.misses,
		Evictions: c.evictions,
		Entries:   len(c.entries),
	}
}

func (c *AstCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.entries = make(map[string]*astCacheNode)
	c.head = nil
	c.tail = nil
	c.hits = 0
	c.misses = 0
	c.evictions = 0
}

func (c *AstCache) moveToFront(node *astCacheNode) {
	if c.head == node {
		return
	}
	c.removeNode(node)
	c.addToFront(node)
}

func (c *AstCache) addToFront(node *astCacheNode) {
	node.prev = nil
	node.next = c.head
	if c.head != nil {
		c.head.prev = node
	}
	c.head = node
	if c.tail == nil {
		c.tail = node
	}
}

func (c *AstCache) removeNode(node *astCacheNode) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		c.head = node.next
	}

	if node.next != nil {
		node.next.prev = node.prev
	} else {
		c.tail = node.prev
	}

	node.prev = nil
	node.next = nil
}

func (c *AstCache) evictTail() {
	if c.tail == nil {
		return
	}
	tailNode := c.tail
	c.removeNode(tailNode)
	delete(c.entries, tailNode.key)
	c.evictions++
}
