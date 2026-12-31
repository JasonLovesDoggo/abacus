package middleware

import (
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ratelimit "github.com/JGLTechnologies/gin-rate-limit"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// The in-memory store has to behave like the Redis one it replaces, so run
// both over the same requests.
func TestMemoryStoreMatchesRedisStore(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	defer client.Close()

	want := ratelimit.RedisStore(&ratelimit.RedisOptions{RedisClient: client, Rate: rate * time.Second, Limit: limit})
	got := newMemoryStore()

	c, _ := gin.CreateTestContext(nil)
	c.Request = httptest.NewRequest("GET", "/", nil)

	for i := range 3 * limit {
		for _, key := range []string{"a", "b" + strconv.Itoa(i%2)} {
			w, g := want.Limit(key, c), got.Limit(key, c)
			require.Equal(t, w.RateLimited, g.RateLimited, "request %d", i)
			require.Equal(t, w.RemainingHits, g.RemainingHits, "request %d", i)
			require.WithinDuration(t, w.ResetTime, g.ResetTime, 1100*time.Millisecond)
		}
	}
}

func TestMemoryStoreWindow(t *testing.T) {
	s := &memoryStore{clients: make(map[string]client)}
	at := func(second int64) ratelimit.Info { return s.limit("ip", time.Unix(second, 0)) }

	for i := range int64(limit) {
		require.False(t, at(100+i/10).RateLimited)
	}

	// The last allowed request was at 102, so it stays shut until 112.
	require.True(t, at(111).RateLimited)
	require.EqualValues(t, 112, at(111).ResetTime.Unix())
	require.EqualValues(t, limit-1, at(112).RemainingHits)

	s.forgetIdle(121)
	require.Len(t, s.clients, 1)
	s.forgetIdle(122)
	require.Empty(t, s.clients)
}

func TestMemoryStoreAllowsExactlyTheLimitAtOnce(t *testing.T) {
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
