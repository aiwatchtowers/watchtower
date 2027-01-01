package watchmanact

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/logredact"
	"watchtower/internal/proctest"
)

// stubGH is a RunFunc over GroupRun that starts a script with body in place
// of gh.
func stubGH(t *testing.T, body string) RunFunc {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		assert.Equal(t, "gh", name)
		return GroupRun(ctx, dir, script, args...)
	}
}

func TestReadPRWork_ReadsDecisionAndNewest20(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	entry := func(n int, key string) map[string]any {
		return map[string]any{"author": map[string]any{"login": "colleague"}, "body": fmt.Sprintf("comment %d", n),
			key: at.Add(time.Duration(n) * time.Minute).Format(time.RFC3339)}
	}
	var comments, reviews []map[string]any
	for n := range 25 {
		if n%5 == 0 {
			reviews = append(reviews, entry(n, "submittedAt"))
		} else {
			comments = append(comments, entry(n, "createdAt"))
		}
	}
	comments[len(comments)-1]["body"] = strings.Repeat("я", 2100) // n = 24, the newest
	reviews = append(reviews, map[string]any{"author": map[string]any{"login": "colleague"}, "body": "", "submittedAt": at.Format(time.RFC3339)})
	raw, err := json.Marshal(map[string]any{"number": 7, "url": "https://github.com/acme/web/pull/7", "state": "OPEN", "reviewDecision": "CHANGES_REQUESTED",
		"comments": comments, "reviews": reviews, "statusCheckRollup": []map[string]any{
			{"__typename": "CheckRun", "name": "test", "status": "COMPLETED", "conclusion": "FAILURE"},
			{"__typename": "StatusContext", "context": "lint", "state": "SUCCESS"}}})
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pr.json"), raw, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "api.json"), []byte("[]"), 0o600))

	pr, err := ReadPRWork(context.Background(), stubGH(t, `echo "$*" >> args; cat "$1.json"`), dir, "wt/billing")
	require.NoError(t, err)
	require.NoError(t, pr.LineCommentsErr)
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	require.NoError(t, err)
	assert.Equal(t, "pr view wt/billing --json number,state,statusCheckRollup,reviewDecision,reviews,comments,url\n"+
		"api --hostname github.com repos/acme/web/pulls/7/comments?per_page=100&sort=created&direction=desc\n", string(args))
	assert.Equal(t, 7, pr.Number)
	assert.Equal(t, "OPEN", pr.State)
	assert.Equal(t, "CHANGES_REQUESTED", pr.ReviewDecision)
	assert.Equal(t, CIRed, pr.CI)
	assert.Len(t, pr.Checks, 2)
	assert.Equal(t, 25, pr.CommentCount, "a review with no text is no comment")
	require.Len(t, pr.Comments, 20)
	assert.Equal(t, 2000, utf8.RuneCountInString(pr.Comments[0].Body))
	for i, c := range pr.Comments {
		assert.Equal(t, at.Add(time.Duration(24-i)*time.Minute), c.At, "newest first, comments and reviews together")
		assert.Equal(t, "colleague", c.Author)
	}
	assert.Equal(t, "comment 5", pr.Comments[19].Body)
}

// lineReviewPR is a PR whose one review asks for changes with no text of its
// own: what it asks is on a line.
const lineReviewPR = `{"number":7,"url":"https://github.com/acme/web/pull/7","state":"OPEN","reviewDecision":"CHANGES_REQUESTED",
	"reviews":[{"author":{"login":"colleague"},"body":"","submittedAt":"2026-12-01T10:00:00Z"}],
	"comments":[{"author":{"login":"colleague"},"body":"thanks","createdAt":"2026-12-01T09:00:00Z"}]}`

