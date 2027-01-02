package cmd

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
)

const pinnedMerge48 = "gh pr merge 48 -R acme/x --squash --match-head-commit "

// setAutoMerge stores auto_merge of workbench 1; the default is all.
func setAutoMerge(t *testing.T, d *db.DB, value string) {
	t.Helper()
	_, err := db.SetWatchmanProjectSetting(d, 1, "auto_merge", value, time.Now())
	require.NoError(t, err)
}

func newGitHubGuardRepo(t *testing.T) *guardRepo {
	t.Helper()
	r := newGuardRepo(t)
	r.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
	return r
}

// allowMerge answers the open check id with the merge of head, as the twin does.
func (r *guardRepo) allowMerge(id int64, head string) {
	r.t.Helper()
	now := r.deps.now()
	lease := now.Add(time.Minute).UTC().Truncate(time.Second)
	_, err := r.d.Exec(`UPDATE watchman_items SET state = 'deciding', lease_until = ? WHERE id = ?`, lease.Format(time.RFC3339), id)
	require.NoError(r.t, err)
	require.NoError(r.t, r.d.WithTx(func(tx *sql.Tx) error {
		ok, err := r.d.AllowGuardMergeTx(tx, id, lease, watchmanact.MergePassKey(pinnedMerge48+head),
			db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Head: head, Branch: "feature/x"}, 1, db.WatchmanOutcome{Outcome: "answered"}, now)
		assert.True(r.t, ok)
		return err
	}))
}

// TestWATCHMAN01_MergeUnderAutoMergeAll pins WATCHMAN-01 (ask #3232): under
// auto_merge = all a merge is checked by Watchman, not parked, and only the
// command pinned to the head he read runs, once.
func TestWATCHMAN01_MergeUnderAutoMergeAll(t *testing.T) {
	r := newGitHubGuardRepo(t)
	woken := 0
	r.deps.wake = func() { woken++ }
	said := r.ask("gh pr merge 48")
	it := r.lastItem()
	assert.Equal(t, fmt.Sprintf(guardMergeChecking, 48, it.ID), said)
	assert.Equal(t, "queued", it.State)
	assert.Equal(t, &db.GuardPR{Repo: "acme/x", Number: 48}, it.MergePR)
	assert.Equal(t, said, r.ask("gh pr merge 48 --squash --delete-branch"), "one check of a pull request")
	assert.Equal(t, 1, woken)

	r.allowMerge(it.ID, guardHead)
	assert.NotEmpty(t, r.ask(pinnedMerge48+guardMoved), "another head")
	assert.Empty(t, r.ask(pinnedMerge48+guardHead))
	assert.NotEmpty(t, r.ask(pinnedMerge48+guardHead), "once")
	var parked int
	require.NoError(t, r.d.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE outcome = 'parked'`).Scan(&parked))
	assert.Zero(t, parked, "the owner is asked nothing")
}

// TestWATCHMAN01_MergeStaysTheOwners pins WATCHMAN-01: any other auto_merge,
// and a call that is no merge of a named pull request, is parked; a merge with
// another owner's action beside it is sent back to be split.
func TestWATCHMAN01_MergeStaysTheOwners(t *testing.T) {
	for name, c := range map[string]struct{ mode, command string }{
		"umbrella":       {"umbrella", "gh pr merge 48"},
		"off":            {"off", "gh pr merge 48"},
		"no number":      {"all", "gh pr merge --squash"},
		"a push to main": {"all", "git push origin HEAD:main"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGitHubGuardRepo(t)
			setAutoMerge(t, r.d, c.mode)
			assert.Contains(t, r.ask(c.command), "Parked for the owner")
			assert.Equal(t, "parked", r.lastItem().Outcome)
			assert.Zero(t, guardChecks(t))
		})
	}
	for _, beside := range []string{"git push origin HEAD:main", "gh release create v1"} {
		t.Run("beside "+beside, func(t *testing.T) {
			r := newGitHubGuardRepo(t)
			assert.Contains(t, r.ask("gh pr merge 48 && "+beside), "run the merge as a separate command")
			assert.Zero(t, guardChecks(t))
		})
	}
	t.Run("the setting is turned down after the yes", func(t *testing.T) {
		r := newGitHubGuardRepo(t)
		r.ask("gh pr merge 48")
		r.allowMerge(r.lastItem().ID, guardHead)
		setAutoMerge(t, r.d, "off")
		assert.Contains(t, r.ask(pinnedMerge48+guardHead), "Parked for the owner")
	})
}

// TestWATCHMAN01_WatchmansMergeAnswersThePrompt pins WATCHMAN-01: his yes to a
// merge answers the agent's own prompt for that command too, once, while the
// setting stands.
func TestWATCHMAN01_WatchmansMergeAnswersThePrompt(t *testing.T) {
	for name, mode := range map[string]string{"all": "all", "turned down": "off"} {
		t.Run(name, func(t *testing.T) {
			p := newPromptChain(t)
			p.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
			run := bashInput(pinnedMerge48 + guardHead)
			p.hook("Bash", bashInput("gh pr merge 48"))
			p.allowMerge(p.lastItem().ID, guardHead)
			assert.Empty(t, p.prompt("Bash", run), "the guard has not let it run yet")
			require.Empty(t, p.hook("Bash", run))
			setAutoMerge(t, p.d, mode)
			if mode != "all" {
				assert.Empty(t, p.prompt("Bash", run))
				return
			}
			assert.Equal(t, permissionAllowJSON, p.prompt("Bash", run))
			assert.Empty(t, p.prompt("Bash", run), "a second prompt")
		})
	}
}
