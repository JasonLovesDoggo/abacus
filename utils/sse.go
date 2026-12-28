package utils

import (
	"log"
	"maps"
	"slices"
	"sync"
)

type ValueEvent struct {
	Message      chan KeyValue
	TotalClients map[string]map[chan int]bool
	Mu           sync.RWMutex
	closed       bool // no more streams, the server is stopping
}

type KeyValue struct {
	Key   string
	Value int
}

func NewValueEventServer() *ValueEvent {
	event := &ValueEvent{
		// Buffered, so requests don't wait for the fan-out.
		Message:      make(chan KeyValue, 20000),
		TotalClients: make(map[string]map[chan int]bool),
	}
	go event.listen()
	return event
}

// Subscribe registers a client for updates to key. Pass the channel to
// Unsubscribe when done. It is closed if the counter is deleted or the client
// falls too far behind.
func (v *ValueEvent) Subscribe(key string) chan int {
	client := make(chan int, 100)
	v.Mu.Lock()
	defer v.Mu.Unlock()

	if v.closed {
		close(client)
		return client
	}

	if v.TotalClients[key] == nil {
		v.TotalClients[key] = make(map[chan int]bool)
	}

	v.TotalClients[key][client] = true

	return client
}

// Unsubscribe removes a client and closes its channel. It does nothing if the
// client is already gone.
func (v *ValueEvent) Unsubscribe(key string, client chan int) {
	v.Mu.Lock()
	defer v.Mu.Unlock()

	if !v.TotalClients[key][client] {
		return
	}

	delete(v.TotalClients[key], client)
	close(client)

	if len(v.TotalClients[key]) == 0 {
		delete(v.TotalClients, key)
	}
}

func (v *ValueEvent) listen() {
	for keyValue := range v.Message {
		// Hold the lock while sending. CloseStream closes these channels under
		// the write lock, and sending on a closed channel panics. The sends
		// never block, so the lock is held only briefly.
		v.Mu.RLock()
		var slow []chan int
		for client := range v.TotalClients[keyValue.Key] {
			select {
			case client <- keyValue.Value:
			default:
				SSEClientDrops.Add(1)
				slow = append(slow, client)
			}
		}
		v.Mu.RUnlock()

		for _, client := range slow {
			v.Unsubscribe(keyValue.Key, client)
		}
	}
}

func (v *ValueEvent) CountClientsForKey(key string) int {
	v.Mu.RLock()
	defer v.Mu.RUnlock()

	if clients, exists := v.TotalClients[key]; exists {
		return len(clients)
	}
	return 0
}

// Global event server
var ValueEventServer *ValueEvent

func init() {
	ValueEventServer = NewValueEventServer()
}

// When you want to update a value and notify clients for a specific key
func SetStream(dbKey string, newValue int) {
	// Use a non-blocking send with default case to prevent blocking
	select {
	case ValueEventServer.Message <- KeyValue{Key: dbKey, Value: newValue}:
		// Message sent successfully
	default:
		SSEMessageDrops.Add(1)
		log.Printf("Warning: Message channel full, update for key %s dropped", dbKey)
	}
}

// CloseAllStreams ends every open stream, and any opened later. For shutdown.
func CloseAllStreams() {
	ValueEventServer.Mu.Lock()
	ValueEventServer.closed = true

	keys := slices.Collect(maps.Keys(ValueEventServer.TotalClients))
	ValueEventServer.Mu.Unlock()

	for _, key := range keys {
		CloseStream(key)
	}
}

func CloseStream(dbKey string) {
	ValueEventServer.Mu.Lock()
	clients := ValueEventServer.TotalClients[dbKey]
	delete(ValueEventServer.TotalClients, dbKey)

	for clientChan := range clients {
		close(clientChan)
	}
	ValueEventServer.Mu.Unlock()

	if len(clients) > 0 {
		log.Printf("Closed all streams for key %s (%d clients)", dbKey, len(clients))
	}
}
