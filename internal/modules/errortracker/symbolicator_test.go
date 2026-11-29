package errortracker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/ingest"
)

type captureStore struct {
	mu  sync.Mutex
	evs []*et.PreparedEvent
}

func (c *captureStore) WriteEvents(_ context.Context, evs []*et.PreparedEvent) (et.WriteResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evs = append(c.evs, evs...)
	return et.WriteResult{Inserted: len(evs)}, nil
}

// renameSym "symbolicates" by renaming the function of every frame to "chargeCard".
type renameSym struct{ panic bool }

func (r renameSym) Symbolicate(_ context.Context, e *ingest.EventItem) bool {
	if r.panic {
		e.Payload = []byte("half-written")
		panic("boom")
	}
	var m map[string]any
	_ = json.Unmarshal(e.Payload, &m)
	exc := m["exception"].(map[string]any)["values"].([]any)[0].(map[string]any)
	for _, f := range exc["stacktrace"].(map[string]any)["frames"].([]any) {
		f.(map[string]any)["function"] = "chargeCard"
	}
	e.Payload, _ = json.Marshal(m)
	e.Record.Frame.Function = "chargeCard"
	return true
}

func jsEvent(id string) *ingest.EventItem {
	rec, payload := excEvent("Error", "card declined", frame{Filename: "/app.min.js", Function: "fc", InApp: boolp(true)})
	rec.EventID, rec.Platform = id, "javascript"
	return &ingest.EventItem{UnitMeta: ingest.UnitMeta{ProjectID: 1}, Record: *rec, Payload: payload}
}

func runWriter(t *testing.T, sym et.Symbolicator, units ...ingest.WorkUnit) []*et.PreparedEvent {
	t.Helper()
	store := &captureStore{}
	q := et.NewQueue(10)
	w := et.NewWriter(q, et.WriterDeps{Store: store, Logger: slog.New(slog.DiscardHandler), Symbolicator: sym}, et.WriterConfig{})
	w.Start()
	q.TryEnqueue(units)
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store.evs
}

func TestSymbolicatorRunsBeforeGrouping(t *testing.T) {
	plain, err := et.Prepare(jsEvent("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Group.Version != et.GroupingVersionV1 {
		t.Fatalf("Prepare version %q", plain.Group.Version)
	}

	evs := runWriter(t, nil, jsEvent("0123456789abcdef0123456789abcdef"))
	if len(evs) != 1 || evs[0].Group.Hash != plain.Group.Hash {
		t.Fatal("without a Symbolicator the hash must be the version 1 hash")
	}

	evs = runWriter(t, renameSym{}, jsEvent("0123456789abcdef0123456789abcdef"))
	g := evs[0].Group
	if g.Version != et.GroupingVersion || g.Hash == plain.Group.Hash {
		t.Fatalf("symbolicated grouping %+v", g)
	}
	if want := "frame:f:/app.min.js|fn:chargeCard"; g.Components[len(g.Components)-1] != want {
		t.Errorf("components %v, want original frame %q", g.Components, want)
	}
	if g.Culprit != "/app.min.js in chargeCard" {
		t.Errorf("culprit %q", g.Culprit)
	}
}

func TestSymbolicatorPanicKeepsEvent(t *testing.T) {
	plain, _ := et.Prepare(jsEvent("0123456789abcdef0123456789abcdef"))
	evs := runWriter(t, renameSym{panic: true}, jsEvent("0123456789abcdef0123456789abcdef"))
	if len(evs) != 1 || evs[0].Group.Hash != plain.Group.Hash || evs[0].Group.Version != et.GroupingVersionV1 {
		t.Fatalf("a panicking Symbolicator must leave the event as sent: %+v", evs)
	}
}
