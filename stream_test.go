package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"pkg.jsn.cam/abacus/utils"
)

func TestStreamSendsInitialValueAndEveryHitToAllSubscribers(t *testing.T) {
	a := newAPI(t)
	a.create("test/live")

	var clients []stream
	for range 20 {
		s := a.stream("test/live")
		s.expect(t, 0)
		clients = append(clients, s)
	}

	for value := 1; value <= 3; value++ {
		a.request("GET", "/hit/test/live", 200)

		for _, s := range clients {
			s.expect(t, value)
		}
	}

	for i, s := range clients {
		s.Close()
		expectSubscribers(t, len(clients)-i-1)
	}

	a.stream("test/live").expect(t, 3)
}

func TestStreamOpensBeforeCreationAndEndsOnDelete(t *testing.T) {
	a := newAPI(t)
	s := a.stream("test/future")
	expectSubscribers(t, 1)

	c := a.create("test/future?initializer=7")
	s.expect(t, 7)
	a.request("POST", "/delete/test/future?token="+c.Token, 200)

	_, err := s.ReadByte()
	require.ErrorIs(t, err, io.EOF)
}

// A disconnect used to overtake registration and leave a subscriber behind.
func TestClientsThatLeaveAtOnceAreForgotten(t *testing.T) {
	a := newAPI(t)
	var wg sync.WaitGroup
	for worker := range 20 {
		wg.Go(func() {
			for i := range 100 {
				timeout := time.Duration(100+worker*i) * time.Microsecond
				ctx, cancel := context.WithTimeout(t.Context(), timeout)
				req, _ := http.NewRequestWithContext(ctx, "GET", a.url+"/stream/leave/at-once", nil)
				if resp, err := a.client.Do(req); err == nil {
					resp.Body.Close()
				}

				cancel()
			}
		})
	}

	wg.Wait()
	expectSubscribers(t, 0)
}

func TestSlowStreamSkipsToTheNewestValue(t *testing.T) {
	a := newAPI(t)
	s := a.stream("test/busy")
	expectSubscribers(t, 1)

	const last = 200_000 // far more than fits between the server and the client
	for value := range last + 1 {
		utils.ValueEventServer.Send("K:test:busy", value)
	}

	events := 0

	for line := ""; line != fmt.Sprintf("data: {\"value\":%d}\n", last); events++ {
		var err error
		line, err = s.ReadString('\n')
		require.NoError(t, err)
	}

	require.Less(t, events/2, last, "nothing was skipped")
}

func TestStuckStreamIsDisconnected(t *testing.T) {
	normal := streamTimeout
	streamTimeout = 200 * time.Millisecond
	t.Cleanup(func() { streamTimeout = normal })

	for _, version := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(version, func(t *testing.T) {
			a := newAPI(t)

			var protocols http.Protocols
			protocols.SetHTTP1(version == "HTTP/1.1")
			protocols.SetUnencryptedHTTP2(version == "HTTP/2")
			a.client.Transport = &http.Transport{
				Protocols: &protocols,
				HTTP2:     &http.HTTP2Config{MaxReceiveBufferPerStream: 64 << 10}, // full sooner
			}
			a.client.Timeout = 0   // only the server may end the stream
			a.stream("test/stuck") // never read
			expectSubscribers(t, 1)

			ctx, stop := context.WithCancel(t.Context())
			defer stop()

			go func() {
				for value := 0; ctx.Err() == nil; value++ {
					utils.ValueEventServer.Send("K:test:stuck", value)
				}
			}()

			gone := func() bool { _, clients := utils.ValueEventServer.Count(); return clients == 0 }
			require.Eventually(t, gone, 30*time.Second, 10*time.Millisecond)
		})
	}
}
