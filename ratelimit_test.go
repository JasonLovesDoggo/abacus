package main

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRateLimitAllowsThirtyRequestsThenSaysWhenToRetry(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "true")

	a := newAPI(t)

	for remaining := 29; remaining >= 0; remaining-- {
		resp := a.request("GET", "/healthcheck", 200)
		require.Equal(t, strconv.Itoa(remaining), resp.Header.Get("RateLimit-Remaining"))
	}

	resp := a.request("GET", "/healthcheck", 429)
	require.Equal(t, "0", resp.Header.Get("RateLimit-Remaining"))

	wait, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	require.NoError(t, err)
	require.GreaterOrEqual(t, wait, 1)
	require.LessOrEqual(t, wait, 10)
}

func TestRateLimitUsesConfiguredClientIPInsteadOfForwardedFor(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "true")

	for _, tc := range []struct{ header, remaining string }{
		{"", "29"},
		{"Fly-Client-IP", "28"},
	} {
		t.Setenv("CLIENT_IP_HEADER", tc.header)

		a := newAPI(t)
		a.headers.Set("Fly-Client-IP", "192.0.2.9")

		a.headers.Set("X-Forwarded-For", "192.0.2.1")
		require.Equal(t, "29", a.request("GET", "/healthcheck", 200).Header.Get("RateLimit-Remaining"))

		a.headers.Set("X-Forwarded-For", "192.0.2.2")
		require.Equal(t, tc.remaining, a.request("GET", "/healthcheck", 200).Header.Get("RateLimit-Remaining"))
	}
}
