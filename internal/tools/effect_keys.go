package tools

import (
	"context"
	"fmt"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
)

// Effect keys of the Jira and Linear writes (ask #2639, AOH Task 20): the
// lookups a retry makes before writing again and a settle makes instead of
// writing. Only Execute writes; everything here reads.

// effectLookupSkew reaches a lookup's window back before the proposal, for
// the clock difference between this machine and the service (and the JQL
// window's truncation to whole minutes).
const effectLookupSkew = 2 * time.Minute

// landedCommentPage and landedCommentMaxPages bound the comment lookup: up
// to 10 pages of 50 of the issue's newest comments.
const (
	landedCommentPage     = 50
	landedCommentMaxPages = 10
)

// findLandedComment returns the id of the comment an earlier attempt of
// action actionID posted on key, "" when there is none: a comment created
// since effectLookupSkew before the proposal whose watchtower.effect
// property holds effectKey. The body and the author are not compared — the
// property decides. It pages newest first and stops at the first older
// comment or the list's end as Jira reports it. Each next page starts on the
// last comment seen: when that one is not where it was (a comment deleted
// or added in between moved the list), a comment could fall between the
// pages, so it cannot tell. A listing with no total says "more" on every
// non-empty page, so there the page holding only that last comment is the
// end. Past landedCommentMaxPages, or at a page that
// adds nothing yet still says more, it cannot tell either: an error, so the
// caller never posts twice.
func findLandedComment(ctx context.Context, d *db.DB, client JiraWriteClient, actionID int64, key, effectKey string) (string, error) {
	row, err := d.GetAgentAction(actionID)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", fmt.Errorf("action #%d not found", actionID)
	}
	proposed, err := time.Parse(time.RFC3339, row.CreatedAt)
	if err != nil {
		return "", fmt.Errorf("action #%d: parsing created_at %q: %w", actionID, row.CreatedAt, err)
	}
	since := proposed.Add(-effectLookupSkew)
	startAt, read, lastID := 0, 0, ""
	for page := 0; page < landedCommentMaxPages; page++ {
		listed, err := client.ListRecentComments(ctx, key, startAt, landedCommentPage)
		if err != nil {
			return "", fmt.Errorf("checking whether the earlier attempt posted the comment: %w", err)
		}
		comments, more := listed.Comments, listed.More
		next := startAt + len(comments) - 1
		if page > 0 {
			// The overlap: the page must open on the last comment seen.
			if len(comments) == 0 || comments[0].ID != lastID {
				return "", fmt.Errorf("cannot tell whether the earlier attempt posted the comment: the comments of %s changed while they were read", key)
			}
			comments = comments[1:]
			if len(comments) == 0 && !listed.Counted {
				// No total: a page holding only the overlap is the end.
				return "", nil
			}
		}
		for _, c := range comments {
			if created, ok := parseJiraTime(c.Created); ok && created.Before(since) {
				// Newest first: the rest predate the proposal.
				return "", nil
			}
			value, found, err := client.GetCommentProperty(ctx, c.ID, jira.EffectPropertyKey)
			if err != nil {
				return "", fmt.Errorf("checking whether the earlier attempt posted the comment: %w", err)
			}
			if found && jira.EffectKeyOf(value) == effectKey {
				return c.ID, nil
			}
		}
		read += len(comments)
		if !more {
			// Jira showed the end of the list: nothing landed.
			return "", nil
		}
		if len(comments) == 0 {
			// "More" with nothing new on the page: the end was never shown.
			break
		}
		lastID, startAt = comments[len(comments)-1].ID, next
	}
	return "", fmt.Errorf("cannot tell whether the earlier attempt posted the comment: %s still had more comments since the proposal after %d read",
		key, read)
}

// parseJiraTime reads a Jira timestamp (jira.NormalizeTimestamp's layouts).
func parseJiraTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05.999999999-0700", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func commentURL(account db.JiraAccount, key, id string) string {
	return browseURL(account, key) + "?focusedCommentId=" + id
}

// settledJiraResult is issueResult's shape for a settle, without the
// mirror refresh: Settle only reads.
func settledJiraResult(url, key, label string) map[string]any {
	return map[string]any{"key": key, "url": url, "label": label, "reused": true}
}

// settleJiraIssue settles a stranded transition or assignment by reading
// the issue: landed when matches holds for it. A failed read is an error.
// It cannot tell the write from the same value set by someone else, which
// is the end state the owner approved.
func settleJiraIssue(ctx context.Context, d *db.DB, factory JiraWriteClientFactory, accountID int64, rawKey string,
	matches func(jira.Issue) bool, label func(key string, issue jira.Issue) string) (any, bool, error) {
	account, client, key, err := openIssue(d, factory, accountID, rawKey)
	if err != nil {
		return nil, false, err
	}
	issue, err := client.GetIssue(ctx, key)
	if err != nil || !matches(issue) {
		return nil, false, err
	}
	return settledJiraResult(browseURL(account, key), key, label(key, issue)), true, nil
}

// settledLinearResult is linearIssueResult's shape for a settle: Settle
// only reads, so it refreshes no mirror — the next sync does.
func settledLinearResult(key, url, label string) map[string]any {
	return map[string]any{"key": key, "url": url, "label": label, "reused": true}
}

// settleLinearIssueField settles a stranded transition or assignment by
// reading the issue: landed when the field read off it already holds the
// pinned value. A missing issue is not landed; a failed read is an error.
// It cannot tell the write from an equal value set by someone else, which
// is the same end state the owner approved.
func settleLinearIssueField(ctx context.Context, d *db.DB, factory LinearWriteClientFactory, tool string, accountID int64, issueID string,
	matches func(linear.IssueRef) bool, result func(db.LinearAccount) map[string]any) (any, bool, error) {
	account, client, err := pinnedLinearClient(d, factory, tool, accountID, issueID)
	if err != nil {
		return nil, false, err
	}
	ref, found, err := client.FetchIssueRef(ctx, issueID)
	if err != nil || !found || !matches(ref) {
		return nil, false, err
	}
	return result(account), true, nil
}
