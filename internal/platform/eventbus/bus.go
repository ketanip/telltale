package eventbus

import (
	"context"
	"errors"
	"log/slog"
	"sync"
)

// Event is a domain event. Name is its topic, e.g. "errortracker.issue_created"; the publishing module
// owns the struct and the name.
type Event interface {
	EventName() string
}

// Handler receives events of the topics it subscribed to. It runs on the subscription's own goroutine,
// one event at a time, in publish order.
type Handler func(ctx context.Context, e Event)

// Publisher is the side modules that emit events depend on.
type Publisher interface {
	// Publish hands events to every matching subscription. It never drops an event: when a
	// subscription's buffer is full it waits (back-pressure) until there is room or ctx is done.
	Publish(ctx context.Context, events ...Event) error
}

// Subscriber is the side modules that react to events depend on.
type Subscriber interface {
	// Subscribe registers h for the named topics (none = every topic) and returns a function that
	// cancels the subscription after delivering what it already holds.
	Subscribe(h Handler, topics ...string) (cancel func())
}

// Bus is both sides.
type Bus interface {
	Publisher
	Subscriber
}

// ErrClosed is returned by Publish after Close.
var ErrClosed = errors.New("eventbus: closed")

// Memory is the in-process bus (v1). Each subscription has a bounded buffer and one goroutine, so a slow
// handler delays only its own subscription and, once its buffer is full, the publisher.
type Memory struct {
	log    *slog.Logger
	buffer int

	mu     sync.RWMutex
	subs   map[*subscription]struct{}
	closed bool
}

type subscription struct {
	topics map[string]bool // nil = all
	ch     chan Event
	done   chan struct{}
	once   sync.Once
}

// NewMemory returns an in-memory bus whose subscriptions buffer up to buffer events (default 1,024).
func NewMemory(logger *slog.Logger, buffer int) *Memory {
	if logger == nil {
		logger = slog.Default()
	}
	if buffer <= 0 {
		buffer = 1024
	}
	return &Memory{log: logger, buffer: buffer, subs: map[*subscription]struct{}{}}
}

// Subscribe implements Subscriber.
func (m *Memory) Subscribe(h Handler, topics ...string) func() {
	s := &subscription{ch: make(chan Event, m.buffer), done: make(chan struct{})}
	if len(topics) > 0 {
		s.topics = make(map[string]bool, len(topics))
		for _, t := range topics {
			s.topics[t] = true
		}
	}
	go func() {
		defer close(s.done)
		for e := range s.ch {
			m.deliver(h, e)
		}
	}()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		close(s.ch)
		return func() {}
	}
	m.subs[s] = struct{}{}
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		_, ok := m.subs[s]
		delete(m.subs, s)
		m.mu.Unlock()
		if ok {
			s.once.Do(func() { close(s.ch) })
		}
		<-s.done
	}
}

func (m *Memory) deliver(h Handler, e Event) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("eventbus: handler panicked", "event", e.EventName(), "panic", r)
		}
	}()
	h(context.Background(), e)
}

// Publish implements Publisher.
func (m *Memory) Publish(ctx context.Context, events ...Event) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return ErrClosed
	}
	for _, e := range events {
		for s := range m.subs {
			if s.topics != nil && !s.topics[e.EventName()] {
				continue
			}
			select {
			case s.ch <- e:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

// Close stops accepting events and waits until every subscription has handled what it holds, or ctx
// is done.
func (m *Memory) Close(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	subs := make([]*subscription, 0, len(m.subs))
	for s := range m.subs {
		subs = append(subs, s)
		s.once.Do(func() { close(s.ch) })
	}
	m.subs = map[*subscription]struct{}{}
	m.mu.Unlock()
	for _, s := range subs {
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
