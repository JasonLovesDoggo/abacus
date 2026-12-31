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
