package watchmanact

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/gitbin"
	"watchtower/internal/textutil"
)

const (
	prWorkComments     = 20   // the newest comments ReadPRWork keeps
	prWorkCommentRunes = 2000 // where it cuts a comment's body
)

// PRWork is a branch's pull request as a reader of the work sees it: its
// checks, the review decision and what the reviewers wrote.
type PRWork struct {
	Number         int
	State          string // OPEN, MERGED, CLOSED
	Checks         []Check
	CI             CIState
	ReviewDecision string // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or ""
	// Comments are the newest prWorkComments, newest first; CommentCount is
	// how many there are.
	Comments     []PRComment
	CommentCount int
}

// PRComment is a comment of the conversation or the text of a review. Path is
// the file it is on: "" for these two, and `gh pr view` lists no others.
type PRComment struct {
	Author, Body, Path string
	At                 time.Time
}

type prWorkComment struct {
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	Body        string `json:"body"`
	CreatedAt   string `json:"createdAt"`   // a comment's
	SubmittedAt string `json:"submittedAt"` // a review's
}

type prWorkRaw struct {
	prRaw
	ReviewDecision string          `json:"reviewDecision"`
	Reviews        []prWorkComment `json:"reviews"`
	Comments       []prWorkComment `json:"comments"`
}

// ReadPRWork reads the PR of branch in dir with one `gh pr view`; a branch
// with no PR is nil, nil. gh takes a branch named like a number for a PR
// number, a URL for a PR of any repository and a leading dash for a flag, so
// such a branch is refused.
func ReadPRWork(ctx context.Context, run RunFunc, dir, branch string) (*PRWork, error) {
	if strings.Trim(strings.TrimPrefix(branch, "#"), "0123456789") == "" || strings.HasPrefix(branch, "-") || strings.Contains(branch, "://") {
		return nil, fmt.Errorf("no PR can be looked up by the branch name %q", branch)
	}
	out, err := run(ctx, dir, "gh", "pr", "view", branch, "--json", "number,state,statusCheckRollup,reviewDecision,reviews,comments")
	if err != nil {
		if noPullRequest(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the PR of %s: %w", branch, err)
	}
	var raw prWorkRaw
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("decoding the PR of %s: %w", branch, err)
	}
	if raw.Number <= 0 {
		return nil, fmt.Errorf("gh answered no PR number for %s", branch)
	}
	info := raw.info()
	ci, _ := ClassifyChecks(info.Checks)
	w := &PRWork{Number: info.Number, State: info.State, Checks: info.Checks, CI: ci, ReviewDecision: raw.ReviewDecision}
	for _, c := range slices.Concat(raw.Comments, raw.Reviews) {
		body := strings.TrimSpace(c.Body)
		if body == "" { // a bare approval, or only comments on lines
			continue
		}
		at := c.CreatedAt
		if at == "" {
			at = c.SubmittedAt
		}
		stamp, _ := time.Parse(time.RFC3339, at) // unreadable = zero, listed last
		w.Comments = append(w.Comments, PRComment{Author: c.Author.Login, Body: textutil.Truncate(body, prWorkCommentRunes, ""), At: stamp})
	}
	w.CommentCount = len(w.Comments)
	slices.SortStableFunc(w.Comments, func(a, b PRComment) int { return b.At.Compare(a.At) })
	w.Comments = w.Comments[:min(len(w.Comments), prWorkComments)]
	return w, nil
}

// GroupRun is a RunFunc whose process has its own process group, killed whole
// when ctx ends; an error carries what the process wrote to stderr.
func GroupRun(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	out, stderr, err := gitbin.Exec(gitbin.WithProcessGroup(ctx), dir, nil, name, args...)
	if err != nil && len(stderr) > 0 {
		err = fmt.Errorf("%w: %s", err, stderr)
	}
	return out, err //nolint:wrapcheck // the caller names the read
}
