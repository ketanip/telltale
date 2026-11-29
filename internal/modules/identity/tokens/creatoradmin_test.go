package tokens

import (
	"context"
	"slices"
	"testing"
)

// fakeRoles is Users with AdminChecker: active users and which of them are admins.
type fakeRoles struct{ active, admin map[int64]bool }

func (f fakeRoles) UserActive(_ context.Context, id int64) (bool, error)  { return f.active[id], nil }
func (f fakeRoles) UserIsAdmin(_ context.Context, id int64) (bool, error) { return f.admin[id], nil }

// S1 (security review 2026-11-29): a token's admin rights follow its creator's current role.
func TestAdminRightsFollowCreator(t *testing.T) {
	roles := fakeRoles{active: map[int64]bool{7: true}, admin: map[int64]bool{7: true}}
	s, _, clk := setup(t, Options{Users: roles})
	in := apiInput()
	in.Scopes = []Scope{ScopeAdmin, ScopeIssuesRead}
	c := mustCreate(t, s, clk, in)

	p, err := s.Authenticate(ctx, c.Secret)
	if err != nil || !p.CreatorAdmin || !p.Has(ScopeAdmin) {
		t.Fatalf("admin creator: %+v %v", p, err)
	}
	roles.admin[7] = false
	s.InvalidateUser(7) // identity calls this after a role change
	p, err = s.Authenticate(ctx, c.Secret)
	if err != nil || p.CreatorAdmin || p.Has(ScopeAdmin) || slices.Contains(p.Scopes, ScopeAdmin) || !p.Has(ScopeIssuesRead) {
		t.Fatalf("demoted creator: %+v %v", p, err)
	}
	if p.Has(ScopeProjectsWrite) {
		t.Fatal("the dropped admin scope still grants other scopes")
	}
}
