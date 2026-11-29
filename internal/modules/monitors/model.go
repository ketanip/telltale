package monitors

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// Errors. Callers map them to HTTP/MCP codes.
var (
	ErrNotFound = errors.New("monitors: not found")
	ErrInvalid  = errors.New("monitors: invalid request")
	ErrConflict = errors.New("monitors: conflict")
	ErrLimit    = errors.New("monitors: limit reached")
)

// Kinds.
const (
	KindCron      = "cron"
	KindHeartbeat = "heartbeat"
	KindUptime    = "uptime"
)

// Statuses (monitors.status). ok/error/missed/timeout are health; paused/disabled are operator states.
const (
	StatusOK       = "ok"
	StatusError    = "error"
	StatusMissed   = "missed"
	StatusTimeout  = "timeout"
	StatusPaused   = "paused"
	StatusDisabled = "disabled"
)

// Check-in statuses (check_ins.status).
const (
	CheckInProgress = "in_progress"
	CheckInOK       = "ok"
	CheckInError    = "error"
	CheckInMissed   = "missed"
	CheckInTimeout  = "timeout"
)

// Schedule types and units.
const (
	ScheduleCrontab  = "crontab"
	ScheduleInterval = "interval"
)

var intervalUnits = map[string]bool{"year": true, "month": true, "week": true, "day": true, "hour": true, "minute": true}

// Defaults (Sentry's for cron monitors). Uptime monitors default to 3 failures before they fail, so one
// dropped request does not page anyone.
const (
	DefaultCheckinMargin       = 1  // minutes
	DefaultMaxRuntime          = 30 // minutes
	DefaultFailureThreshold    = 1
	DefaultUptimeFailures      = 3
	DefaultRecoveryThreshold   = 1
	DefaultUptimeInterval      = 60 // seconds
	DefaultUptimeTimeout       = 10 * time.Second
	MinUptimeIntervalSeconds   = 30
	MaxUptimeIntervalSeconds   = 86400
	maxMinutes                 = 40320 // 28 days, the CHECK on checkin_margin / max_runtime
	maxThreshold               = 720
	maxSlug                    = 50
	maxName                    = 100
	maxURL                     = 2048
	defaultCheckInPage         = 50
	maxCheckInPage             = 500
	heartbeatDefaultIntervalMn = 60
)

// Schedule is a crontab ("0 2 * * *", also @hourly/@daily) or an interval (Value Unit). Uptime monitors
// use an interval in seconds (Unit "second").
type Schedule struct {
	Type    string `json:"type"`
	Crontab string `json:"crontab,omitempty"`
	Value   int64  `json:"value,omitempty"`
	Unit    string `json:"unit,omitempty"`
}

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

