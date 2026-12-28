package utils

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Deleting a counter closes its streams. If an update was being sent to them
// at that moment, the send hit a closed channel and took the process down.
func TestCloseDuringUpdates(t *testing.T) {
	for range 300 {
		v := NewValueEventServer()
		first := v.Subscribe("key")

		for range 199 {
			v.Subscribe("key")
		}

		go func() {
			for n := range 50 {
				v.Send("key", n)
			}
		}()

		<-first // updates are going out now
		v.Close("key")
	}
}

func TestSlowClientGetsTheNewestValue(t *testing.T) {
	v := NewValueEventServer()
	slow, other := v.Subscribe("key"), v.Subscribe("other")

	for n := range 1000 {
		v.Send("key", n)
	}

	require.Equal(t, 999, <-slow)
	require.Empty(t, slow)
	require.Empty(t, other)
}

func TestStreamsOpenedDuringShutdownEnd(t *testing.T) {
	v := NewValueEventServer()
	before := v.Subscribe("key")
	v.CloseAll()

	late := v.Subscribe("key")
	for _, client := range []chan int{before, late} {
		_, open := <-client
		require.False(t, open)
	}

	v.Unsubscribe("key", late) // must not close it twice
}