func TestReadPRWork_CommentOnLine(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pr.json"), []byte(lineReviewPR), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "api.json"),
		[]byte(`[{"user":{"login":"colleague"},"body":"rename it","path":"src/a.go","created_at":"2026-12-01T10:00:00Z"}]`), 0o600))
	pr, err := ReadPRWork(context.Background(), stubGH(t, `cat "$1.json"`), dir, "wt/billing")
	require.NoError(t, err)
	require.NoError(t, pr.LineCommentsErr)
	assert.Equal(t, "CHANGES_REQUESTED", pr.ReviewDecision)
	assert.Equal(t, 2, pr.CommentCount)
	assert.Equal(t, []PRComment{
		{Author: "colleague", Body: "rename it", Path: "src/a.go", At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		{Author: "colleague", Body: "thanks", At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}, pr.Comments)
}

// TestReadPRWork_CountsPastThePage: the count goes on where the page of
// comments on lines ends, else a new one would not change it. A count that
// fails is told and leaves the page.
func TestReadPRWork_CountsPastThePage(t *testing.T) {
	page := make([]map[string]any, 100)
	for i := range page {
		page[i] = map[string]any{"user": map[string]any{"login": "colleague"}, "body": fmt.Sprintf("line %d", i), "path": "src/a.go",
			"created_at": "2026-12-01T10:00:00Z"}
	}
	list, err := json.Marshal(page)
	require.NoError(t, err)
	for name, c := range map[string]struct {
		count, wantErr string
		want           int
	}{
		"counted":  {`echo '{"number":7,"review_comments":150}'`, "", 150},
		"gh fails": {`echo 'HTTP 502' >&2; exit 1`, "HTTP 502", 100},
		"not JSON": {`echo '{'`, "decoding the count", 100},
		"no count": {`echo '{}'`, "no count of the comments", 100},
	} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "pr.json"), []byte(`{"number":7,"url":"https://github.com/acme/web/pull/7","state":"OPEN"}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "list.json"), list, 0o600))
		run := stubGH(t, `case "$*" in "pr "*) cat pr.json;; *"/comments?"*) cat list.json;; *"/pulls/7") `+c.count+`;; *) exit 9;; esac`)
		pr, err := ReadPRWork(context.Background(), run, dir, "wt/billing")
		require.NoError(t, err, name)
		if c.wantErr == "" {
			require.NoError(t, pr.LineCommentsErr, name)
		} else {
			require.Error(t, pr.LineCommentsErr, name)
			assert.Contains(t, logredact.Full(pr.LineCommentsErr), c.wantErr, name)
		}
		assert.Equal(t, c.want, pr.CommentCount, name)
		assert.Len(t, pr.Comments, 20, name)
	}
}

// TestReadPRWork_LineCommentsFail: the second read's failure leaves the
// first one's answer, and is told.
func TestReadPRWork_LineCommentsFail(t *testing.T) {
	noURL := strings.Replace(lineReviewPR, "/pull/7", "", 1)
	for name, c := range map[string]struct{ pr, api, want string }{
		"gh fails":   {lineReviewPR, `echo 'HTTP 502' >&2; exit 1`, "HTTP 502"},
		"not JSON":   {lineReviewPR, `echo '{'`, "decoding the comments on lines"},
		"no address": {noURL, `touch asked`, "no address of the PR"},
	} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "pr.json"), []byte(c.pr), 0o600))
		pr, err := ReadPRWork(context.Background(), stubGH(t, `if [ "$1" = pr ]; then cat pr.json; else `+c.api+`; fi`), dir, "wt/billing")
		require.NoError(t, err, name)
		require.Error(t, pr.LineCommentsErr, name)
		assert.Contains(t, logredact.Full(pr.LineCommentsErr), c.want, name)
		assert.Equal(t, 7, pr.Number, name)
		assert.Len(t, pr.Comments, 1, name)
		assert.NoFileExists(t, filepath.Join(dir, "asked"), name)
	}
}

func TestReadPRWork_NoPR(t *testing.T) {
	pr, err := ReadPRWork(context.Background(), stubGH(t, `echo 'no pull requests found for branch "wt/billing"' >&2; exit 1`), t.TempDir(), "wt/billing")
	require.NoError(t, err)
	assert.Nil(t, pr)
}

// TestReadPRWork_Errors: a gh that fails, or answers something else, is an
// error and never "no PR"; a branch gh would take for a PR number is not
// asked about.
func TestReadPRWork_Errors(t *testing.T) {
	_, err := ReadPRWork(context.Background(), stubGH(t, `echo 'error connecting to api.example.com' >&2; exit 1`), t.TempDir(), "wt/billing")
	require.Error(t, err)
	assert.Contains(t, logredact.Full(err), "error connecting to api.example.com")
	for _, answer := range []string{"not json", "{}"} {
		_, err = ReadPRWork(context.Background(), stubGH(t, "echo '"+answer+"'"), t.TempDir(), "wt/billing")
		require.Error(t, err, answer)
	}
	for _, branch := range []string{"", "12", "#12", "-w", "https://github.com/acme/web/pull/12"} {
		_, err = ReadPRWork(context.Background(), func(context.Context, string, string, ...string) ([]byte, error) {
			t.Errorf("gh ran for the branch %q", branch)
			return nil, nil
		}, t.TempDir(), branch)
		require.Error(t, err, branch)
	}
}

func TestReadPRWork_SlowGhIsKilled(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pid")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	run := stubGH(t, `sleep 1000000 & echo "$$ $!" > pid; wait`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := ReadPRWork(ctx, run, dir, "wt/billing")
		done <- err
	}()
	_, child := proctest.StubPIDs(t, fifo, done)
	cancel()
	require.Error(t, <-done)
	proctest.WaitProcessExit(t, child)
}
