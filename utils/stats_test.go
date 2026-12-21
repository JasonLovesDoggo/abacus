package utils

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// blockPipelines holds every pipeline until release is closed, standing in for
// a slow Redis round trip on a CPU-throttled machine.
type blockPipelines struct{ release chan struct{} }

func (blockPipelines) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (blockPipelines) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (h blockPipelines) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		<-h.release
		return next(ctx, cmds)
	}
}

// While a save is in flight, more requests must not start more save
// goroutines. Before the fix every request past the threshold started one,
// and they all queued on saveMutex (318 at once in prod).
func TestRecordStatDoesNotPileUpSaves(t *testing.T) {
	previousTotal := atomic.SwapInt64(&Total, 0)
	t.Cleanup(func() { atomic.StoreInt64(&Total, previousTotal) })

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	hook := blockPipelines{release: make(chan struct{})}
	client.AddHook(hook)

	sm := NewStatsManager(client)
	base := runtime.NumGoroutine()

	const requests = 500
	for i := 0; i < requests; i++ {
		sm.RecordStat("hit", 1)
	}
	if extra := runtime.NumGoroutine() - base; extra > 5 {
		t.Fatalf("%d requests started %d extra goroutines while a save was blocked; want at most a handful", requests, extra)
	}

	close(hook.release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		total, _ := mr.Get("stats:Total")
		hit, _ := mr.Get("stats:hit")
		if total == "500" && hit == "500" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after release: stats:Total=%q stats:hit=%q, want 500/500", total, hit)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
