package alerts

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/modules/notifications"
)

// Triggers. Issue triggers are built in; monitor triggers are names reserved for Phase 9, whose events
// plug in through RegisterSource (sources.go). Further triggers can be added with RegisterTrigger.
const (
	TriggerIssueCreated   = "issue_created"
	TriggerIssueRegressed = "issue_regressed"
	TriggerIssueUnsnoozed = "issue_unsnoozed"
	// TriggerFrequency fires when an unresolved issue has at least Threshold events within WindowSeconds,
	// counted from issue_hourly_counts (whole hours: the window starts at the hour boundary at or before
	// now − window).
	TriggerFrequency = "frequency"
	// TriggerUserCount fires once per issue when it has affected at least Threshold users.
	TriggerUserCount = "user_count"

	TriggerMonitorMissed    = "monitor_missed"
	TriggerMonitorFailed    = "monitor_failed"
	TriggerMonitorRecovered = "monitor_recovered"
)

// Subject types: what an alert is about.
const (
	SubjectIssue   = "issue"
	SubjectMonitor = "monitor"
)

// IssuePath is the UI path of an issue; %d is issues.id. Links are config.BaseURL() + IssuePath (D19).
const IssuePath = "/issues/%d"

// Limits.
const (
	MinWindowSeconds   = 3600
	MaxWindowSeconds   = 30 * 24 * 3600
	MaxFilterValues    = 20
	MaxChannelsPerRule = 20
)

// TriggerConfig holds the parameters of threshold triggers.
type TriggerConfig struct {
	Threshold     int64 `json:"threshold,omitempty"`
	WindowSeconds int64 `json:"window_seconds,omitempty"`
}

// Filters narrow a rule. Every non-empty filter must match (AND); within one filter any value matches (OR).
// For issues, environments, releases and tags match when the issue has seen that tag value
// (issue_tag_values); levels match the issue level. For other subjects they match the signal's fields.
type Filters struct {
	Environments []string          `json:"environments,omitempty"`
	Levels       []string          `json:"levels,omitempty"`
	Releases     []string          `json:"releases,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
}

// Empty reports whether no filter is set.
func (f Filters) Empty() bool {
	return len(f.Environments) == 0 && len(f.Levels) == 0 && len(f.Releases) == 0 && len(f.Tags) == 0
}

// Rule is an alert rule of a project.
type Rule struct {
	ID        int64
	ProjectID int64
	Name      string
	Trigger   string
	Config    TriggerConfig
	Filters   Filters
	// ChannelIDs are notified when the rule fires; EscalationChannelIDs when it escalates.
	ChannelIDs           []int64
	EscalationChannelIDs []int64
	// People: e-mail at their own address, if their preferences allow (notifications.Preferences).
	NotifyAssignee bool
	NotifyWatchers bool
	NotifyOwners   bool // the users of the project's ownership rules
	// ThrottleSeconds nil = organisation.alert_throttle_seconds: the rule fires at most once per subject in
	// that time.
	ThrottleSeconds *int
	// EscalateAfterSeconds nil = no escalation. Otherwise a fired alert whose issue is still unresolved (or
	// whose monitor has not recovered) that long after is sent once to EscalationChannelIDs.
	EscalateAfterSeconds *int
	Enabled              bool
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// RuleInput creates a rule.
type RuleInput struct {
	ProjectID            int64
	Name                 string
	Trigger              string
	Config               TriggerConfig
	Filters              Filters
	ChannelIDs           []int64
	EscalationChannelIDs []int64
	NotifyAssignee       bool
	NotifyWatchers       bool
	NotifyOwners         bool
	ThrottleSeconds      *int
	EscalateAfterSeconds *int
	Disabled             bool
}

// RuleUpdate changes a rule; nil fields stay. ClearThrottle / ClearEscalation set those back to nil.
type RuleUpdate struct {
	Name                 *string
	Config               *TriggerConfig
	Filters              *Filters
	ChannelIDs           *[]int64
	EscalationChannelIDs *[]int64
	NotifyAssignee       *bool
	NotifyWatchers       *bool
	NotifyOwners         *bool
	ThrottleSeconds      *int
	ClearThrottle        bool
	EscalateAfterSeconds *int
	ClearEscalation      bool
	Enabled              *bool
}

// Signal is something that happened to a subject, from any source: the errortracker events, the threshold
// sweep, or a plugged-in source (Phase 9 monitors). It is the plug-in interface of the engine.
type Signal struct {
	Trigger     string
	ProjectID   int64
	SubjectType string // SubjectIssue | SubjectMonitor
	SubjectID   int64
	// Title is the heading ("Monitor nightly-backup missed a check-in"); for issues it is built from the
	// rule when empty. Headline is the subject's own name or title.
	Title    string
	Headline string
	URL      string // absolute; for issues built from IssuePath when empty
	Level    string // for non-issue subjects: matched by the levels filter
	// Environment, Release and Tags are matched by the filters for non-issue subjects.
	Environment string
	Release     string
	Tags        map[string]string
	Fields      []notifications.Field
	Data        map[string]any
	At          time.Time
	// Resolves marks a recovery (monitor_recovered): pending escalations of the subject are cancelled. A
	// resolving signal still fires rules whose trigger it is (a "recovered" notice).
	Resolves bool
}

var validLevels = map[string]bool{"fatal": true, "error": true, "warning": true, "info": true, "debug": true}

func cleanList(name string, in []string, lower bool) ([]string, error) {
	if len(in) > MaxFilterValues {
		return nil, fmt.Errorf("%w: %s: at most %d values", ErrInvalid, name, MaxFilterValues)
	}
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if lower {
			v = strings.ToLower(v)
		}
		if v == "" || len(v) > 200 {
			return nil, fmt.Errorf("%w: %s: values must be 1-200 characters", ErrInvalid, name)
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out, nil
}

func (f Filters) clean() (Filters, error) {
	var out Filters
	var err error
	if out.Environments, err = cleanList("environments", f.Environments, false); err != nil {
		return out, err
	}
	if out.Releases, err = cleanList("releases", f.Releases, false); err != nil {
		return out, err
	}
	if out.Levels, err = cleanList("levels", f.Levels, true); err != nil {
		return out, err
	}
	for _, l := range out.Levels {
		if !validLevels[l] {
			return out, fmt.Errorf("%w: level %q (fatal, error, warning, info, debug)", ErrInvalid, l)
		}
	}
	if len(f.Tags) > MaxFilterValues {
		return out, fmt.Errorf("%w: tags: at most %d", ErrInvalid, MaxFilterValues)
	}
	for k, v := range f.Tags {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || len(k) > 200 || len(v) > 200 {
			return out, fmt.Errorf("%w: tag keys must be 1-200 characters, values at most 200", ErrInvalid)
		}
		if out.Tags == nil {
			out.Tags = map[string]string{}
		}
		out.Tags[k] = v
	}
	return out, nil
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
