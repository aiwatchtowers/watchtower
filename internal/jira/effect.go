package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// EffectPropertyKey is the entity property a keyed write (create_jira_issue,
// add_jira_comment) stores on the issue or comment it makes, valued
// {"key": "<uuid>"}: the uuid is pinned in the action's args when it is
// proposed, so a later lookup tells the action's own issue or comment from
// one that only has the same text (AOH Task 20).
const EffectPropertyKey = "watchtower.effect"

// effectProperties is the "properties" array a create request carries.
func effectProperties(key string) []map[string]any {
	return []map[string]any{{"key": EffectPropertyKey, "value": map[string]any{"key": key}}}
}

// EffectKeyOf reads the "key" of an EffectPropertyKey value; "" when the
// value has none.
func EffectKeyOf(value json.RawMessage) string {
	var v struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(value, &v) != nil {
		return ""
	}
	return v.Key
}

// GetCommentProperty reads one entity property of a comment. found is false
// on Jira's 404 (no such property — or no such comment); any other failure
// is an error.
func (c *Client) GetCommentProperty(ctx context.Context, commentID, propKey string) (json.RawMessage, bool, error) {
	return c.getProperty(ctx, "/rest/api/3/comment/"+url.PathEscape(commentID)+"/properties/"+url.PathEscape(propKey))
}

func (c *Client) getProperty(ctx context.Context, path string) (json.RawMessage, bool, error) {
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, false, nil
	case resp.StatusCode != http.StatusOK:
		return nil, false, &APIError{Status: resp.StatusCode, Message: jiraErrorMessage(body)}
	case readErr != nil:
		return nil, false, fmt.Errorf("reading GET %s: %w", path, readErr)
	}
	var prop struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(body, &prop); err != nil {
		return nil, false, fmt.Errorf("decoding GET %s: %w", path, err)
	}
	return prop.Value, true, nil
}

// AddCommentWithEffectKey posts a plain-text comment, as AddComment does,
// with effectKey stored on it as its EffectPropertyKey property
// ({"key": effectKey}); "" sends no property. It returns the comment's id.
func (c *Client) AddCommentWithEffectKey(ctx context.Context, key, body, effectKey string) (string, error) {
	if strings.TrimSpace(body) == "" {
		return "", errors.New("jira: comment body is empty")
	}
	payload := map[string]any{"body": ADFDocument(body)}
	if effectKey != "" {
		payload["properties"] = effectProperties(effectKey)
	}
	resp, err := c.send(ctx, http.MethodPost, issuePath(key, "/comment"), payload, http.StatusCreated, http.StatusOK)
	if err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(resp, &created); err != nil {
		return "", fmt.Errorf("decoding add comment response: %w", err)
	}
	return created.ID, nil
}

// CommentPage is one page of ListRecentComments.
type CommentPage struct {
	Comments []IssueComment
	// More is true when the issue may have further (older) comments: the
	// total says so, or — the response carrying no total — the page was not
	// empty (a short page is not proof of the end).
	More bool
	// Counted is true when the response carried a total, so More is Jira's
	// own answer; without one More is only "not shown to have ended".
	Counted bool
}

// ListRecentComments reads one page of an issue's comments, newest first:
// at most limit of them from startAt on.
func (c *Client) ListRecentComments(ctx context.Context, key string, startAt, limit int) (CommentPage, error) {
	params := url.Values{"orderBy": {"-created"}, "startAt": {strconv.Itoa(startAt)}, "maxResults": {strconv.Itoa(limit)}}
	var page CommentList
	if err := c.getWithQuery(ctx, issuePath(key, "/comment"), params, &page); err != nil {
		return CommentPage{}, fmt.Errorf("listing the comments of %s: %w", key, err)
	}
	out := CommentPage{Comments: page.Comments, Counted: page.Total != nil}
	if out.Counted {
		out.More = page.StartAt+len(page.Comments) < *page.Total
	} else {
		out.More = len(page.Comments) > 0
	}
	return out, nil
}

// EffectIssue is one issue of SearchIssueEffectKeys: its key and the "key"
// of its EffectPropertyKey property ("" when it has none).
type EffectIssue struct {
	Key       string
	EffectKey string
}

// EffectSearchPage is one page of SearchIssueEffectKeys.
type EffectSearchPage struct {
	Issues        []EffectIssue
	IsLast        bool
	NextPageToken string
}

// SearchIssueEffectKeys runs one page of the enhanced search for jql and
// returns each issue's key with its EffectPropertyKey property, which the
// search itself carries (properties=watchtower.effect), so a keyed lookup
// makes no per-issue property read. Only the key field is requested.
func (c *Client) SearchIssueEffectKeys(ctx context.Context, jql string, maxResults int, nextPageToken string) (EffectSearchPage, error) {
	params := url.Values{
		"jql":        {jql},
		"maxResults": {strconv.Itoa(maxResults)},
		"fields":     {"key"},
		"properties": {EffectPropertyKey},
	}
	if nextPageToken != "" {
		params.Set("nextPageToken", nextPageToken)
	}
	var res struct {
		IsLast        bool   `json:"isLast"`
		NextPageToken string `json:"nextPageToken"`
		Issues        []struct {
			Key        string                     `json:"key"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"issues"`
	}
	if err := c.getWithQuery(ctx, "/rest/api/3/search/jql", params, &res); err != nil {
		return EffectSearchPage{}, err
	}
	page := EffectSearchPage{IsLast: res.IsLast, NextPageToken: res.NextPageToken}
	for _, issue := range res.Issues {
		ei := EffectIssue{Key: issue.Key}
		if v, ok := issue.Properties[EffectPropertyKey]; ok {
			ei.EffectKey = EffectKeyOf(v)
		}
		page.Issues = append(page.Issues, ei)
	}
	return page, nil
}
