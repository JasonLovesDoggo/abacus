package utils

import (
	"fmt"
	"testing"
)

// Deleting a counter closes its streams. If an update was being sent to them
// at that moment, the send hit a closed channel and took the process down.
func TestCloseStreamDuringUpdates(t *testing.T) {
	for i := range 300 {
		key := fmt.Sprintf("K:close:%d", i)
		first := ValueEventServer.Subscribe(key)

		for range 199 {
			ValueEventServer.Subscribe(key)
		}

		for n := range 50 {
			SetStream(key, n)
		}

		<-first // updates are going out now
		CloseStream(key)
	}
}

func TestStreamsOpenedDuringShutdownEnd(t *testing.T) {
	t.Cleanup(func() { ValueEventServer.closed = false })

	before := ValueEventServer.Subscribe("K:shutdown:key")
	CloseAllStreams()

	late := ValueEventServer.Subscribe("K:shutdown:key")
	for _, client := range []chan int{before, late} {
		if _, open := <-client; open {
			t.Fatal("got a value from a stream that should have ended")
		}
	}

	ValueEventServer.Unsubscribe("K:shutdown:key", late) // must not close it twice
}
