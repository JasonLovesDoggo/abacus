package main

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
