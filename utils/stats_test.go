package utils

import (
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestStatsCountEveryRequestOnce(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	defer client.Close()

	sm := NewStatsManager(client)

	var requests sync.WaitGroup
	for range 16 {
		requests.Go(func() {
			for range 500 {
				sm.RecordStat("hit")
			}

			sm.RecordStat("get")
		})
	}

	server.Close() // counts have to survive this
	sm.Save()
	require.NoError(t, server.Restart())
	requests.Wait()
	sm.Save()
	sm.Save()

	server.CheckGet(t, "stats:hit", "8000")
	server.CheckGet(t, "stats:get", "16")
	server.CheckGet(t, "stats:Total", "8016")
	require.Empty(t, sm.counts)
}
