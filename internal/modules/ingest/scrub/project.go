package scrub

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
)

// ProjectRules are the stricter rules a project adds in the UI (D26). They can only add: rule sets, fields and
// patterns are merged with telltale.yml's, and IP handling can only be made stricter. There is deliberately no
// way to express "turn this off".
type ProjectRules struct {
	RuleSets []string // extra built-in rule sets (config.AllRuleSets)
	Fields   []string // extra key names
	Patterns []string // extra RE2 patterns
	IP       string   // "" = as telltale.yml; otherwise must be at least as strict
	// Revision changes whenever the rules change; Projects recompiles when it does.
	Revision int64
}

func (r ProjectRules) empty() bool {
	return len(r.RuleSets) == 0 && len(r.Fields) == 0 && len(r.Patterns) == 0 && r.IP == ""
}

// Extend returns a scrubber with the project's rules added to s. It fails when the rules name an unknown rule
// set, an invalid pattern, or IP handling looser than s (a project cannot weaken telltale.yml).
func (s *Scrubber) Extend(r ProjectRules) (*Scrubber, error) {
	merged := s.src
	merged.RuleSets = slices.Clone(merged.RuleSets)
	merged.Fields = slices.Clone(merged.Fields)
	merged.Patterns = slices.Clone(merged.Patterns)
	for _, rs := range r.RuleSets {
		if !slices.Contains(config.AllRuleSets, rs) {
			return nil, fmt.Errorf("scrub: project rule set %q is unknown", rs)
		}
		if !slices.Contains(merged.RuleSets, rs) {
			merged.RuleSets = append(merged.RuleSets, rs)
		}
	}
	merged.Fields = append(merged.Fields, r.Fields...)
	merged.Patterns = append(merged.Patterns, r.Patterns...)
	if r.IP != "" {
		want := config.IPStrictness(r.IP)
		if want < 0 {
			return nil, fmt.Errorf("scrub: project ip %q must be one of: keep, anonymize, drop", r.IP)
		}
		if want < s.ip {
			return nil, fmt.Errorf("scrub: project ip %s is looser than telltale.yml privacy.scrubbing.ip %s", r.IP, s.src.IP)
		}
		merged.IP = r.IP
	}
	// Project rules turn rule-based scrubbing on for the project even if telltale.yml left it off.
	if !r.empty() && !merged.On() {
		on := true
		merged.Enabled = &on
	}
	return New(config.Privacy{Scrubbing: merged}, s.mode)
}

// ProjectRulesSource gives a project's extra rules (the projects module, through app wiring). ok=false or
// empty rules mean "telltale.yml only". It is called on the hot path and must be cheap (cached).
type ProjectRulesSource interface {
	ProjectRules(ctx context.Context, projectID int64) (rules ProjectRules, ok bool)
}

// Projects is an ingest.Scrubber that applies telltale.yml's rules plus each project's own. Compiled project
// scrubbers are cached per project and rebuilt when ProjectRules.Revision changes. Invalid project rules fall
// back to the base scrubber, which already enforces telltale.yml.
type Projects struct {
	base  *Scrubber
	src   ProjectRulesSource
	cache sync.Map // project id → *projectEntry
}

type projectEntry struct {
	revision int64
	s        *Scrubber
}

var _ ingest.Scrubber = (*Projects)(nil)

// WithProjects wraps base so that projects can add stricter rules.
func WithProjects(base *Scrubber, src ProjectRulesSource) *Projects {
	return &Projects{base: base, src: src}
}

// Scrub implements ingest.Scrubber.
func (p *Projects) Scrub(ctx context.Context, in ingest.ScrubInput) {
	p.For(ctx, in.Key.ProjectID).Payload(in.Type, in.Payload)
}

// For returns the scrubber used for a project.
func (p *Projects) For(ctx context.Context, projectID int64) *Scrubber {
	rules, ok := p.src.ProjectRules(ctx, projectID)
	if !ok || rules.empty() {
		return p.base
	}
	if e, hit := p.cache.Load(projectID); hit {
		if pe := e.(*projectEntry); pe.revision == rules.Revision {
			return pe.s
		}
	}
	s, err := p.base.Extend(rules)
	if err != nil {
		s = p.base
	}
	p.cache.Store(projectID, &projectEntry{revision: rules.Revision, s: s})
	return s
}
