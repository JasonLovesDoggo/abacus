package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRateLimitedResponseSaysWhenToRetry(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "true")

	// A real server, because a recorder also shows headers set too late.
	server := httptest.NewServer(setupTestRouter())
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/healthcheck", nil)
	require.NoError(t, err)
	req.Header.Set("X-Forwarded-For", "192.0.2.77")

	var resp *http.Response
	for range 100 {
		resp, err = http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
	}

	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

	wait, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	require.NoError(t, err)
	require.GreaterOrEqual(t, wait, 1)
	require.LessOrEqual(t, wait, 10)

	require.Equal(t, "0", resp.Header.Get("RateLimit-Remaining"))
	require.Equal(t, "30;w=10", resp.Header.Get("RateLimit-Policy"))
	require.NotEmpty(t, resp.Header.Get("RateLimit-Reset"))
}
