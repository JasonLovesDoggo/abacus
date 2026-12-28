package utils

import (
	"errors"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// counting returns a read function that answers with how often it was called.
func counting(err error) func(string) (int64, error) {
	var calls int64
	return func(string) (int64, error) {
		calls++
		return calls, err
	}
}

func TestGetCacheReadsAgainOnlyWhenItHasTo(t *testing.T) {
	const ttl = time.Second
	for _, test := range []struct {
		name string
		ttl  time.Duration
		err  error
		wait time.Duration
		want int64 // from the second Fetch
	}{
		{"still fresh", ttl, nil, ttl - 1, 1},
		{"expired", ttl, nil, ttl, 2},
		{"missing counters are cached", ttl, redis.Nil, ttl - 1, 1},
		{"errors are not cached", ttl, errors.New("down"), 0, 2},
		{"turned off", 0, nil, 0, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := NewGetCache(test.ttl, 10)
				read := counting(test.err)
				_, _ = c.Fetch("key", read)
				time.Sleep(test.wait)

				got, err := c.Fetch("key", read)
				require.Equal(t, test.want, got)
				require.Equal(t, test.err, err)
				require.EqualValues(t, test.want, c.Misses.Load())
				require.EqualValues(t, 2-test.want, c.Hits.Load())
			})
		})
	}
}

func TestGetCacheReadsOnceForEveryoneWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewGetCache(time.Second, 10)
		read := counting(nil)
		slow := func(key string) (int64, error) {
			time.Sleep(time.Second)
			return read(key)
		}

		var waiting sync.WaitGroup
		for range 50 {
			waiting.Go(func() {
				got, err := c.Fetch("key", slow)
				require.NoError(t, err)
				require.EqualValues(t, 1, got)
			})
		}

		waiting.Wait()
		require.EqualValues(t, 1, c.Misses.Load())
		require.EqualValues(t, 49, c.Hits.Load())
	})
}

func TestFullGetCacheForgetsExpiredEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewGetCache(time.Second, 100)
		fill := func(prefix string, n int) {
			for i := range n {
				_, _ = c.Fetch(prefix+strconv.Itoa(i), counting(nil))
			}
		}

		fill("old", 90)
		time.Sleep(2 * time.Second)

		fill("new", 9)
		require.Equal(t, 99, c.Size(), "swept before it was full")

		fill("newer", 2)
		require.Equal(t, 11, c.Size())
		require.EqualValues(t, 90, c.Evicted.Load())
	})
}
