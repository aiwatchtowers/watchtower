package cmd

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// --- merge_cap: a goal's own merge rule (spec 5.8, D32) ---------------------

// capGoalOf gives target a goal with mergeCap, or changes the rule of the one
// it has.
func capGoalOf(t *testing.T, d *db.DB, target int64, mergeCap string) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, merge_cap)
		VALUES (?, 'Ship it', '2026-12-29T10:00:00Z', 'owner_ui', ?)
		ON CONFLICT(target_id) DO UPDATE SET merge_cap = excluded.merge_cap`, target, mergeCap)
	require.NoError(t, err)
}

// capSession puts session id on a target whose goal has mergeCap.
func capSession(t *testing.T, d *db.DB, id int64, mergeCap string) (target int64) {
	t.Helper()
	target = plainTarget(t, 1)
	capGoalOf(t, d, target, mergeCap)
	_, err := d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, id)
	require.NoError(t, err)
	return target
}

// TestWATCHMAN01_GuardHookObeysTheGoalCap: on a project where Watchman merges
// everything, the goal's rule parks the session's merge for the owner, and
// takes back a yes Watchman gave before the rule.
func TestWATCHMAN01_GuardHookObeysTheGoalCap(t *testing.T) {
	for _, c := range []struct {
		mergeCap string
		his      bool
	}{{"", true}, {"umbrella", false}, {"off", false}} {
		t.Run("cap "+strconv.Quote(c.mergeCap), func(t *testing.T) {
			r := newGitHubGuardRepo(t)
			setAutoMerge(t, r.d, "all")
			capSession(t, r.d, r.id, c.mergeCap)
			out := r.ask("gh pr merge 48")
			if c.his {
				assert.NotContains(t, out, "Parked for the owner")
				assert.Equal(t, 1, guardChecks(t))
				return
			}
			assert.Contains(t, out, "Parked for the owner")
			assert.Zero(t, guardChecks(t), "nothing is queued for Watchman")
		})
	}
	t.Run("a pass given before the rule", func(t *testing.T) {
		r := newGitHubGuardRepo(t)
		setAutoMerge(t, r.d, "all")
		target := capSession(t, r.d, r.id, "")
		r.ask("gh pr merge 48")
		r.allowMerge(r.lastItem().ID, guardHead)
		capGoalOf(t, r.d, target, "umbrella")
		assert.Contains(t, r.ask(pinnedMerge48+guardHead), "Parked for the owner")
	})
	t.Run("the rule narrows before the pass is taken", func(t *testing.T) {
		for name, narrow := range map[string]func(r *guardRepo, target int64){
			"the goal's":    func(r *guardRepo, target int64) { capGoalOf(t, r.d, target, "umbrella") },
			"the project's": func(r *guardRepo, _ int64) { setAutoMerge(t, r.d, "umbrella") },
		} {
			t.Run(name, func(t *testing.T) {
				r := newGitHubGuardRepo(t)
				setAutoMerge(t, r.d, "all")
				target := capSession(t, r.d, r.id, "")
				r.ask("gh pr merge 48")
				item := r.lastItem().ID
				r.allowMerge(item, guardHead)
				open := r.deps.open
				r.deps.open = func() (watchmanGuardStore, error) {
					s, err := open()
					if err == nil {
						s.(*countingGuardStore).beforePass = func() { narrow(r, target) }
					}
					return s, err
				}
				assert.Contains(t, r.ask(pinnedMerge48+guardHead), "Parked for the owner")
				assert.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM watchman_items WHERE id = `+strconv.FormatInt(item, 10)+` AND pass_used_at IS NULL`),
					"the pass is not used")
			})
		}
	})
	t.Run("the permission prompt", func(t *testing.T) {
		p := newPromptChain(t)
		p.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
		target := capSession(t, p.d, p.id, "")
		run := bashInput(pinnedMerge48 + guardHead)
		p.hook("Bash", bashInput("gh pr merge 48"))
		p.allowMerge(p.lastItem().ID, guardHead)
		require.Empty(t, p.hook("Bash", run))
		capGoalOf(t, p.d, target, "umbrella")
		assert.Empty(t, p.prompt("Bash", run), "Watchman's yes no longer answers it")
	})
}

// TestSubSession_GuardUsesTheParentsMergeCap: a sub-session with no target of
// its own is under the rule of the goal of the session it is covered through;
// a goal that cannot be read leaves the merge to the owner.
func TestSubSession_GuardUsesTheParentsMergeCap(t *testing.T) {
	setup := func(t *testing.T, mergeCap string) *guardRepo {
		r := newGitHubGuardRepo(t)
		setAutoMerge(t, r.d, "all")
		capSession(t, r.d, r.id, mergeCap)
		child := subSessionOf(t, 1, r.id)
		t.Setenv(terminalSessionEnv, strconv.FormatInt(child, 10))
		return r
	}
	t.Run("the parent's rule", func(t *testing.T) {
		r := setup(t, "umbrella")
		assert.Contains(t, r.ask("gh pr merge 48"), "Parked for the owner")
		assert.Zero(t, guardChecks(t))
	})
	t.Run("no rule", func(t *testing.T) {
		r := setup(t, "")
		assert.NotContains(t, r.ask("gh pr merge 48"), "Parked for the owner")
		assert.Equal(t, 1, guardChecks(t))
	})
	t.Run("a goal that cannot be read", func(t *testing.T) {
		r := setup(t, "")
		_, err := r.d.Exec(`ALTER TABLE watchman_goals RENAME COLUMN merge_cap TO merge_cap_gone`)
		require.NoError(t, err)
		assert.Contains(t, r.ask("gh pr merge 48"), "Parked for the owner")
		assert.Zero(t, guardChecks(t))
	})
}

