package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisDialAllowsOneLostSYNButGivesUpWithinTwoSeconds(t *testing.T) {
	connected := errors.New("dial reached Redis")
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  error
	}{
		{"one retransmission", 1200 * time.Millisecond, connected},
		{"unreachable host", time.Minute, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := poolOpts(0)
				opts.MinIdleConns = 0 // Only dial for the ping.
				opts.Dialer = func(ctx context.Context, _, _ string) (net.Conn, error) {
					select {
					case <-time.After(tc.delay):
						return nil, connected
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}

				client := redis.NewClient(opts)
				defer client.Close()

				start := time.Now()
				require.ErrorIs(t, client.Ping(t.Context()).Err(), tc.want)
				require.LessOrEqual(t, time.Since(start), 2*time.Second)
			})
		})
	}
}
