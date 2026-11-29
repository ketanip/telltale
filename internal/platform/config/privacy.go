package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Built-in scrubbing rule sets (ingest spec section 9.2). What each one matches is defined by the scrubber
// (internal/modules/ingest/scrub); config only knows the names.
const (
	RuleSetPasswords   = "passwords"    // keys like password, secret, token, api_key → value replaced
	RuleSetAuthHeaders = "auth_headers" // authorization-style headers and keys; "Bearer …"/"Basic …" values
	RuleSetCookies     = "cookies"      // request.cookies, Cookie / Set-Cookie headers, session-like keys
	RuleSetCardNumbers = "card_numbers" // 13–19 digit runs that pass the Luhn check
	RuleSetNationalIDs = "national_ids" // US SSN for now
	RuleSetEmails      = "emails"       // e-mail addresses in any string value, plus user.email
)

// AllRuleSets lists every built-in rule set, in documentation order.
var AllRuleSets = []string{
	RuleSetPasswords, RuleSetAuthHeaders, RuleSetCookies, RuleSetCardNumbers, RuleSetNationalIDs, RuleSetEmails,
}

// DefaultRuleSets is privacy.scrubbing.rule_sets when scrubbing is switched on in mode none without rule_sets.
var DefaultRuleSets = []string{RuleSetPasswords, RuleSetAuthHeaders, RuleSetCookies, RuleSetCardNumbers}

// IP handling modes, from loosest to strictest.
const (
	IPKeep      = "keep"      // stored as sent (after IP inference, spec 7.5)
	IPAnonymize = "anonymize" // IPv4 /24, IPv6 /48
	IPDrop      = "drop"      // removed
)

// DefaultReplacement replaces a scrubbed value.
const DefaultReplacement = "[Filtered]"

// IPStrictness orders the IP modes: keep 0, anonymize 1, drop 2; -1 for an unknown mode.
func IPStrictness(mode string) int {
	switch mode {
	case IPKeep:
		return 0
	case IPAnonymize:
		return 1
	case IPDrop:
		return 2
	}
	return -1
}

// Privacy holds the `privacy:` section: PII/PHI scrubbing in ingest, before anything is stored (D26, D27,
// ingest spec section 9.2).
type Privacy struct {
	Scrubbing Scrubbing `yaml:"scrubbing"`
}

// Scrubbing is privacy.scrubbing.
type Scrubbing struct {
	// Enabled turns rule-based scrubbing (rule_sets, fields, patterns) on. Default: off in compliance mode
	// none (store everything as sent, D30), on in gdpr/hipaa/strict (D29). `ip` applies either way.
	Enabled *bool `yaml:"enabled"`
	// RuleSets are the built-in sets to apply (AllRuleSets). Not written → the mode's rule sets, or
	// DefaultRuleSets when scrubbing is switched on in mode none; `[]` → none.
	RuleSets []string `yaml:"rule_sets"`
	// Fields are extra key names: an object key that contains one of them (case-insensitive) has its
	// value replaced.
	Fields []string `yaml:"fields"`
	// Patterns are extra regular expressions (Go RE2 syntax); every match inside a string value is
	// replaced.
	Patterns []string `yaml:"patterns"`
	// Replacement is the text a scrubbed value becomes. Default "[Filtered]".
	Replacement string `yaml:"replacement"`
	// IP is keep | anonymize | drop, applied to user.ip_address, session attrs.ip_address,
	// request.env.REMOTE_ADDR and the client-IP request headers. Default: the mode's value (none: keep).
	IP string `yaml:"ip"`
}

// On reports whether rule-based scrubbing is enabled.
func (s Scrubbing) On() bool { return s.Enabled != nil && *s.Enabled }

// HasRuleSet reports whether the named built-in set is enabled.
func (s Scrubbing) HasRuleSet(name string) bool { return s.On() && slices.Contains(s.RuleSets, name) }

func (p *Privacy) applyDefaults(mode string) {
	s := &p.Scrubbing
	mf, ok := ComplianceFloors(mode)
	if !ok { // unknown mode: validateCompliance reports it; default like none
		mf, _ = ComplianceFloors(ModeNone)
	}
	if s.Enabled == nil {
		on := mf.ScrubbingRequired
		s.Enabled = &on
	}
	// nil = key not written; an explicit `rule_sets: []` decodes to an empty, non-nil slice.
	if s.RuleSets == nil {
		switch {
		case len(mf.RuleSets) > 0:
			s.RuleSets = mf.RuleSets // already a copy
		case *s.Enabled:
			s.RuleSets = slices.Clone(DefaultRuleSets)
		default:
			s.RuleSets = []string{}
		}
	}
	for i, r := range s.RuleSets {
		s.RuleSets[i] = strings.ToLower(strings.TrimSpace(r))
	}
	if s.Replacement == "" {
		s.Replacement = DefaultReplacement
	}
	if s.IP == "" {
		s.IP = mf.IP
	}
}

func (p *Privacy) validate() []error {
	var errs []error
	s := p.Scrubbing
	for _, r := range s.RuleSets {
		if !slices.Contains(AllRuleSets, r) {
			errs = append(errs, fmt.Errorf("privacy.scrubbing.rule_sets: unknown rule set %q (known: %s)",
				r, strings.Join(AllRuleSets, ", ")))
		}
	}
	for i, f := range s.Fields {
		if strings.TrimSpace(f) == "" {
			errs = append(errs, fmt.Errorf("privacy.scrubbing.fields[%d] must not be empty", i))
		}
	}
	for i, pat := range s.Patterns {
		if pat == "" {
			errs = append(errs, fmt.Errorf("privacy.scrubbing.patterns[%d] must not be empty", i))
			continue
		}
		if _, err := regexp.Compile(pat); err != nil {
			errs = append(errs, fmt.Errorf("privacy.scrubbing.patterns[%d] is not a valid regular expression: %v", i, err))
		}
	}
	if len(s.Replacement) > 64 {
		errs = append(errs, fmt.Errorf("privacy.scrubbing.replacement must be at most 64 bytes"))
	}
	if IPStrictness(s.IP) < 0 {
		errs = append(errs, fmt.Errorf("privacy.scrubbing.ip %q must be one of: keep, anonymize, drop", s.IP))
	}
	return errs
}
