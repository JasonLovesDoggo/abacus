package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Redis that accepts connections and never answers must not look like a counter
// that doesn't exist, or like one that is 0.
func TestNoAnswerFromRedisIsAnError(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer silent.Close()

	working := Client
	defer func() { Client = working }()

	options := poolOpts(0)
	options.Addr = silent.Addr().String()
	options.ReadTimeout = 20 * time.Millisecond
	Client = redis.NewClient(options)
	defer Client.Close()

	r := setupTestRouter()

	for _, test := range []struct{ method, path string }{
		{"GET", "/hit/outage/key"},
		{"GET", "/hit/outage/key/shield"},
		{"GET", "/get/outage/key"},
		{"GET", "/get/outage/key/shield"},
		{"GET", "/info/outage/key"},
		{"GET", "/create/outage/key"},
		{"GET", "/stats"},
		{"POST", "/set/outage/key?value=1&token=x"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(test.method, test.path, nil))
		require.Equal(t, http.StatusInternalServerError, w.Code, test.path)
		require.Contains(t, w.Body.String(), "Try again later.", test.path)
	}
}