func (s Schedule) validate(kind string) error {
	switch s.Type {
	case ScheduleCrontab:
		if kind != KindCron {
			return fmt.Errorf("%w: only cron monitors take a crontab schedule", ErrInvalid)
		}
		c := strings.TrimSpace(s.Crontab)
		if c == "" || len(c) > 100 {
			return fmt.Errorf("%w: crontab must be 1-100 characters", ErrInvalid)
		}
		if _, err := cronParser.Parse(c); err != nil {
			return fmt.Errorf("%w: crontab %q: %v", ErrInvalid, c, err)
		}
	case ScheduleInterval:
		if kind == KindUptime {
			if s.Unit != "second" || s.Value < MinUptimeIntervalSeconds || s.Value > MaxUptimeIntervalSeconds {
				return fmt.Errorf("%w: uptime interval must be %d-%d seconds", ErrInvalid, MinUptimeIntervalSeconds, MaxUptimeIntervalSeconds)
			}
			return nil
		}
		if !intervalUnits[s.Unit] {
			return fmt.Errorf("%w: interval unit must be minute, hour, day, week, month or year", ErrInvalid)
		}
		if s.Value < 1 || s.Value > 1_000_000 {
			return fmt.Errorf("%w: interval value must be 1-1000000", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: schedule type must be crontab or interval", ErrInvalid)
	}
	return nil
}

// Next returns the first scheduled time strictly after t, in loc (crontab) or t + interval.
func (s Schedule) Next(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	switch s.Type {
	case ScheduleCrontab:
		sch, err := cronParser.Parse(strings.TrimSpace(s.Crontab))
		if err != nil {
			return time.Time{}
		}
		return sch.Next(t.In(loc)).UTC()
	default:
		n := int(s.Value)
		switch s.Unit {
		case "second":
			return t.Add(time.Duration(n) * time.Second)
		case "minute":
			return t.Add(time.Duration(n) * time.Minute)
		case "hour":
			return t.Add(time.Duration(n) * time.Hour)
		case "day":
			return t.AddDate(0, 0, n)
		case "week":
			return t.AddDate(0, 0, 7*n)
		case "month":
			return t.AddDate(0, n, 0)
		case "year":
			return t.AddDate(n, 0, 0)
		}
	}
	return time.Time{}
}

// Uptime is an uptime monitor's request.
type Uptime struct {
	URL    string `json:"url"`
	Method string `json:"method"` // GET (default), HEAD, POST
	// ExpectedStatus is the status code that counts as up; 0 = any 2xx.
	ExpectedStatus  int           `json:"expected_status,omitempty"`
	Timeout         time.Duration `json:"timeout"`
	FollowRedirects bool          `json:"follow_redirects"`
}

// UptimeResult is the last uptime check.
type UptimeResult struct {
	StatusCode int    `json:"status_code,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Monitor is one monitor.
type Monitor struct {
	ID                   int64
	ProjectID            int64
	Slug                 string
	Name                 string
	Kind                 string
	Status               string
	Schedule             Schedule
	Timezone             string
	CheckinMargin        int // minutes
	MaxRuntime           int // minutes
	FailureThreshold     int
	RecoveryThreshold    int
	ConsecutiveFailures  int
	ConsecutiveSuccesses int
	LastCheckInAt        *time.Time
	LastCheckInStatus    string
	NextExpectedAt       *time.Time
	NextDueAt            *time.Time
	Uptime               *Uptime
	UptimeLastResult     UptimeResult
	PingToken            string // heartbeat monitors only
	BadgeToken           string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// Failing reports whether the monitor is in a failing health state.
func (m *Monitor) Failing() bool {
	return m.Status == StatusError || m.Status == StatusMissed || m.Status == StatusTimeout
}

// Active reports whether the monitor takes check-ins (not paused or disabled).
func (m *Monitor) Active() bool { return m.Status != StatusPaused && m.Status != StatusDisabled }

func (m *Monitor) location() *time.Location {
	if loc, err := time.LoadLocation(m.Timezone); err == nil {
		return loc
	}
	return time.UTC
}

// margin is the check-in margin as a duration; at least one minute (Sentry).
func (m *Monitor) margin() time.Duration {
	return time.Duration(max(m.CheckinMargin, 1)) * time.Minute
}

// Input creates or replaces a monitor's settings. Zero numbers take the defaults.
type Input struct {
	Slug              string
	Name              string
	Kind              string // create only; ignored on update
	Schedule          Schedule
	Timezone          string // IANA; "" = UTC
	CheckinMargin     int
	MaxRuntime        int
	FailureThreshold  int
	RecoveryThreshold int
	Uptime            *Uptime // uptime monitors only
}

func (in *Input) normalize(kind string, maxTimeout time.Duration) error {
	in.Slug = strings.TrimSpace(in.Slug)
	if n := len(in.Slug); n < 1 || n > maxSlug || strings.Trim(in.Slug, "abcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
		return fmt.Errorf("%w: slug must be 1-%d characters of a-z, 0-9, _ and -", ErrInvalid, maxSlug)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		in.Name = in.Slug
	}
	if len(in.Name) > maxName {
		return fmt.Errorf("%w: name must be at most %d characters", ErrInvalid, maxName)
	}
	switch kind {
	case KindCron, KindHeartbeat, KindUptime:
	default:
		return fmt.Errorf("%w: kind must be cron, heartbeat or uptime", ErrInvalid)
	}
	if kind == KindUptime && in.Schedule.Type == "" {
		in.Schedule = Schedule{Type: ScheduleInterval, Value: DefaultUptimeInterval, Unit: "second"}
	}
	if kind == KindHeartbeat && in.Schedule.Type == "" {
		in.Schedule = Schedule{Type: ScheduleInterval, Value: heartbeatDefaultIntervalMn, Unit: "minute"}
	}
	in.Schedule.Crontab = strings.TrimSpace(in.Schedule.Crontab)
	if in.Schedule.Type == ScheduleCrontab {
		in.Schedule.Value, in.Schedule.Unit = 0, ""
	} else {
		in.Schedule.Crontab = ""
	}
	if err := in.Schedule.validate(kind); err != nil {
		return err
	}
	in.Timezone = strings.TrimSpace(in.Timezone)
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil || len(in.Timezone) > 64 {
		return fmt.Errorf("%w: unknown time zone %q", ErrInvalid, in.Timezone)
	}
	def := func(v *int, d, lo, hi int, name string) error {
		if *v == 0 {
			*v = d
		}
		if *v < lo || *v > hi {
			return fmt.Errorf("%w: %s must be %d-%d", ErrInvalid, name, lo, hi)
		}
		return nil
	}
	failures := DefaultFailureThreshold
	if kind == KindUptime {
		failures = DefaultUptimeFailures
	}
	if err := errors.Join(
		def(&in.CheckinMargin, DefaultCheckinMargin, 0, maxMinutes, "checkin_margin"),
		def(&in.MaxRuntime, DefaultMaxRuntime, 1, maxMinutes, "max_runtime"),
		def(&in.FailureThreshold, failures, 1, maxThreshold, "failure_threshold"),
		def(&in.RecoveryThreshold, DefaultRecoveryThreshold, 1, maxThreshold, "recovery_threshold"),
	); err != nil {
		return err
	}
	if kind != KindUptime {
		if in.Uptime != nil {
			return fmt.Errorf("%w: only uptime monitors take an uptime request", ErrInvalid)
		}
		return nil
	}
	if in.Uptime == nil {
		return fmt.Errorf("%w: an uptime monitor needs a url", ErrInvalid)
	}
	u := *in.Uptime
	u.URL = strings.TrimSpace(u.URL)
	pu, err := url.Parse(u.URL)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" || len(u.URL) > maxURL {
		return fmt.Errorf("%w: uptime url must be an absolute http(s) URL of at most %d characters", ErrInvalid, maxURL)
	}
	if pu.User != nil {
		return fmt.Errorf("%w: uptime url must not carry a user name or password", ErrInvalid)
	}
	u.Method = strings.ToUpper(strings.TrimSpace(u.Method))
	if u.Method == "" {
		u.Method = "GET"
	}
	if u.Method != "GET" && u.Method != "HEAD" && u.Method != "POST" {
		return fmt.Errorf("%w: uptime method must be GET, HEAD or POST", ErrInvalid)
	}
	if u.ExpectedStatus != 0 && (u.ExpectedStatus < 100 || u.ExpectedStatus > 599) {
		return fmt.Errorf("%w: expected status must be 100-599", ErrInvalid)
	}
	if u.Timeout == 0 {
		u.Timeout = min(DefaultUptimeTimeout, maxTimeout)
	}
	if u.Timeout < 100*time.Millisecond || u.Timeout > maxTimeout {
		return fmt.Errorf("%w: uptime timeout must be 100ms-%s", ErrInvalid, maxTimeout)
	}
	if u.Timeout >= time.Duration(in.Schedule.Value)*time.Second {
		return fmt.Errorf("%w: uptime timeout must be shorter than the interval", ErrInvalid)
	}
	in.Uptime = &u
	return nil
}
