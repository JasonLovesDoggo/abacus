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

func TestSlowClientIsDropped(t *testing.T) {
	v := NewValueEventServer()
	slow, other := v.Subscribe("key"), v.Subscribe("other")

	for n := range 101 { // one more than fits
		v.Send("key", n)
	}

	var got []int
	for n := range slow {
		got = append(got, n)
	}

	require.Len(t, got, 100)
	require.Empty(t, other)

	keys, clients := v.Count()
	require.Equal(t, 1, keys)
	require.Equal(t, 1, clients)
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
