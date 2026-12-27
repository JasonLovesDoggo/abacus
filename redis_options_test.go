package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
)

// pingWithDialer runs one command on an empty pool and returns how long it
// took. Call it inside a synctest bubble, so the time is fake.
func pingWithDialer(dial func(context.Context) error) (time.Duration, error) {
	opts := poolOpts(0)
	opts.Addr = "192.0.2.1:6379"
	opts.MinIdleConns = 0 // only the command's own dial
	opts.Dialer = func(ctx context.Context, _, _ string) (net.Conn, error) { return nil, dial(ctx) }

	client := redis.NewClient(opts)
	defer client.Close()

	start := time.Now()
	err := client.Ping(context.Background()).Err()

	return time.Since(start), err
}

// A Redis host that has gone away drops the SYN, so the dial hangs. PoolTimeout
// doesn't cover that; with the go-redis defaults this took 25.4s.
func TestRedisDialGivesUpQuickly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		took, err := pingWithDialer(func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		assert.Error(t, err)
		assert.LessOrEqual(t, took, 2*time.Second)
	})
}

// TCP resends a lost SYN after 1s. That dial must still get through.
func TestRedisDialSurvivesOneLostSYN(t *testing.T) {
	connected := errors.New("connected")
	synctest.Test(t, func(t *testing.T) {
		_, err := pingWithDialer(func(ctx context.Context) error {
			select {
			case <-time.After(1200 * time.Millisecond): // 1s plus a slow round trip
				return connected
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		assert.ErrorIs(t, err, connected)
	})
}
