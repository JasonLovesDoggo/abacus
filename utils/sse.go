package utils

import "sync"

// ValueEventServer sends new values of counters to the clients that stream them.
var ValueEventServer = NewValueEventServer()

type ValueEvent struct {
	mu      sync.RWMutex
	clients map[string]map[chan int]bool // by counter
	closed  bool                         // no more streams, the server is stopping
}

func NewValueEventServer() *ValueEvent {
	return &ValueEvent{clients: make(map[string]map[chan int]bool)}
}

// Subscribe registers a client for updates to key. Pass the channel to
// Unsubscribe when done. It is closed if the counter is deleted. It only holds
// the newest value, so a slow client skips the ones in between.
func (v *ValueEvent) Subscribe(key string) chan int {
	client := make(chan int, 1)
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.closed {
		close(client)
		return client
	}

	if v.clients[key] == nil {
		v.clients[key] = make(map[chan int]bool)
	}

	v.clients[key][client] = true

	return client
}

// Unsubscribe removes a client and closes its channel. It does nothing if the
// client is already gone.
func (v *ValueEvent) Unsubscribe(key string, client chan int) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if !v.clients[key][client] {
		return
	}

	delete(v.clients[key], client)
	close(client)

	if len(v.clients[key]) == 0 {
		delete(v.clients, key)
	}
}

// Send passes a new value on to the clients of a counter. It never waits for
// them: a value that a client hasn't picked up yet is replaced.
func (v *ValueEvent) Send(key string, value int) {
	// Hold the lock while sending. Channels are closed under the write lock, and
	// sending on a closed channel panics.
	v.mu.RLock()
	defer v.mu.RUnlock()

	for client := range v.clients[key] {
		select {
		case <-client: // still waiting, so out of date
		default:
		}

		select {
		case client <- value:
		default: // another hit just sent its value
		}
	}
}

// Close ends every stream of a counter.
func (v *ValueEvent) Close(key string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.close(key)
}

// CloseAll ends every open stream, and any opened later. For shutdown.
func (v *ValueEvent) CloseAll() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true

	for key := range v.clients {
		v.close(key)
	}
}

func (v *ValueEvent) close(key string) {
	for client := range v.clients[key] {
		close(client)
	}

	delete(v.clients, key)
}

// Count returns how many counters are streamed, and to how many clients.
func (v *ValueEvent) Count() (keys, clients int) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	for _, c := range v.clients {
		clients += len(c)
	}

	return len(v.clients), clients
}
