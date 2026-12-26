package watchmanblock

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/db"
)

// Only the background service reads a stopped merge's pull request: when nobody
// did in ReadWait the card says so and offers Try again, which does not need it.
func TestLoad_NobodyReadsThePullRequest(t *testing.T) {
	b := newBench(t)
	task := b.task(nil)
	pr := db.GuardPR{Repo: "acme/app", Number: 48}
	b.stopOf(b.session(task, 0), task, "feature/x", "main_ref", "gh pr merge 48 --squash", blockedAt, &pr)
	got := b.loadAt(blockedAt.Add(ReadWait-time.Second), task)[task]
	assert.Equal(t, "Reading the pull request…", got.Note)
	assert.Equal(t, []Button{ButtonDeny}, got.Buttons)
	got = b.loadAt(blockedAt.Add(ReadWait), task)[task]
	assert.Equal(t, "Pull request #48 is not read yet. Watchtower's background service may be off.", got.Note)
	assert.Equal(t, []Button{ButtonRetry, ButtonDeny}, got.Buttons)
}
