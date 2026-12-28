package utils

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisTimingHook records how long each command took.
type RedisTimingHook struct{ Pool string }

func (h RedisTimingHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h RedisTimingHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmd)
		h.record(cmd.Name(), start, err)

		return err
	}
}

func (h RedisTimingHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmds)
		h.record("pipeline", start, err)

		return err
	}
}

func (h RedisTimingHook) record(name string, start time.Time, err error) {
	redisDuration.WithLabelValues(h.Pool, name).Observe(time.Since(start).Seconds())

	if err != nil && !errors.Is(err, redis.Nil) {
		redisErrors.WithLabelValues(h.Pool, name).Inc()
	}
}
