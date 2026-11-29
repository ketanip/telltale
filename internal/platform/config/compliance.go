package config

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Compliance modes (D26). Presets of defaults only: provided as is, never "compliant" or "certified"; the operator
// alone is responsible.
const (
	ModeNone   = "none"
	ModeGDPR   = "gdpr"
	ModeHIPAA  = "hipaa"
	ModeStrict = "strict"
)

// ComplianceModes lists the modes from loosest to strictest.
var ComplianceModes = []string{ModeNone, ModeGDPR, ModeHIPAA, ModeStrict}

// Compliance holds the `compliance:` section: the preset mode none|gdpr|hipaa|strict (D26).
//
// none (the default) stores everything exactly as sent: no scrubbing, IPs kept, no fields removed (D30).
// gdpr/hipaa/strict supply default values (ComplianceFloors); any single value may be overridden in its own
// section, looser or stricter (D29). Overrides are never silent: Customised lists them for startup logs,
// doctor, the UI and the activity log.
type Compliance struct {
	Mode string `yaml:"mode"`

	// Customised lists the settings that differ from the mode's defaults, e.g.
	// "privacy.scrubbing.ip: keep (mode default drop)". Computed at load; not read from the file.
	Customised []string `yaml:"-"`
}

func (c *Compliance) applyDefaults() {
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	if c.Mode == "" {
		c.Mode = ModeNone
	}
}

// Ingest removals a mode applies on top of the rule sets (ingest spec 9.2 "Extra removals"). Paths are in the
// normalised event payload. Frame `vars` are never removed (D28): they are scrubbed like any other field.
const (
	RemoveRequestData        = "request.data"
	RemoveRequestCookies     = "request.cookies"
	RemoveRequestQueryValues = "request.query_string values" // values replaced, parameter names kept
	RemoveUserUsername       = "user.username"
	RemoveUserName           = "user.name"
	RemoveUserGeo            = "user.geo"
	RemoveExtra              = "extra"
	RemoveBreadcrumbData     = "breadcrumbs.data"
	RemoveUserEmail          = "user.email"
)

// ComplianceFloor holds the default values of one compliance mode (D29: defaults, overridable). Zero values mean
// "no requirement".
//
// Only the privacy part exists in telltale.yml today and is enforced by validateCompliance. The rest is the
// fixed table later tasks check when their sections land (backup.encryption, auth/sessions, retention):
// each such task adds its check to validateCompliance using these values, so the floors live in one place.
type ComplianceFloor struct {
	Mode string

	// Privacy (enforced now: privacy.scrubbing).
	ScrubbingRequired bool     // privacy.scrubbing.enabled must be true
	RuleSets          []string // privacy.scrubbing.rule_sets must include all of these
	IP                string   // privacy.scrubbing.ip must be at least this strict (IPStrictness)
	Removals          []string // ingest removes these fields itself in this mode (not configurable)

	// Later sections (not enforced yet; the tasks that add the keys enforce them).
	BackupEncryptionRequired bool          // backup.encryption must be configured (Litestream replica encryption)
	TwoFactorRequired        bool          // 2FA (TOTP) required for every user (D24)
	MaxIdleSignOut           time.Duration // session idle timeout must be at most this; 0 = no limit
	MaxSessionLifetime       time.Duration // absolute session timeout must be at most this; 0 = no limit
	MinPasswordLength        int           // minimum password length must be at least this; 0 = none
	MaxEventRetention        time.Duration // event retention (org default and every project) at most this; 0 = no limit
}

var hipaaRemovals = []string{
	RemoveRequestData, RemoveRequestCookies, RemoveRequestQueryValues,
	RemoveUserUsername, RemoveUserName, RemoveUserGeo,
}

var complianceFloors = map[string]ComplianceFloor{
	ModeNone: {
		Mode: ModeNone,
		IP:   IPKeep,
	},
	ModeGDPR: {
		Mode:              ModeGDPR,
		ScrubbingRequired: true,
		RuleSets: []string{RuleSetPasswords, RuleSetAuthHeaders, RuleSetCookies, RuleSetCardNumbers,
			RuleSetEmails},
		IP:                       IPAnonymize,
		BackupEncryptionRequired: true,
		MaxIdleSignOut:           60 * time.Minute,
		MaxSessionLifetime:       7 * 24 * time.Hour,
		MinPasswordLength:        12,
		MaxEventRetention:        365 * 24 * time.Hour,
	},
	ModeHIPAA: {
		Mode:                     ModeHIPAA,
		ScrubbingRequired:        true,
		RuleSets:                 AllRuleSets,
		IP:                       IPDrop,
		Removals:                 hipaaRemovals,
		BackupEncryptionRequired: true,
		TwoFactorRequired:        true,
		MaxIdleSignOut:           15 * time.Minute,
		MaxSessionLifetime:       12 * time.Hour,
		MinPasswordLength:        12,
		MaxEventRetention:        90 * 24 * time.Hour,
	},
	ModeStrict: {
		Mode:                     ModeStrict,
		ScrubbingRequired:        true,
		RuleSets:                 AllRuleSets,
		IP:                       IPDrop,
		Removals:                 append(slices.Clone(hipaaRemovals), RemoveExtra, RemoveBreadcrumbData, RemoveUserEmail),
		BackupEncryptionRequired: true,
		TwoFactorRequired:        true,
		MaxIdleSignOut:           15 * time.Minute,
		MaxSessionLifetime:       8 * time.Hour,
		MinPasswordLength:        14,
		MaxEventRetention:        30 * 24 * time.Hour,
	},
}

// ComplianceFloors returns the floor of a mode. ok is false for an unknown mode. The slices are copies.
func ComplianceFloors(mode string) (f ComplianceFloor, ok bool) {
	f, ok = complianceFloors[mode]
	f.RuleSets = slices.Clone(f.RuleSets)
	f.Removals = slices.Clone(f.Removals)
	return f, ok
}

// HasRemoval reports whether the floor removes the given field (one of the Remove* constants).
func (f ComplianceFloor) HasRemoval(r string) bool { return slices.Contains(f.Removals, r) }

// validateCompliance checks the mode name and records every setting that differs from the mode's defaults in
// c.Compliance.Customised (D29: overrides are allowed, never silent). Later sections (backup encryption, auth,
// retention) add their comparisons here from the same ComplianceFloor.
func (c *Config) validateCompliance() []error {
	mode := c.Compliance.Mode
	mf, ok := ComplianceFloors(mode)
	if !ok {
		return []error{fmt.Errorf("compliance.mode %q must be one of: %s", mode, strings.Join(ComplianceModes, ", "))}
	}
	c.Compliance.Customised = nil
	if mode == ModeNone {
		return nil // none has no defaults to differ from (D30)
	}
	s := c.Privacy.Scrubbing
	note := func(format string, a ...any) {
		c.Compliance.Customised = append(c.Compliance.Customised, fmt.Sprintf(format, a...))
	}
	if mf.ScrubbingRequired && !s.On() {
		note("privacy.scrubbing.enabled: false (mode default true)")
	}
	var missing []string
	for _, r := range mf.RuleSets {
		if !slices.Contains(s.RuleSets, r) {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		note("privacy.scrubbing.rule_sets: without %s (mode default [%s])", strings.Join(missing, ", "), strings.Join(mf.RuleSets, ", "))
	}
	if s.IP != mf.IP {
		note("privacy.scrubbing.ip: %s (mode default %s)", s.IP, mf.IP)
	}
	return nil
}
