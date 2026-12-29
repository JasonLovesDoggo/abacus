package utils

import (
	"fmt"
	"testing"
	"time"
)

// Deleting a counter closes its streams. If an update was being sent to them
// at that moment, the send hit a closed channel and took the process down.
func TestCloseStreamDuringUpdates(t *testing.T) {
	const clients = 200

	for i := range 300 {
		key := fmt.Sprintf("K:close:%d", i)
		first := make(chan int, 100)
		ValueEventServer.NewClients <- KeyClientPair{Key: key, Client: first}

		for range clients - 1 {
			ValueEventServer.NewClients <- KeyClientPair{Key: key, Client: make(chan int, 100)}
		}

		for ValueEventServer.CountClientsForKey(key) < clients {
			time.Sleep(10 * time.Microsecond)
		}

		for n := range 50 {
			SetStream(key, n)
		}

		<-first // updates are going out now
		CloseStream(key)
	}
}