// mergeCapCLI runs `watchman goal merge-cap --json` on target.
func mergeCapCLI(t *testing.T, target int64, args ...string) (watchmanMergeCapJSON, error) {
	t.Helper()
	_, out, err := goalCLI(t, append([]string{"merge-cap", "--target", strconv.FormatInt(target, 10), "--json"}, args...)...)
	var res watchmanMergeCapJSON
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.Equal(t, err == nil, res.OK)
	return res, err
}

// TestMergeCap_OwnerMenuWritesAnyAllowedMode: what the panel's menu calls: it
// lists and writes every rule the project allows, wider or narrower than the
// one before, and refuses one the project does not.
func TestMergeCap_OwnerMenuWritesAnyAllowedMode(t *testing.T) {
	wb, _ := watchmanFixture(t)
	t.Setenv(terminalSessionEnv, "") // the owner's own shell
	target := goalTarget(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)

	setAutoMerge(t, d, "all")
	res, err := mergeCapCLI(t, target)
	require.NoError(t, err)
	assert.Equal(t, watchmanMergeCapJSON{OK: true, TargetID: target, Cap: "project", Project: "all", Mode: "all",
		Allowed: []string{"project", "umbrella", "off"}}, res)
	for _, c := range []struct{ mode, inForce string }{{"off", "off"}, {"umbrella", "umbrella"}, {"project", "all"}, {"umbrella", "umbrella"}} {
		res, err = mergeCapCLI(t, target, "--mode", c.mode)
		require.NoError(t, err, c.mode)
		assert.Equal(t, []string{c.mode, c.inForce}, []string{res.Cap, res.Mode})
	}

	setAutoMerge(t, d, "off") // the project narrowed later
	res, err = mergeCapCLI(t, target)
	require.NoError(t, err)
	assert.Equal(t, []string{"umbrella", "off"}, []string{res.Cap, res.Mode}, "never more than what is in force")
	assert.Equal(t, []string{"project", "off"}, res.Allowed)
	res, err = mergeCapCLI(t, target, "--mode", "umbrella")
	require.ErrorIs(t, err, db.ErrMergeCapWider)
	assert.Equal(t, []string{"umbrella", "off", db.ErrMergeCapWider.Error()}, []string{res.Cap, res.Mode, res.Error})

	_, err = mergeCapCLI(t, target, "--mode", "all")
	require.ErrorContains(t, err, "--mode is project, umbrella or off")
	res, err = mergeCapCLI(t, plainTarget(t, wb))
	require.ErrorIs(t, err, db.ErrNoWatchmanGoal)
	assert.Equal(t, []string{}, res.Allowed)

	t.Setenv(terminalSessionEnv, "1")
	_, _, err = goalCLI(t, "merge-cap", "--target", strconv.FormatInt(target, 10), "--mode", "off")
	require.ErrorContains(t, err, "under an AI agent")
	assert.Equal(t, 1, countIn(t, `SELECT COUNT(*) FROM watchman_goals WHERE merge_cap = 'umbrella'`))
}

// readsAutoMerge reports whether a Go source names the auto_merge setting.
func readsAutoMerge(src string) bool {
	return slices.ContainsFunc([]string{`"auto_merge"`, `'auto_merge'`, "`auto_merge`", ".WatchmanAutoMerge("},
		func(read string) bool { return strings.Contains(src, read) })
}

func TestMergeMode_OneReaderSeesEveryRead(t *testing.T) {
	for src, want := range map[string]bool{
		`s.Values["auto_merge"].Value`: true,
		"q.QueryRow(`SELECT value FROM watchman_project_settings WHERE project_id = ? AND key = 'auto_merge'`)": true,
		"s.Values[`auto_merge`]":                             true,
		`q.QueryRow("SELECT value ... key='auto_merge'")`:    true,
		`d.WatchmanAutoMerge(1)`:                             true,
		`d.WatchmanMergeRuleFor(ctx, 1, 0, 0) // auto_merge`: false,
		`"auto_merge_max"`:                                   false,
	} {
		assert.Equal(t, want, readsAutoMerge(src), src)
	}
}

// TestMergeMode_OneReader: who merges is read in one place, so no path misses
// a goal's rule. The files listed read the project's setting itself, to show,
// store or move it.
func TestMergeMode_OneReader(t *testing.T) {
	settings := map[string]bool{
		"cmd/watchman_goal.go":                            true, // the key of the hand-over file
		"cmd/watchman_settings.go":                        true,
		"internal/db/watchman_merge_cap.go":               true, // the one reader
		"internal/db/watchman_project_settings.go":        true,
		"internal/hub/actions/handlers/watchman.go":       true,
		"internal/watchmangoal/handover.go":               true,
		"internal/workbenchfolders/merge.go":              true,
		"internal/hub/actions/handlers/watchman_start.go": true,
		"internal/hub/slices/sources/watchman_session.go": true,
	}
	wd, err := os.Getwd()
	require.NoError(t, err)
	root := filepath.Dir(wd)
	read := map[string]bool{}
	for _, dir := range []string{"cmd", "internal"} {
		require.NoError(t, filepath.WalkDir(filepath.Join(root, dir), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path) // #nosec G304 G122 --the repository's own sources
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if readsAutoMerge(string(src)) {
				read[rel] = true
				assert.True(t, settings[rel], "%s reads auto_merge itself: ask db.WatchmanMergeRuleFor who merges", rel)
			}
			return nil
		}))
	}
	assert.True(t, read["internal/db/watchman_merge_cap.go"], "the walk found the sources")
}
