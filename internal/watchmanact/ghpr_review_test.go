package watchmanact

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	raw, err := json.Marshal(map[string]any{"number": 7, "state": "OPEN", "reviewDecision": "CHANGES_REQUESTED",
		"comments": comments, "reviews": reviews, "statusCheckRollup": []map[string]any{
			{"__typename": "CheckRun", "name": "test", "status": "COMPLETED", "conclusion": "FAILURE"},
			{"__typename": "StatusContext", "context": "lint", "state": "SUCCESS"}}})
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "answer.json"), raw, 0o600))

	pr, err := ReadPRWork(context.Background(), stubGH(t, `echo "$*" > args; cat answer.json`), dir, "wt/billing")
	require.NoError(t, err)
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	require.NoError(t, err)
	assert.Equal(t, "pr view wt/billing --json number,state,statusCheckRollup,reviewDecision,reviews,comments\n", string(args))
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
	require.ErrorContains(t, err, "error connecting to api.example.com")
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
	raw, err := os.ReadFile(fifo) // opens once the stub does, ends at its close
	require.NoError(t, err)
	gh, child, ok := strings.Cut(strings.TrimSpace(string(raw)), " ")
	require.True(t, ok)
	group, err := strconv.Atoi(gh)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
	pid, err := strconv.Atoi(child)
	require.NoError(t, err)
	cancel()
	require.Error(t, <-done)
	proctest.WaitProcessExit(t, pid)
}
