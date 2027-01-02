package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// ownerReadAt is up to when the owner's approvals cover branch in folder.
func ownerReadAt(t *testing.T, database *db.DB, wb int64, folder, branch string) time.Time {
	t.Helper()
	_, owner, err := database.OwnerApprovals(context.Background(), wb, folder, branch)
	require.NoError(t, err)
	return owner
}

// approvedRound starts a round of the fixture's session, runs before and
// approves it.
func approvedRound(t *testing.T, database *db.DB, wb, s int64, repo string, before func(rid int64)) *db.ReviewRound {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed\n"), 0o644))
	rid := int64(reviewJSON(t, wb, "start", "--session", itoa(s))["round"].(map[string]any)["id"].(float64))
	before(rid)
	done := reviewJSON(t, wb, "approve", "--round", itoa(rid))
	assert.Equal(t, true, done["sent"])
	r, err := database.ReviewRoundByID(rid)
	require.NoError(t, err)
	assert.Equal(t, db.ReviewOutcomeApproved, r.Outcome)
	return r
}

// The owner's approval of a branch covers what he wrote in its sessions so far,
// for that branch and no other.
func TestWorkbenchReview_ApproveCoversTheBranch(t *testing.T) {
	database, wb, s, repo := reviewFixture(t)
	r := approvedRound(t, database, wb, s, repo, func(int64) {})
	at := ownerReadAt(t, database, wb, r.FolderRoot, "main")
	assert.Equal(t, r.SentAt.String, at.UTC().Format(time.RFC3339))
	assert.Zero(t, ownerReadAt(t, database, wb, r.FolderRoot, "feature"), "the task's approval is not the umbrella's")
}

// A round of a branch's tip names its branch, whatever the folder has out.
func TestWorkbenchReview_ApproveCoversTheRoundsBranch(t *testing.T) {
	database, wb, s, repo := reviewFixture(t)
	r := approvedRound(t, database, wb, s, repo, func(rid int64) {
		_, err := database.Exec(`UPDATE review_rounds SET branch = 'feature/export' WHERE id = ?`, rid)
		require.NoError(t, err)
	})
	assert.NotZero(t, ownerReadAt(t, database, wb, r.FolderRoot, "feature/export"))
	assert.Zero(t, ownerReadAt(t, database, wb, r.FolderRoot, "main"))
}

// With the branch not known the approval stands and covers nothing.
func TestWorkbenchReview_ApproveWithoutABranch(t *testing.T) {
	git := func(t *testing.T, repo string, args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	for name, before := range map[string]func(t *testing.T, database *db.DB, repo string){
		"the head moved":        func(t *testing.T, _ *db.DB, repo string) { git(t, repo, "commit", "-aqm", "more") },
		"no branch checked out": func(t *testing.T, _ *db.DB, repo string) { git(t, repo, "checkout", "-q", "--detach") },
		"no repository": func(t *testing.T, _ *db.DB, repo string) {
			require.NoError(t, os.Rename(filepath.Join(repo, ".git"), filepath.Join(repo, "git.old")))
		},
		"a round with no head": func(t *testing.T, database *db.DB, _ string) {
			_, err := database.Exec(`UPDATE review_rounds SET head_sha = ''`)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			database, wb, s, repo := reviewFixture(t)
			approvedRound(t, database, wb, s, repo, func(int64) { before(t, database, repo) })
			var rows int
			require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM watchman_owner_reads`).Scan(&rows))
			assert.Zero(t, rows)
		})
	}
}
