package middleware

import (
	"sync"
	"time"

	ratelimit "github.com/JGLTechnologies/gin-rate-limit"
	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

// A client earns this many requests back every second.
const perSecond = rate.Limit(limit) / window

// memoryStore gives every client a token bucket. It holds up to 30 requests,
// so a client can send that many at once, and refills at 3 per second.
//
// The buckets live in this process, which saves a Redis round trip on every
// request. With several machines, each counts on its own.
type memoryStore struct {
	mu      sync.Mutex
	buckets map[string]*rate.Limiter
}

func newMemoryStore() *memoryStore {
	s := &memoryStore{buckets: make(map[string]*rate.Limiter)}
	go func() {
		for now := range time.Tick(window * time.Second) {
			s.forgetFull(now)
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

	bucket, ok := s.buckets[key]
	if !ok {
		bucket = rate.NewLimiter(perSecond, limit)
		s.buckets[key] = bucket
	}

	allowed := bucket.AllowN(now, 1)
	left := bucket.TokensAt(now)

	// Reset is when the bucket is full again or, for a client that has to
	// wait, when it can send its next request.
	missing := limit - left
	if !allowed {
		missing = 1 - left
	}
	reset := now.Add(time.Duration(missing / float64(perSecond) * float64(time.Second)))

	return ratelimit.Info{
		Limit:         limit,
		RateLimited:   !allowed,
		RemainingHits: uint(left),
		// The header has whole seconds. Round up, so nobody retries too early.
		ResetTime: reset.Add(time.Second - 1).Truncate(time.Second),
	}
}

// forgetFull drops clients with a full bucket. A new one would be the same.
func (s *memoryStore) forgetFull(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for key, bucket := range s.buckets {
		if bucket.TokensAt(now) >= limit {
			delete(s.buckets, key)
		}
	}
}
