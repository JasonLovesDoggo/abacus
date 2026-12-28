package middleware

import (
	"sync"
	"time"

	ratelimit "github.com/JGLTechnologies/gin-rate-limit"
	"github.com/gin-gonic/gin"
)

// memoryStore counts requests per client in this process, which saves a Redis
// round trip on every request. With several machines, each counts on its own.
//
// The rules are the ones ratelimit.RedisStore had: a client's hits reset once
// 10 seconds have passed since its last allowed request.
type memoryStore struct {
	mu      sync.Mutex
	clients map[string]client
}

type client struct {
	last int64 // when a request was last allowed, in Unix seconds
	hits uint
}

func newMemoryStore() *memoryStore {
	s := &memoryStore{clients: make(map[string]client)}
	go func() {
		for now := range time.Tick(rate * time.Second) {
			s.forgetIdle(now.Unix())
		}
	}()

	return s
}

func (s *memoryStore) Limit(key string, _ *gin.Context) ratelimit.Info {
	return s.limit(key, time.Now())
}

func (s *memoryStore) limit(key string, now time.Time) ratelimit.Info {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clients[key]
	if !ok || c.last+rate <= now.Unix() {
		c = client{last: now.Unix()}
	}

	reset := c.last + rate
	info := ratelimit.Info{Limit: limit, ResetTime: now.Add(time.Duration(reset-now.Unix()) * time.Second)}

	if c.hits >= limit {
		info.RateLimited = true
		return info
	}

	c.hits++
	c.last = now.Unix()
	s.clients[key] = c
	info.RemainingHits = limit - c.hits

	return info
}

func (s *memoryStore) forgetIdle(now int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for key, c := range s.clients {
		if c.last+rate <= now {
			delete(s.clients, key)
		}
	}
}
