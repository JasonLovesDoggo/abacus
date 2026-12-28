package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClientIPHeader(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "true")

	r := setupTestRouter()
	remaining := func(headers map[string]string) string {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/healthcheck", nil)

		for name, value := range headers {
			req.Header.Set(name, value)
		}

		r.ServeHTTP(w, req)

		return w.Header().Get("RateLimit-Remaining")
	}

	// Unset, as today: a new X-Forwarded-For is a new client.
	assert.Equal(t, "29", remaining(map[string]string{"X-Forwarded-For": "192.0.2.1", "Fly-Client-IP": "192.0.2.9"}))
	assert.Equal(t, "29", remaining(map[string]string{"X-Forwarded-For": "192.0.2.2", "Fly-Client-IP": "192.0.2.9"}))

	t.Setenv("CLIENT_IP_HEADER", "Fly-Client-IP")
	r = setupTestRouter()
	assert.Equal(t, "29", remaining(map[string]string{"X-Forwarded-For": "192.0.2.3", "Fly-Client-IP": "192.0.2.10"}))
	assert.Equal(t, "28", remaining(map[string]string{"X-Forwarded-For": "192.0.2.4", "Fly-Client-IP": "192.0.2.10"}))
}
