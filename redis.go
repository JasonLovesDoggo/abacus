package main

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

var Client *redis.Client

type dialer = func(ctx context.Context, network, addr string) (net.Conn, error)

// connectRedis sets Client. With TESTING=true it uses a Redis that lives in
// this process and is empty at every start.
func connectRedis() {
	if envIs("TESTING", "true") {
		server, err := miniredis.Run()
		if err != nil {
			log.Fatalf("Failed to start miniredis: %v", err)
		}

		log.Println("Using miniredis for testing")
		Client = redis.NewClient(&redis.Options{Addr: server.Addr()})

		return
	}

	db, _ := strconv.Atoi(os.Getenv("REDIS_DB")) // 0 if not set
	if db < 0 || db > 16 {
		log.Fatalf("Redis DB must be between 0-16: %v", db)
	}

	options := poolOpts(db)
	options.Dialer = giveUpOnTimeout(redis.NewDialer(options))
	log.Println("Listening to redis on: " + options.Addr)
	Client = redis.NewClient(options)
}

// poolOpts is set up to fail fast. When Redis is slow or gone, long waits and
// repeated tries keep requests and connections busy, and make it worse.
func poolOpts(db int) *redis.Options {
	return &redis.Options{
		Addr:     os.Getenv("REDIS_HOST") + ":" + os.Getenv("REDIS_PORT"),
		Username: os.Getenv("REDIS_USERNAME"),
		Password: os.Getenv("REDIS_PASSWORD"),
		DB:       db,

		// Usually about 10 are open. But after this many failed dials, go-redis
		// fails every request, and looks for Redis only about once a second. An
		// outage of 10s has about 180.
		PoolSize:     300,
		MinIdleConns: 10,

		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
		PoolTimeout:  1200 * time.Millisecond,

		// One retry covers a dropped connection.
		MaxRetries:      1,
		MinRetryBackoff: 8 * time.Millisecond,
		MaxRetryBackoff: 100 * time.Millisecond,

		// PoolTimeout doesn't cover dialing. The defaults, 5 tries of 5s, let a
		// request hang for 25s. DialerRetries counts every try, so 1 is no retry.
		DialTimeout:   time.Second,
		DialerRetries: 1,
	}
}

// giveUpOnTimeout stops go-redis from dialing twice for one request when Redis
// can't be reached. Go has two errors for a dial that timed out, and which one
// comes back is up to chance. go-redis dials again after only one of them.
func giveUpOnTimeout(dial dialer) dialer {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			err = context.DeadlineExceeded
		}

		return conn, err
	}
}
