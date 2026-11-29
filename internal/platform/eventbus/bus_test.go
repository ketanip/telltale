package eventbus

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type testEvent struct{ name, v string }

func (e testEvent) EventName() string { return e.name }

func TestPublishDeliversByTopicInOrder(t *testing.T) {
	b := NewMemory(slog.New(slog.DiscardHandler), 2)
	var mu sync.Mutex
	var got, all []string
	cancel := b.Subscribe(func(_ context.Context, e Event) {
		mu.Lock()
		got = append(got, e.(testEvent).v)
		mu.Unlock()
	}, "a")
	b.Subscribe(func(_ context.Context, e Event) {
		mu.Lock()
		all = append(all, e.(testEvent).v)
		mu.Unlock()
	})
	ctx := context.Background()
	for i, n := range []string{"a", "b", "a", "a", "a"} {
		if err := b.Publish(ctx, testEvent{n, string(rune('0' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if want := "0234"; join(got) != want {
		t.Errorf("topic a got %q, want %q", join(got), want)
	}
	if want := "01234"; join(all) != want {
		t.Errorf("all got %q, want %q", join(all), want)
	}
	if err := b.Publish(ctx, testEvent{"a", "x"}); err != ErrClosed {
		t.Errorf("Publish after Close = %v", err)
	}
}

func TestPublishWaitsWhenFullAndHonoursContext(t *testing.T) {
	b := NewMemory(slog.New(slog.DiscardHandler), 1)
	release := make(chan struct{})
	b.Subscribe(func(context.Context, Event) { <-release })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var err error
	for i := 0; i < 5 && err == nil; i++ {
		err = b.Publish(ctx, testEvent{"a", "x"})
	}
	if err != context.DeadlineExceeded {
		t.Fatalf("Publish into a full buffer = %v, want deadline exceeded", err)
	}
	close(release)
	if err := b.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHandlerPanicDoesNotKillSubscription(t *testing.T) {
	b := NewMemory(slog.New(slog.DiscardHandler), 4)
	n := 0
	b.Subscribe(func(_ context.Context, e Event) {
		n++
		if e.(testEvent).v == "boom" {
			panic("boom")
		}
	})
	ctx := context.Background()
	_ = b.Publish(ctx, testEvent{"a", "boom"}, testEvent{"a", "ok"})
	_ = b.Close(ctx)
	if n != 2 {
		t.Errorf("handled %d events, want 2", n)
	}
}

func join(s []string) string {
	out := ""
	for _, x := range s {
		out += x
	}
	return out
}
