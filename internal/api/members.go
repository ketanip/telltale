package api

import (
	"context"
	"net/http"

	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

type membersOut struct {
	Body struct {
		Members []User `json:"members"`
	}
}

type memberIDIn struct {
	UserID int64 `path:"user_id"`
}

type createMemberIn struct {
	Body struct {
		Username    string `json:"username" minLength:"1" maxLength:"100"`
		DisplayName string `json:"display_name,omitempty" maxLength:"100"`
		Email       string `json:"email,omitempty" maxLength:"254"`
		Role        string `json:"role" enum:"admin,member"`
	}
}

type tempPasswordOut struct {
	Body struct {
		Member            *User  `json:"member,omitempty"`
		TemporaryPassword string `json:"temporary_password" doc:"Shown once. The person must change it at the first sign-in."`
	}
}

type updateMemberIn struct {
	UserID int64 `path:"user_id"`
	Body   struct {
		Role        *string `json:"role,omitempty" enum:"admin,member"`
		DisplayName *string `json:"display_name,omitempty" maxLength:"100"`
		Email       *string `json:"email,omitempty" maxLength:"254"`
	}
}

func (a *API) registerMembers() {
	t := tagMembers
	reg(a, op{id: "list-members", method: http.MethodGet, path: "/members", tag: t, acc: read(tokens.ScopeMembersRead),
		summary: "List members (active first)"}, a.listMembers)
	reg(a, op{id: "get-member", method: http.MethodGet, path: "/members/{user_id}", tag: t, acc: read(tokens.ScopeMembersRead),
		summary: "Get a member", errs: []int{http.StatusNotFound}}, a.getMember)
	reg(a, op{id: "create-member", method: http.MethodPost, path: "/members", tag: t, acc: adminSession(), status: http.StatusCreated,
		summary: "Create a member with a temporary password",
		desc:    "Admin only; creating another admin also needs a recent re-authentication. The temporary password is returned once.",
		errs:    []int{http.StatusBadRequest, http.StatusConflict}}, a.createMember)
	reg(a, op{id: "update-member", method: http.MethodPatch, path: "/members/{user_id}", tag: t, acc: sessionOnly(),
		summary: "Change a member's role, display name or e-mail",
		desc:    "Role changes: admin with a recent re-authentication; the last active admin cannot be demoted. Name and e-mail: the person or an admin.",
		errs:    []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict}}, a.updateMember)
	reg(a, op{id: "reset-member-password", method: http.MethodPost, path: "/members/{user_id}/reset-password", tag: t, acc: adminSession(),
		summary: "Give a member a new temporary password", desc: "Signs them out everywhere and lifts a lockout.",
		errs: []int{http.StatusNotFound}}, a.resetPassword)
	reg(a, op{id: "reset-member-2fa", method: http.MethodPost, path: "/members/{user_id}/reset-2fa", tag: t, acc: adminSession(),
		status: http.StatusNoContent, summary: "Remove a member's two-factor (lost device)", errs: []int{http.StatusNotFound}}, a.resetTOTP)
	reg(a, op{id: "deactivate-member", method: http.MethodPost, path: "/members/{user_id}/deactivate", tag: t, acc: adminSession(),
		summary: "Deactivate a member (never deleted; their tokens stop working)",
		errs:    []int{http.StatusNotFound, http.StatusConflict}}, a.deactivate)
	reg(a, op{id: "reactivate-member", method: http.MethodPost, path: "/members/{user_id}/reactivate", tag: t, acc: adminSession(),
		summary: "Let a deactivated member sign in again", errs: []int{http.StatusNotFound}}, a.reactivate)
}

func (a *API) listMembers(ctx context.Context, _ *struct{}) (*membersOut, error) {
	us, err := a.d.Identity.ListUsers(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &membersOut{}
	out.Body.Members = make([]User, 0, len(us))
	for _, u := range us {
		out.Body.Members = append(out.Body.Members, userOut(u))
	}
	return out, nil
}

func (a *API) getMember(ctx context.Context, in *memberIDIn) (*userOutBody, error) {
	u, err := a.d.Identity.GetUser(ctx, in.UserID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &userOutBody{Body: userOut(u)}, nil
}

func (a *API) createMember(ctx context.Context, in *createMemberIn) (*tempPasswordOut, error) {
	b := in.Body
	u, pw, err := a.d.Identity.CreateUser(ctx, callerFrom(ctx).principal(),
		identity.NewUser{Username: b.Username, DisplayName: b.DisplayName, Email: b.Email, Role: identity.Role(b.Role)})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &tempPasswordOut{}
	uo := userOut(u)
	out.Body.Member, out.Body.TemporaryPassword = &uo, pw
	return out, nil
}

func (a *API) updateMember(ctx context.Context, in *updateMemberIn) (*userOutBody, error) {
	p := callerFrom(ctx).principal()
	var u identity.User
	var err error
	if in.Body.DisplayName != nil || in.Body.Email != nil {
		if u, err = a.d.Identity.UpdateProfile(ctx, p, in.UserID,
			identity.ProfileUpdate{DisplayName: in.Body.DisplayName, Email: in.Body.Email}); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	if in.Body.Role != nil {
		if u, err = a.d.Identity.ChangeRole(ctx, p, in.UserID, identity.Role(*in.Body.Role)); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	if u.ID == 0 {
		if u, err = a.d.Identity.GetUser(ctx, in.UserID); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	return &userOutBody{Body: userOut(u)}, nil
}

func (a *API) resetPassword(ctx context.Context, in *memberIDIn) (*tempPasswordOut, error) {
	pw, err := a.d.Identity.ResetPassword(ctx, callerFrom(ctx).principal(), in.UserID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &tempPasswordOut{}
	out.Body.TemporaryPassword = pw
	return out, nil
}

func (a *API) resetTOTP(ctx context.Context, in *memberIDIn) (*noContent, error) {
	if err := a.d.Identity.ResetTOTP(ctx, callerFrom(ctx).principal(), in.UserID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) deactivate(ctx context.Context, in *memberIDIn) (*userOutBody, error) {
	u, err := a.d.Identity.Deactivate(ctx, callerFrom(ctx).principal(), in.UserID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &userOutBody{Body: userOut(u)}, nil
}

func (a *API) reactivate(ctx context.Context, in *memberIDIn) (*userOutBody, error) {
	u, err := a.d.Identity.Reactivate(ctx, callerFrom(ctx).principal(), in.UserID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &userOutBody{Body: userOut(u)}, nil
}
