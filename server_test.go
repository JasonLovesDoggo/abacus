package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Builds and runs the real binary, then talks to it the way Fly does: HTTP/1.1
// for health checks, and h2c with prior knowledge for proxied requests once
// h2_backend = true. Also checks SSE still streams live updates over h2c.
func TestServerSpeaksHTTP1AndH2C(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	bin := filepath.Join(t.TempDir(), "abacus")
	build := exec.Command(goBin, "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	port, metricsPort := freePort(t), freePort(t)
	var logs strings.Builder
	srv := exec.Command(bin)
	srv.Env = append(os.Environ(),
		"TESTING=true", // in-process miniredis, no Sentry
		"PORT="+port,
		"METRICS_ADDR=127.0.0.1:"+metricsPort,
		"PPROF_ENABLED=false",
		"RATE_LIMIT_ENABLED=false",
	)
	srv.Stdout, srv.Stderr = &logs, &logs
	require.NoError(t, srv.Start())
	t.Cleanup(func() {
		_ = srv.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = srv.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = srv.Process.Kill()
		}
		if t.Failed() {
			t.Logf("server output:\n%s", logs.String())
		}
	})
	base := "http://127.0.0.1:" + port

	h1 := &http.Client{Timeout: 5 * time.Second}
	var resp *http.Response
	require.Eventually(t, func() bool {
		resp, err = h1.Get(base + "/healthcheck")
		return err == nil
	}, 15*time.Second, 100*time.Millisecond, "server never came up")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/1.1", resp.Proto)

	var h2cOnly http.Protocols
	h2cOnly.SetUnencryptedHTTP2(true)
	h2 := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Protocols: &h2cOnly}}
	hit := func() string {
		resp, err := h2.Get(base + "/hit/h2ctest/key1")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, "HTTP/2.0", resp.Proto)
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	assert.JSONEq(t, `{"value":1}`, hit())

	// SSE over h2c: the current value arrives first, then a live update.
	stream := &http.Client{Transport: &http.Transport{Protocols: &h2cOnly}}
	resp, err = stream.Get(base + "/stream/h2ctest/key1")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "HTTP/2.0", resp.Proto)
	events := bufio.NewReader(resp.Body)
	nextEvent := func() string {
		for {
			line, err := events.ReadString('\n')
			require.NoError(t, err)
			if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
				return data
			}
		}
	}
	assert.JSONEq(t, `{"value":1}`, nextEvent())
	assert.JSONEq(t, `{"value":2}`, hit())
	assert.JSONEq(t, `{"value":2}`, nextEvent())
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}
