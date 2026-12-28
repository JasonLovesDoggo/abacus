package utils

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/redis/go-redis/v9"
)

// maxTrips is how many batches can be on their way to Redis at once.
const maxTrips = 8

// Batcher lets requests that need Redis at the same moment share a round trip.
// When Redis isn't busy, a request goes at once and on its own. When maxTrips
// batches are on their way, it joins the next one to leave.
type Batcher struct {
	client *redis.Client

	mu    sync.Mutex
	trips int
	next  *batch // nil if nobody is waiting
}

type batch struct {
	pipe redis.Pipeliner
	done chan struct{}
	err  error
}

func NewBatcher(client *redis.Client) *Batcher {
	return &Batcher{client: client}
}

// Do runs the commands that add queues, and waits for their replies. The error
// is about the round trip. Each command also has an error of its own.
func (b *Batcher) Do(add func(redis.Pipeliner)) error {
	b.mu.Lock()
	if b.next == nil {
		b.next = &batch{pipe: b.client.Pipeline(), done: make(chan struct{})}
	}

	mine := b.next
	add(mine.pipe)

	leave := b.trips < maxTrips
	if leave {
		b.trips++
		b.next = nil
	}
	b.mu.Unlock()

	if leave {
		b.send(mine)
	}

	<-mine.done

	return mine.err
}

func (b *Batcher) send(current *batch) {
	cmds, err := current.pipe.Exec(context.Background())

	// If the round trip fails, go-redis can leave commands without an error,
	// as if the reply was 0. An error that Redis replied with is only about one
	// command, which has it, unless Redis refused the connection itself.
	var reply redis.Error
	aboutOneCommand := errors.As(err, &reply) && slices.ContainsFunc(cmds, func(cmd redis.Cmder) bool {
		return cmd.Err() != nil
	})
	if !aboutOneCommand {
		current.err = err
	}

	b.mu.Lock()
	waiting := b.next
	b.next = nil
	if waiting == nil {
		b.trips--
	}
	b.mu.Unlock()

	close(current.done)

	if waiting != nil {
		go b.send(waiting)
	}
}
