package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"watchtower/internal/gitbin"
	"watchtower/internal/logredact"
	"watchtower/internal/textutil"
)

const (
	prWorkComments     = 20   // the newest comments ReadPRWork keeps
	prWorkCommentRunes = 2000 // where it cuts a comment's body
	prLineComments     = 100  // the newest comments on lines it reads, GitHub's largest page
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
	// how many there are, with those on lines past the page that is read.
	Comments     []PRComment
	CommentCount int
	// LineCommentsErr is why the comments on lines of the diff are not in
	// Comments, or not all in CommentCount; nil = the newest prLineComments
	// were read and all are counted.
	LineCommentsErr error
}

// PRComment is a comment of the conversation, the text of a review or a
// comment on a line; Path is the file of the last, "" for the other two.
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

// prLineComment is one of GitHub's pulls/<n>/comments.
type prLineComment struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body      string `json:"body"`
	Path      string `json:"path"`
	CreatedAt string `json:"created_at"`
}

type prWorkRaw struct {
	prRaw
	URL            string          `json:"url"`
	ReviewDecision string          `json:"reviewDecision"`
	Reviews        []prWorkComment `json:"reviews"`
	Comments       []prWorkComment `json:"comments"`
}

// ReadPRWork reads the PR of branch in dir with `gh pr view`, and the comments
// on its lines, which that lists nowhere, with `gh api`: when only those
// fail, the rest stands and LineCommentsErr says so. A branch with no
// PR is nil, nil. gh takes a branch named like a number for a PR
// number, a URL for a PR of any repository and a leading dash for a flag, so
// such a branch is refused.
func ReadPRWork(ctx context.Context, run RunFunc, dir, branch string) (*PRWork, error) {
	if strings.Trim(strings.TrimPrefix(branch, "#"), "0123456789") == "" || strings.HasPrefix(branch, "-") || strings.Contains(branch, "://") {
		return nil, fmt.Errorf("no PR can be looked up by the branch name %q", branch)
	}
	out, err := run(ctx, dir, "gh", "pr", "view", branch, "--json", "number,state,statusCheckRollup,reviewDecision,reviews,comments,url")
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
		at := c.CreatedAt
		if at == "" {
			at = c.SubmittedAt
		}
		w.add(c.Author.Login, c.Body, "", at)
	}
	onLines, more, err := readLineComments(ctx, run, dir, raw.URL)
	w.LineCommentsErr = err
	for _, c := range onLines {
		w.add(c.User.Login, c.Body, c.Path, c.CreatedAt)
	}
	w.CommentCount = len(w.Comments) + more
	slices.SortStableFunc(w.Comments, func(a, b PRComment) int { return b.At.Compare(a.At) })
	w.Comments = w.Comments[:min(len(w.Comments), prWorkComments)]
	return w, nil
}

// add takes a comment that has text; a bare approval, or a review of only
// comments on lines, has none.
func (w *PRWork) add(author, body, path, at string) {
	if body = strings.TrimSpace(body); body == "" {
		return
	}
	stamp, _ := time.Parse(time.RFC3339, at) // unreadable = zero, listed last
	w.Comments = append(w.Comments, PRComment{Author: author, Body: textutil.Truncate(body, prWorkCommentRunes, ""), Path: path, At: stamp})
}

// readLineComments reads the newest comments on lines of the PR at prURL, one
// page, and how many more there are: a full page takes a second read, whose
// failure leaves the page. The repository is the URL's: in a fork gh reads the
// PR of the parent.
func readLineComments(ctx context.Context, run RunFunc, dir, prURL string) (list []prLineComment, more int, err error) {
	u, err := url.Parse(prURL)
	if err != nil {
		return nil, 0, fmt.Errorf("the PR's address: %w", err)
	}
	seg := strings.Split(strings.Trim(u.Path, "/"), "/") // owner/repo/pull/7
	if u.Host == "" || len(seg) != 4 || seg[2] != "pull" {
		return nil, 0, fmt.Errorf("gh answered no address of the PR: %q", prURL)
	}
	pull := fmt.Sprintf("repos/%s/%s/pulls/%s", url.PathEscape(seg[0]), url.PathEscape(seg[1]), url.PathEscape(seg[3]))
	out, err := run(ctx, dir, "gh", "api", "--hostname", u.Host, fmt.Sprintf("%s/comments?per_page=%d&sort=created&direction=desc", pull, prLineComments))
	if err != nil {
		return nil, 0, fmt.Errorf("reading the comments on lines: %w", err)
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, 0, fmt.Errorf("decoding the comments on lines: %w", err)
	}
	if len(list) < prLineComments {
		return list, 0, nil
	}
	if out, err = run(ctx, dir, "gh", "api", "--hostname", u.Host, pull); err != nil {
		return list, 0, fmt.Errorf("counting the comments on lines: %w", err)
	}
	var pr struct {
		ReviewComments *int `json:"review_comments"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return list, 0, fmt.Errorf("decoding the count of the comments on lines: %w", err)
	}
	if pr.ReviewComments == nil {
		return list, 0, errors.New("gh answered no count of the comments on lines")
	}
	return list, max(*pr.ReviewComments-len(list), 0), nil
}

// GroupRun is a RunFunc whose process has its own process group, killed whole
// when ctx ends; an error carries what the process wrote to stderr.
func GroupRun(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	out, stderr, err := gitbin.Exec(gitbin.WithProcessGroup(ctx), dir, nil, name, args...)
	switch {
	case err != nil && len(stderr) > 0:
		err = logredact.Errorf("%w: %s", startError(err), logredact.Text(stderr))
	case err != nil:
		err = startError(err)
	}
	return out, err //nolint:wrapcheck // the caller names the read
}
