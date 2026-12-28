package main

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisDialAllowsASlowConnectionButGivesUpOnce(t *testing.T) {
	connected := errors.New("dial reached Redis")
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  error
	}{
		{"slow connection", 900 * time.Millisecond, connected},
		{"unreachable host", time.Minute, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := poolOpts(0)
				opts.MinIdleConns = 0 // Only dial for the ping.
				opts.Dialer = giveUpOnTimeout(func(ctx context.Context, _, _ string) (net.Conn, error) {
					select {
					case <-time.After(tc.delay):
						return nil, connected
					case <-ctx.Done():
						return nil, &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded}
					}
				})

				client := redis.NewClient(opts)
				defer client.Close()

				start := time.Now()
				require.ErrorIs(t, client.Ping(t.Context()).Err(), tc.want)
				require.LessOrEqual(t, time.Since(start), 1500*time.Millisecond)
			})
		})
	}
}
