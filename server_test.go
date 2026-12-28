package main

import (
	"io"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
)

func TestServerSupportsHTTP1AndH2CAndDrainsStreamsOnShutdown(t *testing.T) {
	db := miniredis.RunT(t)
	h1, cmd := startServer(t, db)
	require.Equal(t, "HTTP/1.1", h1.request("GET", "/healthcheck", 200).Proto)

	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)

	h2 := connect(t, h1.url)
	h2.client.Transport = &http.Transport{Protocols: &protocols}

	hit := h2.request("GET", "/hit/test/key", 200)
	require.Equal(t, "HTTP/2.0", hit.Proto)
	require.JSONEq(t, `{"value":1}`, hit.body)

	live := h2.stream("test/key")
	live.expect(t, 1)
	h2.json("GET", "/hit/test/key", 200, `{"value":2}`)
	live.expect(t, 2)

	live.Close()
	h2.client.CloseIdleConnections()

	open := h1.stream("test/key")
	open.expect(t, 2)

	start := time.Now()
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))

	_, err := open.ReadByte()
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, cmd.Wait())
	require.Less(t, time.Since(start), 2*time.Second)

	db.CheckGet(t, "stats:Total", "5")
	db.CheckGet(t, "stats:hit", "2")
}
