package tokens

import (
	"fmt"
	"slices"
	"strings"
)

// Scope is one permission a token carries.
type Scope string

// The v1 scopes. "write" implies "read" of the same resource; admin implies every scope.
const (
	ScopeProjectsRead    Scope = "projects:read"
	ScopeProjectsWrite   Scope = "projects:write"
	ScopeIssuesRead      Scope = "issues:read"
	ScopeIssuesWrite     Scope = "issues:write"
	ScopeEventsRead      Scope = "events:read"
	ScopeCommentsWrite   Scope = "comments:write"
	ScopeNotesWrite      Scope = "notes:write"
	ScopeReleasesWrite   Scope = "releases:write"
	ScopeSourcemapsWrite Scope = "sourcemaps:write"
	ScopeMonitorsRead    Scope = "monitors:read"
	ScopeMonitorsWrite   Scope = "monitors:write"
	ScopeAlertsRead      Scope = "alerts:read"
	ScopeAlertsWrite     Scope = "alerts:write"
	ScopeMembersRead     Scope = "members:read"
	ScopeOrgRead         Scope = "org:read"
	ScopeActivityRead    Scope = "activity:read"
	ScopeAdmin           Scope = "admin"
)

// AllScopes is every valid scope, in display order.
var AllScopes = []Scope{
	ScopeProjectsRead, ScopeProjectsWrite,
	ScopeIssuesRead, ScopeIssuesWrite,
	ScopeEventsRead,
	ScopeCommentsWrite, ScopeNotesWrite,
	ScopeReleasesWrite, ScopeSourcemapsWrite,
	ScopeMonitorsRead, ScopeMonitorsWrite,
	ScopeAlertsRead, ScopeAlertsWrite,
	ScopeMembersRead, ScopeOrgRead, ScopeActivityRead,
	ScopeAdmin,
}

// Valid reports whether s is a known scope.
func (s Scope) Valid() bool { return slices.Contains(AllScopes, s) }

// grants reports whether holding s grants want: equal, admin, or resource:write granting resource:read.
func (s Scope) grants(want Scope) bool {
	if s == want || s == ScopeAdmin {
		return true
	}
	res, verb, ok := strings.Cut(string(want), ":")
	return ok && verb == "read" && string(s) == res+":write"
}

// normalizeScopes validates, de-duplicates and sorts into AllScopes order.
func normalizeScopes(in []Scope) ([]Scope, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: at least one scope is required", ErrInvalid)
	}
	out := make([]Scope, 0, len(in))
	for _, s := range AllScopes {
		if slices.Contains(in, s) {
			out = append(out, s)
		}
	}
	for _, s := range in {
		if !s.Valid() {
			return nil, fmt.Errorf("%w: unknown scope %q", ErrInvalid, s)
		}
	}
	return out, nil
}
