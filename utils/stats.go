package utils

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

var StatsManager *StatManager

// StatManager counts requests by the first part of their path, and adds the
// counts to the ones in Redis every second.
type StatManager struct {
	client *redis.Client

	mu     sync.Mutex
	counts map[string]int64
}

func NewStatsManager(client *redis.Client) *StatManager {
	return &StatManager{client: client, counts: make(map[string]int64)}
}

func InitializeStatsManager(client *redis.Client) {
	sm := NewStatsManager(client)
	go func() {
		for range time.Tick(time.Second) {
			sm.Save()
		}
	}()

	StatsManager = sm
}

func (sm *StatManager) RecordStat(path string) {
	sm.mu.Lock()
	sm.counts[path]++
	sm.mu.Unlock()
}

// Save adds everything counted so far to Redis.
func (sm *StatManager) Save() {
	sm.mu.Lock()
	counts := sm.counts
	sm.counts = make(map[string]int64)
	sm.mu.Unlock()

	if len(counts) == 0 {
		return
	}

	ctx := context.Background()
	pipe := sm.client.TxPipeline()
	var total int64
	for path, count := range counts {
		pipe.IncrBy(ctx, "stats:"+path, count)
		total += count
	}

	pipe.IncrBy(ctx, "stats:Total", total)

	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("Error saving stats, will try again: %v", err)
		sm.mu.Lock()
		defer sm.mu.Unlock()

		for path, count := range counts {
			sm.counts[path] += count
		}
	}
}
