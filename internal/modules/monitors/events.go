package monitors

import "time"

// Topic names of the domain events this module publishes. alerts subscribes to them by name.
const (
	TopicMonitorFailed    = "monitors.monitor_failed"
	TopicMonitorMissed    = "monitors.monitor_missed"
	TopicMonitorTimeout   = "monitors.monitor_timeout"
	TopicMonitorRecovered = "monitors.monitor_recovered"
)

// MonitorEvent is the payload of every monitor event. Status is the monitor's status after the change
// (error, missed, timeout, ok).
type MonitorEvent struct {
	MonitorID  int64
	ProjectID  int64
	Slug       string
	Name       string
	Kind       string // cron | heartbeat | uptime
	Status     string
	PrevStatus string
	CheckInID  int64     // check_ins.id that caused it; 0 for uptime
	ExpectedAt time.Time // the scheduled slot (missed); zero when not known
	Failures   int       // consecutive failures at the time (failing events)
	Reason     string    // uptime: "status 503", "timeout", "dial: ..."; cron: "" or "duration exceeded"
	At         time.Time
}

// MonitorFailed: a check-in reported error (or an uptime check failed) failure_threshold times in a row.
type MonitorFailed struct{ MonitorEvent }

// MonitorMissed: no check-in arrived by slot + margin, failure_threshold times in a row.
type MonitorMissed struct{ MonitorEvent }

// MonitorTimeout: a run stayed in_progress longer than max_runtime, failure_threshold times in a row.
type MonitorTimeout struct{ MonitorEvent }

// MonitorRecovered: a failing monitor had recovery_threshold successful check-ins in a row.
type MonitorRecovered struct{ MonitorEvent }

// EventName implements eventbus.Event.
func (MonitorFailed) EventName() string { return TopicMonitorFailed }

// EventName implements eventbus.Event.
func (MonitorMissed) EventName() string { return TopicMonitorMissed }

// EventName implements eventbus.Event.
func (MonitorTimeout) EventName() string { return TopicMonitorTimeout }

// EventName implements eventbus.Event.
func (MonitorRecovered) EventName() string { return TopicMonitorRecovered }
