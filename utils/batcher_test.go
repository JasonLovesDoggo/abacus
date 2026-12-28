package utils

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// slowTrips makes every round trip take a while, and counts them.
type slowTrips struct {
	RedisTimingHook
	count atomic.Int64
}

func (s *slowTrips) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		s.count.Add(1)
		time.Sleep(10 * time.Millisecond)

		return next(ctx, cmds)
	}
}

func TestBatcherSharesTripsAndKeepsRepliesApart(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	defer client.Close()

	trips := &slowTrips{}
	client.AddHook(trips)

	b := NewBatcher(client)

	ctx := context.Background()
	var requests sync.WaitGroup
	for i := range 500 {
		requests.Go(func() {
			key := fmt.Sprint("key", i)
			var incr *redis.IntCmd
			var missing *redis.StringCmd
			err := b.Do(func(p redis.Pipeliner) {
				missing = p.Get(ctx, "missing")
				incr = p.IncrBy(ctx, key, int64(i))
			})
			require.NoError(t, err) // a missing key isn't a failed trip
			require.ErrorIs(t, missing.Err(), redis.Nil)
			require.EqualValues(t, i, incr.Val())
		})
	}

	requests.Wait()
	require.Less(t, trips.count.Load(), int64(50))
	require.Zero(t, b.trips)
}

func TestEveryoneOnAFailedTripIsTold(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer silent.Close()

	client := redis.NewClient(&redis.Options{
		Addr:        silent.Addr().String(),
		ReadTimeout: 10 * time.Millisecond,
		MaxRetries:  1,
	})
	defer client.Close()

	b := NewBatcher(client)

	var requests sync.WaitGroup
	for range 50 {
		requests.Go(func() {
			require.Error(t, b.Do(func(p redis.Pipeliner) { p.Incr(context.Background(), "key") }))
		})
	}

	requests.Wait()
	require.Zero(t, b.trips)
}

func TestARefusedLoginIsAFailedTrip(t *testing.T) {
	server := miniredis.RunT(t)
	server.RequireAuth("right")

	client := redis.NewClient(&redis.Options{Addr: server.Addr(), Password: "wrong"})
	defer client.Close()

	err := NewBatcher(client).Do(func(p redis.Pipeliner) { p.Incr(context.Background(), "key") })
	require.Error(t, err)
}
