package main

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
)

// Stops the real binary while a stream is open. The stream should end, the
// last few stats should be saved, and it should not wait around afterwards.
func TestShutdown(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "abacus")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	require.NoError(t, err, string(out))

	mr := miniredis.RunT(t)
	port := freePort(t)
	srv := exec.Command(bin)
	srv.Env = append(os.Environ(),
		"TESTING=false",
		"SENTRY_ENABLED=false",
		"REDIS_HOST="+mr.Host(),
		"REDIS_PORT="+mr.Port(),
		"PORT="+port,
		"METRICS_ADDR=127.0.0.1:"+freePort(t),
	)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Process.Kill() })

	base := "http://127.0.0.1:" + port

	// Reusing connections can leave a spare one open. The server then waits for
	// its first request while shutting down.
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	hit := func() error {
		resp, err := client.Get(base + "/hit/shutdown/key")
		if err == nil {
			err = resp.Body.Close()
		}

		return err
	}

	require.Eventually(t, func() bool { return hit() == nil }, 15*time.Second, 50*time.Millisecond)

	stream, err := client.Get(base + "/stream/shutdown/key")
	require.NoError(t, err)
	defer stream.Body.Close()
	_, err = bufio.NewReader(stream.Body).ReadString('\n')
	require.NoError(t, err)

	start := time.Now()
	require.NoError(t, srv.Process.Signal(syscall.SIGTERM))
	_, err = io.Copy(io.Discard, stream.Body)
	require.NoError(t, err, "the stream was cut off instead of ended")
	require.NoError(t, srv.Wait())
	require.Less(t, time.Since(start), 2*time.Second)

	total, err := mr.Get("stats:Total")
	require.NoError(t, err)
	require.Equal(t, "2", total)
}
