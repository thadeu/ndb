package segment

import (
	lru "container/list"
	"sync"
)

// ColumnCacheBytes is the most the decoded query columns of every segment
// may hold together (column_cache). A scan reads the columns of its filter
// and its groups in every row group; a dashboard opened again, or by many
// users, reads them from here, with no page read, no decompression and no
// decoding. 0 turns the cache off.
var ColumnCacheBytes int64 = 32 << 20

// cols is the column cache of the daemon, least recently used out first.
var cols = &colCache{items: map[colKey]*lru.Element{}, order: lru.New()}

// colKey is one column of one row group.
type colKey struct {
	r    *parquetReader
	g    int
	path string
}

type colEntry struct {
	key   colKey
	col   *Col
	bytes int64
}

type colCache struct {
	mu    sync.Mutex
	items map[colKey]*lru.Element
	order *lru.List
	bytes int64
}

func (c *colCache) get(k colKey) (*Col, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	el, ok := c.items[k]
	if !ok {
		return nil, false
	}

	c.order.MoveToFront(el)

	return el.Value.(*colEntry).col, true
}

func (c *colCache) put(k colKey, col *Col) {
	size := col.bytes()

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.items[k]; ok || size > ColumnCacheBytes {
		return
	}

	c.items[k] = c.order.PushFront(&colEntry{key: k, col: col, bytes: size})
	c.bytes += size

	for c.bytes > ColumnCacheBytes {
		c.remove(c.order.Back())
	}
}

// drop removes the columns of a closed reader.
func (c *colCache) drop(r *parquetReader) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for k, el := range c.items {
		if k.r == r {
			c.remove(el)
		}
	}
}

func (c *colCache) remove(el *lru.Element) {
	e := c.order.Remove(el).(*colEntry)

	delete(c.items, e.key)
	c.bytes -= e.bytes
}

// ColumnCacheUsed is what the column cache holds (metrics).
func ColumnCacheUsed() int64 {
	return cols.cachedBytes()
}

func (c *colCache) cachedBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.bytes
}
