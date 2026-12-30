package pool

import (
	"context"
	"sync"
)

type Cond struct {
	mutex  sync.Mutex
	ch     chan struct{}
	closed bool
}

func NewCond() *Cond {
	return &Cond{
		ch: make(chan struct{}, 0),
	}
}

// Wait waits for the condition to be signaled or for the context to be cancelled.
// If the context is cancelled, it returns the context error. Otherwise, it returns nil.
func (s *Cond) Wait(ctx context.Context) error {
	return wait(ctx, s.subscribe())
}

// subscribe returns a channel that is closed by the next Broadcast.
// Subscribing while holding the lock that guards the awaited state, and only then releasing it,
// guarantees that no Broadcast is missed.
func (s *Cond) subscribe() <-chan struct{} {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.closed {
		s.ch = make(chan struct{}, 0)
		s.closed = false
	}

	return s.ch
}

func wait(ctx context.Context, ch <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ch:
		return nil
	}
}

// Broadcast signals the condition to wake up all goroutine waiting on it.
func (s *Cond) Broadcast() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.closed {
		return
	}

	s.closed = true
	close(s.ch)
}
