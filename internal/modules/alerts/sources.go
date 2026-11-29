package alerts

import (
	"context"
	"slices"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// SourceFunc maps a domain event of one topic to a signal; ok false ignores the event. It runs on the event
// bus goroutine, so it must only convert (no I/O).
//
// This is how other modules' events become alert triggers without alerts importing them. Phase 9 wires the
// monitor events in the composition root:
//
//	alertsSvc.RegisterSource(monitors.TopicMonitorMissed, func(e eventbus.Event) (alerts.Signal, bool) {
//		m, ok := e.(monitors.MonitorMissed)
//		if !ok {
//			return alerts.Signal{}, false
//		}
//		return alerts.Signal{Trigger: alerts.TriggerMonitorMissed, ProjectID: m.ProjectID,
//			SubjectType: alerts.SubjectMonitor, SubjectID: m.MonitorID, Title: "Missed check-in",
//			Headline: m.Name, URL: baseURL + "/monitors/…", Level: "error", Environment: m.Environment, At: m.At}, true
//	})
//
// MonitorRecovered maps to TriggerMonitorRecovered with Resolves: true, which also cancels pending
// escalations of that monitor.
type SourceFunc func(e eventbus.Event) (Signal, bool)

// RegisterSource maps events of topic to signals. Call before Subscribe; a second registration of a topic
// replaces the first.
func (s *Service) RegisterSource(topic string, fn SourceFunc) {
	s.mu.Lock()
	s.sources[topic] = fn
	s.mu.Unlock()
}

// Subscribe subscribes the engine to every registered topic on the bus and returns the cancel function. The
// handler only converts and enqueues; Run does the work.
func (s *Service) Subscribe(bus eventbus.Subscriber) (cancel func()) {
	s.mu.RLock()
	topics := make([]string, 0, len(s.sources))
	for t := range s.sources {
		topics = append(topics, t)
	}
	s.mu.RUnlock()
	slices.Sort(topics)
	return bus.Subscribe(func(_ context.Context, e eventbus.Event) {
		s.mu.RLock()
		fn := s.sources[e.EventName()]
		s.mu.RUnlock()
		if fn == nil {
			return
		}
		if sig, ok := fn(e); ok {
			s.Enqueue(sig)
		}
	}, topics...)
}

func (s *Service) registerIssueSources() {
	s.sources[errortracker.TopicIssueCreated] = func(e eventbus.Event) (Signal, bool) {
		ev, ok := e.(errortracker.IssueCreated)
		if !ok {
			return Signal{}, false
		}
		var fields []notifications.Field
		if ev.Release != "" {
			fields = append(fields, notifications.Field{Name: "Release", Value: ev.Release})
		}
		return Signal{Trigger: TriggerIssueCreated, ProjectID: ev.ProjectID, SubjectType: SubjectIssue, SubjectID: ev.IssueID,
			Release: ev.Release, Fields: fields, At: ev.FirstSeen, Data: map[string]any{"event_id": ev.EventID}}, true
	}
	s.sources[errortracker.TopicIssueRegressed] = func(e eventbus.Event) (Signal, bool) {
		ev, ok := e.(errortracker.IssueRegressed)
		if !ok {
			return Signal{}, false
		}
		fields := []notifications.Field{{Name: "Was resolved", Value: ev.PreviousResolution}}
		if ev.Release != "" {
			fields = append(fields, notifications.Field{Name: "Release", Value: ev.Release})
		}
		return Signal{Trigger: TriggerIssueRegressed, ProjectID: ev.ProjectID, SubjectType: SubjectIssue, SubjectID: ev.IssueID,
			Release: ev.Release, Fields: fields, At: ev.RegressedAt, Data: map[string]any{"event_id": ev.EventID}}, true
	}
	s.sources[errortracker.TopicIssueUnsnoozed] = func(e eventbus.Event) (Signal, bool) {
		ev, ok := e.(errortracker.IssueUnsnoozed)
		if !ok {
			return Signal{}, false
		}
		return Signal{Trigger: TriggerIssueUnsnoozed, ProjectID: ev.ProjectID, SubjectType: SubjectIssue, SubjectID: ev.IssueID,
			Fields: []notifications.Field{{Name: "Reason", Value: ev.Reason}}, At: ev.UnsnoozedAt}, true
	}
}
