package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// compliantPrivacy is a privacy block that meets every floor.
const compliantPrivacy = `privacy:
  scrubbing:
    rule_sets: [passwords, auth_headers, cookies, card_numbers, national_ids, emails]
    ip: drop
`

func parseMode(t *testing.T, mode, extra string) error {
	t.Helper()
	_, err := Parse([]byte("url: http://localhost:7419\ncompliance: {mode: " + mode + "}\n" + extra))
	return err
}

func TestComplianceModeNoneAcceptsDefaults(t *testing.T) {
	if err := parseMode(t, "none", ""); err != nil {
		t.Fatalf("mode none with defaults: %v", err)
	}
	if err := parseMode(t, "none", "privacy: {scrubbing: {enabled: false, rule_sets: [], ip: keep}}\n"); err != nil {
		t.Fatalf("mode none with scrubbing off: %v", err)
	}
}

func TestComplianceUnknownMode(t *testing.T) {
	err := parseMode(t, "soc2", "")
	if err == nil || !strings.Contains(err.Error(), `compliance.mode "soc2" must be one of: none, gdpr, hipaa, strict`) {
		t.Fatalf("err = %v", err)
	}
}

func TestComplianceModeIsCaseInsensitive(t *testing.T) {
	if err := parseMode(t, "HIPAA", compliantPrivacy); err != nil {
		t.Fatalf("HIPAA: %v", err)
	}
}

func TestComplianceModeDefaultsPerMode(t *testing.T) {
	// D29: a mode supplies defaults; with nothing written, the mode's values apply and nothing is customised.
	for _, mode := range []string{ModeGDPR, ModeHIPAA, ModeStrict} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := Parse([]byte("url: http://localhost:7419\ncompliance: {mode: " + mode + "}\n"))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			mf, _ := ComplianceFloors(mode)
			s := cfg.Privacy.Scrubbing
			if !s.On() || !slices.Equal(s.RuleSets, mf.RuleSets) || s.IP != mf.IP {
				t.Fatalf("mode defaults not applied: %+v", s)
			}
			if len(cfg.Compliance.Customised) != 0 {
				t.Fatalf("Customised = %v, want none", cfg.Compliance.Customised)
			}
		})
	}
}

func TestComplianceOverridesAreAllowedAndListed(t *testing.T) {
	// D29: looser values are allowed, never silent.
	cfg, err := Parse([]byte("url: http://localhost:7419\ncompliance: {mode: hipaa}\n" +
		"privacy: {scrubbing: {enabled: false, rule_sets: [passwords], ip: keep}}\n"))
	if err != nil {
		t.Fatalf("overrides must be accepted: %v", err)
	}
	got := strings.Join(cfg.Compliance.Customised, "\n")
	for _, w := range []string{
		"privacy.scrubbing.enabled: false (mode default true)",
		"privacy.scrubbing.rule_sets: without auth_headers, cookies, card_numbers, national_ids, emails",
		"privacy.scrubbing.ip: keep (mode default drop)",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("Customised %q missing %q", got, w)
		}
	}
}

func TestComplianceGDPRAllowsAnonymizeAndStricter(t *testing.T) {
	ok := "privacy: {scrubbing: {rule_sets: [passwords, auth_headers, cookies, card_numbers, emails], ip: anonymize}}\n"
	if err := parseMode(t, "gdpr", ok); err != nil {
		t.Fatalf("gdpr floor exactly: %v", err)
	}
	stricter := "privacy: {scrubbing: {rule_sets: [passwords, auth_headers, cookies, card_numbers, emails, national_ids], ip: drop, fields: [diagnosis]}}\n"
	if err := parseMode(t, "gdpr", stricter); err != nil {
		t.Fatalf("stricter than gdpr: %v", err)
	}
}

func TestComplianceReportsWithOtherErrors(t *testing.T) {
	_, err := Parse([]byte("compliance: {mode: soc2}\nprivacy: {scrubbing: {patterns: ['(']}}\n"))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, w := range []string{"url is required", "patterns[0]", `compliance.mode "soc2"`} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("err %q missing %q", err, w)
		}
	}
}

func TestComplianceFloorsTable(t *testing.T) {
	prev := -1
	for _, m := range ComplianceModes {
		f, ok := ComplianceFloors(m)
		if !ok || f.Mode != m {
			t.Fatalf("ComplianceFloors(%q) = %+v, %v", m, f, ok)
		}
		// Each mode is at least as strict as the one before it.
		if IPStrictness(f.IP) < prev {
			t.Errorf("%s: ip %s looser than the previous mode", m, f.IP)
		}
		prev = IPStrictness(f.IP)
		for _, r := range f.RuleSets {
			if !slices.Contains(AllRuleSets, r) {
				t.Errorf("%s: unknown rule set %q", m, r)
			}
		}
		if slices.Contains(f.Removals, "frame.vars") || slices.Contains(f.Removals, "vars") {
			t.Errorf("%s: frame vars must never be removed (D28)", m)
		}
	}
	none, _ := ComplianceFloors(ModeNone)
	if none.ScrubbingRequired || len(none.RuleSets) != 0 || none.BackupEncryptionRequired || none.TwoFactorRequired {
		t.Errorf("mode none must not require anything: %+v", none)
	}
	h, _ := ComplianceFloors(ModeHIPAA)
	if !h.TwoFactorRequired || !h.BackupEncryptionRequired || h.MaxIdleSignOut != 15*time.Minute ||
		!h.HasRemoval(RemoveRequestData) || h.HasRemoval(RemoveExtra) {
		t.Errorf("hipaa floor: %+v", h)
	}
	s, _ := ComplianceFloors(ModeStrict)
	for _, r := range append(slices.Clone(h.Removals), RemoveExtra, RemoveBreadcrumbData, RemoveUserEmail) {
		if !s.HasRemoval(r) {
			t.Errorf("strict floor lacks removal %s", r)
		}
	}
	if _, ok := ComplianceFloors("soc2"); ok {
		t.Error("unknown mode must not be ok")
	}
	// Returned slices are copies.
	g, _ := ComplianceFloors(ModeGDPR)
	g.RuleSets[0] = "changed"
	if g2, _ := ComplianceFloors(ModeGDPR); g2.RuleSets[0] != RuleSetPasswords {
		t.Error("ComplianceFloors returned a shared slice")
	}
}
