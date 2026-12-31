package middleware

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

func TestTokenBucket(t *testing.T) {
	s := &memoryStore{buckets: make(map[string]*rate.Limiter)}
	start := time.Unix(100, 0)

	for i := range limit {
		info := s.limit("ip", start)
		require.False(t, info.RateLimited)
		require.EqualValues(t, limit-1-i, info.RemainingHits)
	}

	// The bucket is empty. The next request comes back after a third of a
	// second, which the reset time rounds up to a whole one.
	info := s.limit("ip", start)
	require.True(t, info.RateLimited)
	require.EqualValues(t, 101, info.ResetTime.Unix())

	// Two seconds give six requests back.
	later := start.Add(2 * time.Second)
	for range 6 {
		require.False(t, s.limit("ip", later).RateLimited)
	}
	require.True(t, s.limit("ip", later).RateLimited)

	// Ten seconds fill it again, and then there is nothing left to remember.
	s.forgetFull(later.Add(9 * time.Second))
	require.Len(t, s.buckets, 1)
	s.forgetFull(later.Add(10 * time.Second))
	require.Empty(t, s.buckets)
}

func TestSteadyClientUnderTheLimitIsNeverBlocked(t *testing.T) {
	s := &memoryStore{buckets: make(map[string]*rate.Limiter)}
	now := time.Unix(100, 0)

	for range 1000 {
		require.False(t, s.limit("ip", now).RateLimited)
		now = now.Add(time.Second / 2)
	}
}

func TestTokenBucketAllowsExactlyTheLimitAtOnce(t *testing.T) {
	s := newMemoryStore()
	now := time.Now()
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if !s.limit("ip", now).RateLimited {
				allowed.Add(1)
			}
		})
	}

	wg.Wait()
	require.EqualValues(t, limit, allowed.Load())
}
