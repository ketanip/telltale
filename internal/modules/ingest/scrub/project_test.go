package scrub

import (
	"context"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
)

type fakeRules map[int64]ProjectRules

func (f fakeRules) ProjectRules(_ context.Context, id int64) (ProjectRules, bool) {
	r, ok := f[id]
	return r, ok
}

func TestExtendOnlyAdds(t *testing.T) {
	base := mustNew(t, []string{config.RuleSetPasswords}, config.ModeNone, func(c *config.Scrubbing) { c.IP = config.IPAnonymize })
	ext, err := base.Extend(ProjectRules{RuleSets: []string{config.RuleSetEmails}, Fields: []string{"diagnosis"},
		Patterns: []string{`MRN-\d+`}, IP: config.IPDrop})
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	got := scrubEvent(t, ext, `{"user":{"ip_address":"203.0.113.7"},"extra":{"password":"p","diagnosis":"d","m":"MRN-1 jane.doe@example.com"}}`)
	assertJSON(t, got, `{"user":{},"extra":{"password":"[Filtered]","diagnosis":"[Filtered]","m":"[Filtered] [Filtered]"}}`)
	// The base is unchanged.
	got = scrubEvent(t, base, `{"user":{"ip_address":"203.0.113.7"},"extra":{"diagnosis":"d"}}`)
	assertJSON(t, got, `{"user":{"ip_address":"203.0.113.0"},"extra":{"diagnosis":"d"}}`)

	for name, r := range map[string]ProjectRules{
		"looser ip":   {IP: config.IPKeep},
		"unknown set": {RuleSets: []string{"nope"}},
		"bad pattern": {Patterns: []string{"("}},
		"bad ip":      {IP: "hash"},
	} {
		if _, err := base.Extend(r); err == nil {
			t.Errorf("%s: Extend accepted %+v", name, r)
		}
	}
}

func TestExtendTurnsScrubbingOnForTheProject(t *testing.T) {
	base := mustNew(t, nil, config.ModeNone, func(c *config.Scrubbing) { off := false; c.Enabled = &off })
	ext, err := base.Extend(ProjectRules{Fields: []string{"diagnosis"}})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, scrubEvent(t, ext, `{"extra":{"diagnosis":"d"}}`), `{"extra":{"diagnosis":"[Filtered]"}}`)
}

func TestProjectsRouter(t *testing.T) {
	base := mustNew(t, []string{config.RuleSetPasswords}, config.ModeNone, nil)
	src := fakeRules{
		2: {Fields: []string{"diagnosis"}, Revision: 1},
		3: {IP: config.IPKeep},                    // invalid (would loosen nothing, but keep == base keep is fine)
		4: {Patterns: []string{"("}, Revision: 7}, // invalid: falls back to base
	}
	p := WithProjects(base, src)
	ctx := context.Background()
	run := func(pid int64, in string) map[string]any {
		m := decode(t, in)
		p.Scrub(ctx, ingest.ScrubInput{Key: ingest.KeyInfo{ProjectID: pid}, Type: ingest.ItemEvent, Payload: m})
		return m
	}
	in := `{"extra":{"password":"p","diagnosis":"d"}}`
	assertJSON(t, run(1, in), `{"extra":{"password":"[Filtered]","diagnosis":"d"}}`)
	assertJSON(t, run(2, in), `{"extra":{"password":"[Filtered]","diagnosis":"[Filtered]"}}`)
	assertJSON(t, run(4, in), `{"extra":{"password":"[Filtered]","diagnosis":"d"}}`)

	first := p.For(ctx, 2)
	if p.For(ctx, 2) != first {
		t.Error("compiled project scrubber not cached")
	}
	src[2] = ProjectRules{Fields: []string{"diagnosis", "allergy"}, Revision: 2}
	if p.For(ctx, 2) == first {
		t.Error("project scrubber not rebuilt after a revision change")
	}
	assertJSON(t, run(2, `{"extra":{"allergy":"a"}}`), `{"extra":{"allergy":"[Filtered]"}}`)
	if p.For(ctx, 1) != base || p.For(ctx, 4) != base {
		t.Error("projects without (valid) rules must use the base scrubber")
	}
}
