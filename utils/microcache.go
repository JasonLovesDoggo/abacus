package utils

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

// GetCacheV is replaced by InitGetCache when the server starts.
var GetCacheV = NewGetCache(250*time.Millisecond, 100_000)

func InitGetCache(ttl time.Duration, maxEntries int) {
	GetCacheV = NewGetCache(ttl, maxEntries)
}

// GetCache remembers the values of counters for a moment, so that a popular
// counter is read from Redis a few times a second and not for every request.
// It also remembers that a counter doesn't exist.
type GetCache struct {
	ttl        time.Duration // 0 turns the cache off
	maxEntries int

	mu        sync.RWMutex
	entries   map[string]cachedCounter
	nextSweep time.Time

	reads singleflight.Group

	Hits    atomic.Uint64
	Misses  atomic.Uint64
	Evicted atomic.Uint64
}

type cachedCounter struct {
	value   int64
	err     error // nil or redis.Nil
	expires time.Time
}

func NewGetCache(ttl time.Duration, maxEntries int) *GetCache {
	return &GetCache{ttl: ttl, maxEntries: maxEntries, entries: make(map[string]cachedCounter)}
}

// Fetch returns the value of key, from read if it isn't cached. When many
// requests want the same key at once, one of them reads it for all.
func (c *GetCache) Fetch(key string, read func(string) (int64, error)) (int64, error) {
	if c.ttl <= 0 {
		c.Misses.Add(1)
		return read(key)
	}

	c.mu.RLock()
	cached, ok := c.entries[key]
	c.mu.RUnlock()

	if ok && time.Now().Before(cached.expires) {
		c.Hits.Add(1)
		return cached.value, cached.err
	}

	readIt := false
	value, err, _ := c.reads.Do(key, func() (any, error) {
		readIt = true

		value, err := read(key)
		if err == nil || errors.Is(err, redis.Nil) {
			c.store(key, value, err)
		}

		return value, err
	})
	if readIt {
		c.Misses.Add(1)
	} else {
		c.Hits.Add(1)
	}

	return value.(int64), err
}

func (c *GetCache) store(key string, value int64, err error) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.entries) >= c.maxEntries && now.After(c.nextSweep) {
		c.nextSweep = now.Add(c.ttl)

		for key, cached := range c.entries {
			if now.After(cached.expires) {
				delete(c.entries, key)
				c.Evicted.Add(1)
			}
		}
	}

	c.entries[key] = cachedCounter{value, err, now.Add(c.ttl)}
}

func (c *GetCache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return len(c.entries)
}
