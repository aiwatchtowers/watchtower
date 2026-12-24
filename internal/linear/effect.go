package linear

import (
	"context"
	"errors"
	"fmt"
)

// CommentRef points at a comment.
type CommentRef struct {
	ID  string
	URL string
}

// CreateCommentWithID adds a comment to an issue under a client-chosen id,
// as IssueCreateInput.ID does for an issue: a retry can look the comment up
// by it (FetchCommentRef) instead of posting it twice. "" lets Linear pick,
// which is CreateComment. It returns the comment's id.
func (c *Client) CreateCommentWithID(ctx context.Context, id, issueID, body string) (string, error) {
	var out struct {
		CommentCreate struct {
			Success bool `json:"success"`
			Comment *struct {
				ID string `json:"id"`
			} `json:"comment"`
		} `json:"commentCreate"`
	}
	input := map[string]any{"issueId": issueID, "body": body}
	if id != "" {
		input["id"] = id
	}
	if err := c.Do(ctx, mutationCommentNew, map[string]any{"input": input}, &out); err != nil {
		return "", fmt.Errorf("commenting on linear issue %s: %w", issueID, err)
	}
	if !out.CommentCreate.Success || out.CommentCreate.Comment == nil {
		return "", fmt.Errorf("commenting on linear issue %s: %w", issueID, errMutationRejected)
	}
	return out.CommentCreate.Comment.ID, nil
}

const queryCommentRef = `query LinearCommentRef($id: String!) { comment(id: $id) { id url } }`

// FetchCommentRef looks a comment up by id, as FetchIssueRef does an issue:
// found is false on Linear's "Entity not found" or a null comment; any other
// failure is an error.
func (c *Client) FetchCommentRef(ctx context.Context, id string) (CommentRef, bool, error) {
	var out struct {
		Comment *struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"comment"`
	}
	err := c.Do(ctx, queryCommentRef, map[string]any{"id": id}, &out)
	switch {
	case errors.Is(err, ErrNotFound):
		return CommentRef{}, false, nil
	case err != nil:
		return CommentRef{}, false, fmt.Errorf("looking up linear comment %s: %w", id, err)
	case out.Comment == nil:
		return CommentRef{}, false, nil
	}
	return CommentRef{ID: out.Comment.ID, URL: out.Comment.URL}, true, nil
}
