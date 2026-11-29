package config

import (
	"slices"
	"strings"
	"testing"
)

func TestPrivacyDefaults(t *testing.T) {
	// Mode none (the default) stores everything as sent: no scrubbing, IPs kept (D30).
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	s := cfg.Privacy.Scrubbing
	if s.On() || len(s.RuleSets) != 0 || s.IP != IPKeep ||
		s.Replacement != DefaultReplacement || len(s.Fields) != 0 || len(s.Patterns) != 0 {
		t.Fatalf("mode none must not scrub: %+v", s)
	}
	if cfg.Compliance.Mode != ModeNone || len(cfg.Compliance.Customised) != 0 {
		t.Fatalf("compliance = %+v, want none with no customisation", cfg.Compliance)
	}
}

func TestPrivacyEnabledInModeNoneUsesDefaultRuleSets(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\nprivacy: {scrubbing: {enabled: true}}\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	s := cfg.Privacy.Scrubbing
	if !s.On() || !slices.Equal(s.RuleSets, DefaultRuleSets) {
		t.Fatalf("scrubbing switched on without rule_sets: %+v", s)
	}
	// The default slice must not alias the package variable.
	s.RuleSets[0] = "changed"
	if DefaultRuleSets[0] != RuleSetPasswords {
		t.Fatal("DefaultRuleSets was modified through a parsed config")
	}
}

func TestPrivacyExplicitValues(t *testing.T) {
	cfg, err := Parse([]byte(`url: http://localhost:7419
privacy:
  scrubbing:
    enabled: false
    rule_sets: []
    fields: [ssn_last4, " Diagnosis "]
    patterns: ['MRN-\d{6}']
    replacement: "***"
    ip: drop
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	s := cfg.Privacy.Scrubbing
	if s.On() || s.RuleSets == nil || len(s.RuleSets) != 0 || s.IP != IPDrop || s.Replacement != "***" ||
		len(s.Fields) != 2 || len(s.Patterns) != 1 {
		t.Fatalf("explicit values not kept: %+v", s)
	}
	if s.HasRuleSet(RuleSetPasswords) {
		t.Fatal("HasRuleSet true with scrubbing off")
	}
}

func TestPrivacyRuleSetNamesAreNormalised(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\nprivacy: {scrubbing: {rule_sets: [' Emails', PASSWORDS]}}\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !slices.Equal(cfg.Privacy.Scrubbing.RuleSets, []string{RuleSetEmails, RuleSetPasswords}) {
		t.Fatalf("rule_sets = %v", cfg.Privacy.Scrubbing.RuleSets)
	}
}

func TestPrivacyValidation(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want []string
	}{
		"unknown rule set": {"privacy: {scrubbing: {rule_sets: [passwords, ssn]}}", []string{`unknown rule set "ssn"`}},
		"bad pattern":      {"privacy: {scrubbing: {patterns: ['a(b']}}", []string{"privacy.scrubbing.patterns[0] is not a valid regular expression"}},
		"empty pattern":    {"privacy: {scrubbing: {patterns: ['']}}", []string{"privacy.scrubbing.patterns[0] must not be empty"}},
		"empty field":      {"privacy: {scrubbing: {fields: [ok, ' ']}}", []string{"privacy.scrubbing.fields[1] must not be empty"}},
		"bad ip":           {"privacy: {scrubbing: {ip: hash}}", []string{`privacy.scrubbing.ip "hash"`}},
		"long replacement": {"privacy: {scrubbing: {replacement: '" + strings.Repeat("x", 65) + "'}}", []string{"replacement must be at most 64 bytes"}},
		"unknown key":      {"privacy: {scrubbing: {rulesets: [passwords]}}", []string{"rulesets"}},
		"all at once": {"privacy: {scrubbing: {rule_sets: [nope], patterns: ['('], ip: maybe}}",
			[]string{"unknown rule set", "patterns[0]", `ip "maybe"`}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte("url: http://localhost:7419\n" + tc.yaml + "\n"))
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err %q missing %q", err, w)
				}
			}
		})
	}
}

func TestIPStrictness(t *testing.T) {
	if !(IPStrictness(IPKeep) < IPStrictness(IPAnonymize) && IPStrictness(IPAnonymize) < IPStrictness(IPDrop)) {
		t.Fatal("IP modes not ordered keep < anonymize < drop")
	}
	if IPStrictness("other") != -1 {
		t.Fatal("unknown mode must be -1")
	}
}
