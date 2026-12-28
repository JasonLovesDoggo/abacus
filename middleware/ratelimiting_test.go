package middleware

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLimiterWindow(t *testing.T) {
	l := &limiter{clients: make(map[string]client)}

	for i := range int64(limit) {
		allowed, remaining, _ := l.use("ip", 100+i/10)
		require.True(t, allowed)
		require.EqualValues(t, limit-1-i, remaining)
	}

	// The last allowed request was at 102, so it stays shut until 112.
	allowed, _, resets := l.use("ip", 111)
	require.False(t, allowed)
	require.EqualValues(t, 112, resets)

	allowed, remaining, _ := l.use("ip", 112)
	require.True(t, allowed)
	require.Equal(t, limit-1, remaining)

	l.forgetIdle(121)
	require.Len(t, l.clients, 1)
	l.forgetIdle(122)
	require.Empty(t, l.clients)
}

func TestLimiterAllowsExactlyTheLimitAtOnce(t *testing.T) {
	l := &limiter{clients: make(map[string]client)}
	var allowed atomic.Int64
	var requests sync.WaitGroup
	for range 200 {
		requests.Go(func() {
			if ok, _, _ := l.use("ip", 100); ok {
				allowed.Add(1)
			}
		})
	}

	requests.Wait()
	require.EqualValues(t, limit, allowed.Load())
}
