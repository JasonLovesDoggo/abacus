package utils

import (
	"log"
	"sync"
	"time"
)

type ValueEvent struct {
	Message       chan KeyValue
	NewClients    chan KeyClientPair
	ClosedClients chan KeyClientPair
	TotalClients  map[string]map[chan int]bool
	Mu            sync.RWMutex
}

type KeyValue struct {
	Key   string
	Value int
}

type KeyClientPair struct {
	Key    string
	Client chan int
}

func NewValueEventServer() *ValueEvent {
	event := &ValueEvent{
		// Use buffered channels to prevent blocking
		Message:       make(chan KeyValue, 20000),
		NewClients:    make(chan KeyClientPair, 5000),
		ClosedClients: make(chan KeyClientPair, 5000),
		TotalClients:  make(map[string]map[chan int]bool),
	}
	go event.listen()
	return event
}

func (v *ValueEvent) listen() {
	for {
		select {
		case newClient := <-v.NewClients:
			v.Mu.Lock()
			if _, exists := v.TotalClients[newClient.Key]; !exists {
				v.TotalClients[newClient.Key] = make(map[chan int]bool)
			}
			v.TotalClients[newClient.Key][newClient.Client] = true
			v.Mu.Unlock()
			log.Printf("Client added for key %s. Total clients: %d", newClient.Key, len(v.TotalClients[newClient.Key]))

		case closedClient := <-v.ClosedClients:
			v.Mu.Lock()
			if clients, exists := v.TotalClients[closedClient.Key]; exists {
				if _, ok := clients[closedClient.Client]; ok {
					delete(clients, closedClient.Client)

					// Close channel safely
					close(closedClient.Client)

					log.Printf("Removed client for key %s", closedClient.Key)

					// Clean up key map if no more clients
					if len(clients) == 0 {
						delete(v.TotalClients, closedClient.Key)
						log.Printf("No more clients for key %s, removed key entry", closedClient.Key)
					}
				}
			}
			v.Mu.Unlock()

		case keyValue := <-v.Message:
			// Hold the lock while sending. CloseStream closes these channels under
			// the write lock, and sending on a closed channel panics. The sends
			// never block, so the lock is held only briefly.
			v.Mu.RLock()
			var failedClients []chan int
			for clientChan := range v.TotalClients[keyValue.Key] {
				select {
				case clientChan <- keyValue.Value:
					// Message sent successfully
				default:
					// Channel full, client is slow - mark for removal
					SSEClientDrops.Add(1)
					failedClients = append(failedClients, clientChan)
				}
			}
			v.Mu.RUnlock()

			// Schedule removal of failed clients
			for _, failedClient := range failedClients {
				select {
				case v.ClosedClients <- KeyClientPair{Key: keyValue.Key, Client: failedClient}:
					// Client scheduled for removal
				default:
					// If ClosedClients channel is full, try again later
					go func(key string, client chan int) {
						time.Sleep(200 * time.Millisecond)
						select {
						case v.ClosedClients <- KeyClientPair{Key: key, Client: client}:
							// Success on retry
						default:
							log.Printf("Failed to remove client for key %s even after retry", key)
						}
					}(keyValue.Key, failedClient)
				}
			}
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
