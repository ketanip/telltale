package api

import (
	"context"
	"net/http"
	"time"

	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
)

type actorT = activity.Actor

// Comment is one comment of an issue's thread. AuthorType agent marks an agent's comment (D18).
type Comment struct {
	ID         int64      `json:"id"`
	IssueID    int64      `json:"issue_id"`
	AuthorType string     `json:"author_type" enum:"user,agent"`
	AuthorID   int64      `json:"author_id"`
	AuthorName string     `json:"author_name"`
	Body       string     `json:"body"`
	CreatedAt  time.Time  `json:"created_at"`
	EditedAt   *time.Time `json:"edited_at,omitempty"`
}

func commentOut(c workflow.Comment) Comment {
	return Comment{ID: c.ID, IssueID: c.IssueID, AuthorType: string(c.AuthorType), AuthorID: c.AuthorID,
		AuthorName: c.AuthorName, Body: c.Body, CreatedAt: c.CreatedAt.UTC(), EditedAt: tptr(c.EditedAt)}
}

type commentsOut struct {
	Body struct {
		Comments []Comment `json:"comments"`
	}
}

type commentOutBody struct{ Body Comment }

type addCommentIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		Body string `json:"body" minLength:"1" maxLength:"20000"`
	}
}

type commentIDIn struct {
	CommentID int64 `path:"comment_id"`
}

type editCommentIn struct {
	CommentID int64 `path:"comment_id"`
	Body      struct {
		Body string `json:"body" minLength:"1" maxLength:"20000"`
	}
}

type watchersOut struct {
	Body struct {
		UserIDs []int64 `json:"user_ids"`
	}
}

func (a *API) registerComments() {
	t := tagComments
	cw := tokens.ScopeCommentsWrite
	reg(a, op{id: "list-comments", method: http.MethodGet, path: "/issues/{issue}/comments", tag: t, acc: read(tokens.ScopeIssuesRead),
		summary: "List an issue's comments, oldest first", errs: []int{http.StatusNotFound}}, a.listComments)
	reg(a, op{id: "add-comment", method: http.MethodPost, path: "/issues/{issue}/comments", tag: t, acc: write(cw, "issue.comment"),
		status: http.StatusCreated, summary: "Comment on an issue",
		desc: "Approval-mode agents may comment without approval.", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.addComment)
	reg(a, op{id: "edit-comment", method: http.MethodPatch, path: "/comments/{comment_id}", tag: t, acc: write(cw, "issue.comment_edit"),
		status: http.StatusNoContent, summary: "Change my comment", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.editComment)
	reg(a, op{id: "delete-comment", method: http.MethodDelete, path: "/comments/{comment_id}", tag: t, acc: write(cw, "issue.comment_delete"),
		status: http.StatusNoContent, summary: "Delete my comment", errs: []int{http.StatusNotFound}}, a.deleteComment)
	reg(a, op{id: "list-watchers", method: http.MethodGet, path: "/issues/{issue}/watchers", tag: t, acc: read(tokens.ScopeIssuesRead),
		summary: "Who watches an issue (user ids)", errs: []int{http.StatusNotFound}}, a.watchers)
	reg(a, op{id: "watch-issue", method: http.MethodPut, path: "/issues/{issue}/watch", tag: t,
		acc: write(tokens.ScopeIssuesWrite, "issue.watch"), summary: "Watch an issue (people only)",
		errs: []int{http.StatusNotFound}}, a.watch)
	reg(a, op{id: "unwatch-issue", method: http.MethodDelete, path: "/issues/{issue}/watch", tag: t,
		acc: write(tokens.ScopeIssuesWrite, "issue.unwatch"), summary: "Stop watching an issue",
		errs: []int{http.StatusNotFound}}, a.unwatch)
}

func (a *API) listComments(ctx context.Context, in *issueRefIn) (*commentsOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	cs, err := a.d.Workflow.ListComments(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &commentsOut{}
	out.Body.Comments = make([]Comment, 0, len(cs))
	for _, c := range cs {
		out.Body.Comments = append(out.Body.Comments, commentOut(c))
	}
	return out, nil
}

func (a *API) addComment(ctx context.Context, in *addCommentIn) (*commentOutBody, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	c, err := a.d.Workflow.AddComment(ctx, callerFrom(ctx).actor(), id, in.Body.Body)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &commentOutBody{Body: commentOut(c)}, nil
}

func (a *API) editComment(ctx context.Context, in *editCommentIn) (*noContent, error) {
	if err := a.d.Workflow.EditComment(ctx, callerFrom(ctx).actor(), in.CommentID, in.Body.Body); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) deleteComment(ctx context.Context, in *commentIDIn) (*noContent, error) {
	if err := a.d.Workflow.DeleteComment(ctx, callerFrom(ctx).actor(), in.CommentID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) watchers(ctx context.Context, in *issueRefIn) (*watchersOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	ids, err := a.d.Workflow.Watchers(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &watchersOut{}
	out.Body.UserIDs = nonNil(ids)
	return out, nil
}

func (a *API) watch(ctx context.Context, in *issueRefIn) (*changedOut, error) {
	return a.toggle(ctx, in.Issue, a.d.Workflow.Watch)
}

func (a *API) unwatch(ctx context.Context, in *issueRefIn) (*changedOut, error) {
	return a.toggle(ctx, in.Issue, a.d.Workflow.Unwatch)
}

func (a *API) toggle(ctx context.Context, ref string, fn func(context.Context, actorT, int64) (bool, error)) (*changedOut, error) {
	id, err := a.issueID(ctx, ref)
	if err != nil {
		return nil, err
	}
	changed, err := fn(ctx, callerFrom(ctx).actor(), id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &changedOut{}
	out.Body.Changed = changed
	return out, nil
}
