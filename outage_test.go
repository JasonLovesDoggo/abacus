package main

import (
	"net"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Redis that never answers must not look like a counter that is missing or 0.
func TestNoAnswerFromRedisIsAnError(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer silent.Close()

	working := Client
	defer func() { Client = working }()

	Client = redis.NewClient(&redis.Options{
		Addr:        silent.Addr().String(),
		ReadTimeout: 20 * time.Millisecond,
		MaxRetries:  1,
	})
	defer Client.Close()

	a := serve(t, setupTestRouter())

	for _, tc := range []struct{ method, path, message string }{
		{"GET", "/hit/test/key", "Failed to get data."},
		{"GET", "/hit/test/key/shield", "Failed to get data."},
		{"GET", "/get/test/key", "Failed to get data."},
		{"GET", "/get/test/key/shield", "Failed to get data."},
		{"GET", "/info/test/key", "Failed to get data."},
		{"GET", "/create/test/key", "Failed to create."},
		{"GET", "/stats", "Failed to get stats."},
		{"POST", "/set/test/key?value=1&token=x", "Failed to verify token."},
	} {
		a.json(tc.method, tc.path, 500, `{"error":"`+tc.message+` Try again later."}`)
	}
}
